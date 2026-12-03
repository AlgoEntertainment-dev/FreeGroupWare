package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
)

// バックアップの暗号化形式
//
//	"GYOMUBK1"           8 バイト … 形式の識別子
//	salt                16 バイト … 鍵導出のソルト
//	noncePrefix          4 バイト … 各チャンクの nonce の前半
//	[chunk]*                       … 4 バイトの長さ + 暗号文（GCM タグ込み）
//	0x00000000           4 バイト … 終端
//
// 平文全体をメモリに載せずに済むよう、64KiB ごとのチャンクに分けて
// AES-256-GCM で暗号化する。各チャンクの nonce は
// noncePrefix(4) + カウンタ(8) とし、同じ鍵で重複しないようにしている。
const (
	magic       = "GYOMUBK1"
	saltLen     = 16
	prefixLen   = 4
	chunkSize   = 64 * 1024
	maxChunkLen = chunkSize + 64 // GCM タグの分だけ余裕を持たせる
)

// ErrWrongPassphrase は復号に失敗したことを表す。
var ErrWrongPassphrase = errors.New("バックアップの暗号を解除できません。パスフレーズが違う可能性があります")

// deriveKey はパスフレーズから 256bit の鍵を導出する。
func deriveKey(passphrase string, salt []byte) []byte {
	return argon2.IDKey([]byte(passphrase), salt, 3, 64*1024, 2, 32)
}

// Encrypt は src を暗号化して dst へ書き出す。
func Encrypt(dst io.Writer, src io.Reader, passphrase string) error {
	if passphrase == "" {
		return errors.New("暗号化のパスフレーズが指定されていません")
	}

	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("乱数を生成できません: %w", err)
	}
	noncePrefix := make([]byte, prefixLen)
	if _, err := rand.Read(noncePrefix); err != nil {
		return fmt.Errorf("乱数を生成できません: %w", err)
	}

	block, err := aes.NewCipher(deriveKey(passphrase, salt))
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	if _, err := dst.Write([]byte(magic)); err != nil {
		return err
	}
	if _, err := dst.Write(salt); err != nil {
		return err
	}
	if _, err := dst.Write(noncePrefix); err != nil {
		return err
	}

	buf := make([]byte, chunkSize)
	nonce := make([]byte, aead.NonceSize())
	copy(nonce, noncePrefix)

	var counter uint64
	for {
		n, readErr := io.ReadFull(src, buf)
		if n > 0 {
			binary.BigEndian.PutUint64(nonce[prefixLen:], counter)
			sealed := aead.Seal(nil, nonce, buf[:n], nil)

			var lenBuf [4]byte
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(sealed)))
			if _, err := dst.Write(lenBuf[:]); err != nil {
				return err
			}
			if _, err := dst.Write(sealed); err != nil {
				return err
			}
			counter++
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("バックアップの読み込みに失敗しました: %w", readErr)
		}
	}

	// 終端
	var zero [4]byte
	_, err = dst.Write(zero[:])
	return err
}

// Decrypt は暗号化されたバックアップを復号して dst へ書き出す。
func Decrypt(dst io.Writer, src io.Reader, passphrase string) error {
	header := make([]byte, len(magic)+saltLen+prefixLen)
	if _, err := io.ReadFull(src, header); err != nil {
		return fmt.Errorf("バックアップの形式を判別できません: %w", err)
	}
	if string(header[:len(magic)]) != magic {
		return errors.New("このファイルは暗号化バックアップではありません")
	}

	salt := header[len(magic) : len(magic)+saltLen]
	noncePrefix := header[len(magic)+saltLen:]

	block, err := aes.NewCipher(deriveKey(passphrase, salt))
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	nonce := make([]byte, aead.NonceSize())
	copy(nonce, noncePrefix)

	var counter uint64
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(src, lenBuf[:]); err != nil {
			return fmt.Errorf("バックアップが途中で終わっています: %w", err)
		}
		size := binary.BigEndian.Uint32(lenBuf[:])
		if size == 0 {
			return nil // 正常終了
		}
		if size > maxChunkLen {
			return errors.New("バックアップが壊れています（データ長が不正です）")
		}

		chunk := make([]byte, size)
		if _, err := io.ReadFull(src, chunk); err != nil {
			return fmt.Errorf("バックアップが途中で終わっています: %w", err)
		}

		binary.BigEndian.PutUint64(nonce[prefixLen:], counter)
		plain, err := aead.Open(nil, nonce, chunk, nil)
		if err != nil {
			// 鍵違いと改竄を区別できないため、まとめて案内する
			return ErrWrongPassphrase
		}
		if _, err := dst.Write(plain); err != nil {
			return err
		}
		counter++
	}
}

// IsEncrypted はファイルの先頭を見て暗号化されているかを判定する。
func IsEncrypted(r io.Reader) (bool, error) {
	head := make([]byte, len(magic))
	n, err := io.ReadFull(r, head)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return string(head[:n]) == magic, nil
}
