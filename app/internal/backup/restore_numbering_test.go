package backup_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 本番と同じフォルダ構成の作業場所。
type restoreEnv struct {
	dataDir, dbPath, attachDir, backupDir string
}

func newRestoreEnv(t *testing.T) restoreEnv {
	t.Helper()
	dataDir := t.TempDir()
	e := restoreEnv{
		dataDir:   dataDir,
		dbPath:    filepath.Join(dataDir, "data", "gyomu.db"),
		attachDir: filepath.Join(dataDir, "data", "attachments"),
		backupDir: filepath.Join(dataDir, "backups"),
	}
	for _, d := range []string{e.attachDir, e.backupDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func openMigrated(t *testing.T, path string) *store.DB {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("DB を開けません: %v", err)
	}
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	return db
}

func (e restoreEnv) manager(db *store.DB) *backup.Manager {
	return backup.NewManager(backup.Options{
		DB: db, DataDir: e.dataDir, DatabasePath: e.dbPath, AttachmentDir: e.attachDir,
		BackupDir: e.backupDir, AppVersion: "test", KeepGens: 5,
	})
}

// issueQuoteNo は見積番号を 1 つ発行して確定する。
func issueQuoteNo(t *testing.T, db *store.DB) string {
	t.Helper()
	on, err := timeutil.ParseDate("2026-09-10", timeutil.JST)
	if err != nil {
		t.Fatal(err)
	}
	var no string
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		var err error
		no, err = numbering.Next(context.Background(), tx, numbering.CodeQuote, on, 4)
		return err
	}); err != nil {
		t.Fatalf("採番に失敗しました: %v", err)
	}
	return no
}

func counterNext(t *testing.T, db *store.DB) int64 {
	t.Helper()
	var next int64
	err := db.Read().QueryRowContext(context.Background(),
		`SELECT next_seq FROM numbering_counter WHERE code = 'quote' AND period = '2026'`).Scan(&next)
	if err != nil {
		t.Fatalf("採番カウンターを読めません: %v", err)
	}
	return next
}

// restartWithPendingRestore は、アプリの再起動時と同じ順序で復元を適用する
// （cmd/gyomu/main.go の手順: 控えを読む → 差し替え前の DB から拾う → 差し替え → 開く → 突き合わせ）。
func restartWithPendingRestore(t *testing.T, e restoreEnv) (*store.DB, *numbering.Watermark, []numbering.Adjustment) {
	t.Helper()
	ctx := context.Background()
	w, err := numbering.OpenWatermark(numbering.DefaultWatermarkPath(e.dataDir))
	if err != nil {
		t.Fatalf("控えを読めません: %v", err)
	}
	if !backup.HasPendingRestoreAt(e.dataDir) {
		t.Fatal("復元の予約がありません")
	}
	issued, err := numbering.CaptureFromDatabase(ctx, e.dbPath)
	if err != nil {
		t.Fatalf("差し替え前の DB から番号を拾えません: %v", err)
	}
	if _, err := w.Merge(issued); err != nil {
		t.Fatal(err)
	}
	res, err := backup.ApplyPendingRestore(e.dataDir, e.dbPath, e.attachDir)
	if err != nil || res == nil || !res.OK {
		t.Fatalf("復元を適用できません: %+v err=%v", res, err)
	}
	if err := backup.FinishAppliedRestore(e.dataDir); err != nil {
		t.Fatal(err)
	}
	db := openMigrated(t, e.dbPath)
	t.Cleanup(func() { _ = db.Close() })
	numbering.UseWatermark(w)
	adj, err := numbering.Reconcile(ctx, db, w)
	if err != nil {
		t.Fatalf("採番の突き合わせに失敗しました: %v", err)
	}
	return db, w, adj
}

// バックアップ後に発行した番号は、そのバックアップから復元しても再発行しないこと。
//
// 復元で DB 全体（採番カウンターを含む）が過去へ戻るため、何もしなければ
// 取引先へ渡した見積書と同じ番号をもう一度発行してしまう。
func TestRestoreDoesNotReuseIssuedNumbers(t *testing.T) {
	ctx := context.Background()
	e := newRestoreEnv(t)
	t.Cleanup(func() { numbering.UseWatermark(nil) })

	db := openMigrated(t, e.dbPath)
	testfixture.Company(t, db, "テスト株式会社")
	w, err := numbering.OpenWatermark(numbering.DefaultWatermarkPath(e.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	numbering.UseWatermark(w)

	if got := issueQuoteNo(t, db); got != "Q-2026-0001" {
		t.Fatalf("1 件目 = %s", got)
	}
	issueQuoteNo(t, db) // Q-2026-0002

	archive, err := e.manager(db).Create(ctx, backup.CreateOptions{Note: "採番テスト"})
	if err != nil {
		t.Fatal(err)
	}

	// バックアップの後に発行（取引先へ渡した想定）
	issueQuoteNo(t, db) // Q-2026-0003
	if got := issueQuoteNo(t, db); got != "Q-2026-0004" {
		t.Fatalf("4 件目 = %s", got)
	}

	if _, err := e.manager(db).PrepareRestore(ctx, archive.Name, backup.RestoreOptions{}); err != nil {
		t.Fatalf("復元を準備できません: %v", err)
	}
	_ = db.Close()
	numbering.UseWatermark(nil)

	db2, _, adj := restartWithPendingRestore(t, e)

	// 突き合わせる前の状態を確かめるため、調整の記録を見る:
	// 復元で DB のカウンターは「次は 3」に戻っており、それを「次は 5」へ進めたはず
	if len(adj) != 1 || adj[0].Code != "quote" || adj[0].From != 3 || adj[0].To != 5 {
		t.Fatalf("カウンターの調整が想定と異なります: %+v", adj)
	}
	if got := counterNext(t, db2); got != 5 {
		t.Fatalf("調整後のカウンター = %d（5 のはず）", got)
	}
	if got := issueQuoteNo(t, db2); got != "Q-2026-0005" {
		t.Fatalf("復元後の番号が %s でした。Q-2026-0003 を再発行すると取引先の書類と重複します", got)
	}
}

// 控えのファイルが失われていても、差し替え前の DB から発行済みの番号を拾い直すこと。
func TestRestoreWithoutWatermarkFileUsesPreRestoreDatabase(t *testing.T) {
	ctx := context.Background()
	e := newRestoreEnv(t)
	t.Cleanup(func() { numbering.UseWatermark(nil) })

	db := openMigrated(t, e.dbPath)
	testfixture.Company(t, db, "テスト株式会社")
	numbering.UseWatermark(nil) // 控えなしで発行した（古い版で発行した）状態を作る

	issueQuoteNo(t, db) // 0001
	archive, err := e.manager(db).Create(ctx, backup.CreateOptions{Note: "控えなし"})
	if err != nil {
		t.Fatal(err)
	}
	issueQuoteNo(t, db) // 0002
	issueQuoteNo(t, db) // 0003

	if _, err := e.manager(db).PrepareRestore(ctx, archive.Name, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_ = os.Remove(numbering.DefaultWatermarkPath(e.dataDir))

	db2, w, _ := restartWithPendingRestore(t, e)
	if w.Max("quote", "2026") != 3 {
		t.Fatalf("差し替え前の DB から拾った最大番号 = %d（3 のはず）", w.Max("quote", "2026"))
	}
	if got := issueQuoteNo(t, db2); got != "Q-2026-0004" {
		t.Fatalf("復元後の番号 = %s（Q-2026-0004 のはず）", got)
	}
}

// 通常のトランザクションのロールバックは番号を消費しないこと（番号が飛ばない）。
// 復元の保護（控え）は「確定した採番」だけを記録するため、ここは従来どおりになる。
func TestRollbackDoesNotConsumeNumberOrWatermark(t *testing.T) {
	ctx := context.Background()
	e := newRestoreEnv(t)
	t.Cleanup(func() { numbering.UseWatermark(nil) })

	db := openMigrated(t, e.dbPath)
	t.Cleanup(func() { _ = db.Close() })
	testfixture.Company(t, db, "テスト株式会社")
	w, err := numbering.OpenWatermark(numbering.DefaultWatermarkPath(e.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	numbering.UseWatermark(w)

	issueQuoteNo(t, db) // 0001

	on, _ := timeutil.ParseDate("2026-09-10", timeutil.JST)
	failed := errors.New("業務の登録に失敗した")
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		no, err := numbering.Next(ctx, tx, numbering.CodeQuote, on, 4)
		if err != nil {
			return err
		}
		if no != "Q-2026-0002" {
			t.Errorf("トランザクション内の番号 = %s", no)
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("想定したエラーになりません: %v", err)
	}
	if got := w.Max("quote", "2026"); got != 1 {
		t.Fatalf("ロールバックした採番が控えに記録されました（控え = %d）", got)
	}
	if got := issueQuoteNo(t, db); got != "Q-2026-0002" {
		t.Fatalf("ロールバック後の番号 = %s（番号が飛んでいます）", got)
	}
	if got := w.Max("quote", "2026"); got != 2 {
		t.Fatalf("確定した採番が控えに記録されていません（控え = %d）", got)
	}
}

// バックアップの保存先に書き込めなくても、状態として報告され、保存先を直せば元に戻ること。
// （起動を止めない。業務 DB の故障とは区別する）
func TestBackupDirProblemIsReportedAndRecoverable(t *testing.T) {
	ctx := context.Background()
	e := newRestoreEnv(t)
	db := openMigrated(t, e.dbPath)
	t.Cleanup(func() { _ = db.Close() })
	testfixture.Company(t, db, "テスト株式会社")

	// 保存先に「ファイル」がある（フォルダを作れない）状態
	blocked := filepath.Join(e.dataDir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := backup.NewManager(backup.Options{
		DB: db, DataDir: e.dataDir, DatabasePath: e.dbPath, AttachmentDir: e.attachDir,
		BackupDir: filepath.Join(blocked, "backups"), AppVersion: "test",
	})
	h := mgr.CheckHealth()
	if h.OK || h.Problem == "" || h.Remedy == "" {
		t.Fatalf("保存先の問題が報告されません: %+v", h)
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "失敗するはず"}); err == nil {
		t.Fatal("書き込めない保存先へのバックアップが成功扱いになりました")
	}
	if mgr.Health().OK {
		t.Fatal("失敗したのに状態が正常のままです")
	}
	if list, err := mgr.List(); err != nil || len(list) != 0 {
		t.Fatalf("一覧は空で返るはずです: %v %v", list, err)
	}

	// 相対パスは受け付けない（どこに保存されるか分からなくなるため）
	if _, err := mgr.ChangeBackupDir("backups2"); err == nil {
		t.Fatal("相対パスの保存先を受け付けました")
	}
	fixed := filepath.Join(e.dataDir, "backups-fixed")
	h2, err := mgr.ChangeBackupDir(fixed)
	if err != nil || !h2.OK {
		t.Fatalf("正しい保存先に直せません: %+v %v", h2, err)
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "直したあと"}); err != nil {
		t.Fatalf("保存先を直したあともバックアップできません: %v", err)
	}
	if !mgr.Health().OK {
		t.Fatalf("成功したのに状態が異常のままです: %+v", mgr.Health())
	}
}
