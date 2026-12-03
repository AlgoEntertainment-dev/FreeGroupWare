// Package filestore は、業務のファイル（添付・共有資料・社内メールの添付など）の実体を置く場所の抽象。
// 業務の処理（添付・共有資料・社内メールの添付・全消去・バックアップの一覧・全データの書き出し）は Store だけを使う。
//
//   - Local: 業務データの場所のフォルダ（鍵の最初の区切りが種類〈attachments など〉で、種類ごとのフォルダに対応する。
//     鍵 attachments/202609/<ID>.pdf は、添付のフォルダの 202609\<ID>.pdf）。無償のローカル版の置き場は、これだけ
//
// 鍵は、アプリが決めた値だけを使う（画面・API から受け取らない・出さない）。どの実装も、鍵の形を確かめてから使う（ValidKey）。
// 受け取りはいつもアプリが権限を確かめてから中継する。
package filestore

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

// 保存先の種類（Store.Kind）。無償のローカル版は KindLocal だけ。
const KindLocal = "local"

// エラー（errors.Is で見分ける）。
var (
	ErrNotFound            = errors.New("ファイルの実体が見つかりません")
	ErrInvalidKey          = errors.New("ファイルの保存先の鍵の形が正しくありません")
	ErrIntegrity           = errors.New("ファイルの中身が、確かめた大きさ・SHA-256 と合いません")
	ErrRangeNotSatisfiable = errors.New("指定された範囲が、ファイルの外です")
	ErrExists              = errors.New("同じ鍵のファイルが、すでにあります")
)

// Info は、置いたファイル 1 つの情報。
type Info struct {
	Key          string
	Size         int64
	ContentType  string
	ETag         string
	LastModified time.Time
}

// Range は読む範囲（Start から End まで。End も含む。End が負なら終わりまで）。
type Range struct {
	Start int64
	End   int64
}

// Object は、開いたファイル（Range を指定したときは、その部分）。
type Object struct {
	Body io.ReadCloser
	// Size はファイル全体の大きさ。Offset・Length は Body の始まりの位置と大きさ
	Size, Offset, Length int64
	ContentType          string
}

// Store は、ファイルの実体の置き場。
type Store interface {
	// Kind は KindLocal。
	Kind() string
	// Put は、大きさ size・SHA-256（16 進）sha256Hex のファイルを置く。中身が大きさ・SHA-256 と合わなければ ErrIntegrity で、何も残さない。
	Put(ctx context.Context, key string, body io.Reader, size int64, sha256Hex, contentType string) error
	// Open は、ファイル（rng があればその部分）を読むために開く。無ければ ErrNotFound。
	Open(ctx context.Context, key string, rng *Range) (*Object, error)
	// Stat は、ファイルの情報を返す。無ければ ErrNotFound。
	Stat(ctx context.Context, key string) (Info, error)
	// Delete は、ファイルを消す（無くても誤りにしない）。
	Delete(ctx context.Context, key string) error
	// List は、鍵が prefix で始まるファイルを、1 つずつ fn に渡す（fn が誤りを返したら止める）。
	List(ctx context.Context, prefix string, fn func(Info) error) error
}

// PathStore は、鍵をこの PC のファイルの場所に直せる保存先（Local）。受け取りの隔離の場所からの移動（filescan.File.MoveTo）に使う。
type PathStore interface {
	Store
	Path(key string) (string, error)
}

// ValidKey は、鍵の形を確かめる（英数字と - _ . / だけ。空の区切り・「.」で始まる区切り・前後の / は受け付けない。1024 バイトまで）。
func ValidKey(key string) error {
	if key == "" || len(key) > 1024 || key[0] == '/' || key[len(key)-1] == '/' {
		return ErrInvalidKey
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/':
		default:
			return ErrInvalidKey
		}
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg[0] == '.' {
			return ErrInvalidKey
		}
	}
	return nil
}

// validPrefix は、一覧の prefix の形を確かめる（空か、鍵の形のあとに / が付いたもの・鍵の形そのもの）。
func validPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	return ValidKey(strings.TrimSuffix(prefix, "/"))
}

var (
	categoryRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
)

// ValidCategory は、種類の名前の形か（英小文字で始まる、英小文字・数字・- の 40 文字まで。例 attachments・shared-documents）。
func ValidCategory(c string) bool { return categoryRE.MatchString(c) }

// LocalKey は、ローカルの保存先の鍵（{種類}/{種類のフォルダからの場所}）を作る。
func LocalKey(category, storedName string) (string, error) {
	if !ValidCategory(category) {
		return "", ErrInvalidKey
	}
	key := category + "/" + storedName
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return key, nil
}
