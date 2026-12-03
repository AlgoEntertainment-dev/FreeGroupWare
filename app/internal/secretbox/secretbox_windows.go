//go:build windows

package secretbox

import (
	"encoding/base64"
	"errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const prefix = "dpapi:"

// Seal は秘密を、この PC でだけ戻せる保存用の文字列にする。
func Seal(plain []byte) (string, error) { return sealWith(entropy, plain) }

// Open は保存用の文字列から秘密を戻す。別の PC で作られたものは戻せない（ErrCannotOpen）。
func Open(sealed string) ([]byte, error) { return openWith(entropy, sealed) }

// SealFor は、用途（例: "backup-passphrase/v1"）を混ぜて封をする。ほかの用途の封では開けない。
func SealFor(purpose string, plain []byte) (string, error) {
	return sealWith(purposeEntropy(purpose), plain)
}

// OpenFor は、SealFor で封をした秘密を戻す（用途が違う・別の PC で作られたものは ErrCannotOpen）。
func OpenFor(purpose, sealed string) ([]byte, error) {
	return openWith(purposeEntropy(purpose), sealed)
}

func sealWith(ent, plain []byte) (string, error) {
	if len(plain) == 0 {
		return "", errors.New("空の秘密は保存しません")
	}
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	e := windows.DataBlob{Size: uint32(len(ent)), Data: &ent[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, &e, 0, nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN|windows.CRYPTPROTECT_LOCAL_MACHINE, &out); err != nil {
		return "", errors.New("秘密を暗号化できません: " + err.Error())
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) }()
	return prefix + base64.StdEncoding.EncodeToString(unsafe.Slice(out.Data, out.Size)), nil
}

func openWith(ent []byte, sealed string) ([]byte, error) {
	b64, ok := strings.CutPrefix(sealed, prefix)
	if !ok {
		return nil, ErrCannotOpen
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) == 0 {
		return nil, ErrCannotOpen
	}
	in := windows.DataBlob{Size: uint32(len(raw)), Data: &raw[0]}
	e := windows.DataBlob{Size: uint32(len(ent)), Data: &ent[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &e, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, ErrCannotOpen
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) }()
	plain := make([]byte, out.Size)
	copy(plain, unsafe.Slice(out.Data, out.Size))
	return plain, nil
}
