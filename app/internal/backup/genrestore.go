package backup

// 世代の確かめ・試しの復元。前の形式の書庫と同じ決まり・同じ記録で扱う。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/timeutil"
)

// openGenByName は、いまの保存先の世代を開いて確かめ、この PC の記録と照らす（パスフレーズが空なら、保存したパスフレーズを使う）。
func (m *Manager) openGenByName(ctx context.Context, name, passphrase string, deep bool) (*genSource, error) {
	st := openStore(m.BackupDir())
	pass := passphrase
	if pass == "" {
		if c, err := st.readCommit(name); err == nil && c.Encrypted {
			pass = m.savedPassphrase()
		}
	}
	max := latestSchema()
	if max == 0 && m.db != nil {
		max, _ = m.db.SchemaVersion(ctx)
	}
	g, err := openGen(ctx, st, name, genOpen{passphrase: pass, sign: m.existingKey(), maxExtract: m.maxExtract, maxSchema: max,
		dataDir: m.dataDir, deep: deep, keys: m.keys})
	if err != nil {
		return nil, err
	}
	m.applyRecordsTo(ctx, g.res)
	return g, nil
}

// fileCheckError は、戻すファイルを確かめる口が断ったこと（展開の誤りと分ける）。
type fileCheckError struct{ err error }

func (e *fileCheckError) Error() string { return e.err.Error() }
func (e *fileCheckError) Unwrap() error { return e.err }

// testRestoreGen は、世代の試しの復元をする:
// 書き終えた印・内容の記録・REFS を照らし、塊がそろっていることを確かめる → DB を作業領域へ出して、整合性・件数・DB の移行を試す →
// ファイルを区切って作業領域へ出し（SHA-256 を照らす）、戻すファイルを確かめる口に通す。いまのデータには触らない。
func (m *Manager) testRestoreGen(ctx context.Context, name, passphrase string) (*TestRestoreResult, error) {
	m.cleanupWorkLocked()
	work, err := m.newWorkDir()
	if err != nil {
		return nil, fmt.Errorf("作業領域を作れません: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	g, err := m.openGenByName(ctx, name, passphrase, false)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	vr := g.res
	mf := vr.Manifest
	res := &TestRestoreResult{
		Name: vr.Name, At: timeutil.NowString(), SHA256: vr.SHA256, Authenticity: vr.Authenticity,
		SchemaVersion: mf.SchemaVersion, DatabaseOnly: mf.DatabaseOnly, Steps: []string{},
	}
	if !vr.OK || g.man == nil {
		res.Problems = append(res.Problems, vr.Problems...)
		if len(res.Problems) == 0 {
			res.Problems = append(res.Problems, "内容の記録を開けません。")
		}
	} else {
		res.Steps = append(res.Steps, fmt.Sprintf("内容の記録と塊の一覧が、書き終えた印の記録（SHA-256）と一致し、塊 %d 個がそろっていました", vr.Blobs))
		if err := m.checkWorkSpace(mf.DatabaseBytes*2+testBatchBytes, "試しの復元（展開）"); err != nil {
			return nil, err
		}
		dest, _ := filepath.Abs(filepath.Join(work, "restore"))
		if err := g.extractEntry(dest, dbEntryName, g.man.Database); err != nil {
			res.Problems = append(res.Problems, "作業領域に展開できません: "+err.Error())
		} else if err := g.extractExtras(dest); err != nil {
			res.Problems = append(res.Problems, "作業領域に展開できません: "+err.Error())
		} else {
			res.Steps = append(res.Steps, fmt.Sprintf("データベースの写し（%s）を作業領域に出しました（いまのデータには触っていません）", humanBytes(uint64(mf.DatabaseBytes))))
			m.checkGenFiles(ctx, g, work, res)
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

// checkGenFiles は、世代のファイルを区切って作業領域へ出し（SHA-256 を照らす）、戻すファイルを確かめる口に通し、数を記録と比べる。
func (m *Manager) checkGenFiles(ctx context.Context, g *genSource, work string, res *TestRestoreResult) {
	if g.man.DatabaseOnly || len(g.man.Areas) == 0 {
		res.Steps = append(res.Steps, "ファイル（添付・共有資料）は入っていません（データベースだけの世代です）")
		return
	}
	counts, err := g.extractFilesBatched(ctx, work, testBatchBytes, func(dir string) error {
		if m.RestoreFileCheck == nil {
			return nil
		}
		if err := m.RestoreFileCheck(ctx, dir); err != nil {
			return &fileCheckError{err: err}
		}
		return nil
	})
	res.Attachments, res.SharedDocuments, res.MailAttachments = counts[areaAttachments], counts[areaShared], counts[areaMail]
	var fe *fileCheckError
	switch {
	case errors.As(err, &fe):
		res.Problems = append(res.Problems, "戻すファイルを確かめると問題がありました: "+fe.err.Error())
		return
	case err != nil:
		res.Problems = append(res.Problems, "作業領域に展開できません: "+err.Error())
		return
	}
	for _, a := range g.man.Areas {
		if counts[a.Name] != len(a.Files) {
			res.Problems = append(res.Problems, fmt.Sprintf("%sの数が記録と違います（記録 %d・展開 %d）。", areaLabel(a.Name), len(a.Files), counts[a.Name]))
		}
	}
	res.Steps = append(res.Steps, fmt.Sprintf("添付ファイル %d 件・共有資料のファイル %d 件・社内メールの添付 %d 件の SHA-256 を照らしました",
		res.Attachments, res.SharedDocuments, res.MailAttachments))
	if m.RestoreFileCheck != nil {
		res.Steps = append(res.Steps, "戻すファイルの検査に通りました")
	}
}
