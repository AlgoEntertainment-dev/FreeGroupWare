package backup

// 世代: 作る・開いて確かめる・取り出す・別の保存先へ写す。
//
// 作る:
//  1. 業務データの場所の作業領域で、DB の一貫した写し（WAL を書き戻してから VACUUM INTO）を取り、表ごとの件数を数える
//  2. 添付・共有資料（すべての版）・社内メールの添付を数える（SHA-256。変わっていないファイルは控えの値を使う。hashcache.go）
//  3. 置き場に無い塊の大きさで保存先の空きを確かめる（足りなければ、保存先には何も書かない）
//  4. 共有の印を置き、DB の写し・DB の外のファイル・置き場に無いファイルだけを塊として置く（途中の名前で書いて同期し、
//     読み戻して照合してから名前を付ける）。変わっていないファイルは、前の世代と同じ塊を使う（写し直さない）
//  5. REFS・内容の記録・署名を書き、最後に書き終えた印（COMMIT.json）を書く。印を書く前に止まった世代は、一覧に出さず、戻さない
//  6. 世代を残す決まりに照らして古い世代を消し、掃除（どの世代も使わない塊を消す）をする

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	"sync"
	"time"

	"gyomu/app/internal/timeutil"
)

// 形式（Options.Format）。
const (
	// FormatStore は、世代の置き場（変わっていないファイルを写し直さない。既定）
	FormatStore = "store"
	// FormatArchive は、1 つのファイル（zip）にまとめる前の形式（形式 2）。持ち出し用の書庫（このときだけ別のパスフレーズ）と、
	// 前の版の書庫の確かめ・復元に使う
	FormatArchive = "archive"
)

// 世代の種類（genCommit.Kind・Archive.Kind）。
const (
	GenKindAuto       = "auto"
	GenKindManual     = "manual"
	GenKindPreRestore = "pre_restore"
	// GenKindUpdate は、前の版の自動更新が作った世代（いまは作らない。前の世代を読むために残す）
	GenKindUpdate = "update"
)

// 世代に入れるファイルの場所の名前（書庫の中の頭と同じ）。
const (
	areaAttachments = "attachments"
	areaShared      = "shared-documents"
	areaMail        = "mail-attachments"
)

const (
	blobAAD = "gyomu-blob"
	// testBatchBytes は、試しの復元で、戻すファイルの検査のために一度に作業領域へ出す大きさ（業務データのドライブを使い切らない）
	testBatchBytes int64 = 512 << 20
)

func manifestAAD(name string) string { return "gyomu-manifest:" + name }

func areaLabel(name string) string {
	switch name {
	case areaAttachments:
		return "添付ファイル"
	case areaShared:
		return "共有資料のファイル"
	case areaMail:
		return "社内メールの添付"
	}
	return name
}

// GenManifest は、世代の内容の記録（manifest.gyb の中身）。
type GenManifest struct {
	Format        string `json:"format"`
	FormatVersion int    `json:"format_version"`
	Name          string `json:"name"`
	CreatedAt     string `json:"created_at"`
	AppVersion    string `json:"app_version"`
	SchemaVersion int    `json:"schema_version"`
	Kind          string `json:"kind"`
	Note          string `json:"note"`
	SourceDataDir string `json:"source_data_dir,omitempty"`
	DatabaseOnly  bool   `json:"database_only,omitempty"`
	// KeyID は、暗号化した鍵の世代の識別子（暗号化しないときは空）
	KeyID    string             `json:"key_id,omitempty"`
	Database BlobRef            `json:"database"`
	Counts   map[string]int64   `json:"counts,omitempty"`
	Extras   map[string]BlobRef `json:"extras,omitempty"`
	// Areas は、入れたファイルの場所（添付・共有資料・社内メールの添付）。入れた場所だけが並ぶ（戻すと、その場所を入れ替える）
	Areas []GenArea `json:"areas"`
	// ObjectStore は、前の版のクラウド版で作った世代であること（"s3"。**読むだけ**。このアプリは書かない）。
	// 前の版の記録にある objects・object_count・object_bytes は、読むときに黙って読み飛ばす（Manifest.ObjectStore を見よ）
	ObjectStore string `json:"object_store,omitempty"`
	// Skipped は、作っている間に消えた・変わったファイル（完全に消したものなど）で、入っていない数
	Skipped int `json:"skipped,omitempty"`
}

// BlobRef は、中身 1 つ（SHA-256 と大きさ。塊の名前は、ここから決まる）。
type BlobRef struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// GenArea は、ファイルの場所 1 つ。
type GenArea struct {
	Name  string    `json:"name"`
	Files []GenFile `json:"files"`
}

// GenFile は、ファイル 1 つ（場所からの相対・中身の SHA-256・大きさ）。
type GenFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type fileArea struct{ name, dir string }

// fileAreas は、世代に入れるファイルの場所。
func (m *Manager) fileAreas() []fileArea {
	var out []fileArea
	for _, a := range []fileArea{{areaAttachments, m.attachmentDir}, {areaShared, m.sharedDocDir}, {areaMail, m.mailDir}} {
		if a.dir != "" {
			out = append(out, a)
		}
	}
	return out
}

// genKindOf は、作る指定から世代の種類を決める。
func genKindOf(opt CreateOptions) string {
	switch {
	case opt.PreRestore:
		return GenKindPreRestore
	case opt.Auto:
		return GenKindAuto
	}
	return GenKindManual
}

// ---------------------------------------------------------------------------
// 鍵の控え（パスフレーズから鍵を作るのは重いため、プロセスの中で覚えておく）
// ---------------------------------------------------------------------------

type keyCache struct {
	mu sync.Mutex
	m  map[string]*storeKey
}

func newKeyCache() *keyCache { return &keyCache{m: map[string]*storeKey{}} }

// get は、パスフレーズと鍵の世代の材料に合う鍵を返す（パスフレーズが違う・材料が壊れていれば nil）。
func (c *keyCache) get(pass string, k storeKeyInfo) *storeKey {
	h := sha256.Sum256([]byte("gyomu/backup-key-cache\x00" + pass))
	id := fmt.Sprintf("%x|%s|%s|%d|%d|%d", h, k.ID, k.Salt, k.Time, k.Memory, k.Threads)
	c.mu.Lock()
	v, ok := c.m[id]
	c.mu.Unlock()
	if ok {
		return v
	}
	key, err := deriveStoreKey(pass, k)
	if err != nil {
		key = nil
	}
	c.mu.Lock()
	if len(c.m) > 32 {
		c.m = map[string]*storeKey{}
	}
	c.m[id] = key
	c.mu.Unlock()
	return key
}

// keyForWrite は、書くときの鍵を返す（名札の鍵の世代のうち、パスフレーズに合うもの。無ければ新しい鍵の世代を作る。
// isNew なら、塊を置く前に名札へ足す）。パスフレーズを決め直すと鍵の世代が変わり、次の世代はすべての中身を置き直す。
func (m *Manager) keyForWrite(st *genStore, pass string) (*storeKey, storeKeyInfo, bool, error) {
	if info, err := st.readInfo(); err == nil {
		for i := len(info.Keys) - 1; i >= 0; i-- {
			if key := m.keys.get(pass, info.Keys[i]); key != nil {
				return key, info.Keys[i], false, nil
			}
		}
	}
	ki, err := newStoreKeyInfo()
	if err != nil {
		return nil, ki, false, err
	}
	key, err := deriveStoreKey(pass, ki)
	if err != nil || key == nil {
		return nil, ki, false, fmt.Errorf("暗号の鍵を作れません: %v", err)
	}
	ki.ID = key.id
	return key, ki, true, nil
}

// ---------------------------------------------------------------------------
// 作る
// ---------------------------------------------------------------------------

// dbSnapshot は、DB の一貫した写し。
type dbSnapshot struct {
	path   string
	size   int64
	schema int
	counts map[string]int64
}

// snapshotDB は、作業領域に DB の一貫した写しを作り、版と表ごとの件数を数える。
func (m *Manager) snapshotDB(ctx context.Context, work string) (*dbSnapshot, error) {
	if m.db == nil {
		return nil, errors.New("データベースが開かれていません")
	}
	// WAL を本体へ書き戻してから、一貫した写しを作る（写しを取る間の書き込みは写しに入らない。業務は止めない）
	if err := m.db.Checkpoint(ctx); err != nil {
		return nil, fmt.Errorf("データベースの書き戻しに失敗しました: %w", err)
	}
	s := &dbSnapshot{path: filepath.Join(work, "snapshot.db")}
	if _, err := m.db.Read().ExecContext(ctx, `VACUUM INTO ?`, s.path); err != nil {
		return nil, fmt.Errorf("データベースの一貫した写しを作れません: %w", err)
	}
	schema, counts, err := snapshotFacts(ctx, s.path)
	if err != nil {
		return nil, fmt.Errorf("データベースの写しを確かめられません: %w", err)
	}
	s.schema, s.counts, s.size = schema, counts, fileSize(s.path)
	return s, nil
}

// scannedFile は、世代に入れるファイル 1 つ。
type scannedFile struct {
	area, rel, path string
	info            fs.FileInfo
	sha             string
}

// scanAreas は、入れるファイルを数える（受け取りの途中の .incoming は入れない。この PC に戻せない名前のものは入れない）。
// 数えている間に消えた・変わったファイルは skipped に数える（完全に消したものなど）。
func (m *Manager) scanAreas(ctx context.Context, cache *hashCache) (map[string][]scannedFile, int, int, error) {
	out := map[string][]scannedFile{}
	skipped, unsafe := 0, 0
	for _, a := range m.fileAreas() {
		out[a.name] = []scannedFile{}
		if !dirExists(a.dir) {
			continue
		}
		err := filepath.WalkDir(a.dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) && p != a.dir {
					skipped++
					return nil
				}
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				if d.Name() == ".incoming" {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(a.dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if safeEntryPath(a.name+"/"+rel) != nil {
				unsafe++
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					skipped++
					return nil
				}
				return err
			}
			sum, err := cache.sum(a.name+"/"+rel, p, info)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errFileChanged) {
					skipped++
					return nil
				}
				return fmt.Errorf("ファイルを読めません（%s）: %w", a.name+"/"+rel, err)
			}
			out[a.name] = append(out[a.name], scannedFile{area: a.name, rel: rel, path: p, info: info, sha: sum})
			return nil
		})
		if err != nil {
			return nil, 0, 0, fmt.Errorf("%sを数えられません: %w", areaLabel(a.name), err)
		}
	}
	return out, skipped, unsafe, nil
}

// extraFile は、DB の外のファイル（採番の控え・設定ファイルの写し）。
type extraFile struct{ name, path string }

func (m *Manager) extraFiles() []extraFile {
	var out []extraFile
	for _, x := range []extraFile{{extraWatermark, filepath.Join(m.dataDir, extraWatermark)}, {extraConfig, m.configPath}} {
		if x.path == "" {
			continue
		}
		if st, err := os.Stat(x.path); err == nil && !st.IsDir() {
			out = append(out, x)
		}
	}
	return out
}

// refIndex は、書き終えた世代の REFS から、塊の入れ物の SHA-256 と大きさを引く（新しい世代から、要るときだけ読む）。
type refIndex struct {
	st    *genStore
	gens  []genEntry
	next  int
	lines map[string]refLine
}

func newRefIndex(st *genStore) *refIndex {
	x := &refIndex{st: st, lines: map[string]refLine{}}
	gens, _ := st.listGens()
	for _, g := range gens {
		if !g.Incomplete && g.Problem == "" {
			x.gens = append(x.gens, g)
		}
	}
	sort.Slice(x.gens, func(i, j int) bool { return x.gens[i].Commit.CreatedAt > x.gens[j].Commit.CreatedAt })
	return x
}

func (x *refIndex) lookup(name string) (refLine, bool) {
	if l, ok := x.lines[name]; ok {
		return l, true
	}
	for x.next < len(x.gens) {
		g := x.gens[x.next]
		x.next++
		refs, err := x.st.readRefs(g.Name, g.Commit)
		if err != nil {
			continue
		}
		for _, r := range refs {
			if _, ok := x.lines[r.Name]; !ok {
				x.lines[r.Name] = r
			}
		}
		if l, ok := x.lines[name]; ok {
			return l, true
		}
	}
	return refLine{}, false
}

// genWriter は、世代 1 つを書く間の状態。
type genWriter struct {
	st    *genStore
	key   *storeKey
	refs  map[string]refLine
	index *refIndex
	// newBlobs・newStored・newPlain・newFilePlain は、新しく置いた塊の数・置き場での大きさ・元の大きさ・そのうちファイルの元の大きさ
	newBlobs     int
	newStored    int64
	newPlain     int64
	newFilePlain int64
}

func (w *genWriter) nameFor(plain string) string { return blobNameFor(plain, w.key) }

// reuse は、置き場にすでにある塊を、この世代でも使う（前の世代の REFS にあればそれを使い、無ければ〔止まった作業の残り〕中身を確かめる）。
// 壊れていれば false（呼ぶ側で、わきへどけて置き直す）。
func (w *genWriter) reuse(name string, size int64, plainSHA string, plainBytes int64) bool {
	if l, ok := w.index.lookup(name); ok && l.StoredBytes == size {
		w.refs[name] = l
		return true
	}
	f, err := os.Open(w.st.blobPath(name))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	keys := func(id string) *storeKey {
		if w.key != nil && id == w.key.id {
			return w.key
		}
		return nil
	}
	sum, n, err := decodeBlob(&limitedWriter{w: io.Discard, limit: plainBytes}, io.TeeReader(f, h), keys, blobAAD)
	if err != nil || sum != plainSHA || n != plainBytes {
		return false
	}
	_, _ = io.Copy(h, f) // 終わりの印のあとまで数える（入れ物全体の SHA-256）
	w.refs[name] = refLine{Name: name, StoredSHA256: hex.EncodeToString(h.Sum(nil)), StoredBytes: size}
	return true
}

// errVanished は、置く途中でファイルが消えたこと（完全に消されたなど）。
var errVanished = errors.New("ファイルが消えました")

// put は、中身を塊として置く（すでに同じ中身の塊があれば置かない）。known は、数えたときの SHA-256 と大きさ（分からなければ空）。
func (w *genWriter) put(path string, known BlobRef, mode compressMode, isFile bool) (BlobRef, error) {
	if known.SHA256 != "" {
		name := w.nameFor(known.SHA256)
		if _, ok := w.refs[name]; ok {
			return known, nil
		}
		if size, ok := w.st.blobSize(name); ok {
			if w.reuse(name, size, known.SHA256, known.Bytes) {
				return known, nil
			}
			// 置き場の塊が壊れていた: わきへどけて、いまのファイルから置き直す
			slog.Warn("バックアップの置き場の塊が壊れていたため、置き直します", "blob", name)
			_ = w.st.quarantineBlob(name)
		}
	}
	in, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return BlobRef{}, errVanished
		}
		return BlobRef{}, fmt.Errorf("ファイルを読めません（%s）: %w", filepath.Base(path), err)
	}
	defer func() { _ = in.Close() }()
	var salt []byte
	if known.SHA256 != "" {
		salt = contentSalt(w.key, known.SHA256)
	}
	res, err := w.st.putBlob(w.nameFor, func(dst io.Writer) (encoded, error) {
		return encodeBlob(dst, in, w.key, blobAAD, mode, salt)
	})
	if err != nil {
		return BlobRef{}, err
	}
	ref := BlobRef{SHA256: res.Enc.PlainSHA256, Bytes: res.Enc.PlainBytes}
	if _, ok := w.refs[res.Name]; ok {
		return ref, nil
	}
	if !res.Created {
		// ほかの作業が、同じ中身の塊を先に置いた（同じ中身なら同じバイト列。念のため REFS の値か中身で確かめる）
		size, _ := w.st.blobSize(res.Name)
		if !w.reuse(res.Name, size, ref.SHA256, ref.Bytes) {
			return BlobRef{}, &Error{Kind: KindBroken, Message: "置き場の塊が壊れています（" + res.Name + "）。もう一度お試しください。"}
		}
		return ref, nil
	}
	w.refs[res.Name] = refLine{Name: res.Name, StoredSHA256: res.Enc.StoredSHA256, StoredBytes: res.Enc.StoredBytes}
	w.newBlobs++
	w.newStored += res.Enc.StoredBytes
	w.newPlain += res.Enc.PlainBytes
	if isFile {
		w.newFilePlain += res.Enc.PlainBytes
	}
	if hookAfterBlob != nil {
		if err := hookAfterBlob(w.newBlobs, w.st.blobPath(res.Name)); err != nil {
			return BlobRef{}, err
		}
	}
	return ref, nil
}

// createGenLocked は、世代を 1 つ作る（opMu を持って呼ぶ。pass が空でなければ暗号化する）。
func (m *Manager) createGenLocked(ctx context.Context, opt CreateOptions, pass, dir string) (*Archive, error) {
	kind := genKindOf(opt)
	// 作業に要る空き（データベースの写しの分だけ。ファイルは作業領域を通さずに保存先へ書く）
	dbEst := fileSize(m.dbPath) + fileSize(m.dbPath+"-wal") + 1<<20
	if free, err := m.freeBytes(m.dataDir); err == nil && free < uint64(dbEst*2+workReserve) {
		return nil, &Error{Kind: KindNoSpace, Place: PlaceData,
			Message: fmt.Sprintf("業務データの場所の空き容量が足りないため、バックアップを作れません（作業に要る見積もり %s・空き %s）。",
				humanBytes(uint64(dbEst*2+workReserve)), humanBytes(free)),
			Remedy: "業務データのドライブの空きを増やしてから、もう一度お試しください（業務のデータベースを守るため、空きが少ないときは作りません）。"}
	}
	work, err := m.newWorkDir()
	if err != nil {
		return nil, dataWriteFailure("作業領域を作る", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	snap, err := m.snapshotDB(ctx, work)
	if err != nil {
		return nil, err
	}
	cache := loadHashCache(m.dataDir)
	areas, skipped, unsafe, err := m.scanAreas(ctx, cache)
	if err != nil {
		return nil, err
	}
	extras := m.extraFiles()
	st := openStore(dir)
	var key *storeKey
	var kinfo storeKeyInfo
	newKey := false
	if pass != "" {
		if key, kinfo, newKey, err = m.keyForWrite(st, pass); err != nil {
			return nil, err
		}
	}

	// 保存先の空き（置き場に無い塊の大きさで見積もる。保存先には、まだ何も書いていない）
	fileCount := 0
	need := snap.size + destReserve + 64<<10
	seen := map[string]bool{}
	for _, files := range areas {
		for _, f := range files {
			fileCount++
			name := blobNameFor(f.sha, key)
			if seen[name] {
				continue
			}
			seen[name] = true
			if _, ok := st.blobSize(name); !ok {
				need += f.info.Size() + f.info.Size()/2048 + 4096
			}
		}
	}
	need += int64(fileCount) * 400 // 内容の記録と REFS
	for _, x := range extras {
		need += fileSize(x.path) + 4096
	}
	if free, err := m.freeBytes(dir); err == nil && free < uint64(need) {
		e := &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("保存先の空き容量が足りません（書き込む見積もり %s・空き %s）。保存先には何も書いていません。", humanBytes(uint64(need)), humanBytes(free)),
			Remedy:  "保存先の空きを増やすか、空きの多い媒体を保存先にしてください。世代を残す決まり（毎日・毎週・毎月）の数を減らすと、古い世代が消えて空きます。"}
		m.markProblem(dir, e)
		return nil, e
	}

	fail := func(err error) (*Archive, error) {
		if be := AsError(err); be != nil && be.Place != PlaceData && be.Kind != KindBusy && be.Kind != KindBroken {
			m.markProblem(dir, err)
		}
		return nil, err
	}
	if err := st.ensure(); err != nil {
		return fail(writeFailure("保存先に世代の置き場を作る", err))
	}
	lock, err := st.acquire(ctx, "backup", false, 2*time.Minute)
	if err != nil {
		return fail(err)
	}
	defer lock.release()
	if newKey {
		if err := st.addKey(kinfo); err != nil {
			return fail(writeFailure("保存先の名札（STORE.json）に書く", err))
		}
	}
	prefix := autoPrefix
	if opt.PreRestore {
		prefix = preRestorePrefix
	}
	name, err := st.claimGen(prefix + "-" + stampNow())
	if err != nil {
		return fail(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(st.genDir(name)) // 書き終えていない世代は残さない（使った塊は、次の掃除で片付く）
		}
	}()

	w := &genWriter{st: st, key: key, refs: map[string]refLine{}, index: newRefIndex(st)}
	createdAt := timeutil.NowString()
	gm := GenManifest{
		Format: genFormat, FormatVersion: GenFormatVersion, Name: name, CreatedAt: createdAt, AppVersion: m.appVersion,
		SchemaVersion: snap.schema, Kind: kind, Note: opt.Note, SourceDataDir: m.dataDir, Counts: snap.counts,
		Extras: map[string]BlobRef{}, Areas: []GenArea{},
	}
	if key != nil {
		gm.KeyID = key.id
	}
	dbRef, err := w.put(snap.path, BlobRef{}, compressAlways, false)
	if err != nil {
		return fail(err)
	}
	gm.Database = dbRef
	dbStored := w.refs[w.nameFor(dbRef.SHA256)].StoredBytes
	_ = os.Remove(snap.path)
	logical := dbRef.Bytes
	for _, x := range extras {
		ref, err := w.put(x.path, BlobRef{}, compressAlways, false)
		if errors.Is(err, errVanished) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		gm.Extras[x.name] = ref
		logical += ref.Bytes
	}
	var fileBytes int64
	for _, a := range m.fileAreas() {
		ga := GenArea{Name: a.name, Files: make([]GenFile, 0, len(areas[a.name]))}
		for _, f := range areas[a.name] {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			ref, err := w.put(f.path, BlobRef{SHA256: f.sha, Bytes: f.info.Size()}, compressAuto, true)
			if errors.Is(err, errVanished) {
				skipped++
				continue
			}
			if err != nil {
				return fail(err)
			}
			if ref.SHA256 != f.sha {
				cache.learn(f.area+"/"+f.rel, f.info, ref.SHA256) // 読んでいる間に変わった（書いた中身の値にする）
			}
			ga.Files = append(ga.Files, GenFile{Path: f.rel, SHA256: ref.SHA256, Bytes: ref.Bytes})
			fileBytes += ref.Bytes
		}
		gm.Areas = append(gm.Areas, ga)
	}
	gm.Skipped = skipped
	logical += fileBytes

	// 内容の記録・REFS・署名。書き終えた印は最後
	raw, err := json.Marshal(gm)
	if err != nil {
		return fail(err)
	}
	var mbuf bytes.Buffer
	if _, err := encodeBlob(&mbuf, bytes.NewReader(raw), key, manifestAAD(name), compressAlways, nil); err != nil {
		return fail(err)
	}
	refsRaw := encodeRefs(w.refs)
	if err := st.writeGenFile(name, refsName, refsRaw); err != nil {
		return fail(err)
	}
	if err := st.writeGenFile(name, genManifestName, mbuf.Bytes()); err != nil {
		return fail(err)
	}
	sign, kerr := m.signingKey()
	if kerr != nil {
		// 鍵を作れなくても、バックアップは止めない（真正性は「確かめられない」になる。中身の SHA-256 は確かめられる）
		slog.Warn("バックアップの署名の鍵を用意できません（署名なしで作ります）", "error", kerr)
		sign = nil
	}
	if sign != nil {
		sraw, err := json.Marshal(sign.sign(raw))
		if err != nil {
			return fail(err)
		}
		if err := st.writeGenFile(name, genSigName, sraw); err != nil {
			return fail(err)
		}
	}
	if hookBeforeCommit != nil {
		if err := hookBeforeCommit(st.genDir(name)); err != nil {
			return fail(err)
		}
	}
	msum, rsum := sha256.Sum256(mbuf.Bytes()), sha256.Sum256(refsRaw)
	commit := genCommit{
		Format: genFormat, FormatVersion: GenFormatVersion, Name: name, CreatedAt: createdAt, Kind: kind, Encrypted: key != nil,
		ManifestSHA256: hex.EncodeToString(msum[:]), ManifestBytes: int64(mbuf.Len()), RefsSHA256: hex.EncodeToString(rsum[:]), RefCount: len(w.refs),
		LogicalBytes: logical, FileCount: countGenFiles(gm), FileBytes: fileBytes,
		NewBlobs: w.newBlobs, NewStoredBytes: w.newStored + int64(mbuf.Len()+len(refsRaw)), NewPlainBytes: w.newPlain, NewFileBytes: w.newFilePlain,
		DatabaseBytes: dbRef.Bytes, DatabaseStoredBytes: dbStored, SchemaVersion: snap.schema, AppVersion: m.appVersion,
		CommittedAt: timeutil.NowString(),
	}
	if key != nil {
		k := kinfo
		commit.Key = &k
	} else {
		commit.Note = opt.Note
	}
	craw, err := json.MarshalIndent(commit, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := st.writeGenFile(name, commitName, craw); err != nil {
		return fail(err)
	}
	committed = true
	lock.release()
	if err := cache.save(); err != nil {
		slog.Warn("ファイルの SHA-256 の控えを書けませんでした（次のバックアップで数え直します）", "error", err)
	}
	m.markOK(dir)

	var warnings []string
	if skipped > 0 {
		warnings = append(warnings, fmt.Sprintf("作っている間に消えた・変わったファイル %d 件は、この世代に入っていません（完全に消したものなど）。", skipped))
	}
	if unsafe > 0 {
		warnings = append(warnings, fmt.Sprintf("この PC に戻せない名前のファイル %d 件は、入れていません（アプリが置いたファイルではありません）。", unsafe))
	}
	if !opt.PreRestore {
		warnings = append(warnings, m.pruneLocked(ctx, dir)...)
	}
	for _, x := range warnings {
		slog.Warn("バックアップは作れましたが、注意があります", "detail", x)
	}
	auth := AuthUnverifiable
	switch {
	case sign != nil:
		auth = AuthVerified
	case key != nil:
		auth = AuthPassphrase
	}
	now := timeutil.NowString()
	rec := archiveRecord{
		Name: name, SHA256: commit.ManifestSHA256, Size: logical, Encrypted: key != nil, Note: opt.Note,
		ArchiveCreatedAt: createdAt, Origin: "here", Warnings: warnings,
		VerifiedAt: now, VerifyOK: sql.NullBool{Bool: true, Valid: true},
		VerifyMessage: "作ったときに、保存先へ書いた塊と内容の記録を読み戻して照合しました（記録と一致）。",
		Authenticity:  auth,
	}
	if sign != nil {
		rec.KeyID = sign.id
	}
	m.saveRecord(ctx, rec)
	vol := m.volume(dir)
	same, _ := samePhysicalDisk(m.volume(m.dbPath), vol)
	m.saveMedium(ctx, name, commit.ManifestSHA256, "created", dir, vol, same)
	return &Archive{
		Name: name, Path: filepath.Join(dir, name), CreatedAt: createdAt, SizeBytes: logical, StoredBytes: commit.NewStoredBytes,
		Encrypted: key != nil, Note: opt.Note, Readable: key == nil, SchemaVersion: snap.schema, PreRestore: opt.PreRestore,
		SHA256: commit.ManifestSHA256, Recorded: true, State: StateOK, StateMessage: rec.VerifyMessage, CheckedAt: now,
		Authenticity: auth, Warnings: warnings, Format: FormatStore, Kind: kind,
	}, nil
}

func countGenFiles(gm GenManifest) int {
	n := 0
	for _, a := range gm.Areas {
		n += len(a.Files)
	}
	return n
}

// ---------------------------------------------------------------------------
// 一覧
// ---------------------------------------------------------------------------

// scanGens は、保存先の世代を一覧の形で返す（書き終えた印の無いもの〔書いている途中・止まったもの〕は出さない）。
func scanGens(dir string) []Archive {
	st := openStore(dir)
	if !st.present() {
		return nil
	}
	gens, err := st.listGens()
	if err != nil {
		return nil
	}
	var out []Archive
	for _, g := range gens {
		if g.Incomplete {
			continue
		}
		a := Archive{Name: g.Name, Path: filepath.Join(dir, g.Name), Format: FormatStore, State: StateUnchecked,
			PreRestore: strings.HasPrefix(g.Name, preRestorePrefix+"-")}
		if g.Problem != "" {
			a.broken = "書き終えた印が壊れています（" + g.Problem + "）。"
			a.CreatedAt = createdFromName(g.Name)
			out = append(out, a)
			continue
		}
		c := g.Commit
		a.CreatedAt, a.SizeBytes, a.StoredBytes, a.Encrypted, a.Note = c.CreatedAt, c.LogicalBytes, c.NewStoredBytes, c.Encrypted, c.Note
		a.Readable, a.SchemaVersion, a.SHA256, a.Kind, a.DatabaseOnly = !c.Encrypted, c.SchemaVersion, c.ManifestSHA256, c.Kind, c.DatabaseOnly
		a.PreRestore = a.PreRestore || c.Kind == GenKindPreRestore
		out = append(out, a)
	}
	return out
}

// createdFromName は、名前（backup-20260915-220000.gen）から作った日時を読む（読めなければ空）。
func createdFromName(name string) string {
	base := strings.TrimSuffix(name, genSuffix)
	i := strings.IndexByte(base, '-')
	if i < 0 || len(base) < i+16 {
		return ""
	}
	t, err := time.ParseInLocation("20060102-150405", base[i+1:i+16], timeutil.JST)
	if err != nil {
		return ""
	}
	return timeutil.Format(t)
}

// ---------------------------------------------------------------------------
// 開いて確かめる
// ---------------------------------------------------------------------------

// genOpen は、世代を開くときの材料。
type genOpen struct {
	passphrase string
	// sign はこの PC の署名の鍵（無ければ nil）
	sign       *signKey
	maxExtract int64
	maxSchema  int
	dataDir    string
	// deep なら、すべての塊を開いて中身の SHA-256 を確かめる（false なら、塊があることと大きさだけ）
	deep bool
	keys *keyCache
	// noKey なら、暗号化した世代でもパスフレーズ無しで開く（内容の記録は開かず、書き終えた印・REFS・塊の入れ物の SHA-256 だけを確かめる。写すときに使う）
	noKey bool
}

// genSource は、開いて確かめた世代（復元・試しの復元の取り出し元）。
type genSource struct {
	res  *VerifyResult
	st   *genStore
	name string
	c    genCommit
	man  *GenManifest
	key  *storeKey
	refs map[string]refLine
	lock *storeLock
}

func (g *genSource) result() *VerifyResult { return g.res }

// Close は、置き場の印を片付ける。
func (g *genSource) Close() {
	if g != nil {
		g.lock.release()
	}
}

func (g *genSource) keyLookup(id string) *storeKey {
	if g.key != nil && id == g.key.id {
		return g.key
	}
	return nil
}

func genNotFound(name string) *Error {
	return &Error{Kind: KindInvalid, Message: "指定されたバックアップが見つかりません: " + name,
		Remedy: "保存先の媒体がつながっているか、一覧を読み直して確かめてください。"}
}

// wantBlob は、内容の記録から決まる塊 1 つ（名前 → 中身の SHA-256・大きさ・何の中身か）。
type wantBlob struct {
	ref   BlobRef
	label string
}

// openGen は、世代を開いて確かめる（共有の印を置く。Close で片付ける）。確かめられないとき（見つからない・パスフレーズ・ほかの作業）は
// 誤りを返す。壊れている・書き換えられている・塊が無いときは res.OK = false。
func openGen(ctx context.Context, st *genStore, name string, o genOpen) (*genSource, error) {
	if !isGenName(name) || !st.present() {
		return nil, genNotFound(name)
	}
	if o.keys == nil {
		o.keys = newKeyCache()
	}
	lock, err := st.acquire(ctx, "read", false, 2*time.Minute)
	if err != nil {
		if be := AsError(err); (be != nil && be.Kind == KindBusy) || ctx.Err() != nil {
			return nil, err
		}
		// 書き込めない媒体（書き込み禁止の USB など）には印を置けない。そのときは印なしで読む（書けない置き場は、ほかの作業も片付けられない）
		lock = nil
	}
	g := &genSource{st: st, name: name, lock: lock, refs: map[string]refLine{}}
	keep := false
	defer func() {
		if !keep {
			lock.release()
		}
	}()
	res := &VerifyResult{Name: name, Problems: []string{}, Format: FormatStore}
	g.res = res
	c, err := st.readCommit(name)
	if errors.Is(err, fs.ErrNotExist) {
		if dirExists(st.genDir(name)) {
			return nil, &Error{Kind: KindBroken, Message: "この世代は書き終えていません（作っている途中か、途中で止まったものです）。戻せません。"}
		}
		return nil, genNotFound(name)
	}
	if err != nil {
		if be := AsError(err); be != nil && be.Kind == KindTooNew {
			res.SchemaTooNew = true
		}
		res.Problems = append(res.Problems, err.Error())
		finishResult(res)
		keep = true
		return g, nil
	}
	g.c = c
	res.SHA256, res.SizeBytes, res.Encrypted, res.StoredBytes = c.ManifestSHA256, c.LogicalBytes, c.Encrypted, c.NewStoredBytes
	res.Manifest = Manifest{FormatVersion: GenFormatVersion, CreatedAt: c.CreatedAt, AppVersion: c.AppVersion, SchemaVersion: c.SchemaVersion,
		Note: c.Note, DatabaseOnly: c.DatabaseOnly, ObjectStore: c.ObjectStore, Attachments: map[string]string{}}

	mraw, err := st.readGenFile(name, genManifestName, maxGenManifestBytes)
	if err != nil {
		res.Problems = append(res.Problems, "内容の記録（"+genManifestName+"）を読めません: "+err.Error())
	} else if sum := sha256.Sum256(mraw); hex.EncodeToString(sum[:]) != c.ManifestSHA256 || int64(len(mraw)) != c.ManifestBytes {
		res.Problems = append(res.Problems, "内容の記録が、書き終えた印の記録（SHA-256）と違います（壊れているか、書き換えられています）。")
	}
	refs, err := st.readRefs(name, c)
	if err != nil {
		res.Problems = append(res.Problems, err.Error())
	}
	for _, r := range refs {
		g.refs[r.Name] = r
	}
	res.Blobs = len(g.refs)

	if c.Encrypted && !o.noKey {
		switch {
		case o.passphrase == "":
			return nil, &Error{Kind: KindPassphrase, Message: "暗号化したバックアップです。作ったときに決めたパスフレーズを入れてください。",
				Remedy: "パスフレーズは「保存・バックアップ設定」で決めたもの（または、作ったときに入れたもの）です。"}
		case c.Key == nil:
			res.Problems = append(res.Problems, "暗号化した世代なのに、鍵の世代の材料がありません（壊れています）。")
		default:
			if g.key = o.keys.get(o.passphrase, *c.Key); g.key == nil {
				return nil, &Error{Kind: KindPassphrase, Message: "パスフレーズが違うか、バックアップが書き換えられています（暗号を解けません）。",
					Remedy: "作ったときに決めたパスフレーズを入れ直してください。パスフレーズを決め直したときは、決め直す前のパスフレーズです。"}
			}
		}
	}

	var plain []byte
	if len(res.Problems) == 0 && (!c.Encrypted || g.key != nil) {
		var buf bytes.Buffer
		if _, _, err := decodeBlob(&limitedWriter{w: &buf, limit: maxGenManifestBytes}, bytes.NewReader(mraw), g.keyLookup, manifestAAD(name)); err != nil {
			res.Problems = append(res.Problems, "内容の記録を開けません（壊れているか、書き換えられています）。")
		} else {
			plain = buf.Bytes()
			var gm GenManifest
			switch err := json.Unmarshal(plain, &gm); {
			case err != nil:
				res.Problems = append(res.Problems, "内容の記録が正しくありません: "+err.Error())
			case gm.Format != genFormat || gm.Name != name:
				res.Problems = append(res.Problems, "内容の記録の形式・名前が、この世代と合いません（書き換えられている可能性があります）。")
			case gm.FormatVersion > GenFormatVersion:
				res.SchemaTooNew = true
				res.Problems = append(res.Problems, fmt.Sprintf("この世代の形式（版 %d）は、このアプリでは扱えません。アプリを新しい版にしてください。", gm.FormatVersion))
			default:
				g.man = &gm
			}
		}
	}
	if g.man != nil {
		gm := g.man
		res.Manifest = gm.legacyView()
		for _, a := range gm.Areas {
			res.Areas = append(res.Areas, a.Name)
		}
		res.OtherPlace = gm.SourceDataDir != "" && o.dataDir != "" && !samePath(gm.SourceDataDir, o.dataDir)
		if o.maxSchema > 0 && gm.SchemaVersion > o.maxSchema {
			res.SchemaTooNew = true
			res.Problems = append(res.Problems, fmt.Sprintf(
				"このバックアップは新しい版のアプリ（スキーマ %d）で作られています。このアプリ（スキーマ %d）では戻せません。アプリを新しい版にしてください。",
				gm.SchemaVersion, o.maxSchema))
		}
		want, entryBytes, problems := g.expected()
		res.Problems = append(res.Problems, problems...)
		limit := o.maxExtract
		if limit <= 0 {
			limit = defaultMaxExtract
		}
		if entryBytes > limit {
			res.Problems = append(res.Problems, fmt.Sprintf("展開すると大きすぎます（%s。上限 %s）。", humanBytes(uint64(entryBytes)), humanBytes(uint64(limit))))
		} else {
			res.EntryBytes = entryBytes
		}
		if len(want) != len(g.refs) {
			res.Problems = append(res.Problems, "塊の一覧（REFS）が、内容の記録と合いません（書き換えられている可能性があります）。")
		} else {
			for n := range want {
				if _, ok := g.refs[n]; !ok {
					res.Problems = append(res.Problems, "塊の一覧（REFS）が、内容の記録と合いません（書き換えられている可能性があります）。")
					break
				}
			}
		}
		if len(res.Problems) == 0 {
			g.checkBlobs(ctx, want, o.deep, res)
		}
	} else if c.Encrypted && o.noKey && len(res.Problems) == 0 {
		// 鍵なしで写すとき: 塊があることと、入れ物の SHA-256（写しながら照らす）だけ
		g.checkStored(ctx, o.deep, res)
	}
	var sig *signature
	if sraw, err := st.readGenFile(name, genSigName, maxSignatureBytes); err == nil {
		var s signature
		if json.Unmarshal(sraw, &s) == nil && s.KeyID != "" {
			sig = &s
		}
	}
	if plain != nil {
		judgeSignature(sig, plain, o.sign, res)
	} else {
		res.Authenticity = AuthUnverifiable
		res.AuthenticityMessage = "内容の記録を開いていないため、真正性は確かめていません。"
	}
	finishResult(res)
	keep = true
	return g, nil
}

// expected は、内容の記録から決まる塊（名前 → 中身）と、展開したときの大きさの合計を返す（展開できない名前・同じ場所があれば問題）。
func (g *genSource) expected() (map[string]wantBlob, int64, []string) {
	gm := g.man
	want := map[string]wantBlob{}
	var total int64
	var problems []string
	add := func(ref BlobRef, label string) {
		// SHA-256 は小文字の 16 進 64 桁だけ（暗号化しないときは、そのまま塊の名前・場所に使うため、ほかの形は受け付けない）
		if !validBlobName(ref.SHA256) || ref.Bytes < 0 {
			problems = append(problems, label+"の記録が正しくありません。")
			return
		}
		want[blobNameFor(ref.SHA256, g.key)] = wantBlob{ref: ref, label: label}
		total += ref.Bytes
	}
	add(gm.Database, "データベースの写し")
	for n, x := range gm.Extras {
		if safeEntryPath(extrasPrefix+n) != nil || strings.Contains(n, "/") {
			problems = append(problems, "この PC に展開できない名前のファイルが入っています: "+n)
			continue
		}
		add(x, "DB の外のファイル（採番の控え・設定の写し）")
	}
	bad, dup := 0, 0
	for _, a := range gm.Areas {
		if a.Name != areaAttachments && a.Name != areaShared && a.Name != areaMail {
			problems = append(problems, "知らないファイルの場所が入っています: "+a.Name)
			continue
		}
		seen := map[string]bool{}
		for _, f := range a.Files {
			key := strings.ToLower(f.Path)
			switch {
			case safeEntryPath(a.Name+"/"+f.Path) != nil:
				bad++
				continue
			case seen[key]:
				dup++
				continue
			}
			seen[key] = true
			add(BlobRef{SHA256: f.SHA256, Bytes: f.Bytes}, areaLabel(a.Name))
		}
	}
	if bad > 0 {
		problems = append(problems, fmt.Sprintf("この PC に展開できない名前のファイルが入っています（%d 件）。", bad))
	}
	if dup > 0 {
		problems = append(problems, fmt.Sprintf("同じ名前のファイルが 2 つ入っています（%d 件）。", dup))
	}
	return want, total, problems
}

// checkBlobs は、塊があること・大きさ（REFS と同じ）を確かめ、deep ならすべてを開いて中身の SHA-256 を確かめる
// （中身の合わない塊はわきへどけ、次に作るとき、同じ中身のファイルがあれば置き直す）。
func (g *genSource) checkBlobs(ctx context.Context, want map[string]wantBlob, deep bool, res *VerifyResult) {
	missing, corrupt := map[string]int{}, map[string]int{}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if ctx.Err() != nil {
			res.Problems = append(res.Problems, "確かめを途中でやめました。")
			return
		}
		w := want[n]
		size, ok := g.st.blobSize(n)
		switch {
		case !ok:
			missing[w.label]++
			continue
		case size != g.refs[n].StoredBytes:
			corrupt[w.label]++
			continue
		case !deep:
			continue
		}
		if !g.verifyBlob(n, w.ref) {
			corrupt[w.label]++
			_ = g.st.quarantineBlob(n)
		}
	}
	res.MissingBlobs, res.CorruptBlobs = sumCounts(missing), sumCounts(corrupt)
	for _, l := range sortedKeys(missing) {
		res.Problems = append(res.Problems, fmt.Sprintf("%s %d 件の中身（塊）が保存先にありません。", l, missing[l]))
	}
	for _, l := range sortedKeys(corrupt) {
		res.Problems = append(res.Problems, fmt.Sprintf("%s %d 件の中身（塊）が記録（SHA-256）と一致しません（壊れているか、書き換えられています）。", l, corrupt[l]))
	}
}

// verifyBlob は、塊を開いて、中身の SHA-256・大きさと、入れ物の SHA-256（REFS）を確かめる。
func (g *genSource) verifyBlob(name string, ref BlobRef) bool {
	f, err := os.Open(g.st.blobPath(name))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	sum, n, err := decodeBlob(&limitedWriter{w: io.Discard, limit: ref.Bytes}, io.TeeReader(f, h), g.keyLookup, blobAAD)
	if err != nil || sum != ref.SHA256 || n != ref.Bytes {
		return false
	}
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == g.refs[name].StoredSHA256
}

// checkStored は、鍵なしで、塊があることと大きさ（deep なら入れ物の SHA-256）を REFS と照らす。
func (g *genSource) checkStored(ctx context.Context, deep bool, res *VerifyResult) {
	missing, corrupt := 0, 0
	for n, r := range g.refs {
		if ctx.Err() != nil {
			res.Problems = append(res.Problems, "確かめを途中でやめました。")
			return
		}
		size, ok := g.st.blobSize(n)
		switch {
		case !ok:
			missing++
		case size != r.StoredBytes:
			corrupt++
		case deep:
			if sum, _, err := hashFile(g.st.blobPath(n)); err != nil || sum != r.StoredSHA256 {
				corrupt++
			}
		}
	}
	res.MissingBlobs, res.CorruptBlobs = missing, corrupt
	if missing > 0 {
		res.Problems = append(res.Problems, fmt.Sprintf("中身（塊）%d 件が保存先にありません。", missing))
	}
	if corrupt > 0 {
		res.Problems = append(res.Problems, fmt.Sprintf("中身（塊）%d 件が記録（SHA-256）と一致しません（壊れているか、書き換えられています）。", corrupt))
	}
}

func sumCounts(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// legacyView は、前の形式の内容の記録の形にした要点（画面・復元の準備・試しの復元の数の照合で、前の形式と同じ項目を使うため）。
func (gm *GenManifest) legacyView() Manifest {
	mf := Manifest{
		FormatVersion: GenFormatVersion, CreatedAt: gm.CreatedAt, AppVersion: gm.AppVersion, SchemaVersion: gm.SchemaVersion,
		DatabaseSHA256: gm.Database.SHA256, DatabaseBytes: gm.Database.Bytes,
		Attachments: map[string]string{}, SharedDocuments: map[string]string{}, MailAttachments: map[string]string{},
		Extras: map[string]ExtraFile{}, Counts: gm.Counts, SourceDataDir: gm.SourceDataDir, DatabaseOnly: gm.DatabaseOnly,
		ObjectStore: gm.ObjectStore, Note: gm.Note,
	}
	for n, x := range gm.Extras {
		mf.Extras[n] = ExtraFile{SHA256: x.SHA256, Bytes: x.Bytes}
	}
	for _, a := range gm.Areas {
		var bytes int64
		for _, f := range a.Files {
			bytes += f.Bytes
		}
		switch a.Name {
		case areaAttachments:
			for _, f := range a.Files {
				mf.Attachments[f.Path] = f.SHA256
			}
			mf.AttachmentCount, mf.AttachmentBytes = len(a.Files), bytes
		case areaShared:
			for _, f := range a.Files {
				mf.SharedDocuments[f.Path] = f.SHA256
			}
			mf.SharedDocumentCount, mf.SharedDocumentBytes = len(a.Files), bytes
		case areaMail:
			for _, f := range a.Files {
				mf.MailAttachments[f.Path] = f.SHA256
			}
			mf.MailIncluded, mf.MailAttachmentCount, mf.MailAttachmentBytes = true, len(a.Files), bytes
		}
	}
	return mf
}

// ---------------------------------------------------------------------------
// 取り出す
// ---------------------------------------------------------------------------

// extractAll は、世代のすべて（DB・DB の外のファイル・入れたファイルの場所）を dest へ出す（SHA-256 を照らしながら書く）。
func (g *genSource) extractAll(ctx context.Context, dest string) error {
	if g.man == nil {
		return &Error{Kind: KindBroken, Message: "内容の記録を開けていないため、取り出せません。"}
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if err := g.extractEntry(absDest, dbEntryName, g.man.Database); err != nil {
		return err
	}
	if err := g.extractExtras(absDest); err != nil {
		return err
	}
	for _, a := range g.man.Areas {
		if err := os.MkdirAll(filepath.Join(absDest, a.Name), 0o700); err != nil {
			return dataWriteFailure("業務データの場所に展開する", err)
		}
		for _, f := range a.Files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := g.extractEntry(absDest, a.Name+"/"+f.Path, BlobRef{SHA256: f.SHA256, Bytes: f.Bytes}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *genSource) extractExtras(absDest string) error {
	names := make([]string, 0, len(g.man.Extras))
	for n := range g.man.Extras {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := g.extractEntry(absDest, extrasPrefix+n, g.man.Extras[n]); err != nil {
			return err
		}
	}
	return nil
}

// extractEntry は、中身 1 つを absDest の entry の場所へ書き出し、SHA-256 と大きさを照らす（中身が合わない塊は、わきへどける）。
func (g *genSource) extractEntry(absDest, entry string, ref BlobRef) error {
	if err := safeEntryPath(entry); err != nil {
		return &Error{Kind: KindBroken, Message: err.Error()}
	}
	target := filepath.Join(absDest, filepath.FromSlash(entry))
	if !within(target, absDest) || samePath(target, absDest) {
		return &Error{Kind: KindBroken, Message: "書庫に展開できない名前があります: " + entry}
	}
	name := blobNameFor(ref.SHA256, g.key)
	in, err := os.Open(g.st.blobPath(name))
	if err != nil {
		return &Error{Kind: KindBroken, Message: entry + " の中身（塊）が保存先にありません。"}
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return dataWriteFailure("業務データの場所に展開する", err)
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return dataWriteFailure("業務データの場所に展開する", err)
	}
	sum, n, derr := decodeBlob(&limitedWriter{w: out, limit: ref.Bytes}, in, g.keyLookup, blobAAD)
	serr := out.Sync()
	cerr := out.Close()
	var we *writeError
	switch {
	case errors.Is(derr, errTooLarge):
		_ = g.st.quarantineBlob(name)
		return &Error{Kind: KindBroken, Message: entry + " の中身が、記録より大きくなっています（壊れているか、書き換えられています）。"}
	case errors.As(derr, &we):
		return dataWriteFailure("業務データの場所に展開する", we.err)
	case derr != nil:
		if !errors.Is(derr, errBlobNoKey) {
			_ = g.st.quarantineBlob(name)
		}
		return &Error{Kind: KindBroken, Message: entry + " の中身を開けません（壊れているか、書き換えられています）。"}
	case serr != nil || cerr != nil:
		return dataWriteFailure("業務データの場所に展開する", errors.Join(serr, cerr))
	case sum != ref.SHA256 || n != ref.Bytes:
		_ = g.st.quarantineBlob(name)
		return &Error{Kind: KindBroken, Message: entry + " の中身が記録（SHA-256）と違います。"}
	}
	return nil
}

// extractFilesBatched は、入れたファイルを区切って作業領域へ出し（SHA-256 を照らしながら）、区切りごとに check を呼んでから片付ける
// （試しの復元で、戻すファイルの検査を、業務データのドライブを使い切らずに通すため）。場所ごとの数を返す。
func (g *genSource) extractFilesBatched(ctx context.Context, work string, limit int64, check func(dir string) error) (map[string]int, error) {
	counts := map[string]int{}
	if g.man == nil {
		return counts, &Error{Kind: KindBroken, Message: "内容の記録を開けていないため、取り出せません。"}
	}
	batch, size, used := "", int64(0), false
	flush := func() error {
		if !used {
			return nil
		}
		defer func() { _ = os.RemoveAll(batch) }()
		if check != nil {
			for _, a := range g.man.Areas {
				if d := filepath.Join(batch, a.Name); dirExists(d) {
					if err := check(d); err != nil {
						return err
					}
				}
			}
		}
		used, size = false, 0
		return nil
	}
	n := 0
	for _, a := range g.man.Areas {
		for _, f := range a.Files {
			if err := ctx.Err(); err != nil {
				return counts, err
			}
			if !used {
				n++
				batch = filepath.Join(work, fmt.Sprintf("batch-%d", n))
				used = true
			}
			if err := g.extractEntry(batch, a.Name+"/"+f.Path, BlobRef{SHA256: f.SHA256, Bytes: f.Bytes}); err != nil {
				return counts, err
			}
			counts[a.Name]++
			size += f.Bytes
			if size >= limit {
				if err := flush(); err != nil {
					return counts, err
				}
			}
		}
	}
	return counts, flush()
}

// ---------------------------------------------------------------------------
// 別の保存先へ写す（外付けの媒体。足りない塊だけを写す）
// ---------------------------------------------------------------------------

// copyGenTo は、世代を別の保存先の置き場へ写す（その世代が使う塊のうち、写す先に無いものだけを写し、最後に書き終えた印を写す）。
// 写す元は、この PC の記録と照らし、すべての塊を確かめてから写す（壊れたもの・書き換えられたものは写さない）。
func (m *Manager) copyGenTo(ctx context.Context, name, destDir string) (*CopyResult, error) {
	src := openStore(m.BackupDir())
	c, err := src.readCommit(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, genNotFound(name)
		}
		return nil, &Error{Kind: KindBroken, Message: "この世代は壊れているため写しません（" + err.Error() + "）。"}
	}
	o := genOpen{sign: m.existingKey(), maxExtract: m.maxExtract, maxSchema: latestSchema(), dataDir: m.dataDir, deep: true, keys: m.keys}
	if c.Encrypted {
		if o.passphrase = m.savedPassphrase(); o.passphrase == "" || (c.Key != nil && m.keys.get(o.passphrase, *c.Key) == nil) {
			o.noKey = true // 決め直す前のパスフレーズで作ったもの: 入れ物の SHA-256 で確かめて写す
		}
	}
	g, err := openGen(ctx, src, name, o)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	if !g.res.OK {
		return nil, &Error{Kind: KindBroken, Message: "この世代は、確かめると問題があったため写しません: " + strings.Join(g.res.Problems, " ")}
	}
	recs := m.recordsByName(ctx)[name]
	match, here := false, false
	for _, r := range recs {
		match = match || r.SHA256 == c.ManifestSHA256
		here = here || r.Origin == "here"
	}
	if here && !match {
		return nil, &Error{Kind: KindBroken, Message: "この世代は、作ったときの記録（SHA-256）と違います。書き換えられた可能性があるため、写しません。"}
	}

	dst := openStore(destDir)
	var need int64 = destReserve + 64<<10
	for _, r := range g.refs {
		if size, ok := dst.blobSize(r.Name); !ok || size != r.StoredBytes {
			need += r.StoredBytes + 4096
		}
	}
	need += c.ManifestBytes
	if free, err := m.freeBytes(destDir); err == nil && free < uint64(need) {
		return nil, &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("写す先の空き容量が足りません（写す見積もり %s・空き %s）。写す先には何も書いていません。", humanBytes(uint64(need)), humanBytes(free)),
			Remedy:  "空きの多い媒体を使うか、媒体の中の古い世代を整理してください。"}
	}
	if err := dst.ensure(); err != nil {
		return nil, writeFailure("写す先に世代の置き場を作る", err)
	}
	lock, err := dst.acquire(ctx, "copy", false, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	defer lock.release()
	res := &CopyResult{Name: name, Dir: destDir, SHA256: c.ManifestSHA256, SizeBytes: c.LogicalBytes, Format: FormatStore}
	already := false
	if dc, err := dst.readCommit(name); err == nil {
		if dc.ManifestSHA256 != c.ManifestSHA256 {
			return nil, &Error{Kind: KindInvalid, Message: "写す先に、同じ名前の別の世代があります（" + name + "）。写しません。",
				Remedy: "写す先のフォルダを確かめてください。別の媒体を使うこともできます。"}
		}
		already = true
	} else if dirExists(dst.genDir(name)) {
		_ = dst.deleteGen(name) // 前に途中で止まった写しの残り
	}
	names := make([]string, 0, len(g.refs))
	for n := range g.refs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		copied, err := dst.copyBlobFrom(src, g.refs[n])
		if err != nil {
			return nil, err
		}
		if copied {
			res.CopiedBlobs++
			res.CopiedBytes += g.refs[n].StoredBytes
		} else {
			res.SkippedBlobs++
		}
	}
	if c.Key != nil {
		if err := dst.addKey(*c.Key); err != nil {
			return nil, writeFailure("写す先の名札（STORE.json）に書く", err)
		}
	}
	if !already {
		if err := os.Mkdir(dst.genDir(name), 0o700); err != nil {
			return nil, writeFailure("写す先に世代のフォルダを作る", err)
		}
		ok := false
		defer func() {
			if !ok {
				_ = os.RemoveAll(dst.genDir(name))
			}
		}()
		files := []string{refsName, genManifestName}
		if _, err := os.Stat(filepath.Join(src.genDir(name), genSigName)); err == nil {
			files = append(files, genSigName)
		}
		for _, f := range append(files, commitName) { // 書き終えた印は最後
			raw, err := src.readGenFile(name, f, maxGenManifestBytes)
			if err != nil {
				return nil, &Error{Kind: KindBroken, Message: "写す元の " + f + " を読めません。"}
			}
			if f == genManifestName {
				if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != c.ManifestSHA256 {
					return nil, &Error{Kind: KindBroken, Message: "写す元の内容の記録が、書き終えた印と違います（書き換えられています）。"}
				}
			}
			if err := dst.writeGenFile(name, f, raw); err != nil {
				return nil, err
			}
			res.CopiedBytes += int64(len(raw))
		}
		ok = true
	}
	lock.release()
	// 写す先も、同じ決まりで古い世代を片付ける（媒体がいっぱいにならないように。前の形式の書庫には触らない）
	res.Warnings = m.pruneStore(ctx, destDir, false)
	vol := m.volume(destDir)
	same, how := samePhysicalDisk(m.volume(m.dbPath), vol)
	m.saveMedium(ctx, name, c.ManifestSHA256, "copied", destDir, vol, same)
	res.Volume, res.SameDisk = vol, same
	res.Message = fmt.Sprintf("「%s」の世代の置き場へ写して、読み戻して照合しました（新しく写した塊 %d 個・%s、写す先にあった塊 %d 個）。",
		destDir, res.CopiedBlobs, humanBytes(uint64(res.CopiedBytes)), res.SkippedBlobs)
	if already {
		res.Message = fmt.Sprintf("「%s」には、この世代がすでに写してありました（足りなかった塊 %d 個を写しました）。", destDir, res.CopiedBlobs)
	}
	if same {
		res.Warning = sameDiskWarning(how)
	} else {
		res.Message += "写し終えたら、媒体を取り外して、親機から離れた場所に保管してください。"
	}
	return res, nil
}
