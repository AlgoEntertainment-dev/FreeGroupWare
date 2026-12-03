package backup

// 試しの復元。
//
// バックアップを業務データの場所の作業領域へ実際に展開し、DB を開いて整合性（integrity_check）・表ごとの件数・
// このアプリの版までの DB の移行を確かめ、戻すファイル（添付ファイル・共有資料）の SHA-256 と数を照らす（戻すファイルを確かめる口も通す）。
// いまのデータには触らない。結果はバックアップ（名前と SHA-256）ごとに記録し、一覧の「試しの復元: 済み（日時）／まだ」に出す。
// 試していないバックアップを「復元できます」とは出さない。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// TestRestoreResult は、試しの復元の結果。
type TestRestoreResult struct {
	Name         string `json:"name"`
	At           string `json:"at"`
	OK           bool   `json:"ok"`
	Message      string `json:"message"`
	SHA256       string `json:"sha256"`
	Authenticity string `json:"authenticity"`
	// SchemaVersion は書庫の DB の版、MigratedTo はこのアプリの版まで移行した結果の版
	SchemaVersion   int              `json:"schema_version"`
	MigratedTo      int              `json:"migrated_to"`
	Counts          map[string]int64 `json:"counts,omitempty"`
	Attachments     int              `json:"attachments"`
	SharedDocuments int              `json:"shared_documents"`
	// MailAttachments は、展開した社内メールの添付の数
	MailAttachments int      `json:"mail_attachments"`
	DatabaseOnly    bool     `json:"database_only,omitempty"`
	Steps           []string `json:"steps"`
	Problems        []string `json:"problems,omitempty"`
}

// TestRestore は、試しの復元をする（パスフレーズが空なら、保存したパスフレーズを使う）。
// 中身の問題は結果（OK=false）で返し、確かめられないとき（パスフレーズ・空き容量など）は誤りを返す（そのときは記録しない）。
func (m *Manager) TestRestore(ctx context.Context, name, passphrase string) (*TestRestoreResult, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	defer m.track(ActivityTestRestore, "試しの復元をしています")()
	return m.testRestoreLocked(ctx, name, passphrase)
}

func (m *Manager) testRestoreLocked(ctx context.Context, name, passphrase string) (*TestRestoreResult, error) {
	path, err := m.resolve(name)
	if err != nil {
		return nil, err
	}
	if isGenName(name) {
		return m.testRestoreGen(ctx, name, passphrase)
	}
	m.cleanupWorkLocked()
	work, err := m.newWorkDir()
	if err != nil {
		return nil, fmt.Errorf("作業領域を作れません: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	oa, err := m.inspect(ctx, path, passphrase, work)
	if err != nil {
		return nil, err
	}
	defer oa.Close()
	vr := oa.res
	mf := vr.Manifest
	res := &TestRestoreResult{
		Name: vr.Name, At: timeutil.NowString(), SHA256: vr.SHA256, Authenticity: vr.Authenticity,
		SchemaVersion: mf.SchemaVersion, DatabaseOnly: mf.DatabaseOnly, Steps: []string{},
	}
	if !vr.OK {
		res.Problems = append(res.Problems, vr.Problems...)
	} else {
		res.Steps = append(res.Steps, "書庫の中身が、内容の記録（SHA-256）と一致しました")
		// 展開したもの＋DB の移行を試す写し
		if err := m.checkWorkSpace(vr.EntryBytes+mf.DatabaseBytes, "試しの復元（展開）"); err != nil {
			return nil, err
		}
		dest := filepath.Join(work, "restore")
		if err := extractListed(ctx, oa, dest); err != nil {
			res.Problems = append(res.Problems, "作業領域に展開できません: "+err.Error())
		} else {
			res.Steps = append(res.Steps, fmt.Sprintf("作業領域に展開しました（%s。いまのデータには触っていません）", humanBytes(uint64(vr.EntryBytes))))
			m.checkRestoredFiles(ctx, dest, mf, res)
			checkRestoredDB(ctx, filepath.Join(dest, filepath.FromSlash(dbEntryName)), mf, res)
		}
	}
	if err := refuseCloudMade(mf); err != nil {
		res.Problems = append(res.Problems, err.Error())
	}
	res.OK = len(res.Problems) == 0
	if res.OK {
		res.Message = "試しの復元で、戻せることを確かめました（DB を開いて整合性・件数・DB の移行を確かめ、ファイルの SHA-256 を照らしました）。"
	} else {
		res.Message = "試しの復元で問題が見つかりました: " + strings.Join(res.Problems, " ")
	}
	m.recordVerify(ctx, vr)
	m.saveTestRestore(ctx, archiveRecord{
		Name: vr.Name, SHA256: vr.SHA256, Size: vr.SizeBytes, Encrypted: vr.Encrypted, Note: mf.Note,
		ArchiveCreatedAt: mf.CreatedAt, KeyID: vr.KeyID, Authenticity: vr.Authenticity,
	}, res)
	return res, nil
}

// checkRestoredFiles は、展開した添付ファイル・共有資料の数を記録と比べ、戻すファイルを確かめる口を通す。
func (m *Manager) checkRestoredFiles(ctx context.Context, dest string, mf Manifest, res *TestRestoreResult) {
	if mf.DatabaseOnly {
		res.Steps = append(res.Steps, "データベースだけのバックアップです（添付ファイル・共有資料は入っていません）")
		return
	}
	att, shared := filepath.Join(dest, "attachments"), filepath.Join(dest, "shared-documents")
	mailDir := filepath.Join(dest, "mail-attachments")
	res.Attachments, res.SharedDocuments, res.MailAttachments = countFiles(att), countFiles(shared), countFiles(mailDir)
	if res.Attachments != mf.AttachmentCount {
		res.Problems = append(res.Problems, fmt.Sprintf("添付ファイルの数が記録と違います（記録 %d・展開 %d）。", mf.AttachmentCount, res.Attachments))
	}
	if res.SharedDocuments != len(mf.SharedDocuments) {
		res.Problems = append(res.Problems, fmt.Sprintf("共有資料のファイルの数が記録と違います（記録 %d・展開 %d）。", len(mf.SharedDocuments), res.SharedDocuments))
	}
	if res.MailAttachments != len(mf.MailAttachments) || (mf.MailIncluded && res.MailAttachments != mf.MailAttachmentCount) {
		res.Problems = append(res.Problems, fmt.Sprintf("社内メールの添付の数が記録と違います（記録 %d・展開 %d）。", len(mf.MailAttachments), res.MailAttachments))
	}
	res.Steps = append(res.Steps, fmt.Sprintf("添付ファイル %d 件・共有資料のファイル %d 件・社内メールの添付 %d 件の SHA-256 を照らしました",
		res.Attachments, res.SharedDocuments, res.MailAttachments))
	if m.RestoreFileCheck == nil {
		return
	}
	for _, d := range []string{att, shared, mailDir} {
		if !dirExists(d) {
			continue
		}
		if err := m.RestoreFileCheck(ctx, d); err != nil {
			res.Problems = append(res.Problems, "戻すファイルを確かめると問題がありました: "+err.Error())
			return
		}
	}
	res.Steps = append(res.Steps, "戻すファイルの検査に通りました")
}

// checkRestoredDB は、展開した DB を開いて、整合性・件数を確かめ、写しでこのアプリの版までの DB の移行を試す。
func checkRestoredDB(ctx context.Context, dbFile string, mf Manifest, res *TestRestoreResult) {
	ci, err := store.VerifyCopy(ctx, dbFile)
	if err != nil {
		res.Problems = append(res.Problems, "データベースを確かめられません: "+err.Error())
		return
	}
	res.Steps = append(res.Steps, fmt.Sprintf("データベースを開いて、整合性（integrity_check）を確かめました（版 %d）", ci.SchemaVersion))
	if c, err := openReadOnly(dbFile); err != nil {
		res.Problems = append(res.Problems, "データベースの件数を数えられません: "+err.Error())
	} else {
		counts, cerr := countRows(ctx, c)
		_ = c.Close()
		switch {
		case cerr != nil:
			res.Problems = append(res.Problems, cerr.Error())
		case len(mf.Counts) == 0:
			res.Counts = counts
			res.Steps = append(res.Steps, fmt.Sprintf("表ごとの件数を数えました（%d 表。前の版で作ったため、記録との照合はしていません）", len(counts)))
		default:
			res.Counts = counts
			if mism := compareCounts(mf.Counts, counts); len(mism) > 0 {
				res.Problems = append(res.Problems, mism...)
			} else {
				res.Steps = append(res.Steps, fmt.Sprintf("表ごとの件数が記録と一致しました（%d 表）", len(mf.Counts)))
			}
		}
	}
	// DB の移行（このアプリの版まで）を、写しで試す
	mig := filepath.Join(filepath.Dir(dbFile), "migrate-test.db")
	if err := copyFile(dbFile, mig); err != nil {
		res.Problems = append(res.Problems, "DB の移行を試す写しを作れません: "+err.Error())
		return
	}
	db, err := store.Open(mig)
	if err != nil {
		res.Problems = append(res.Problems, "DB の移行を試すために開けません: "+err.Error())
		return
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Migrate(ctx); err != nil {
		res.Problems = append(res.Problems, "このアプリの版までの DB の移行に失敗しました: "+err.Error())
		return
	}
	if err := db.QuickCheck(ctx); err != nil {
		res.Problems = append(res.Problems, "移行したあとのデータベースに問題があります: "+err.Error())
		return
	}
	res.MigratedTo, _ = db.SchemaVersion(ctx)
	res.Steps = append(res.Steps, fmt.Sprintf("このアプリの版（%d）までの DB の移行を試しました", res.MigratedTo))
}
