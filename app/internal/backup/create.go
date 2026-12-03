package backup

// バックアップの作成。
//
//  1. 暗号化の決めを確かめる（暗号化すると決めているのにパスフレーズが使えなければ、何も書かずにやめる）
//  2. 前に止まった作業の残りを片付け、保存先に書き込めるかと、作業に要る空き容量（見積もり）を確かめる
//  3. 業務データの場所の作業領域（.work-*）で、DB の一貫した写し（VACUUM INTO）→ 書庫（manifest・署名）→ 暗号化 を作る
//  4. 保存先の空きを書庫の実の大きさで確かめてから、完成したファイルだけを途中の名前で書き、
//     読み戻して SHA-256 を照合し、上書きしない名前の付け替えで置く（途中で失敗したら、途中のファイルを片付ける）
//  5. 記録（backup_archive・backup_medium_log）を残し、古い世代を消す（消せなくても作成は成功。注意として残す）

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/timeutil"
)

const (
	// workReserve は、作業のあとも業務データのドライブに残す空き（業務のデータベースを守るため）
	workReserve int64 = 256 << 20
	// destReserve は、保存先に残す空き
	destReserve int64 = 16 << 20
	// preChangeDirName は、前の版が「AI の変更の直前の写し」を置いた場所（保存先の中）。このアプリは作らない。
	// 前の版が途中で止まって残したファイルの片付け（cleanupWorkLocked）にだけ使う
	preChangeDirName = "pre-ai"
)

// 試験で差し替える口（export_test.go）。ふだんは nil・os.Remove。
var (
	// hookAfterWrite は、保存先へ途中の名前で書き終えた直後に呼ぶ（誤りを返すと、書き込みの失敗として扱う）
	hookAfterWrite func(partial string) error
	// hookBeforePlace は、名前を付け替える直前に呼ぶ（同じ名前のファイルが先にできた場合を試す）
	hookBeforePlace func(final string)
	removeFile      = os.Remove
)

// CreateOptions はバックアップ作成時の指定。
type CreateOptions struct {
	// Note は「自動」「手動」など、一覧に表示する説明。
	Note string
	// Passphrase が空でなければ、このパスフレーズで暗号化する（空なら、暗号化の決め〔保存・バックアップ設定〕に従う）。
	Passphrase string
	// Auto は自動のバックアップ（最後の実行の記録に「自動」と残す）
	Auto bool
	// PreRestore は、復元の前の退避（名前を pre-restore- にし、世代の削除をしない）
	PreRestore bool
}

// Create はバックアップを 1 件作成する。
func (m *Manager) Create(ctx context.Context, opt CreateOptions) (*Archive, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	defer m.track(ActivityCreate, "バックアップを作っています")()
	// 前に止まった作業の残りを片付ける（いちばん外の操作の最初だけ。入れ子の作成〔復元の前の退避〕では、動いている作業領域を消さない）
	m.cleanupWorkLocked()
	a, err := m.createLocked(ctx, opt)
	if !opt.PreRestore {
		m.recordRun(ctx, opt, a, err)
	}
	return a, err
}

// recordRun は、最後に作った結果（自動・手動）を残す（画面とお知らせで、失敗の理由と直し方を示す）。
func (m *Manager) recordRun(ctx context.Context, opt CreateOptions, a *Archive, err error) {
	r := RunRecord{At: timeutil.NowString(), Seq: runSeq.Add(1), Kind: "manual", OK: err == nil}
	if opt.Auto {
		r.Kind = "auto"
	}
	if a != nil {
		r.Name, r.Warnings = a.Name, a.Warnings
	}
	if err != nil {
		r.Problem = err.Error()
		if be := AsError(err); be != nil {
			r.ErrorKind, r.Problem, r.Remedy = be.Kind, be.Message, be.Remedy
		}
	}
	m.saveLastRun(ctx, r)
	if r.OK {
		// 最後に作れたとき（失敗が続いても、最後に作れた日時を画面に出す）
		m.saveLastSuccess(ctx, r)
	}
}

// builtArchive は、作業領域で作り終えた書庫。
type builtArchive struct {
	path     string
	sum      string
	size     int64
	manifest Manifest
	keyID    string
}

func (m *Manager) createLocked(ctx context.Context, opt CreateOptions) (*Archive, error) {
	dir := m.BackupDir() // いまの保存先へ作る（結果を保存先の状態に映す）
	pass := opt.Passphrase
	if pass == "" {
		p, err := m.autoPassphrase()
		if err != nil {
			return nil, err
		}
		pass = p
	}

	// 保存先（媒体が外れた・書き込めない・見つからない）
	if h := probeDest(dir); !h.OK {
		e := &Error{Kind: h.Kind, Message: h.Problem, Remedy: h.Remedy}
		m.markProblem(dir, e)
		return nil, e
	}
	if m.useStore(opt) {
		// 世代の置き場へ（変わっていないファイルは写し直さない）
		return m.createGenLocked(ctx, opt, pass, dir)
	}

	// 作業に要る空き（見積もり）。業務のデータベースと同じドライブのため、足りなければ作らない
	est := m.estimateBytes()
	need := est*2 + workReserve
	if pass != "" {
		need += est
	}
	if free, err := m.freeBytes(m.dataDir); err == nil && free < uint64(need) {
		return nil, &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("業務データの場所の空き容量が足りないため、バックアップを作れません（作業に要る見積もり %s・空き %s）。",
				humanBytes(uint64(need)), humanBytes(free)),
			Remedy: "業務データのドライブの空きを増やしてから、もう一度お試しください（業務のデータベースを守るため、空きが少ないときは作りません）。"}
	}

	work, err := m.newWorkDir()
	if err != nil {
		return nil, fmt.Errorf("作業領域を作れません: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	b, err := m.buildArchive(ctx, work, opt, pass)
	if err != nil {
		return nil, err
	}

	// 保存先の空き（書庫の実の大きさで確かめる。保存先には、まだ何も書いていない）
	if free, err := m.freeBytes(dir); err == nil && free < uint64(b.size+destReserve) {
		e := &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("保存先の空き容量が足りません（バックアップ %s・空き %s）。保存先には何も書いていません。",
				humanBytes(uint64(b.size)), humanBytes(free)),
			Remedy: "保存先の空きを増やすか、空きの多い媒体を保存先にしてください。古いバックアップを別の媒体へ移すと空きます。"}
		m.markProblem(dir, e)
		return nil, e
	}

	prefix := autoPrefix
	if opt.PreRestore {
		prefix = preRestorePrefix
	}
	suffix := ".zip"
	if pass != "" {
		suffix = ".zip.enc"
	}
	name, path, err := placeFile(b.path, dir, prefix+"-"+stampNow(), suffix, b.sum)
	if err != nil {
		m.markProblem(dir, err)
		return nil, err
	}
	m.markOK(dir)

	var warnings []string
	if !opt.PreRestore {
		if m.format == FormatArchive {
			warnings = m.rotate(dir)
		} else {
			// 世代の置き場を使うときは、前の形式の書庫も、世代と同じ決まり（毎日・毎週・毎月）で片付ける
			warnings = m.pruneLocked(ctx, dir)
		}
	}
	for _, w := range warnings {
		slog.Warn("バックアップは作れましたが、古い世代を消せませんでした", "detail", w)
	}

	auth := AuthUnverifiable
	switch {
	case b.keyID != "":
		auth = AuthVerified
	case pass != "":
		auth = AuthPassphrase
	}
	now := timeutil.NowString()
	rec := archiveRecord{
		Name: name, SHA256: b.sum, Size: b.size, Encrypted: pass != "", Note: opt.Note,
		ArchiveCreatedAt: b.manifest.CreatedAt, KeyID: b.keyID, Origin: "here", Warnings: warnings,
		VerifiedAt: now, VerifyOK: sql.NullBool{Bool: true, Valid: true},
		VerifyMessage: "作ったときに、保存先へ書いたファイルを読み戻して照合しました（記録と一致）。",
		Authenticity:  auth,
	}
	m.saveRecord(ctx, rec)
	vol := m.volume(dir)
	same, _ := samePhysicalDisk(m.volume(m.dbPath), vol)
	m.saveMedium(ctx, name, b.sum, "created", dir, vol, same)

	return &Archive{
		Name: name, Path: path, CreatedAt: b.manifest.CreatedAt, SizeBytes: b.size, Encrypted: pass != "",
		Note: opt.Note, Readable: pass == "", SchemaVersion: b.manifest.SchemaVersion, PreRestore: opt.PreRestore,
		SHA256: b.sum, Recorded: true, State: StateOK, StateMessage: rec.VerifyMessage, CheckedAt: now,
		Authenticity: auth, Warnings: warnings,
	}, nil
}

// useStore は、世代の置き場へ作るか（前の形式にするのは、形式を FormatArchive にしたとき・このときだけ別のパスフレーズで暗号化する
// 持ち出し用の書庫）。
func (m *Manager) useStore(opt CreateOptions) bool {
	return m.format != FormatArchive && opt.Passphrase == ""
}

// estimateBytes は、書庫に入れるものの大きさの見積もり（圧縮する前）。
func (m *Manager) estimateBytes() int64 {
	return fileSize(m.dbPath) + fileSize(m.dbPath+"-wal") + 1<<20 +
		treeSize(m.attachmentDir) + treeSize(m.sharedDocDir) + treeSize(m.mailDir)
}

// newWorkDir は、業務データの場所に作業領域を作る（平文の写しを保存先へ置かないため）。
func (m *Manager) newWorkDir() (string, error) {
	if err := os.MkdirAll(m.dataDir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(m.dataDir, workPrefix)
}

// buildArchive は、作業領域で書庫を作る（DB の一貫した写し → 書庫 → 必要なら暗号化）。
func (m *Manager) buildArchive(ctx context.Context, work string, opt CreateOptions, pass string) (*builtArchive, error) {
	if m.db == nil {
		return nil, errors.New("データベースが開かれていません")
	}
	// WAL を本体へ書き戻してから、一貫した写しを作る（写しを取る間の書き込みは写しに入らない。業務は止めない）
	if err := m.db.Checkpoint(ctx); err != nil {
		return nil, fmt.Errorf("データベースの書き戻しに失敗しました: %w", err)
	}
	snapshot := filepath.Join(work, "snapshot.db")
	if _, err := m.db.Read().ExecContext(ctx, `VACUUM INTO ?`, snapshot); err != nil {
		return nil, fmt.Errorf("データベースの一貫した写しを作れません: %w", err)
	}
	schema, counts, err := snapshotFacts(ctx, snapshot)
	if err != nil {
		return nil, fmt.Errorf("データベースの写しを確かめられません: %w", err)
	}
	dbSum, dbSize, err := hashFile(snapshot)
	if err != nil {
		return nil, err
	}
	mf := Manifest{
		FormatVersion: ManifestVersion, CreatedAt: timeutil.NowString(), AppVersion: m.appVersion,
		SchemaVersion: schema, DatabaseSHA256: dbSum, DatabaseBytes: dbSize,
		Attachments: map[string]string{}, SharedDocuments: map[string]string{}, MailAttachments: map[string]string{}, Extras: map[string]ExtraFile{},
		Counts: counts, SourceDataDir: m.dataDir, Note: opt.Note,
	}
	key, kerr := m.signingKey()
	if kerr != nil {
		// 鍵を作れなくても、バックアップは止めない（真正性は「確かめられない」になる。中身の SHA-256 は確かめられる）
		slog.Warn("バックアップの署名の鍵を用意できません（署名なしで作ります）", "error", kerr)
		key = nil
	}
	zipPath := filepath.Join(work, "archive.zip")
	if err := m.writeZip(zipPath, snapshot, &mf, key); err != nil {
		return nil, err
	}
	_ = os.Remove(snapshot)

	final := zipPath
	if pass != "" {
		enc := zipPath + ".enc"
		if err := encryptFile(zipPath, enc, pass); err != nil {
			return nil, err
		}
		_ = os.Remove(zipPath)
		final = enc
	}
	sum, size, err := hashFile(final)
	if err != nil {
		return nil, err
	}
	b := &builtArchive{path: final, sum: sum, size: size, manifest: mf}
	if key != nil {
		b.keyID = key.id
	}
	return b, nil
}

// writeZip は、書庫を作る（DB → 添付ファイル → 共有資料 → DB の外のファイル → manifest と署名）。
func (m *Manager) writeZip(path, snapshot string, mf *Manifest, key *signKey) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("バックアップのファイルを作れません: %w", err)
	}
	zw := zip.NewWriter(out)
	fail := func(err error) error {
		_ = zw.Close()
		_ = out.Close()
		return err
	}
	if _, _, err := addFileHashed(zw, snapshot, dbEntryName); err != nil {
		return fail(err)
	}
	n, size, err := addTree(zw, m.attachmentDir, attachPrefix, mf.Attachments)
	if err != nil {
		return fail(fmt.Errorf("添付ファイルをバックアップできません: %w", err))
	}
	mf.AttachmentCount, mf.AttachmentBytes = n, size
	// 共有資料（すべての版のファイル）。版のファイルは追記だけで、DB に登録する前に置くため、DB の写しが指すファイルは必ずここにある
	n, size, err = addTree(zw, m.sharedDocDir, sharedDocPrefix, mf.SharedDocuments)
	if err != nil {
		return fail(fmt.Errorf("共有資料をバックアップできません: %w", err))
	}
	mf.SharedDocumentCount, mf.SharedDocumentBytes = n, size
	// 社内メールの添付。実体は送る前に置き、DB に登録してからは消さない（消すのは DB の行を消したあと）ため、
	// DB の写しが指すファイルは必ずここにある。置き場を決めていないとき（前の版の組み立て）は入れない
	if m.mailDir != "" {
		n, size, err = addTree(zw, m.mailDir, mailAttachPrefix, mf.MailAttachments)
		if err != nil {
			return fail(fmt.Errorf("社内メールの添付をバックアップできません: %w", err))
		}
		mf.MailIncluded, mf.MailAttachmentCount, mf.MailAttachmentBytes = true, n, size
	}
	// DB の外のファイル（採番の控え・設定ファイルの写し）。無ければ入れない
	for _, x := range []struct{ name, src string }{
		{extraWatermark, filepath.Join(m.dataDir, extraWatermark)},
		{extraConfig, m.configPath},
	} {
		if x.src == "" {
			continue
		}
		if st, err := os.Stat(x.src); err != nil || st.IsDir() {
			continue
		}
		sum, n, err := addFileHashed(zw, x.src, extrasPrefix+x.name)
		if err != nil {
			return fail(err)
		}
		mf.Extras[x.name] = ExtraFile{SHA256: sum, Bytes: n}
	}
	// manifest は最後に書く（集計が確定してから）。書いたそのままの中身に署名する
	raw, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := addBytes(zw, manifestName, raw); err != nil {
		return fail(err)
	}
	if key != nil {
		sraw, err := json.Marshal(key.sign(raw))
		if err != nil {
			return fail(err)
		}
		if err := addBytes(zw, signatureName, sraw); err != nil {
			return fail(err)
		}
	}
	if err := zw.Close(); err != nil {
		_ = out.Close()
		return fmt.Errorf("バックアップを書き出せません: %w", err)
	}
	serr := out.Sync()
	cerr := out.Close()
	return errors.Join(serr, cerr)
}

// addTree は、フォルダの中のファイルを書庫へ入れる（受け取りの途中の一時ファイル .incoming は入れない）。
// sums に「フォルダからの場所 → SHA-256」を入れ、数と大きさの合計を返す。フォルダが無ければ何もしない。
func addTree(zw *zip.Writer, root, prefix string, sums map[string]string) (int, int64, error) {
	if root == "" {
		return 0, 0, nil
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return 0, 0, nil
	}
	var (
		count int
		total int64
	)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".incoming" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		sum, n, err := addFileHashed(zw, p, prefix+rel)
		if err != nil {
			return err
		}
		sums[rel] = sum
		count++
		total += n
		return nil
	})
	return count, total, err
}

// snapshotFacts は、DB の写しを読むだけで開き（ファイルは変えない）、適用済みのマイグレーションの版と、表ごとの件数を数える。
func snapshotFacts(ctx context.Context, path string) (int, map[string]int64, error) {
	c, err := openReadOnly(path)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = c.Close() }()
	var schema int
	if err := c.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migration`).Scan(&schema); err != nil {
		return 0, nil, fmt.Errorf("マイグレーションの版を読めません: %w", err)
	}
	counts, err := countRows(ctx, c)
	return schema, counts, err
}

// openReadOnly は、DB のファイルを読むだけで開く（WAL・ロックのファイルも作らない）。
func openReadOnly(path string) (*sql.DB, error) {
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("ファイルの場所に ? や # は使えません")
	}
	return sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
}

// countRows は、表ごとの件数を数える（数えられない表は飛ばす）。
func countRows(ctx context.Context, c *sql.DB) (map[string]int64, error) {
	rows, err := c.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("表の一覧を読めません: %w", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			names = append(names, n)
		}
	}
	_ = rows.Close()
	out := make(map[string]int64, len(names))
	for _, n := range names {
		var c64 int64
		if err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+strings.ReplaceAll(n, `"`, `""`)+`"`).Scan(&c64); err == nil {
			out[n] = c64
		}
	}
	return out, nil
}

// placeFile は、完成したファイル src を保存先 dir に置く。途中の名前で書いて同期し、読み戻して SHA-256 を照合してから、
// 上書きしない名前の付け替えで置く（同じ名前があれば、次の名前を選ぶ）。途中で失敗したら、途中のファイルを片付ける。
func placeFile(src, dir, base, suffix, sum string) (string, string, error) {
	name, final, err := uniqueArchiveName(dir, base, suffix)
	if err != nil {
		return "", "", &Error{Kind: KindOther, Message: err.Error()}
	}
	partial := filepath.Join(dir, name+partialMarker+randomHex(4))
	if err := copyToNew(src, partial); err != nil {
		_ = os.Remove(partial)
		return "", "", writeFailure("保存先に書き込む", err)
	}
	if hookAfterWrite != nil {
		if err := hookAfterWrite(partial); err != nil {
			_ = os.Remove(partial)
			return "", "", writeFailure("保存先に書き込む", err)
		}
	}
	got, _, err := hashFile(partial)
	if err != nil {
		_ = os.Remove(partial)
		return "", "", writeFailure("保存先に書いたファイルを読み戻す", err)
	}
	if got != sum {
		_ = os.Remove(partial)
		return "", "", &Error{Kind: KindReadBack,
			Message: "保存先に書いたファイルを読み戻すと、内容が違いました（媒体の故障の可能性があります）。途中まで書いたファイルは片付けました。",
			Remedy:  "媒体を確かめるか、別の媒体を保存先にしてから、もう一度お試しください。"}
	}
	for i := 0; i < 20; i++ {
		if hookBeforePlace != nil {
			hookBeforePlace(final)
		}
		err = renameNoReplace(partial, final)
		if err == nil {
			return name, final, nil
		}
		if !isExistError(err) {
			_ = os.Remove(partial)
			return "", "", writeFailure("保存先にファイルを置く", err)
		}
		// 同じ名前のファイルが先にできた（上書きしない。次の名前を選ぶ）
		if name, final, err = uniqueArchiveName(dir, base, suffix); err != nil {
			break
		}
	}
	_ = os.Remove(partial)
	return "", "", &Error{Kind: KindOther, Message: "バックアップのファイル名を決められませんでした（同じ名前のファイルがあります）。",
		Remedy: "保存先のファイルを確かめてから、もう一度お試しください。"}
}

// copyToNew は、src を新しいファイル dst へ写して同期する（dst が既にあれば誤り）。
func copyToNew(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := io.Copy(out, in)
	serr := out.Sync()
	cerr := out.Close()
	return errors.Join(werr, serr, cerr)
}

// rotate は、世代数を超えた古い自動・手動のバックアップ（backup-*）を消す（復元の前の退避・ほかの名前のファイルは消さない）。
// 消せなかったものは注意として返す（作成は成功のまま）。
func (m *Manager) rotate(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{"古い世代を調べられませんでした: " + err.Error()}
	}
	type item struct {
		name string
		mod  time.Time
		size int64
	}
	var list []item
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !isArchiveName(n) || !strings.HasPrefix(n, autoPrefix+"-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, item{n, info.ModTime(), info.Size()})
	}
	if len(list) <= m.keepGens {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].mod.Equal(list[j].mod) {
			return list[i].mod.After(list[j].mod)
		}
		return list[i].name > list[j].name
	})
	// 試しの復元で戻せることを確かめた、いちばん新しいものは、世代の数を超えても消さない
	// （新しいものの試しの復元が続けて失敗しても、戻せる世代を 1 つは残す）
	recs := m.recordsByName(context.Background())
	keepRestorable := ""
	for _, it := range list {
		if r, _ := pickRecord(recs[it.name], it.size); r != nil && r.VerifyOK.Valid && r.VerifyOK.Bool && r.TestRestoreOK.Valid && r.TestRestoreOK.Bool {
			keepRestorable = it.name
			break
		}
	}
	var warnings []string
	for _, it := range list[m.keepGens:] {
		if it.name == keepRestorable {
			slog.Info("試しの復元で戻せることを確かめた最新のバックアップのため、世代の数を超えても残します", "name", it.name)
			continue
		}
		if err := removeFile(filepath.Join(dir, it.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("古い世代（%s）を消せませんでした（%v）。このままでは保存先の空きが減っていきます。", it.name, err))
		}
	}
	return warnings
}

// CleanupWork は、前に止まった作業の残り（業務データの場所の .work-*・保存先の途中のファイルと前の版の作業領域・
// 印を付ける前に止まった復元の作業領域）を片付ける。起動のときと、作る前に呼ぶ。片付けた数を返す。
func (m *Manager) CleanupWork() int {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.cleanupWorkLocked()
}

func (m *Manager) cleanupWorkLocked() int {
	n := removeEntries(m.dataDir, func(name string, dir bool) bool { return dir && strings.HasPrefix(name, workPrefix) })
	bdir := m.BackupDir()
	n += removeEntries(bdir, func(name string, dir bool) bool {
		// 前の版は、保存先の中に作業領域（平文の DB の写し）を作っていた
		return (dir && strings.HasPrefix(name, workPrefix)) || (!dir && strings.Contains(name, partialMarker))
	})
	n += removeEntries(filepath.Join(bdir, preChangeDirName), func(name string, dir bool) bool {
		return !dir && strings.Contains(name, partialMarker)
	})
	// 世代の置き場の、止まった作業の残り（途中のファイル・書き終えた印の無い世代）。ほかの作業が動いていれば、次の回にする
	if st := openStore(bdir); st.present() {
		if res, err := st.sweep(context.Background(), false); err == nil && !res.Deferred {
			n += res.RemovedTmp + res.RemovedGens
		}
	}
	if st, err := os.Stat(m.pendingDir()); err == nil && st.IsDir() && !HasPendingRestoreAt(m.dataDir) {
		if os.RemoveAll(m.pendingDir()) == nil {
			n++
		}
	}
	// 前の版の確かめは、%TEMP% に平文で戻していた（1 時間より前のものだけ片付ける）
	old := time.Now().Add(-time.Hour)
	n += removeEntries(os.TempDir(), func(name string, dir bool) bool {
		if !dir || !strings.HasPrefix(name, "gyomu-verify-") {
			return false
		}
		st, err := os.Stat(filepath.Join(os.TempDir(), name))
		return err == nil && st.ModTime().Before(old)
	})
	if n > 0 {
		slog.Info("バックアップの作業の残りを片付けました", "count", n)
	}
	return n
}

// removeEntries は、フォルダの中で match に合うものを消す（消せた数を返す）。
func removeEntries(dir string, match func(name string, isDir bool) bool) int {
	if dir == "" {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !match(e.Name(), e.IsDir()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err == nil {
			n++
		}
	}
	return n
}
