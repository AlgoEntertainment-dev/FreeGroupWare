// Package auth はパスワード・セッション・ログイン試行制限を担う。
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id のパラメータ。
//
// 保存形式にパラメータを含めるため、将来ここを強化しても
// 既存のハッシュはそのまま検証できる。
const (
	argonTime    uint32 = 3
	argonMemory  uint32 = 64 * 1024 // 64 MiB
	argonThreads uint8  = 2
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16
)

// パスワードの最低要件。
//
// 数字・記号の強制はしない。利用者が「Pa$$w0rd」のような推測されやすい形へ
// 誘導されがちで、かえって弱くなるため。長さを重視する。
const (
	MinPasswordLength = 10
	MaxPasswordLength = 256 // 極端に長い入力による計算資源の消費を防ぐ
)

var (
	// ErrPasswordTooShort はパスワードが短すぎることを表す。
	ErrPasswordTooShort = fmt.Errorf("パスワードは %d 文字以上にしてください", MinPasswordLength)
	// ErrPasswordTooLong はパスワードが長すぎることを表す。
	ErrPasswordTooLong = fmt.Errorf("パスワードは %d 文字以内にしてください", MaxPasswordLength)
	// ErrInvalidHash は保存されたハッシュの形式が不正であることを表す。
	ErrInvalidHash = errors.New("パスワードの保存形式が不正です")
)

// ValidatePasswordPolicy はパスワードが最低要件を満たすかを確かめる。
func ValidatePasswordPolicy(plain string) error {
	n := utf8.RuneCountInString(plain)
	if n < MinPasswordLength {
		return ErrPasswordTooShort
	}
	if n > MaxPasswordLength {
		return ErrPasswordTooLong
	}
	if strings.TrimSpace(plain) == "" {
		return errors.New("パスワードに空白以外の文字を含めてください")
	}
	return nil
}

// HashPassword は Argon2id でパスワードをハッシュ化し、PHC 文字列を返す。
//
// 戻り値の例:
//
//	$argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>
func HashPassword(plain string) (string, error) {
	if err := ValidatePasswordPolicy(plain); err != nil {
		return "", err
	}

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("乱数を生成できません: %w", err)
	}

	key := argon2.IDKey([]byte(plain), salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword は保存されたハッシュと入力を照合する。
//
// 比較は定数時間で行い、実行時間からパスワードを推測されないようにする。
func VerifyPassword(encoded, plain string) (bool, error) {
	p, salt, want, err := decodeHash(encoded)
	if err != nil {
		return false, err
	}

	got := argon2.IDKey([]byte(plain), salt, p.time, p.memory, p.threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// NeedsRehash は、保存されたハッシュが現在のパラメータより弱いかを返す。
// ログイン成功時にこれが true なら、新しいパラメータで作り直すとよい。
func NeedsRehash(encoded string) bool {
	p, _, _, err := decodeHash(encoded)
	if err != nil {
		return true
	}
	return p.time < argonTime || p.memory < argonMemory || p.threads < argonThreads
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

func decodeHash(encoded string) (argonParams, []byte, []byte, error) {
	var p argonParams

	parts := strings.Split(encoded, "$")
	// ["", "argon2id", "v=19", "m=...,t=...,p=...", salt, hash]
	if len(parts) != 6 || parts[0] != "" {
		return p, nil, nil, ErrInvalidHash
	}
	if parts[1] != "argon2id" {
		return p, nil, nil, fmt.Errorf("%w: 対応していない方式です (%s)", ErrInvalidHash, parts[1])
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return p, nil, nil, ErrInvalidHash
	}
	if version != argon2.Version {
		return p, nil, nil, fmt.Errorf("%w: 対応していないバージョンです (%d)", ErrInvalidHash, version)
	}

	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.time, &p.threads); err != nil {
		return p, nil, nil, ErrInvalidHash
	}
	if p.memory == 0 || p.time == 0 || p.threads == 0 {
		return p, nil, nil, ErrInvalidHash
	}

	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return p, nil, nil, ErrInvalidHash
	}
	hash, err := b64.DecodeString(parts[5])
	if err != nil || len(hash) == 0 {
		return p, nil, nil, ErrInvalidHash
	}
	return p, salt, hash, nil
}

// dummyHash は、存在しないユーザーに対しても同等の計算を行うための固定ハッシュ。
//
// ログイン失敗時に計算を省くと、応答時間の差から「そのログインIDは存在する」と
// 推測できてしまう。それを防ぐために使う。
var dummyHash = func() string {
	h, err := HashPassword("dummy-password-for-timing-equalization")
	if err != nil {
		panic(err)
	}
	return h
}()

// EqualizeTiming は、ユーザーが存在しない場合でもハッシュ計算を行い、
// 応答時間を揃える。戻り値は常に false。
func EqualizeTiming(plain string) bool {
	ok, _ := VerifyPassword(dummyHash, plain)
	return ok && false
}
