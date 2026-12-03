package backup_test

// 別の PC への復元（元の親機が壊れた想定。同じ PC の別のフォルダ・別の並びでの模擬）:
// 新規インストール → はじめての起動の「バックアップから始める」→ 外部媒体から復元 → DB の移行 → 起動 → 管理者のログイン →
// 社員・部署・権限・伝票の件数・添付と共有資料の SHA-256・版履歴・操作履歴の確認。元の PC 固有の保存先の決めは既定に戻す。

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// countAll は、表ごとの件数。
func countAll(t *testing.T, db *store.DB) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Read().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			tables = append(tables, n)
		}
	}
	_ = rows.Close()
	out := map[string]int64{}
	for _, n := range tables {
		var c int64
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+n+`"`).Scan(&c); err == nil {
			out[n] = c
		}
	}
	return out
}

// hashTree は、フォルダの中のファイルの SHA-256（フォルダからの場所 → SHA-256）。
func hashTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = fileSHA(t, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRestoreOnAnotherPCWithDifferentPaths(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { numbering.UseWatermark(nil) })

	// ---- 元の PC（前の版の並び: data\gyomu.db・data\attachments・data\shared-documents）
	rootA := filepath.Join(t.TempDir(), "PC-A", "Gyomu")
	dbPathA := filepath.Join(rootA, "data", "gyomu.db")
	attA := filepath.Join(rootA, "data", "attachments")
	shA := filepath.Join(rootA, "data", "shared-documents")
	medium := filepath.Join(t.TempDir(), "USB-E", "バックアップ") // 外付けの媒体の模擬（同じ PC の別のフォルダ）
	dbA := openMigrated(t, dbPathA)
	closeA := func() { _ = dbA.Close() }
	t.Cleanup(closeA)

	testfixture.Company(t, dbA, "元の PC の会社")
	dept := testfixture.Department(t, dbA, "D01", "製造部", 0)
	emp := testfixture.Employee(t, dbA, "E001", "山田", "太郎", dept)
	testfixture.User(t, dbA, "admin", "管理者", emp, rbac.RoleCodeAdmin)
	w, err := numbering.OpenWatermark(numbering.DefaultWatermarkPath(rootA))
	if err != nil {
		t.Fatal(err)
	}
	numbering.UseWatermark(w)
	issueQuoteNo(t, dbA)        // Q-2026-0001
	qno := issueQuoteNo(t, dbA) // Q-2026-0002（伝票の番号）
	audit.Record(ctx, dbA.Write(), audit.Entry{Action: audit.ActionSettingUpdate, TargetType: "test", Summary: "元の PC での操作"})

	// 添付ファイル・共有資料（2 つの版）と、その版の履歴
	for rel, body := range map[string]string{"2026/09/見積書.pdf": "%PDF 見積", "2026/09/図面.png": "PNG 図面"} {
		p := filepath.Join(attA, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := timeutil.NowString()
	// 伝票（見積）。番号は発行した番号を使う
	cres, err := dbA.Write().ExecContext(ctx, `INSERT INTO customer (code, name, created_at, updated_at) VALUES ('C001', '取引先', ?, ?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	custID, _ := cres.LastInsertId()
	if _, err := dbA.Write().ExecContext(ctx, `
        INSERT INTO quote (quote_no, customer_id, subject, quoted_on, created_at, updated_at) VALUES (?, ?, '部品の見積', '2026-09-10', ?, ?)`,
		qno, custID, now, now); err != nil {
		t.Fatal(err)
	}
	res0, err := dbA.Write().ExecContext(ctx, `INSERT INTO document (title, target_all, current_version, created_at, updated_at) VALUES ('作業の手順書', 1, 2, ?, ?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	docID, _ := res0.LastInsertId()
	for i, body := range []string{"%PDF 第 1 版", "%PDF 第 2 版"} {
		stored := filepath.ToSlash(filepath.Join("202609", "v"+string(rune('1'+i))+".pdf"))
		p := filepath.Join(shA, filepath.FromSlash(stored))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := dbA.Write().ExecContext(ctx, `
            INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
            VALUES (?, ?, '手順書.pdf', ?, 'pdf', 'pdf', 'application/pdf', ?, ?, ?)`, docID, i+1, stored, len(body), fileSHA(t, p), now); err != nil {
			t.Fatal(err)
		}
	}
	// 元の PC 固有の保存先の決め（新しい PC には無い場所）
	gone := filepath.Join(t.TempDir(), "外付けの媒体の決め", "バックアップ")
	if _, err := dbA.Write().ExecContext(ctx, `INSERT INTO app_setting (key, value, updated_at) VALUES ('backup.dir', ?, ?)`, gone, now); err != nil {
		t.Fatal(err)
	}

	wantCounts := countAll(t, dbA)
	wantAtt, wantShared := hashTree(t, attA), hashTree(t, shA)
	mgrA := backup.NewManager(backup.Options{
		DB: dbA, DataDir: rootA, DatabasePath: dbPathA, AttachmentDir: attA, SharedDocumentDir: shA,
		BackupDir: medium, AppVersion: "test",
	})
	a, err := mgrA.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	numbering.UseWatermark(nil)
	closeA()
	// 元の親機が壊れた（業務データの場所ごと無くなった。外付けの媒体だけが残った）
	if err := os.RemoveAll(rootA); err != nil {
		t.Fatal(err)
	}

	// ---- 新しい PC（新しい並び: database・attachments・shared-documents。別の場所）
	rootB := filepath.Join(t.TempDir(), "新しい PC", "業務データ")
	archive := filepath.Join(medium, a.Name)
	vr, err := backup.InspectFile(ctx, archive, "", rootB)
	if err != nil || !vr.OK || vr.Authenticity != backup.AuthUnverifiable || !vr.OtherPlace {
		t.Fatalf("新しい PC での確かめ: %+v %v", vr, err)
	}
	if _, err := os.Stat(filepath.Dir(rootB)); err == nil {
		t.Error("確かめただけで、業務データの場所（と、そのために作った親のフォルダ）を残しました")
	}
	// 確かめないまま始めようとして断ったときも、作ったフォルダを残さない
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: archive, DataDir: rootB}); kindOf(err) != backup.KindUnverified {
		t.Fatalf("真正性を確かめられないまま始めました: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(rootB)); err == nil {
		t.Error("断ったのに、作ったフォルダを残しました")
	}
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: archive, DataDir: rootB, AcceptUnverified: true}); err != nil {
		t.Fatalf("バックアップから始められません: %v", err)
	}
	// 採番の控え（バックアップに入れたもの）を、置く前に合わせられる
	wm := backup.PendingExtraPath(rootB, "numbering-issued.json")
	if wm == "" {
		t.Fatal("バックアップに採番の控えが入っていません")
	}
	if bw, err := numbering.OpenWatermark(wm); err != nil || bw.Max("quote", "2026") != 2 {
		t.Fatalf("採番の控え: %v", err)
	}

	dbPathB := filepath.Join(rootB, "database", "gyomu.db")
	attB, shB := filepath.Join(rootB, "attachments"), filepath.Join(rootB, "shared-documents")
	res, err := backup.ApplyPendingRestoreDirs(rootB, dbPathB, backup.RestoreDirs{Attachments: attB, SharedDocuments: shB})
	if err != nil || res == nil || !res.OK || !res.OtherPlace || !res.StartFromBackup {
		t.Fatalf("新しい PC への適用: %+v %v", res, err)
	}
	if left := asideLeft(t, rootB, filepath.Join(rootB, "database")); len(left) > 0 {
		t.Errorf("新しい PC に、空のフォルダの退避が残っています: %v", left)
	}

	// DB の移行 → 起動
	dbB := openMigrated(t, dbPathB)
	t.Cleanup(func() { _ = dbB.Close() })
	got := countAll(t, dbB)
	for table, n := range wantCounts {
		if got[table] != n {
			t.Errorf("表「%s」の件数: 元 %d・戻したもの %d", table, n, got[table])
		}
	}
	for _, table := range []string{"employee", "department", "app_user", "user_role", "quote", "document_version", "audit_log"} {
		if got[table] == 0 {
			t.Errorf("表「%s」が空です（試験のデータが入っていません）", table)
		}
	}
	if gotAtt := hashTree(t, attB); !sameMap(gotAtt, wantAtt) {
		t.Errorf("添付ファイルの SHA-256: 元 %v・戻したもの %v", wantAtt, gotAtt)
	}
	if gotShared := hashTree(t, shB); !sameMap(gotShared, wantShared) {
		t.Errorf("共有資料の SHA-256: 元 %v・戻したもの %v", wantShared, gotShared)
	}
	var summary string
	_ = dbB.Read().QueryRowContext(ctx, `SELECT summary FROM audit_log WHERE target_type = 'test'`).Scan(&summary)
	if summary != "元の PC での操作" {
		t.Errorf("操作履歴が戻っていません: %q", summary)
	}
	// 管理者のログイン
	sessions := auth.NewSessionManager(dbB, time.Hour)
	authn := auth.NewAuthenticator(dbB, sessions, auth.LoginPolicy{MaxFailures: 5, Lockout: time.Minute})
	if lr, err := authn.Login(ctx, "admin", testfixture.TestPassword, "127.0.0.1", "test"); err != nil || lr == nil {
		t.Fatalf("新しい PC で管理者がログインできません: %v", err)
	}

	// 元の PC 固有の保存先の決めは、この PC に無いため既定に戻す。クラウド連携の有効化し直しを案内する
	mgrB := backup.NewManager(backup.Options{
		DB: dbB, DataDir: rootB, DatabasePath: dbPathB, AttachmentDir: attB, SharedDocumentDir: shB,
		BackupDir: filepath.Join(rootB, "backups"), AppVersion: "test",
	})
	notes := mgrB.AfterRestore(ctx, res)
	if v := setting(t, dbB, "backup.dir"); v != "" {
		t.Errorf("元の PC の保存先の決めが残っています: %s", v)
	}
	joined := strings.Join(notes, " ")
	// 入れ直すものが 3 つとも案内に出ていることを確かめる（クラウド連携は、無償のローカル版には無いため案内しない）
	if !strings.Contains(joined, "既定の保存先") || !strings.Contains(joined, "入れ直") {
		t.Errorf("案内: %v", notes)
	}
	for _, want := range []string{"パスフレーズ", "給与・会計", "社外送信"} {
		if !strings.Contains(joined, want) {
			t.Errorf("戻したあとに入れ直すものの案内に %q がありません: %v", want, notes)
		}
	}
	if strings.Contains(joined, "クラウド") {
		t.Errorf("ローカル版に無いクラウド連携を案内しています: %v", notes)
	}
	if lr := mgrB.LastRestore(ctx); lr == nil || !lr.OK {
		t.Errorf("最後の復元の記録: %+v", lr)
	}
	if err := backup.FinishAppliedRestore(rootB); err != nil {
		t.Fatal(err)
	}
	// 新しい PC で作るバックアップは、新しい PC の鍵で署名される
	b2, err := mgrB.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil || b2.Authenticity != backup.AuthVerified {
		t.Fatalf("新しい PC でのバックアップ: %+v %v", b2, err)
	}
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
