package backup

// 世代の置き場（保存先の gyomu-store）。
//
//	gyomu-store/
//	  STORE.json            … 置き場の名札（形式・識別子・鍵の世代の材料〔salt など。秘密ではない〕の一覧）
//	  blobs/<2 文字>/<名前>  … 塊（ファイル 1 つ・データベースの写し 1 つの中身。名前は中身の SHA-256。暗号化するときは鍵つきの名前）
//	  gens/<世代の名前>/
//	    REFS                … この世代が使う塊の一覧（名前・入れ物の SHA-256・大きさ。鍵が無くても、片付け・写し・確かめができる）
//	    manifest.gyb        … 内容の記録（ファイルの場所 → 中身の SHA-256・大きさ。入れ物の形。暗号化するときは暗号化する）
//	    manifest.sig        … この PC の鍵の署名（内容の記録の平文に HMAC-SHA256）
//	    COMMIT.json         … 書き終えた印（いちばん最後に、一時ファイルに書いて同期してから名前を付ける。内容の記録と REFS の SHA-256 を持つ）
//	  tmp/                  … 書いている途中のファイル（名前を付ける前。止まった作業の残りは、掃除で片付ける）
//	  locks/                … 作業の印（storelock.go）
//
// COMMIT.json の無い世代は、書いている途中か、途中で止まったもの（一覧に出さない・戻さない）。塊は、どの世代からも使われなく
// なったときにだけ、掃除（sweep）で消す（掃除は専用の印を置いて、作る・写す・読む作業が無いときだけ行う）。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"gyomu/app/internal/timeutil"
)

const (
	// storeDirName は、保存先の中の、世代の置き場のフォルダ
	storeDirName  = "gyomu-store"
	storeInfoName = "STORE.json"
	storeFormat   = "gyomu-backup-store"
	genFormat     = "gyomu-backup-generation"
	// GenFormatVersion は、世代の形式の版（前の形式の書庫〔1 つのファイル〕は 2）
	GenFormatVersion = 3
	genSuffix        = ".gen"
	refsName         = "REFS"
	refsHeader       = "# gyomu-backup-refs v1"
	genManifestName  = "manifest.gyb"
	genSigName       = "manifest.sig"
	commitName       = "COMMIT.json"
	deletingPrefix   = ".deleting-"
	corruptMarker    = ".corrupt-"
	// maxGenManifestBytes は、内容の記録の平文の上限（ファイル 100 万個でも収まる大きさ）
	maxGenManifestBytes = 1 << 30
	maxRefsBytes        = 512 << 20
	maxCommitBytes      = 1 << 20
)

// 試験で差し替える口（export_test.go）。
var (
	// hookAfterBlob は、新しい塊を置き場に置いた直後に呼ぶ（n は、この作成で置いた数。誤りを返すと作成をやめる）
	hookAfterBlob func(n int, path string) error
	// hookBeforeCommit は、書き終えた印（COMMIT.json）を書く直前に呼ぶ（誤りを返すと、印を書かずにやめる）
	hookBeforeCommit func(genDir string) error
	// removeGen は、世代のフォルダを消す（ふだんは os.RemoveAll）
	removeGen = os.RemoveAll
)

// storeKeyInfo は、鍵の世代の材料（秘密ではない。パスフレーズと合わせて鍵を作る）。
type storeKeyInfo struct {
	ID        string `json:"id"`
	KDF       string `json:"kdf"`
	Salt      string `json:"salt"`
	Time      uint32 `json:"time"`
	Memory    uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
	CreatedAt string `json:"created_at,omitempty"`
}

// storeInfo は、置き場の名札（STORE.json）。
type storeInfo struct {
	Format    string         `json:"format"`
	Version   int            `json:"version"`
	ID        string         `json:"id"`
	CreatedAt string         `json:"created_at"`
	Note      string         `json:"note"`
	Keys      []storeKeyInfo `json:"keys,omitempty"`
}

// genCommit は、世代の書き終えた印（COMMIT.json）。一覧は、これだけを読んで出す（内容の記録を開かない）。
type genCommit struct {
	Format        string `json:"format"`
	FormatVersion int    `json:"format_version"`
	Name          string `json:"name"`
	CreatedAt     string `json:"created_at"`
	// Kind は、auto（自動）・manual（手動）・pre_restore（復元の前の退避）・update（アプリの更新の前）
	Kind string `json:"kind"`
	// Note は説明（暗号化しないときだけ。暗号化したときは、内容の記録とこの PC の記録にだけある）
	Note      string `json:"note,omitempty"`
	Encrypted bool   `json:"encrypted"`
	// Key は、暗号化したときの鍵の世代の材料（STORE.json が無くなっても、パスフレーズから鍵を作れるように、ここにも持つ）
	Key            *storeKeyInfo `json:"key,omitempty"`
	ManifestSHA256 string        `json:"manifest_sha256"`
	ManifestBytes  int64         `json:"manifest_bytes"`
	RefsSHA256     string        `json:"refs_sha256"`
	RefCount       int           `json:"ref_count"`
	// LogicalBytes は、戻すと出てくる大きさ（データベース・ファイル・DB の外のファイルの合計）
	LogicalBytes int64 `json:"logical_bytes"`
	FileCount    int   `json:"file_count"`
	FileBytes    int64 `json:"file_bytes"`
	// NewBlobs・NewStoredBytes・NewPlainBytes は、この世代で置き場に新しく置いた塊の数・置き場での大きさ・元の大きさ
	NewBlobs       int   `json:"new_blobs"`
	NewStoredBytes int64 `json:"new_stored_bytes"`
	NewPlainBytes  int64 `json:"new_plain_bytes"`
	// NewFileBytes は、そのうちファイルの元の大きさ（1 日に変わった量の見積もりに使う）
	NewFileBytes        int64  `json:"new_file_bytes"`
	DatabaseBytes       int64  `json:"database_bytes"`
	DatabaseStoredBytes int64  `json:"database_stored_bytes"`
	SchemaVersion       int    `json:"schema_version"`
	AppVersion          string `json:"app_version"`
	DatabaseOnly        bool   `json:"database_only,omitempty"`
	// ObjectStore は、前の版のクラウド版で作った世代であること（**読むだけ**。このアプリは書かない。Manifest.ObjectStore を見よ）
	ObjectStore string `json:"object_store,omitempty"`
	CommittedAt string `json:"committed_at"`
}

// refLine は、REFS の 1 行（塊 1 つ）。
type refLine struct {
	Name         string
	StoredSHA256 string
	StoredBytes  int64
}

// genStore は、世代の置き場。
type genStore struct {
	root string
}

// openStore は、保存先 dir の世代の置き場を返す（まだ何も作らない）。
func openStore(dir string) *genStore { return &genStore{root: filepath.Join(dir, storeDirName)} }

func (s *genStore) present() bool { return dirExists(s.root) }

func (s *genStore) blobsDir() string { return filepath.Join(s.root, "blobs") }
func (s *genStore) gensDir() string  { return filepath.Join(s.root, "gens") }
func (s *genStore) tmpDir() string   { return filepath.Join(s.root, "tmp") }

// ensure は、置き場のフォルダと名札を作る（あればそのまま）。
func (s *genStore) ensure() error {
	for _, d := range []string{s.root, s.blobsDir(), s.gensDir(), s.tmpDir(), filepath.Join(s.root, storeLockDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	p := filepath.Join(s.root, storeInfoName)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	info := storeInfo{Format: storeFormat, Version: 1, ID: randomHex(16), CreatedAt: timeutil.NowString(),
		Note: "バックアップの世代の置き場です。中のファイルを動かしたり消したりしないでください（世代の片付けはアプリが行います）。"}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp-" + randomHex(4)
	if err := writeFileSync(tmp, raw); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameNoReplace(tmp, p); err != nil {
		_ = os.Remove(tmp)
		if isExistError(err) {
			return nil // ほかの作業が先に作った
		}
		return err
	}
	return nil
}

// readInfo は、名札を読む（無ければ空）。
func (s *genStore) readInfo() (storeInfo, error) {
	var info storeInfo
	raw, err := os.ReadFile(filepath.Join(s.root, storeInfoName))
	if errors.Is(err, fs.ErrNotExist) {
		return info, nil
	}
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return info, fmt.Errorf("置き場の名札（%s）が壊れています: %w", storeInfoName, err)
	}
	return info, nil
}

// addKey は、名札に鍵の世代の材料を足す（同じ識別子があれば何もしない）。名札を書き換える間は、短い専用の印を置く。
func (s *genStore) addKey(k storeKeyInfo) error {
	unlock, err := s.metaLock()
	if err != nil {
		return err
	}
	defer unlock()
	info, err := s.readInfo()
	if err != nil {
		return err
	}
	for _, x := range info.Keys {
		if x.ID == k.ID {
			return nil
		}
	}
	if info.Format == "" {
		info = storeInfo{Format: storeFormat, Version: 1, ID: randomHex(16), CreatedAt: timeutil.NowString()}
	}
	info.Keys = append(info.Keys, k)
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.root, storeInfoName), raw)
}

// metaLock は、名札を書き換える間の短い専用の印（STORE.json.lock。30 秒より古いものは残りとして片付ける）。
func (s *genStore) metaLock() (func(), error) {
	p := filepath.Join(s.root, storeInfoName+".lock")
	for i := 0; i < 150; i++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(p) }, nil
		}
		if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) > 30*time.Second {
			_ = os.Remove(p)
			continue
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, busyError()
}

// ---------------------------------------------------------------------------
// 鍵
// ---------------------------------------------------------------------------

// newStoreKeyInfo は、新しい鍵の世代の材料を作る（識別子は、パスフレーズから鍵を作ったあとで決める）。
func newStoreKeyInfo() (storeKeyInfo, error) {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return storeKeyInfo{}, fmt.Errorf("乱数を作れません: %w", err)
	}
	return storeKeyInfo{KDF: "argon2id", Salt: hex.EncodeToString(salt), Time: 3, Memory: 64 * 1024, Threads: 2, CreatedAt: timeutil.NowString()}, nil
}

// deriveStoreKey は、パスフレーズと鍵の世代の材料から鍵を作る。材料に識別子があれば照らし、違えば nil（パスフレーズが違う）。
func deriveStoreKey(passphrase string, k storeKeyInfo) (*storeKey, error) {
	salt, err := hex.DecodeString(k.Salt)
	switch {
	case k.KDF != "argon2id":
		return nil, fmt.Errorf("鍵の作り方（%s）を扱えません", k.KDF)
	case err != nil || len(salt) < 16 || len(salt) > 64:
		return nil, errors.New("鍵の材料（salt）が正しくありません")
	case k.Time < 1 || k.Time > 10 || k.Memory < 8*1024 || k.Memory > 1<<20 || k.Threads < 1 || k.Threads > 16:
		// 途方もない値（書き換えられた名札）で、メモリーや時間を使い切らない
		return nil, errors.New("鍵の作り方の値が、扱える範囲の外です")
	}
	master := argon2.IDKey([]byte(passphrase), salt, k.Time, k.Memory, k.Threads, 32)
	sub := func(label string) []byte {
		m := hmac.New(sha256.New, master)
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	key := &storeKey{id: hex.EncodeToString(sub("gyomu/backup-store/key-id/v1")[:blobKeyIDLen]),
		enc: sub("gyomu/backup-store/enc/v1"), name: sub("gyomu/backup-store/name-key/v1")}
	if k.ID != "" && !hmac.Equal([]byte(k.ID), []byte(key.id)) {
		return nil, nil
	}
	return key, nil
}

// ---------------------------------------------------------------------------
// 塊
// ---------------------------------------------------------------------------

// validBlobName は、塊の名前の形（小文字の 16 進 64 桁）かを返す。
func validBlobName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, c := range name {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (s *genStore) blobPath(name string) string {
	return filepath.Join(s.blobsDir(), name[:2], name)
}

// blobSize は、塊の大きさを返す（無ければ false）。
func (s *genStore) blobSize(name string) (int64, bool) {
	st, err := os.Stat(s.blobPath(name))
	if err != nil || st.IsDir() {
		return 0, false
	}
	return st.Size(), true
}

// putResult は、塊を置いた結果。
type putResult struct {
	Name    string
	Enc     encoded
	Created bool
}

// putBlob は、encode で中身を途中の名前（tmp）に書いて同期し、読み戻して照合してから、中身の SHA-256 から決めた名前で置く
// （上書きしない名前の付け替え。同じ名前が先にあれば、書いたものを片付けて先のものを使う）。
func (s *genStore) putBlob(nameFor func(plainSHA string) string, encode func(w io.Writer) (encoded, error)) (putResult, error) {
	var res putResult
	tmp := filepath.Join(s.tmpDir(), "blob-"+randomHex(8)+partialMarker+randomHex(4))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return res, writeFailure("保存先に書き込む", err)
	}
	bw := bufio.NewWriterSize(f, 256<<10)
	// 保存先への書き込みの誤りには印を付ける（元のファイルを読めない誤りと分けて、媒体を抜いた・権限なしなどとして示す）
	enc, eerr := encode(taggedWriter{w: bw})
	ferr := bw.Flush()
	serr := f.Sync()
	cerr := f.Close()
	if eerr != nil {
		_ = os.Remove(tmp)
		var we *writeError
		if errors.As(eerr, &we) {
			return res, writeFailure("保存先に書き込む", we.err)
		}
		return res, eerr
	}
	if err := errors.Join(ferr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return res, writeFailure("保存先に書き込む", err)
	}
	if hookAfterWrite != nil {
		if err := hookAfterWrite(tmp); err != nil {
			_ = os.Remove(tmp)
			return res, writeFailure("保存先に書き込む", err)
		}
	}
	if err := checkReadBack(tmp, enc.StoredSHA256); err != nil {
		_ = os.Remove(tmp)
		return res, err
	}
	res.Enc = enc
	res.Name = nameFor(enc.PlainSHA256)
	final := s.blobPath(res.Name)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		_ = os.Remove(tmp)
		return res, writeFailure("保存先のフォルダを作る", err)
	}
	switch err := placeNoReplace(tmp, final); {
	case err == nil:
		res.Created = true
	case isExistError(err):
		_ = os.Remove(tmp) // ほかの作業が、同じ中身を先に置いた
	default:
		_ = os.Remove(tmp)
		return res, writeFailure("保存先にファイルを置く", err)
	}
	return res, nil
}

// checkReadBack は、書いたファイルを読み戻して、書きながら数えた SHA-256 と照らす。
func checkReadBack(path, want string) error {
	got, _, err := hashFile(path)
	if err != nil {
		return writeFailure("保存先に書いたファイルを読み戻す", err)
	}
	if got != want {
		return &Error{Kind: KindReadBack,
			Message: "保存先に書いたファイルを読み戻すと、内容が違いました（媒体の故障の可能性があります）。途中まで書いたファイルは片付けました。",
			Remedy:  "媒体を確かめるか、別の媒体を保存先にしてから、もう一度お試しください。"}
	}
	return nil
}

// copyBlobFrom は、ほかの置き場の塊を、この置き場へ写す（REFS の SHA-256 と大きさで照らしながら写し、読み戻して照合してから置く）。
// すでに同じ名前で同じ大きさのものがあれば写さない（false）。
func (s *genStore) copyBlobFrom(src *genStore, r refLine) (bool, error) {
	if size, ok := s.blobSize(r.Name); ok && size == r.StoredBytes {
		return false, nil
	}
	in, err := os.Open(src.blobPath(r.Name))
	if err != nil {
		return false, &Error{Kind: KindBroken, Message: "写す元の塊がありません: " + r.Name}
	}
	defer func() { _ = in.Close() }()
	res, err := s.putBlob(func(string) string { return r.Name }, func(w io.Writer) (encoded, error) {
		h := sha256.New()
		n, err := io.Copy(taggedWriter{w: io.MultiWriter(w, h)}, in)
		if err != nil {
			var we *writeError
			if errors.As(err, &we) {
				return encoded{}, we
			}
			return encoded{}, &Error{Kind: KindBroken, Message: "写す元の塊を読めません（壊れている可能性があります）: " + r.Name}
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if sum != r.StoredSHA256 || n != r.StoredBytes {
			return encoded{}, &Error{Kind: KindBroken, Message: "写す元の塊が、記録（SHA-256）と違います（壊れているか、書き換えられています）: " + r.Name}
		}
		return encoded{PlainSHA256: sum, StoredSHA256: sum, StoredBytes: n}, nil
	})
	if err != nil {
		return false, err
	}
	if !res.Created {
		// 同じ名前のものが先にあった（大きさが違うものは壊れているため、わきへどけてから置き直す）
		if size, ok := s.blobSize(r.Name); ok && size != r.StoredBytes {
			if qerr := s.quarantineBlob(r.Name); qerr != nil {
				return false, qerr
			}
			return s.copyBlobFrom(src, r)
		}
	}
	return res.Created, nil
}

// quarantineBlob は、壊れていた塊をわきへどける（名前を変える。次に作るとき、同じ中身のファイルがあれば置き直す）。
func (s *genStore) quarantineBlob(name string) error {
	p := s.blobPath(name)
	return os.Rename(p, p+corruptMarker+stampNow())
}

// ---------------------------------------------------------------------------
// 世代
// ---------------------------------------------------------------------------

// isGenName は、世代の名前の形（backup-・pre-restore- で始まり .gen で終わり、使える文字だけ）かを返す。
func isGenName(name string) bool {
	if !strings.HasSuffix(name, genSuffix) || len(name) > 128 || name != filepath.Base(name) {
		return false
	}
	if !strings.HasPrefix(name, autoPrefix+"-") && !strings.HasPrefix(name, preRestorePrefix+"-") {
		return false
	}
	for _, c := range strings.TrimSuffix(name, genSuffix) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c == '-') {
			return false
		}
	}
	return true
}

func (s *genStore) genDir(name string) string { return filepath.Join(s.gensDir(), name) }

// claimGen は、まだ使われていない世代の名前を選び、フォルダを作って押さえる（同じ秒に作っても重ならない）。
func (s *genStore) claimGen(base string) (string, error) {
	for i := 0; i < 1000; i++ {
		name := base + genSuffix
		if i > 0 {
			name = fmt.Sprintf("%s-%d%s", base, i+1, genSuffix)
		}
		err := os.Mkdir(s.genDir(name), 0o700)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", writeFailure("保存先に世代のフォルダを作る", err)
		}
	}
	return "", &Error{Kind: KindOther, Message: "世代の名前を決められませんでした（同じ名前の世代があります）。"}
}

// writeGenFile は、世代のフォルダにファイルを書く（途中の名前で書いて同期し、読み戻して照合してから名前を付ける）。
func (s *genStore) writeGenFile(name, file string, data []byte) error {
	p := filepath.Join(s.genDir(name), file)
	tmp := p + partialMarker + randomHex(4)
	if err := writeNewFile(tmp, nil); err != nil {
		return writeFailure("保存先に書き込む", err)
	}
	if err := writeFileSync(tmp, data); err != nil {
		_ = os.Remove(tmp)
		return writeFailure("保存先に書き込む", err)
	}
	if hookAfterWrite != nil {
		if err := hookAfterWrite(tmp); err != nil {
			_ = os.Remove(tmp)
			return writeFailure("保存先に書き込む", err)
		}
	}
	sum := sha256.Sum256(data)
	if err := checkReadBack(tmp, hex.EncodeToString(sum[:])); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := placeNoReplace(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return writeFailure("保存先にファイルを置く", err)
	}
	return nil
}

// placeNoReplace は、上書きしない名前の付け替え。ウイルス対策などが、書いたばかりのファイルを少しの間開いているときは、少し待ってやり直す
// （はじめての世代は、ファイルの数だけ名前を付けるため、前の形式〔1 回だけ〕より、ぶつかりやすい）。
func placeNoReplace(from, to string) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = renameNoReplace(from, to); err == nil || isExistError(err) || !isBusyError(err) {
			return err
		}
		time.Sleep(time.Duration(i+1) * 100 * time.Millisecond)
	}
	return err
}

// readGenFile は、世代のフォルダのファイルを読む（大きすぎれば断る）。
func (s *genStore) readGenFile(name, file string, limit int64) ([]byte, error) {
	f, err := os.Open(filepath.Join(s.genDir(name), file))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s が大きすぎます", file)
	}
	return data, nil
}

// readCommit は、世代の書き終えた印を読む（無ければ fs.ErrNotExist）。
func (s *genStore) readCommit(name string) (genCommit, error) {
	raw, err := s.readGenFile(name, commitName, maxCommitBytes)
	if err != nil {
		return genCommit{}, err
	}
	return parseCommit(raw, name)
}

// parseCommit は、世代の書き終えた印を読む（形式・名前・版を確かめる）。
func parseCommit(raw []byte, name string) (genCommit, error) {
	var c genCommit
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("書き終えた印（%s）が壊れています: %w", commitName, err)
	}
	switch {
	case c.Format != genFormat:
		return c, fmt.Errorf("書き終えた印（%s）の形式が違います", commitName)
	case c.Name != name:
		return c, fmt.Errorf("書き終えた印（%s）の名前（%s）が、世代のフォルダの名前と違います", commitName, c.Name)
	case c.FormatVersion > GenFormatVersion:
		return c, &Error{Kind: KindTooNew, Message: fmt.Sprintf("この世代の形式（版 %d）は、このアプリでは扱えません。", c.FormatVersion),
			Remedy: "アプリを新しい版に更新してから、もう一度お試しください。"}
	}
	return c, nil
}

// genEntry は、置き場の世代 1 つ（一覧に使う）。
type genEntry struct {
	Name   string
	Commit genCommit
	// Incomplete は、書き終えた印が無い（書いている途中か、途中で止まった）
	Incomplete bool
	// Problem は、書き終えた印が壊れているときの理由
	Problem string
}

// listGens は、置き場の世代を返す（書き終えた印の無いもの・壊れたものも返す。消している途中のものは返さない）。
func (s *genStore) listGens() ([]genEntry, error) {
	entries, err := os.ReadDir(s.gensDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []genEntry
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() || strings.HasPrefix(n, ".") || !isGenName(n) {
			continue
		}
		c, err := s.readCommit(n)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			out = append(out, genEntry{Name: n, Incomplete: true})
		case err != nil:
			out = append(out, genEntry{Name: n, Problem: err.Error()})
		default:
			out = append(out, genEntry{Name: n, Commit: c})
		}
	}
	return out, nil
}

// deleteGen は、世代を消す（先に名前を変えて一覧から外し〔一度で消える〕、それから中身を消す。塊は消さない。掃除で消す）。
func (s *genStore) deleteGen(name string) error {
	if !isGenName(name) {
		return errors.New("世代の名前が正しくありません")
	}
	aside := filepath.Join(s.gensDir(), deletingPrefix+name+"-"+randomHex(4))
	if err := os.Rename(s.genDir(name), aside); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := removeGen(aside); err != nil {
		return fmt.Errorf("世代 %s の残りを消せませんでした（次の掃除で片付けます）: %w", name, err)
	}
	return nil
}

// encodeRefs は、REFS を作る（名前の順）。
func encodeRefs(refs map[string]refLine) []byte {
	names := make([]string, 0, len(refs))
	for n := range refs {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	b.WriteString(refsHeader + "\n")
	for _, n := range names {
		r := refs[n]
		fmt.Fprintf(&b, "%s %s %d\n", r.Name, r.StoredSHA256, r.StoredBytes)
	}
	return b.Bytes()
}

// parseRefs は、REFS を読む（形の違う行があれば誤り）。
func parseRefs(raw []byte) ([]refLine, error) {
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) == 0 || lines[0] != refsHeader {
		return nil, errors.New("塊の一覧（REFS）の形が正しくありません")
	}
	out := make([]refLine, 0, len(lines)-1)
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if len(f) != 3 || !validBlobName(f[0]) || len(f[1]) != 64 {
			return nil, errors.New("塊の一覧（REFS）に、形の違う行があります")
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || n < 0 {
			return nil, errors.New("塊の一覧（REFS）の大きさが正しくありません")
		}
		out = append(out, refLine{Name: f[0], StoredSHA256: f[1], StoredBytes: n})
	}
	return out, nil
}

// readRefs は、世代の REFS を読み、書き終えた印の SHA-256 と照らす。
func (s *genStore) readRefs(name string, c genCommit) ([]refLine, error) {
	raw, err := s.readGenFile(name, refsName, maxRefsBytes)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != c.RefsSHA256 {
		return nil, errors.New("塊の一覧（REFS）が、書き終えた印の記録（SHA-256）と違います")
	}
	return parseRefs(raw)
}

// ---------------------------------------------------------------------------
// 掃除（使っていない塊・止まった作業の残りを片付ける。mark-and-sweep）
// ---------------------------------------------------------------------------

// sweepResult は、掃除の結果。
type sweepResult struct {
	// Deferred は、ほかの作業が動いていたため、掃除を次の回に回したこと
	Deferred     bool
	RemovedBlobs int
	FreedBytes   int64
	RemovedTmp   int
	RemovedGens  int
	// Problems は、塊を消さなかった理由（どの世代が何を使うか分からないときは、何も消さない）
	Problems []string
}

// sweep は、専用の印を置けたら（作る・写す・読む作業が無いとき）、止まった作業の残り（途中のファイル・書き終えた印の無い世代）を片付け、
// blobs なら、どの世代の REFS にも無い塊を消す。印を置けなければ、何もせずに Deferred を返す。
// REFS を読めない世代・書き終えた印の壊れた世代があれば、塊は 1 つも消さない（使うかもしれないものを消さない）。
func (s *genStore) sweep(ctx context.Context, blobs bool) (sweepResult, error) {
	var res sweepResult
	if !s.present() {
		return res, nil
	}
	lock, err := s.acquire(ctx, "prune", true, 0)
	if err != nil {
		if be := AsError(err); be != nil && be.Kind == KindBusy {
			res.Deferred = true
			return res, nil
		}
		return res, err
	}
	defer lock.release()

	res.RemovedTmp = removeEntries(s.tmpDir(), func(string, bool) bool { return true })
	marked := map[string]bool{}
	markOK := true
	entries, err := os.ReadDir(s.gensDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, err
	}
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(n, deletingPrefix) {
			if removeGen(filepath.Join(s.gensDir(), n)) == nil {
				res.RemovedGens++
			}
			continue
		}
		if !isGenName(n) {
			continue
		}
		// 世代のフォルダの中の、書いている途中のファイル（.partial-）は片付ける（専用の印があるため、書いている作業は無い）
		removeEntries(s.genDir(n), func(name string, dir bool) bool { return !dir && strings.Contains(name, partialMarker) })
		c, err := s.readCommit(n)
		if errors.Is(err, fs.ErrNotExist) {
			// 書き終えた印が無い = 途中で止まった作業の残り（戻さない世代。使っていた塊は、ほかの世代が使っていなければ消える）
			if removeGen(s.genDir(n)) == nil {
				res.RemovedGens++
			}
			continue
		}
		if err != nil {
			// 印が壊れている: 世代は残し（一覧で「壊れている」と示す）、REFS が読めればそれを守る
			if refs, rerr := s.readRefsUnchecked(n); rerr == nil {
				for _, r := range refs {
					marked[r.Name] = true
				}
				continue
			}
			markOK = false
			res.Problems = append(res.Problems, fmt.Sprintf("世代 %s の書き終えた印と塊の一覧を読めないため、使っていない塊を消しませんでした。", n))
			continue
		}
		refs, err := s.readRefs(n, c)
		if err != nil {
			markOK = false
			res.Problems = append(res.Problems, fmt.Sprintf("世代 %s の塊の一覧（REFS）を読めないため、使っていない塊を消しませんでした（%v）。", n, err))
			continue
		}
		for _, r := range refs {
			marked[r.Name] = true
		}
	}
	if !blobs || !markOK || ctx.Err() != nil {
		return res, nil
	}
	err = filepath.WalkDir(s.blobsDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n := d.Name()
		if validBlobName(n) && marked[n] {
			return nil
		}
		info, ierr := d.Info()
		if rerr := os.Remove(p); rerr == nil {
			res.RemovedBlobs++
			if ierr == nil {
				res.FreedBytes += info.Size()
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, err
	}
	return res, nil
}

// readRefsUnchecked は、書き終えた印と照らさずに REFS を読む（印が壊れた世代の塊を守るためだけに使う）。
func (s *genStore) readRefsUnchecked(name string) ([]refLine, error) {
	raw, err := s.readGenFile(name, refsName, maxRefsBytes)
	if err != nil {
		return nil, err
	}
	return parseRefs(raw)
}

// ---------------------------------------------------------------------------
// 置き場の大きさ
// ---------------------------------------------------------------------------

// GenerationStats は、世代 1 つの大きさ。
type GenerationStats struct {
	Name string `json:"name"`
	// LogicalBytes は、戻すと出てくる大きさ
	LogicalBytes int64 `json:"logical_bytes"`
	// NewStoredBytes は、作ったときに置き場に増えた大きさ
	NewStoredBytes int64 `json:"new_stored_bytes"`
	// UniqueStoredBytes は、この世代だけが使っている塊の大きさ（この世代だけを消したときに空く大きさ）
	UniqueStoredBytes int64 `json:"unique_stored_bytes"`
	// ReferencedStoredBytes は、この世代が使う塊の、置き場での大きさの合計（ほかの世代と共有するものも含む）
	ReferencedStoredBytes int64 `json:"referenced_stored_bytes"`
}

// StoreStats は、世代の置き場の大きさ（論理の大きさと、実際に置き場で使っている大きさ）。
type StoreStats struct {
	Dir    string `json:"dir"`
	Exists bool   `json:"exists"`
	// StoredBytes は、置き場で使っている大きさ（塊と世代のファイルの大きさの合計）
	StoredBytes int64 `json:"stored_bytes"`
	BlobCount   int   `json:"blob_count"`
	BlobBytes   int64 `json:"blob_bytes"`
	// UnreferencedBytes は、どの世代も使っていない塊（次の掃除で消えるもの）
	UnreferencedBytes int64 `json:"unreferenced_bytes"`
	GenerationCount   int   `json:"generation_count"`
	// LogicalBytes は、すべての世代の論理の大きさの合計（前の形式なら、これだけの大きさが要った）
	LogicalBytes int64             `json:"logical_bytes"`
	Generations  []GenerationStats `json:"generations"`
	// ArchiveCount・ArchiveBytes は、保存先の、前の形式の書庫（1 つのファイル）の数と大きさ
	ArchiveCount int   `json:"archive_count"`
	ArchiveBytes int64 `json:"archive_bytes"`
}

// storeStats は、置き場を数える（REFS を読むだけ。鍵は要らない）。
func storeStats(dir string) (StoreStats, error) {
	out := StoreStats{Dir: dir, Generations: []GenerationStats{}}
	if list, err := scanDir(dir); err == nil {
		for _, a := range list {
			out.ArchiveCount++
			out.ArchiveBytes += a.SizeBytes
		}
	}
	s := openStore(dir)
	if !s.present() {
		return out, nil
	}
	out.Exists = true
	sizes := map[string]int64{}
	_ = filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		out.StoredBytes += info.Size()
		if filepath.Dir(filepath.Dir(p)) == s.blobsDir() && validBlobName(d.Name()) {
			sizes[d.Name()] = info.Size()
			out.BlobCount++
			out.BlobBytes += info.Size()
		}
		return nil
	})
	gens, err := s.listGens()
	if err != nil {
		return out, err
	}
	refsOf := map[string][]refLine{}
	count := map[string]int{}
	for _, g := range gens {
		if g.Incomplete || g.Problem != "" {
			continue
		}
		refs, err := s.readRefs(g.Name, g.Commit)
		if err != nil {
			continue
		}
		refsOf[g.Name] = refs
		for _, r := range refs {
			count[r.Name]++
		}
		out.GenerationCount++
		out.LogicalBytes += g.Commit.LogicalBytes
	}
	for name, size := range sizes {
		if count[name] == 0 {
			out.UnreferencedBytes += size
		}
	}
	for _, g := range gens {
		refs, ok := refsOf[g.Name]
		if !ok {
			continue
		}
		gs := GenerationStats{Name: g.Name, LogicalBytes: g.Commit.LogicalBytes, NewStoredBytes: g.Commit.NewStoredBytes}
		for _, r := range refs {
			gs.ReferencedStoredBytes += r.StoredBytes
			if count[r.Name] == 1 {
				gs.UniqueStoredBytes += r.StoredBytes
			}
		}
		out.Generations = append(out.Generations, gs)
	}
	sort.Slice(out.Generations, func(i, j int) bool { return out.Generations[i].Name > out.Generations[j].Name })
	return out, nil
}
