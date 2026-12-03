package backup

// 世代の置き場の入れ物の形。塊（ファイル 1 つの中身）と、世代の内容の記録を、同じ形で書く。
//
//	"GYBLOB01"   8 バイト … 形式の識別子
//	flags        1 バイト … 1: deflate で縮めた・2: 暗号化した
//	予備          3 バイト … 0
//	（暗号化したときだけ）
//	key_id       8 バイト … 鍵の世代の識別子（パスフレーズを決め直すと変わる）
//	salt        32 バイト … この塊だけの鍵を作る値（塊ごとに乱数）
//	中身
//	  暗号化しない: 縮めた（か、そのままの）バイト列
//	  暗号化する  : 64KiB ごとに [4 バイトの長さ][AES-256-GCM の暗号文]、最後に長さ 0
//	               nonce は 4 バイトの 0 と 8 バイトの番号。追加の認証データ（AAD）は塊の名前（別の名前の塊と入れ替えると開けない）
//
// 塊の鍵は、置き場の鍵と塊ごとの salt から HMAC-SHA256 で作る（塊ごとに鍵が違うため、nonce の番号が塊どうしで重なっても安全）。
// 中身の正しさは、開いた平文の SHA-256 を、内容の記録の値と照らして確かめる（途中で切った・入れ替えたものも、ここで見つかる）。

import (
	"bufio"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	blobMagic       = "GYBLOB01"
	blobFlagDeflate = 1
	blobFlagSealed  = 2
	blobKeyIDLen    = 8
	blobSaltLen     = 32
	blobHeadLen     = 12
	// blobSampleBytes は、縮めるかを決めるために試しに縮める先頭の大きさ
	blobSampleBytes = 256 << 10
)

// 入れ物の誤り（呼ぶ側で、壊れている・鍵が無いを分ける）。
var (
	errBlobFormat = errors.New("入れ物の形が正しくありません（壊れている可能性があります）")
	errBlobNoKey  = errors.New("暗号化した中身の鍵がありません（パスフレーズが違うか、決め直す前のパスフレーズで作ったものです）")
	errBlobAuth   = errors.New("暗号化した中身を開けません（壊れているか、書き換えられています）")
)

// compressMode は、縮めるかの決め方。
type compressMode int

const (
	// compressAuto は、先頭を試しに縮めて、よく縮むときだけ縮める（写真・PDF など、もう縮めてあるものは縮めない）
	compressAuto compressMode = iota
	// compressAlways は、いつも縮める（データベースの写し・内容の記録）
	compressAlways
)

// storeKey は、置き場の暗号の鍵（パスフレーズと、鍵の世代の salt から作る）。
type storeKey struct {
	// id は鍵の世代の識別子（16 桁の 16 進）
	id string
	// enc は暗号の鍵、name は塊の名前を作る鍵（どちらも 32 バイト）
	enc  []byte
	name []byte
}

// keyLookup は、鍵の世代の識別子から鍵を返す（無ければ nil）。
type keyLookup func(id string) *storeKey

// encoded は、入れ物に書いた結果。
type encoded struct {
	// PlainSHA256・PlainBytes は元の中身の SHA-256 と大きさ
	PlainSHA256 string
	PlainBytes  int64
	// StoredSHA256・StoredBytes は書いたバイト列（入れ物全体）の SHA-256 と大きさ（読み戻しの照合・写すときの照合に使う）
	StoredSHA256 string
	StoredBytes  int64
	Compressed   bool
}

// encodeBlob は、src を入れ物の形で dst に書く（key が nil なら暗号化しない）。aad は暗号化するときの追加の認証データ。
// salt は塊の鍵を作る値（nil なら乱数。ファイルは中身から決めた値を渡し、同じ中身を置き直しても同じバイト列になるようにする）。
func encodeBlob(dst io.Writer, src io.Reader, key *storeKey, aad string, mode compressMode, salt []byte) (encoded, error) {
	var res encoded
	br := bufio.NewReaderSize(src, blobSampleBytes)
	compress := true
	if mode == compressAuto {
		sample, err := br.Peek(blobSampleBytes)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
			return res, err
		}
		compress = worthCompressing(sample)
	}
	stored := sha256.New()
	cw := &countWriter{w: io.MultiWriter(dst, stored)}
	head := make([]byte, blobHeadLen, blobHeadLen+blobKeyIDLen+blobSaltLen)
	copy(head, blobMagic)
	if compress {
		head[8] |= blobFlagDeflate
	}
	var out io.Writer = cw
	var sealer *sealWriter
	if key != nil {
		head[8] |= blobFlagSealed
		id, err := hex.DecodeString(key.id)
		if err != nil || len(id) != blobKeyIDLen {
			return res, errors.New("鍵の識別子が正しくありません")
		}
		if len(salt) != blobSaltLen {
			salt = make([]byte, blobSaltLen)
			if _, err := rand.Read(salt); err != nil {
				return res, fmt.Errorf("乱数を作れません: %w", err)
			}
		}
		head = append(head, id...)
		head = append(head, salt...)
		s, err := newSealWriter(cw, blobSubKey(key, salt), aad)
		if err != nil {
			return res, err
		}
		sealer = s
		out = sealer
	}
	if _, err := cw.Write(head); err != nil {
		return res, err
	}
	var fw *flate.Writer
	if compress {
		w, err := flate.NewWriter(out, flate.DefaultCompression)
		if err != nil {
			return res, err
		}
		fw = w
		out = fw
	}
	plain := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, plain), br)
	if err != nil {
		return res, err
	}
	if fw != nil {
		if err := fw.Close(); err != nil {
			return res, err
		}
	}
	if sealer != nil {
		if err := sealer.Close(); err != nil {
			return res, err
		}
	}
	res.PlainSHA256, res.PlainBytes = hex.EncodeToString(plain.Sum(nil)), n
	res.StoredSHA256, res.StoredBytes = hex.EncodeToString(stored.Sum(nil)), cw.n
	res.Compressed = compress
	return res, nil
}

// worthCompressing は、先頭を試しに縮めて、1 割より多く縮むかを返す（空なら縮めない）。
func worthCompressing(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	cw := &countWriter{w: io.Discard}
	fw, err := flate.NewWriter(cw, flate.BestSpeed)
	if err != nil {
		return true
	}
	_, _ = fw.Write(sample)
	_ = fw.Close()
	return cw.n*10 < int64(len(sample))*9
}

// blobHeader は、入れ物の見出し。
type blobHeader struct {
	compressed bool
	sealed     bool
	keyID      string
	salt       []byte
}

// readBlobHeader は、入れ物の見出しを読む。
func readBlobHeader(r io.Reader) (blobHeader, error) {
	var h blobHeader
	head := make([]byte, blobHeadLen)
	if _, err := io.ReadFull(r, head); err != nil {
		return h, errBlobFormat
	}
	if string(head[:8]) != blobMagic || head[8]&^(blobFlagDeflate|blobFlagSealed) != 0 || head[9] != 0 || head[10] != 0 || head[11] != 0 {
		return h, errBlobFormat
	}
	h.compressed, h.sealed = head[8]&blobFlagDeflate != 0, head[8]&blobFlagSealed != 0
	if h.sealed {
		rest := make([]byte, blobKeyIDLen+blobSaltLen)
		if _, err := io.ReadFull(r, rest); err != nil {
			return h, errBlobFormat
		}
		h.keyID, h.salt = hex.EncodeToString(rest[:blobKeyIDLen]), rest[blobKeyIDLen:]
	}
	return h, nil
}

// decodeBlob は、入れ物を開いて、元の中身を dst に書き、その SHA-256 と大きさを返す。
// 暗号化したものは keys で鍵を探す（無ければ errBlobNoKey）。aad は書いたときと同じ値を渡す。
func decodeBlob(dst io.Writer, src io.Reader, keys keyLookup, aad string) (string, int64, error) {
	h, err := readBlobHeader(src)
	if err != nil {
		return "", 0, err
	}
	var in io.Reader = src
	if h.sealed {
		var key *storeKey
		if keys != nil {
			key = keys(h.keyID)
		}
		if key == nil {
			return "", 0, errBlobNoKey
		}
		o, err := newOpenReader(src, blobSubKey(key, h.salt), aad)
		if err != nil {
			return "", 0, err
		}
		in = o
	}
	if h.compressed {
		fr := flate.NewReader(in)
		defer func() { _ = fr.Close() }()
		in = fr
	}
	plain := sha256.New()
	n, err := io.Copy(io.MultiWriter(taggedWriter{w: dst}, plain), in)
	if err != nil {
		var we *writeError
		switch {
		case errors.As(err, &we):
			return "", n, we // 書き出す側の誤り（呼ぶ側で、壊れている〔読む側〕と分ける）
		case errors.Is(err, errBlobAuth), errors.Is(err, errBlobFormat):
			return "", n, err
		}
		return "", n, fmt.Errorf("%w（%v）", errBlobFormat, err)
	}
	return hex.EncodeToString(plain.Sum(nil)), n, nil
}

// writeError は、書き出す側（dst）の誤りの印（読む側の誤り〔壊れている〕と分けるため）。
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// contentSalt は、中身の SHA-256 から塊の鍵の値（salt）を決める（同じ鍵の世代で同じ中身なら、同じバイト列になる）。
func contentSalt(key *storeKey, plainSHA string) []byte {
	if key == nil {
		return nil
	}
	m := hmac.New(sha256.New, key.enc)
	m.Write([]byte("gyomu/backup-store/salt/v1\x00"))
	m.Write([]byte(plainSHA))
	return m.Sum(nil)
}

// taggedWriter は、書き出す側の誤りに印を付ける。
type taggedWriter struct{ w io.Writer }

func (t taggedWriter) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if err != nil {
		return n, &writeError{err: err}
	}
	return n, nil
}

// limitedWriter は、決めた大きさを超えて書こうとしたら誤りにする（記録より大きい中身〔縮めた爆弾など〕で空きを使い切らない）。
type limitedWriter struct {
	w     io.Writer
	limit int64
	n     int64
}

var errTooLarge = errors.New("記録より大きな中身です")

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.limit {
		return 0, errTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

// blobSubKey は、塊ごとの鍵（置き場の鍵と、塊の salt から作る）。
func blobSubKey(key *storeKey, salt []byte) []byte {
	m := hmac.New(sha256.New, key.enc)
	m.Write([]byte("gyomu/backup-store/blob/v1\x00"))
	m.Write(salt)
	return m.Sum(nil)
}

// blobNameFor は、中身の SHA-256 から塊の名前を作る。暗号化しないときは SHA-256 そのもの。暗号化するときは、
// 名前の鍵で HMAC-SHA256 にする（中身の SHA-256 を名前に出さない。同じ鍵の世代の中では同じ中身が同じ名前になる）。
func blobNameFor(plainSHA string, key *storeKey) string {
	if key == nil {
		return plainSHA
	}
	m := hmac.New(sha256.New, key.name)
	m.Write([]byte("gyomu/backup-store/name/v1\x00"))
	m.Write([]byte(plainSHA))
	return hex.EncodeToString(m.Sum(nil))
}

// sealWriter は、64KiB ごとに AES-256-GCM で閉じて書く。
type sealWriter struct {
	w     io.Writer
	aead  cipher.AEAD
	aad   []byte
	buf   []byte
	out   []byte
	nonce []byte
	ctr   uint64
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func newSealWriter(w io.Writer, key []byte, aad string) (*sealWriter, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return &sealWriter{w: w, aead: aead, aad: []byte(aad), buf: make([]byte, 0, chunkSize),
		out: make([]byte, 0, chunkSize+aead.Overhead()), nonce: make([]byte, aead.NonceSize())}, nil
}

func (s *sealWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		k := chunkSize - len(s.buf)
		if k > len(p) {
			k = len(p)
		}
		s.buf = append(s.buf, p[:k]...)
		p = p[k:]
		written += k
		if len(s.buf) == chunkSize {
			if err := s.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (s *sealWriter) flush() error {
	binary.BigEndian.PutUint64(s.nonce[len(s.nonce)-8:], s.ctr)
	s.out = s.aead.Seal(s.out[:0], s.nonce, s.buf, s.aad)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s.out)))
	if _, err := s.w.Write(lenBuf[:]); err != nil {
		return err
	}
	if _, err := s.w.Write(s.out); err != nil {
		return err
	}
	s.ctr++
	s.buf = s.buf[:0]
	return nil
}

// Close は、残りを閉じて書き、終わりの印（長さ 0）を書く。
func (s *sealWriter) Close() error {
	if len(s.buf) > 0 {
		if err := s.flush(); err != nil {
			return err
		}
	}
	var zero [4]byte
	_, err := s.w.Write(zero[:])
	return err
}

// openReader は、sealWriter で書いたものを開いて読む。
type openReader struct {
	r     io.Reader
	aead  cipher.AEAD
	aad   []byte
	nonce []byte
	ctr   uint64
	chunk []byte
	plain []byte
	pos   int
	done  bool
}

func newOpenReader(r io.Reader, key []byte, aad string) (*openReader, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return &openReader{r: r, aead: aead, aad: []byte(aad), nonce: make([]byte, aead.NonceSize()),
		chunk: make([]byte, maxChunkLen), plain: make([]byte, 0, chunkSize)}, nil
}

func (o *openReader) Read(p []byte) (int, error) {
	for o.pos >= len(o.plain) {
		if o.done {
			return 0, io.EOF
		}
		var lenBuf [4]byte
		if _, err := io.ReadFull(o.r, lenBuf[:]); err != nil {
			return 0, errBlobFormat
		}
		size := binary.BigEndian.Uint32(lenBuf[:])
		if size == 0 {
			o.done = true
			return 0, io.EOF
		}
		if size > maxChunkLen {
			return 0, errBlobFormat
		}
		c := o.chunk[:size]
		if _, err := io.ReadFull(o.r, c); err != nil {
			return 0, errBlobFormat
		}
		binary.BigEndian.PutUint64(o.nonce[len(o.nonce)-8:], o.ctr)
		plain, err := o.aead.Open(o.plain[:0], o.nonce, c, o.aad)
		if err != nil {
			return 0, errBlobAuth
		}
		o.plain, o.pos = plain, 0
		o.ctr++
	}
	n := copy(p, o.plain[o.pos:])
	o.pos += n
	return n, nil
}
