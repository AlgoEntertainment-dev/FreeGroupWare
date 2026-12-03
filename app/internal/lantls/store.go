package lantls

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DirName は、業務データの場所の中の置き場（認証局の公開の証明書と、封をした秘密鍵）。
	DirName      = "lan-https"
	caCertFile   = "ca.crt"
	caKeyFile    = "ca-key.sealed"
	purposeCAKey = "lan-https-ca-key/v1"
)

// Store は、認証局の置き場。封と開封は差し替えられる（ふだんは secretbox の SealFor・OpenFor。試験では別のもの）。
type Store struct {
	Dir  string
	Seal func(purpose string, plain []byte) (string, error)
	Open func(purpose, sealed string) ([]byte, error)
}

// ErrUnreadable は、置いてある認証局を、この PC では開けないこと（別の PC から移した・Windows を入れ直した・壊れた）。
var ErrUnreadable = errors.New("置いてある認証局を、この PC では開けません")

// Load は、置いてある認証局を読む（無ければ nil, nil）。開けなければ ErrUnreadable を包んだ誤りを返す。
func (s Store) Load() (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(s.Dir, caCertFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sealed, err := os.ReadFile(filepath.Join(s.Dir, caKeyFile))
	if err != nil {
		return nil, fmt.Errorf("%w（秘密鍵のファイルを読めません: %v）", ErrUnreadable, err)
	}
	blk, _ := pem.Decode(certPEM)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%w（証明書の形が正しくありません）", ErrUnreadable)
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w（証明書を読めません: %v）", ErrUnreadable, err)
	}
	keyDER, err := s.Open(purposeCAKey, strings.TrimSpace(string(sealed)))
	if err != nil {
		return nil, fmt.Errorf("%w（秘密鍵の封を開けません: %v）", ErrUnreadable, err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyDER)
	clear(keyDER)
	if err != nil {
		return nil, fmt.Errorf("%w（秘密鍵を読めません: %v）", ErrUnreadable, err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || !key.PublicKey.Equal(cert.PublicKey) || !cert.IsCA {
		return nil, fmt.Errorf("%w（証明書と秘密鍵が合いません）", ErrUnreadable)
	}
	return &CA{Cert: cert, DER: blk.Bytes, key: key}, nil
}

// Save は、認証局を置く（秘密鍵は封をしてから書く。平文では書かない。どちらも一時ファイルに書いてから置き換える）。
func (s Store) Save(ca *CA) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		return err
	}
	sealed, err := s.Seal(purposeCAKey, keyDER)
	clear(keyDER)
	if err != nil {
		return fmt.Errorf("認証局の秘密鍵を封じられません: %w", err)
	}
	if err := writeAtomic(filepath.Join(s.Dir, caKeyFile), []byte(sealed)); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.Dir, caCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.DER}))
}

// Ensure は、認証局を読み、無い・開けない・期限が近いときは作って置く。作ったら created が true で、reason に理由を返す
// （開けなかったとき・作り直したときは、子機に入れ直してもらう必要がある）。
func (s Store) Ensure(displayName string, names []string, now time.Time) (ca *CA, created bool, reason string, err error) {
	ca, err = s.Load()
	switch {
	case err != nil && errors.Is(err, ErrUnreadable):
		reason = err.Error()
	case err != nil:
		return nil, false, "", err
	case ca != nil && now.Add(renewBefore).After(ca.Cert.NotAfter):
		reason = "認証局の期限が近いため、作り直しました"
	case ca != nil:
		return ca, false, "", nil
	default:
		reason = "はじめて認証局を作りました"
	}
	ca, err = NewCA(displayName, names, now)
	if err != nil {
		return nil, false, "", err
	}
	if err := s.Save(ca); err != nil {
		return nil, false, "", err
	}
	return ca, true, reason, nil
}

// Regenerate は、認証局を作り直して置く（前のものは使えなくなる。子機に入れ直してもらう）。
func (s Store) Regenerate(displayName string, names []string, now time.Time) (*CA, error) {
	ca, err := NewCA(displayName, names, now)
	if err != nil {
		return nil, err
	}
	if err := s.Save(ca); err != nil {
		return nil, err
	}
	return ca, nil
}

func writeAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.tmp-%d", path, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
