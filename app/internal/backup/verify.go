package backup

// バックアップの確かめ（中身・真正性）。
//
//   - 書庫に入っているものが、内容の記録（manifest.json）とそろっているか（記録に無いもの・同じ名前・この PC に展開できない名前が
//     あれば、壊れている・書き換えられているとみなして使わない）。展開する大きさの合計にも上限を置く
//   - DB・添付ファイル・共有資料・DB の外のファイルの SHA-256 を、記録と照らす
//   - 真正性: この PC の鍵の署名（manifest.sig）・パスフレーズの暗号（認証つき。書き換えると暗号を解けない）・
//     この PC の記録（作ったときの SHA-256）。別の PC では鍵が無いため「確かめられない（中身の SHA-256 は書庫の記録と一致）」とし、
//     利用者が確かめたうえでだけ進められる

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gyomu/app/internal/fsinfo"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 真正性（Authenticity）。
const (
	// AuthVerified は、この PC の鍵の署名・この PC で作ったときの記録と一致したこと
	AuthVerified = "verified"
	// AuthPassphrase は、パスフレーズの暗号（書き換えると暗号を解けない）で守られていること
	AuthPassphrase = "passphrase"
	// AuthUnverifiable は、確かめられないこと（別の PC・前の版で作った）。中身の SHA-256 は書庫の記録と一致
	AuthUnverifiable = "unverifiable"
	// AuthTampered は、署名・この PC の記録と合わないこと（書き換えられている）
	AuthTampered = "tampered"
)

// VerifyResult は確かめの結果。
type VerifyResult struct {
	OK       bool     `json:"ok"`
	Manifest Manifest `json:"manifest"`
	// Problems は見つかった問題。空なら健全。
	Problems []string `json:"problems"`
	// SchemaTooNew が true なら、書庫のほうが新しくこのアプリでは復元できない。
	SchemaTooNew bool   `json:"schema_too_new"`
	Name         string `json:"name"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	Encrypted    bool   `json:"encrypted"`
	// Authenticity は真正性（AuthVerified など）。AuthenticityMessage はその説明
	Authenticity        string `json:"authenticity"`
	AuthenticityMessage string `json:"authenticity_message"`
	// KeyID は署名した鍵の識別子（鍵そのものではない。署名が無ければ空）
	KeyID string `json:"key_id,omitempty"`
	// OtherPlace は、別の PC・別の業務データの場所で作ったこと
	OtherPlace bool `json:"other_place"`
	// TestRestore は、この PC で最後に試しの復元をした結果（無ければ nil）
	TestRestore *TestRestoreSummary `json:"test_restore,omitempty"`
	// Restorable は、試しの復元で戻せることを確かめてあること（画面の「復元できます」は、これが true のときだけ）
	Restorable bool `json:"restorable"`
	// Message は画面に出す要点（「記録と一致（壊れていません）」など）
	Message string `json:"message"`
	// EntryBytes は、展開したときの大きさの合計
	EntryBytes int64 `json:"entry_bytes"`
	// Format は形式（store: 世代・archive: 前の形式の書庫）。StoredBytes は、世代を作ったときに保存先に増えた大きさ
	Format      string `json:"format,omitempty"`
	StoredBytes int64  `json:"stored_bytes,omitempty"`
	// Areas は、世代に入っているファイルの場所（attachments・shared-documents・mail-attachments。戻すと、その場所を入れ替える）
	Areas []string `json:"areas,omitempty"`
	// Blobs・MissingBlobs・CorruptBlobs は、世代が使う塊の数と、無い・中身の合わない塊の数
	Blobs        int `json:"blobs,omitempty"`
	MissingBlobs int `json:"missing_blobs,omitempty"`
	CorruptBlobs int `json:"corrupt_blobs,omitempty"`
}

// inspectOptions は、書庫を確かめるときの材料。
type inspectOptions struct {
	passphrase string
	// key はこの PC の鍵（無ければ nil）
	key *signKey
	// work は、暗号化した書庫の暗号を解く作業領域（業務データの場所の .work-*）
	work       string
	maxExtract int64
	// maxSchema は、このアプリで扱える最新のスキーマ版（0 なら確かめない）
	maxSchema int
	freeBytes func(string) (uint64, error)
	// dataDir は、いまの業務データの場所（別の場所で作ったかの判断に使う）
	dataDir string
}

// openedArchive は、確かめた書庫（zip として開いたもの）。
type openedArchive struct {
	res *VerifyResult
	zr  *zip.ReadCloser
	// files は、内容の記録にある名前 → 書庫の中のファイル
	files map[string]*zip.File
}

func (o *openedArchive) Close() {
	if o != nil && o.zr != nil {
		_ = o.zr.Close()
	}
}

// inspectArchive は、書庫を開いて中身と真正性を確かめる（暗号化したものは作業領域で暗号を解く）。
// 開けない・パスフレーズが違うなど、確かめられないときは誤りを返す。壊れている・書き換えられているときは res.OK = false。
func inspectArchive(ctx context.Context, path string, o inspectOptions) (*openedArchive, error) {
	sum, size, err := hashFile(path)
	if err != nil {
		return nil, readFailure(err)
	}
	res := &VerifyResult{Name: filepath.Base(path), SHA256: sum, SizeBytes: size, Problems: []string{}}
	oa := &openedArchive{res: res, files: map[string]*zip.File{}}
	enc, err := fileIsEncrypted(path)
	if err != nil {
		return nil, readFailure(err)
	}
	res.Encrypted = enc
	zipPath := path
	if enc {
		if o.passphrase == "" {
			return nil, &Error{Kind: KindPassphrase, Message: "暗号化したバックアップです。作ったときに決めたパスフレーズを入れてください。",
				Remedy: "パスフレーズは「保存・バックアップ設定」で決めたもの（または、作ったときに入れたもの）です。"}
		}
		if o.freeBytes != nil {
			if free, err := o.freeBytes(o.work); err == nil && free < uint64(size+workReserve) {
				return nil, &Error{Kind: KindNoSpace,
					Message: fmt.Sprintf("業務データの場所の空きが足りないため、暗号を解いて確かめられません（要る空き %s・空き %s）。",
						humanBytes(uint64(size+workReserve)), humanBytes(free)),
					Remedy: "業務データのドライブの空きを増やしてから、もう一度お試しください。"}
			}
		}
		zipPath = filepath.Join(o.work, "decrypted.zip")
		if err := decryptFile(path, zipPath, o.passphrase); err != nil {
			_ = os.Remove(zipPath)
			if errors.Is(err, ErrWrongPassphrase) {
				return nil, &Error{Kind: KindPassphrase, Message: "パスフレーズが違うか、バックアップが書き換えられています（暗号を解けません）。",
					Remedy: "作ったときに決めたパスフレーズを入れ直してください。"}
			}
			res.Problems = append(res.Problems, "暗号化したバックアップを最後まで読めません（壊れている可能性があります）: "+err.Error())
			finishResult(res)
			return oa, nil
		}
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		res.Problems = append(res.Problems, "書庫を開けません（壊れている可能性があります）。")
		finishResult(res)
		return oa, nil
	}
	oa.zr = zr
	raw, err := readEntryBytes(&zr.Reader, manifestName, maxManifestBytes)
	if err != nil {
		res.Problems = append(res.Problems, "内容の記録（manifest.json）を読めません: "+err.Error())
		finishResult(res)
		return oa, nil
	}
	mf, err := parseManifest(raw)
	if err != nil {
		if be := AsError(err); be != nil && be.Kind == KindTooNew {
			res.SchemaTooNew = true
		}
		res.Problems = append(res.Problems, "内容の記録（manifest.json）が正しくありません: "+err.Error())
		finishResult(res)
		return oa, nil
	}
	res.Manifest = *mf
	res.OtherPlace = res.OtherPlace || (mf.SourceDataDir != "" && o.dataDir != "" && !samePath(mf.SourceDataDir, o.dataDir))
	if o.maxSchema > 0 && mf.SchemaVersion > o.maxSchema {
		res.SchemaTooNew = true
		res.Problems = append(res.Problems, fmt.Sprintf(
			"このバックアップは新しい版のアプリ（スキーマ %d）で作られています。このアプリ（スキーマ %d）では戻せません。アプリを新しい版にしてください。",
			mf.SchemaVersion, o.maxSchema))
	}

	// 書庫に入っているもの（記録に無いもの・同じ名前・この PC に展開できない名前があれば使わない）
	want := expectedEntries(mf)
	var unexpected, badNames []string
	var total uint64
	for _, f := range zr.File {
		if _, dup := oa.files[f.Name]; dup {
			res.Problems = append(res.Problems, "同じ名前のファイルが 2 つ入っています: "+f.Name)
			continue
		}
		if err := safeEntryPath(f.Name); err != nil {
			badNames = append(badNames, f.Name)
			continue
		}
		if !want[f.Name] {
			unexpected = append(unexpected, f.Name)
			continue
		}
		oa.files[f.Name] = f
		total += f.UncompressedSize64
	}
	if len(badNames) > 0 {
		res.Problems = append(res.Problems, fmt.Sprintf("この PC に展開できない名前のファイルが入っています（%d 件。例: %q）。", len(badNames), badNames[0]))
	}
	if len(unexpected) > 0 {
		sort.Strings(unexpected)
		res.Problems = append(res.Problems, fmt.Sprintf("内容の記録に無いファイルが入っています（%d 件。例: %s）。書き換えられた可能性があるため使いません。",
			len(unexpected), unexpected[0]))
	}
	limit := o.maxExtract
	if limit <= 0 {
		limit = defaultMaxExtract
	}
	if total > uint64(limit) {
		res.Problems = append(res.Problems, fmt.Sprintf("展開すると大きすぎます（%s。上限 %s）。", humanBytes(total), humanBytes(uint64(limit))))
	} else {
		res.EntryBytes = int64(total)
	}
	if len(res.Problems) == 0 {
		checkEntryHashes(ctx, oa, mf, res)
	}
	judgeAuthenticity(oa, raw, o.key, res)
	finishResult(res)
	return oa, nil
}

// expectedEntries は、内容の記録から、書庫に入っているはずの名前を返す。
func expectedEntries(mf *Manifest) map[string]bool {
	out := map[string]bool{manifestName: true, signatureName: true, dbEntryName: true}
	for rel := range mf.Attachments {
		out[attachPrefix+rel] = true
	}
	for rel := range mf.SharedDocuments {
		out[sharedDocPrefix+rel] = true
	}
	for rel := range mf.MailAttachments {
		out[mailAttachPrefix+rel] = true
	}
	for n := range mf.Extras {
		out[extrasPrefix+n] = true
	}
	return out
}

// checkEntryHashes は、DB・添付ファイル・共有資料・DB の外のファイルの SHA-256 を記録と照らす。
func checkEntryHashes(ctx context.Context, oa *openedArchive, mf *Manifest, res *VerifyResult) {
	if f := oa.files[dbEntryName]; f == nil {
		res.Problems = append(res.Problems, "データベースが入っていません。")
	} else if sum, n, err := hashEntry(f); err != nil {
		res.Problems = append(res.Problems, "データベースを読み取れません（壊れている可能性があります）。")
	} else {
		if sum != mf.DatabaseSHA256 {
			res.Problems = append(res.Problems, "データベースの中身が記録（SHA-256）と一致しません。ファイルが壊れているか、書き換えられています。")
		}
		if n != mf.DatabaseBytes {
			res.Problems = append(res.Problems, "データベースの大きさが記録と一致しません。")
		}
	}
	check := func(label, prefix string, sums map[string]string) {
		keys := make([]string, 0, len(sums))
		for k := range sums {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		missing, corrupt := 0, 0
		for _, rel := range keys {
			if ctx.Err() != nil {
				return
			}
			f := oa.files[prefix+rel]
			if f == nil {
				missing++
				continue
			}
			if got, _, err := hashEntry(f); err != nil || got != sums[rel] {
				corrupt++
			}
		}
		if missing > 0 {
			res.Problems = append(res.Problems, fmt.Sprintf("%s %d 件が入っていません。", label, missing))
		}
		if corrupt > 0 {
			res.Problems = append(res.Problems, fmt.Sprintf("%s %d 件が記録（SHA-256）と一致しません（壊れているか、書き換えられています）。", label, corrupt))
		}
	}
	check("添付ファイル", attachPrefix, mf.Attachments)
	check("共有資料のファイル", sharedDocPrefix, mf.SharedDocuments)
	check("社内メールの添付", mailAttachPrefix, mf.MailAttachments)
	extras := map[string]string{}
	for n, x := range mf.Extras {
		extras[n] = x.SHA256
	}
	check("DB の外のファイル（採番の控え・設定の写し）", extrasPrefix, extras)
	if ctx.Err() != nil {
		res.Problems = append(res.Problems, "確かめを途中でやめました。")
	}
}

// hashEntry は、書庫の中のファイルを展開しながら SHA-256 と大きさを数える
// （見出しの大きさと食い違えば、zip の読み取りが誤りを返す）。
func hashEntry(f *zip.File) (string, int64, error) {
	rc, err := f.Open()
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, rc)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// judgeAuthenticity は、署名（manifest.sig）と暗号から真正性を決める。
func judgeAuthenticity(oa *openedArchive, manifestRaw []byte, key *signKey, res *VerifyResult) {
	var sig *signature
	if oa.files[signatureName] != nil && oa.zr != nil {
		if raw, err := readEntryBytes(&oa.zr.Reader, signatureName, maxSignatureBytes); err == nil {
			var s signature
			if json.Unmarshal(raw, &s) == nil && s.KeyID != "" {
				sig = &s
			}
		}
	}
	judgeSignature(sig, manifestRaw, key, res)
}

// judgeSignature は、署名（manifest.sig）と暗号から真正性を決める（前の形式の書庫と世代で、同じ決まり）。
func judgeSignature(sig *signature, manifestRaw []byte, key *signKey, res *VerifyResult) {
	if sig != nil {
		res.KeyID = sig.KeyID
		// この PC の鍵ではない署名: 別の PC（か、この PC の鍵を作り直す前）で作ったもの。業務データの場所が同じでも、別の PC として扱う
		if key == nil || sig.KeyID != key.id {
			res.OtherPlace = true
		}
	}
	switch {
	case sig != nil && key != nil && sig.KeyID == key.id:
		if key.verify(manifestRaw, *sig) {
			res.Authenticity = AuthVerified
			res.AuthenticityMessage = "この PC の鍵の署名と一致しました（書き換えられていません）。"
		} else {
			res.Authenticity = AuthTampered
			res.AuthenticityMessage = "この PC の鍵の署名と合いません。"
			res.Problems = append(res.Problems, "署名が合いません（内容の記録が書き換えられています）。このバックアップは使いません。")
		}
	case res.Encrypted:
		res.Authenticity = AuthPassphrase
		res.AuthenticityMessage = "パスフレーズの暗号で守られています（書き換えると暗号を解けません）。"
		if sig != nil {
			res.AuthenticityMessage += "署名は、この PC の鍵のものではありません（別の PC で作ったものです）。"
		}
	case sig != nil:
		res.Authenticity = AuthUnverifiable
		res.AuthenticityMessage = "この PC の鍵では確かめられません（別の PC で作ったもの・この PC の鍵を作り直す前のもの、または書き換えられたものの可能性があります）。"
	default:
		res.Authenticity = AuthUnverifiable
		res.AuthenticityMessage = "署名がありません（前の版で作ったもの、または書き換えられたものの可能性があります）。"
	}
	if res.Authenticity == AuthUnverifiable && len(res.Problems) == 0 {
		res.AuthenticityMessage += "中身の SHA-256 は、書庫の中の記録と一致しています。"
	}
}

// finishResult は、問題と真正性から、よし・あしと画面に出す要点を決める（何度呼んでもよい）。
func finishResult(res *VerifyResult) {
	res.OK = len(res.Problems) == 0 && !res.SchemaTooNew && res.Authenticity != AuthTampered
	switch {
	case res.Authenticity == AuthTampered:
		res.Message = "書き換えられています（署名・記録と合いません）。このバックアップは使いません。"
	case res.SchemaTooNew:
		res.Message = "新しい版のアプリで作ったため、このアプリでは戻せません。"
	case !res.OK:
		res.Message = "壊れているか、足りないものがあります。このバックアップは使いません。"
	default:
		res.Message = "記録と一致（壊れていません）。"
	}
}

// Verify は、バックアップの中身と真正性を確かめ、結果をこの PC の記録に残す（パスフレーズが空なら、保存したパスフレーズを使う）。
//
// 「復元したら壊れていた」を防ぐため、復元の前に必ず確かめる。確かめて「記録と一致」でも、試しの復元をしていなければ
// 「復元できます」とはしない（Restorable）。
func (m *Manager) Verify(ctx context.Context, name, passphrase string) (*VerifyResult, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	path, err := m.resolve(name)
	if err != nil {
		return nil, err
	}
	if isGenName(name) {
		// 世代は、すべての塊を開いて、中身の SHA-256 まで確かめる
		g, err := m.openGenByName(ctx, name, passphrase, true)
		if err != nil {
			return nil, err
		}
		defer g.Close()
		m.recordVerify(ctx, g.res)
		return g.res, nil
	}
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
	m.recordVerify(ctx, oa.res)
	return oa.res, nil
}

// inspect は、書庫を確かめ（暗号化したもので、パスフレーズが空なら保存したパスフレーズを使う）、この PC の記録とも照らす。
func (m *Manager) inspect(ctx context.Context, path, passphrase, work string) (*openedArchive, error) {
	pass := passphrase
	if pass == "" {
		if enc, err := fileIsEncrypted(path); err == nil && enc {
			pass = m.savedPassphrase()
		}
	}
	max := latestSchema()
	if max == 0 && m.db != nil {
		max, _ = m.db.SchemaVersion(ctx)
	}
	oa, err := inspectArchive(ctx, path, inspectOptions{
		passphrase: pass, key: m.existingKey(), work: work, maxExtract: m.maxExtract, maxSchema: max,
		freeBytes: m.freeBytes, dataDir: m.dataDir,
	})
	if err != nil {
		return nil, err
	}
	m.applyRecordsTo(ctx, oa.res)
	return oa, nil
}

const recordMismatchProblem = "この PC で作ったときの記録（SHA-256）と違います。書き換えられた可能性があるため、使いません。"

// applyRecordsTo は、この PC の記録（作ったときの SHA-256・試しの復元の結果）と照らす。
func (m *Manager) applyRecordsTo(ctx context.Context, res *VerifyResult) {
	recs := m.recordsByName(ctx)[res.Name]
	var match, here *archiveRecord
	for i := range recs {
		if match == nil && recs[i].SHA256 == res.SHA256 {
			match = &recs[i]
		}
		if here == nil && recs[i].Origin == "here" {
			here = &recs[i]
		}
	}
	switch {
	case match == nil && here != nil:
		res.Authenticity = AuthTampered
		res.AuthenticityMessage = "この PC で作ったときの記録（SHA-256）と合いません。"
		res.Problems = append(res.Problems, recordMismatchProblem)
	case match != nil && match.Origin == "here" && res.Authenticity == AuthUnverifiable && len(res.Problems) == 0:
		res.Authenticity = AuthVerified
		res.AuthenticityMessage = "この PC で作ったときの記録（SHA-256）と一致しました（書き換えられていません）。"
	}
	if match != nil && match.TestRestoreOK.Valid {
		res.TestRestore = &TestRestoreSummary{At: match.TestRestoredAt, OK: match.TestRestoreOK.Bool, Message: match.TestRestoreMessage}
	}
	finishResult(res)
	res.Restorable = res.OK && res.TestRestore != nil && res.TestRestore.OK
}

// recordVerify は、確かめた結果をこの PC の記録に残す（保存先で見つけたものは origin=found）。
func (m *Manager) recordVerify(ctx context.Context, res *VerifyResult) {
	msg := res.Message
	if !res.OK && len(res.Problems) > 0 {
		msg = strings.Join(res.Problems, " ")
	}
	m.saveRecord(ctx, archiveRecord{
		Name: res.Name, SHA256: res.SHA256, Size: res.SizeBytes, Encrypted: res.Encrypted, Note: res.Manifest.Note,
		ArchiveCreatedAt: res.Manifest.CreatedAt, KeyID: res.KeyID, VerifiedAt: timeutil.NowString(),
		VerifyOK: sql.NullBool{Bool: res.OK, Valid: true}, VerifyMessage: msg, Authenticity: res.Authenticity,
	})
}

// ---------------------------------------------------------------------------
// はじめての起動（DB を開く前）で使うもの
// ---------------------------------------------------------------------------

// ListDir は、フォルダの中のバックアップを新しい順に返す（はじめての起動で、外付けの媒体から選ぶときに使う。記録とは照らさない）。
func ListDir(dir string) ([]Archive, error) {
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		return nil, &Error{Kind: KindInvalid, Message: "フォルダは、ドライブ名から始まる場所で指定してください（例: E:\\バックアップ）。"}
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return nil, &Error{Kind: KindMissing, Message: "フォルダが見つかりません: " + dir,
			Remedy: "バックアップを保管した媒体をつないで、フォルダの場所を確かめてください。"}
	}
	list, err := scanDir(filepath.Clean(dir))
	if err != nil {
		return nil, readFailure(err)
	}
	// 外付けの媒体の世代の置き場（gyomu-store）の世代も並べる（名前は <フォルダ>\<世代の名前> として選べる）
	list = append(list, scanGens(filepath.Clean(dir))...)
	sortArchives(list)
	for i := range list {
		if list[i].Format == "" {
			list[i].Format = FormatArchive
		}
		if list[i].broken != "" {
			list[i].State, list[i].StateMessage = StateBroken, list[i].broken
		}
	}
	return list, nil
}

// InspectFile は、はじめての起動の「バックアップから始める」で選んだファイルを確かめる（この PC の鍵はまだ無いため、
// 暗号化していないものの真正性は「確かめられない」になる）。暗号化したものは dataRoot（決めた業務データの場所）の作業領域で
// 暗号を解いて確かめ、何も残さない。
func InspectFile(ctx context.Context, path, passphrase, dataRoot string) (*VerifyResult, error) {
	p, err := checkArchivePath(path)
	if err != nil {
		return nil, err
	}
	if base := filepath.Base(p); isGenName(base) {
		// 世代は、媒体の置き場で確かめる（すべての塊を開く。この PC の鍵はまだ無いため、暗号化していないものの真正性は「確かめられない」）
		g, err := openGen(ctx, openStore(filepath.Dir(p)), base, genOpen{passphrase: passphrase, maxExtract: defaultMaxExtract,
			maxSchema: latestSchema(), dataDir: dataRoot, deep: true, keys: newKeyCache()})
		if err != nil {
			return nil, err
		}
		g.Close()
		return g.res, nil
	}
	created, err := makeDirs(dataRoot)
	if err != nil {
		return nil, dataWriteFailure("業務データの場所を作る", err)
	}
	defer removeCreated(created) // 作ったフォルダ（親も）は、空なら消す（何も残さない）
	work, err := os.MkdirTemp(dataRoot, workPrefix)
	if err != nil {
		return nil, dataWriteFailure("作業領域を作る", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	oa, err := inspectArchive(ctx, p, inspectOptions{
		passphrase: passphrase, work: work, maxExtract: defaultMaxExtract, maxSchema: latestSchema(),
		freeBytes: fsinfo.FreeBytes, dataDir: dataRoot,
	})
	if err != nil {
		return nil, err
	}
	oa.Close()
	return oa.res, nil
}

// checkArchivePath は、はじめての起動で選んだバックアップのファイルの場所を確かめる（書庫の名前・ファイルがあること）。
func checkArchivePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if !filepath.IsAbs(p) {
		return "", &Error{Kind: KindInvalid, Message: "バックアップのファイルは、ドライブ名から始まる場所で指定してください（例: E:\\バックアップ\\backup-20260915-220000.zip）。"}
	}
	p = filepath.Clean(p)
	if base := filepath.Base(p); isGenName(base) {
		// 世代（<フォルダ>\<世代の名前>。フォルダの gyomu-store の中にある）
		if _, err := openStore(filepath.Dir(p)).readCommit(base); errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Kind: KindMissing, Message: "バックアップ（世代）が見つかりません: " + p,
				Remedy: "バックアップを保管した媒体をつないで、場所を確かめてください。"}
		}
		return p, nil
	}
	if !isArchiveName(filepath.Base(p)) {
		return "", &Error{Kind: KindInvalid, Message: "バックアップのファイル（.zip か .zip.enc）か、世代（.gen）を指定してください。"}
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return "", &Error{Kind: KindMissing, Message: "バックアップのファイルが見つかりません: " + p,
			Remedy: "バックアップを保管した媒体をつないで、場所を確かめてください。"}
	}
	return p, nil
}

// makeDirs は、フォルダを作り、新しく作ったフォルダ（深いものから。親も含む）を返す（片付けに使う）。
func makeDirs(dir string) ([]string, error) {
	var created []string
	for p := filepath.Clean(dir); ; {
		if _, err := os.Stat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		created = append(created, p)
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return created, nil
}

// removeCreated は、makeDirs で作ったフォルダを、空なら消す（深いものから）。
func removeCreated(created []string) {
	for _, p := range created {
		_ = os.Remove(p)
	}
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

var (
	latestOnce sync.Once
	latestVer  int
)

// latestSchema は、このアプリで扱える最新のスキーマ版（マイグレーションの最後の番号。読めなければ 0）。
func latestSchema() int {
	latestOnce.Do(func() {
		ms, err := store.LoadMigrations()
		if err != nil {
			return
		}
		for _, mg := range ms {
			if mg.Version > latestVer {
				latestVer = mg.Version
			}
		}
	})
	return latestVer
}

// fileIsEncrypted は、ファイルの先頭を見て、暗号化したバックアップかを返す。
func fileIsEncrypted(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	return IsEncrypted(f)
}

// decryptFile は、暗号化したバックアップの暗号を解いて dst（作業領域）へ書く。
func decryptFile(src, dst, passphrase string) error {
	if passphrase == "" {
		return errors.New("暗号化されたバックアップです。パスフレーズを入力してください")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	derr := Decrypt(out, in, passphrase)
	cerr := out.Close()
	if derr != nil {
		return derr
	}
	return cerr
}

// samePath は、2 つの場所が同じか（大文字・小文字を区別しない）。
func samePath(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
