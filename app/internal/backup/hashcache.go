package backup

// ファイルの SHA-256 の控え（業務データの場所の backup-filehash.json）。
//
// 添付・共有資料・社内メールの添付は、置いたあとは中身を変えない（新しい版は別のファイルになる）。そのため、場所・大きさ・
// 更新日時が前と同じなら、前に数えた SHA-256 をそのまま使う（毎日すべてを読み直さない）。7 日に 1 回は、すべてを読み直す。
// 控えは速くするためだけのもので、無い・読めない・壊れているときは、すべてを読み直す（控えが無くても正しく動く）。
// 新しく置き場へ書く塊は、書きながら数えた SHA-256 で名前を決める（控えが間違っていても、違う名前で置くことはない）。

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	// hashCacheName は、控えのファイルの名前（業務データの場所のいちばん上。会社のデータの全消去で消す）
	hashCacheName = "backup-filehash.json"
	// hashCacheFullEvery は、控えを使わずにすべてを読み直す間隔
	hashCacheFullEvery = 7 * 24 * time.Hour
)

// errFileChanged は、読んでいる途中でファイルの大きさが変わったこと。
var errFileChanged = errors.New("読んでいる途中でファイルが変わりました")

type hashCacheEntry struct {
	Size  int64  `json:"s"`
	ModNS int64  `json:"m"`
	SHA   string `json:"h"`
}

type hashCacheFile struct {
	Version int                       `json:"version"`
	Note    string                    `json:"note"`
	FullAt  string                    `json:"full_at"`
	Entries map[string]hashCacheEntry `json:"entries"`
}

// hashCache は、1 回のバックアップで使う控え。
type hashCache struct {
	path   string
	old    map[string]hashCacheEntry
	next   map[string]hashCacheEntry
	fullAt time.Time
	// hits・misses は、控えを使えた数と、読み直した数（記録と試験に使う）
	hits, misses int
}

// loadHashCache は、控えを読む（7 日より前にすべてを読み直したきりなら、使わずにすべてを読み直す）。
func loadHashCache(dataDir string) *hashCache {
	c := &hashCache{path: filepath.Join(dataDir, hashCacheName), next: map[string]hashCacheEntry{}}
	if raw, err := os.ReadFile(c.path); err == nil {
		var f hashCacheFile
		if json.Unmarshal(raw, &f) == nil && f.Version == 1 {
			if t, err := time.Parse(time.RFC3339, f.FullAt); err == nil && time.Since(t) < hashCacheFullEvery && !t.After(time.Now().Add(time.Hour)) {
				c.old, c.fullAt = f.Entries, t
			}
		}
	}
	if c.old == nil {
		c.fullAt = time.Now().UTC()
	}
	return c
}

// sum は、ファイルの SHA-256 を返す（控えに、同じ大きさ・更新日時のものがあれば、それを使う）。key は "attachments/2026/09/x.pdf" の形。
func (c *hashCache) sum(key, path string, info fs.FileInfo) (string, error) {
	if e, ok := c.old[key]; ok && e.Size == info.Size() && e.ModNS == info.ModTime().UnixNano() && len(e.SHA) == 64 {
		c.next[key] = e
		c.hits++
		return e.SHA, nil
	}
	sum, n, err := hashFile(path)
	if err != nil {
		return "", err
	}
	if n != info.Size() {
		return "", errFileChanged
	}
	c.next[key] = hashCacheEntry{Size: n, ModNS: info.ModTime().UnixNano(), SHA: sum}
	c.misses++
	return sum, nil
}

// learn は、置き場へ書きながら数えた SHA-256 を控えに入れる（控えと違ったときに、正しい値にする）。
func (c *hashCache) learn(key string, info fs.FileInfo, sum string) {
	c.next[key] = hashCacheEntry{Size: info.Size(), ModNS: info.ModTime().UnixNano(), SHA: sum}
}

// save は、今回見たファイルだけの控えを書く（消えたファイルは控えからも消える。書けなくてもバックアップは止めない）。
func (c *hashCache) save() error {
	raw, err := json.Marshal(hashCacheFile{
		Version: 1, Note: "バックアップで、変わっていないファイルを読み直さないための控えです（消しても、次のバックアップで作り直します）。",
		FullAt: c.fullAt.UTC().Format(time.RFC3339), Entries: c.next,
	})
	if err != nil {
		return err
	}
	return writeFileAtomic(c.path, raw)
}
