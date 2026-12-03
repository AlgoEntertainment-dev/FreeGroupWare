package backup

// 自動のバックアップの暗号化と、バックアップの真正性の鍵。
//
//   - 画面で決めたパスフレーズは、DPAPI（この PC の範囲）で封をして、業務データの場所の backup-protection.json に置く。
//     DB には置かない（復元で DB が前の時点に戻っても、暗号化の決め・パスフレーズ・鍵が戻らないように）。平文ではどこにも書かない
//   - 真正性の鍵（HMAC-SHA256・32 バイト）も同じファイルに封をして置き、書庫の manifest.json に署名する（manifest.sig）
//   - 別の PC・Windows を入れ直した PC では封を開けられない。パスフレーズは決め直してもらい、鍵は作り直す
//     （前の PC で作った暗号化しないバックアップの真正性は確かめられない。中身の SHA-256 は確かめる）

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"unicode/utf8"

	"gyomu/app/internal/secretbox"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

const (
	// ProtectionFileName は、暗号化の決めと鍵のファイルの名前（業務データの場所のいちばん上。保存場所を移すときは一緒に移す）。
	ProtectionFileName = "backup-protection.json"
	purposePassphrase  = "backup-passphrase/v1"
	purposeSigningKey  = "backup-signing-key/v1"
	// MinPassphraseLength はパスフレーズの最短の文字数。
	MinPassphraseLength = 8
	maxPassphraseLength = 256
	sigAlg              = "HMAC-SHA256"
)

// settingEncryptDecided は、画面で決めた「暗号化する・しない」の控え（DB の app_setting。"1" か "0"）。
// 決めのファイルが消えた・別の PC へ移したときに、平文の写しを外へ書かないための目印（決めそのものは、決めのファイルが持つ）。
const settingEncryptDecided = "backup.encrypt_decided"

type protectionFile struct {
	Version int    `json:"version"`
	Note    string `json:"note"`
	// Encrypt は、画面で決めた「自動のバックアップを暗号化する」（nil なら設定ファイルの backup.encrypt）
	Encrypt          *bool  `json:"encrypt,omitempty"`
	PassphraseSealed string `json:"passphrase_sealed,omitempty"`
	PassphraseSetAt  string `json:"passphrase_set_at,omitempty"`
	KeySealed        string `json:"key_sealed,omitempty"`
	KeyID            string `json:"key_id,omitempty"`
	// Retention は、画面で決めた世代を残す決まり（nil なら設定ファイル・既定）
	Retention *RetentionPolicy `json:"retention,omitempty"`
	UpdatedAt string           `json:"updated_at,omitempty"`
}

// ProtectionPath は、暗号化の決めと鍵のファイルの場所。
func ProtectionPath(dataDir string) string { return filepath.Join(dataDir, ProtectionFileName) }

func readProtection(dataDir string) (protectionFile, error) {
	var p protectionFile
	raw, err := os.ReadFile(ProtectionPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return protectionFile{}, fmt.Errorf("%s の形式が正しくありません: %w", ProtectionFileName, err)
	}
	return p, nil
}

// writeProtection は、一時ファイルに書いてから置き換える（書きかけのファイルを残さない）。
func writeProtection(dataDir string, p protectionFile) error {
	p.Version = 1
	p.Note = "バックアップの暗号化の決めと、封をした鍵です（この PC でだけ開けます）。削除・編集をしないでください。"
	p.UpdatedAt = timeutil.NowString()
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	// 同期してから置き換える（停電で中身の無いファイルになり、暗号化の決めが消えないように）
	return writeFileAtomic(ProtectionPath(dataDir), raw)
}

// ProtectionEncrypts は、画面の決め（無ければ設定ファイルの値）で、バックアップを暗号化するかを返す。
// DB を開く前（データベースを更新する前の写しの置き場所を決めるとき）に使う。決めのファイルを読めないときは、暗号化するものとして扱う（安全の側）。
func ProtectionEncrypts(dataDir string, configDefault bool) bool {
	p, err := readProtection(dataDir)
	switch {
	case err != nil:
		return true
	case p.Encrypt != nil:
		return *p.Encrypt
	}
	return configDefault
}

// EncryptDecidedIn は、画面で「暗号化する」と決めた控えが DB にあるかを返す（DB を開いた直後、Manager を作る前にも使う）。
func EncryptDecidedIn(ctx context.Context, db *store.DB) bool {
	if db == nil {
		return false
	}
	var v string
	_ = db.Read().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, settingEncryptDecided).Scan(&v)
	return v == "1"
}

// ProtectionStatus は、画面に出す暗号化の状態（パスフレーズそのものは出さない）。
type ProtectionStatus struct {
	// Encrypt は、自動のバックアップ（と、復元の前の退避）を暗号化するか
	Encrypt bool `json:"encrypt"`
	// Source は、Encrypt をどこで決めたか（"screen" 画面・"config" 設定ファイル）
	Source        string `json:"source"`
	HasPassphrase bool   `json:"has_passphrase"`
	// PassphraseReadable が false なら、保存したパスフレーズをこの PC では開けない（別の PC から移した・Windows を入れ直した）
	PassphraseReadable bool   `json:"passphrase_readable"`
	PassphraseSetAt    string `json:"passphrase_set_at,omitempty"`
	// KeyID は真正性の鍵の識別子（鍵そのものではない）
	KeyID string `json:"key_id,omitempty"`
	// Ready は、決めどおりに作れる（暗号化しない・パスフレーズが使える）こと
	Ready   bool   `json:"ready"`
	Problem string `json:"problem,omitempty"`
	Remedy  string `json:"remedy,omitempty"`
}

// ProtectionStatus は、いまの暗号化の状態を返す。
func (m *Manager) ProtectionStatus() ProtectionStatus {
	m.protMu.Lock()
	defer m.protMu.Unlock()
	p, err := readProtection(m.dataDir)
	return m.statusOf(p, err)
}

func (m *Manager) statusOf(p protectionFile, readErr error) ProtectionStatus {
	st := ProtectionStatus{Encrypt: m.encryptDefault, Source: "config", KeyID: p.KeyID, PassphraseSetAt: p.PassphraseSetAt}
	if p.Encrypt != nil {
		st.Encrypt, st.Source = *p.Encrypt, "screen"
	}
	if readErr != nil {
		// 決めが分からないときは、暗号化すると決めていたものとして扱う（平文の写しを外へ書かない。安全の側に倒す）
		st.Encrypt, st.Source, st.Ready = true, "screen", false
		st.Problem = "暗号化の決めのファイル（" + ProtectionFileName + "）を読めません（" + readErr.Error() + "）。" +
			"暗号化していない写しを外へ書かないため、自動のバックアップを止めています。"
		st.Remedy = "「保存・バックアップ設定」の「バックアップの暗号化」で、決め直してください。"
		return st
	}
	if p.Encrypt == nil && EncryptDecidedIn(context.Background(), m.db) {
		// 画面で「暗号化する」と決めた控え（DB）があるのに、決めのファイルが無い（消えた・別の PC へ移した）
		st.Encrypt, st.Source, st.Ready = true, "screen", false
		st.Problem = "バックアップを暗号化すると決めた記録がありますが、暗号化の決めのファイル（" + ProtectionFileName + "）がありません" +
			"（別の PC へ移した・ファイルが消えた可能性があります）。暗号化していない写しを外へ書かないため、自動のバックアップを止めています。"
		st.Remedy = "「保存・バックアップ設定」の「バックアップの暗号化」で、パスフレーズを決め直してください（暗号化をやめるときも、そこで決めてください）。"
		return st
	}
	if p.PassphraseSealed != "" {
		st.HasPassphrase = true
		if _, err := secretbox.OpenFor(purposePassphrase, p.PassphraseSealed); err == nil {
			st.PassphraseReadable = true
		}
	}
	st.Ready = !st.Encrypt || st.PassphraseReadable
	if st.Encrypt && !st.PassphraseReadable {
		if st.HasPassphrase {
			st.Problem = "バックアップを暗号化すると決めていますが、保存したパスフレーズをこの PC では開けません（別の PC から移した・Windows を入れ直した可能性があります）。"
		} else {
			st.Problem = "バックアップを暗号化すると決めていますが、パスフレーズが決まっていません。"
		}
		st.Remedy = "「保存・バックアップ設定」の「バックアップの暗号化」で、パスフレーズを決めてください。" +
			"決めるまで、自動のバックアップは作りません（暗号化していない写しを外へ書かないため）。"
	}
	return st
}

// SetProtection は、自動のバックアップを暗号化するかと、パスフレーズを決める（passphrase が空なら、いまのパスフレーズのまま）。
// パスフレーズは DPAPI で封をして保存する（平文ではどこにも書かない。ログ・操作履歴にも出さない）。
func (m *Manager) SetProtection(encrypt bool, passphrase string) (ProtectionStatus, error) {
	m.protMu.Lock()
	defer m.protMu.Unlock()
	p, err := readProtection(m.dataDir)
	if err != nil {
		// 形の壊れたファイルは、別の名前で残してから作り直す（鍵も、次に使うときに作り直す）。
		// 読めない（権限・ドライブの誤り）ときは作り直さない（鍵を失わないため）
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		if !errors.As(err, &se) && !errors.As(err, &te) {
			return m.statusOf(p, err), fmt.Errorf("暗号化の決めのファイルを読めません: %w", err)
		}
		broken := ProtectionPath(m.dataDir) + ".broken-" + stampNow()
		if rerr := os.Rename(ProtectionPath(m.dataDir), broken); rerr != nil {
			return m.statusOf(p, err), fmt.Errorf("形の壊れた暗号化の決めのファイルを、別の名前で残せません: %w", rerr)
		}
		slog.Warn("形の壊れた暗号化の決めのファイルを別の名前で残し、作り直します", "file", broken)
		p = protectionFile{}
	}
	if passphrase != "" {
		if n := utf8.RuneCountInString(passphrase); n < MinPassphraseLength || n > maxPassphraseLength {
			return m.statusOf(p, nil), &Error{Kind: KindInvalid,
				Message: fmt.Sprintf("パスフレーズは %d〜%d 文字にしてください。", MinPassphraseLength, maxPassphraseLength),
				Remedy:  "忘れると、暗号化したバックアップから戻せません。紙に書いて金庫に入れるなど、パソコンとは別の場所に控えてください。"}
		}
		sealed, err := secretbox.SealFor(purposePassphrase, []byte(passphrase))
		if err != nil {
			return m.statusOf(p, nil), fmt.Errorf("パスフレーズを封じられません: %w", err)
		}
		p.PassphraseSealed, p.PassphraseSetAt = sealed, timeutil.NowString()
	}
	if encrypt {
		if p.PassphraseSealed == "" {
			return m.statusOf(p, nil), &Error{Kind: KindNoPassphrase, Message: "暗号化するときは、パスフレーズを決めてください。"}
		}
		if _, err := secretbox.OpenFor(purposePassphrase, p.PassphraseSealed); err != nil {
			return m.statusOf(p, nil), &Error{Kind: KindNoPassphrase,
				Message: "保存したパスフレーズをこの PC では開けません。新しいパスフレーズを決めてください。"}
		}
	}
	p.Encrypt = &encrypt
	if err := writeProtection(m.dataDir, p); err != nil {
		return m.statusOf(p, nil), fmt.Errorf("暗号化の決めを保存できません: %w", err)
	}
	// 決めの控えを DB にも残す（決めのファイルが消えた・別の PC へ移したときに、平文で書かないため）
	decided := "0"
	if encrypt {
		decided = "1"
	}
	m.setSetting(context.Background(), settingEncryptDecided, decided)
	return m.statusOf(p, nil), nil
}

// savedPassphrase は、保存したパスフレーズを返す（無い・開けなければ空）。暗号化したバックアップを開くときに使う。
func (m *Manager) savedPassphrase() string {
	m.protMu.Lock()
	defer m.protMu.Unlock()
	p, err := readProtection(m.dataDir)
	if err != nil || p.PassphraseSealed == "" {
		return ""
	}
	b, err := secretbox.OpenFor(purposePassphrase, p.PassphraseSealed)
	if err != nil {
		return ""
	}
	return string(b)
}

// autoPassphrase は、暗号化の決めに従うときのパスフレーズを返す（暗号化しないなら空）。
// 暗号化すると決めているのにパスフレーズが使えなければ、KindNoPassphrase の誤りを返す（平文では作らない）。
func (m *Manager) autoPassphrase() (string, error) {
	m.protMu.Lock()
	p, err := readProtection(m.dataDir)
	st := m.statusOf(p, err)
	m.protMu.Unlock()
	if !st.Encrypt {
		return "", nil
	}
	if !st.Ready {
		return "", &Error{Kind: KindNoPassphrase, Message: st.Problem, Remedy: st.Remedy}
	}
	pass := m.savedPassphrase()
	if pass == "" {
		return "", &Error{Kind: KindNoPassphrase, Message: "暗号化のパスフレーズを開けません。", Remedy: st.Remedy}
	}
	return pass, nil
}

// signKey は真正性の鍵。
type signKey struct {
	id  string
	key []byte
}

// signature は、manifest.json の署名（manifest.sig）。
type signature struct {
	Alg   string `json:"alg"`
	KeyID string `json:"key_id"`
	MAC   string `json:"mac"`
}

func keyIDOf(key []byte) string {
	sum := sha256.Sum256(append([]byte("gyomu/backup-key-id/v1\x00"), key...))
	return hex.EncodeToString(sum[:8])
}

func (k *signKey) sign(manifest []byte) signature {
	mac := hmac.New(sha256.New, k.key)
	mac.Write(manifest)
	return signature{Alg: sigAlg, KeyID: k.id, MAC: hex.EncodeToString(mac.Sum(nil))}
}

func (k *signKey) verify(manifest []byte, s signature) bool {
	if s.Alg != sigAlg || s.KeyID != k.id {
		return false
	}
	want, err := hex.DecodeString(s.MAC)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, k.key)
	mac.Write(manifest)
	return hmac.Equal(mac.Sum(nil), want)
}

// existingKey は、いまある真正性の鍵を返す（無い・この PC で開けなければ nil。作らない）。確かめるときに使う。
func (m *Manager) existingKey() *signKey {
	m.protMu.Lock()
	defer m.protMu.Unlock()
	p, err := readProtection(m.dataDir)
	if err != nil || p.KeySealed == "" {
		return nil
	}
	b, err := secretbox.OpenFor(purposeSigningKey, p.KeySealed)
	if err != nil || len(b) != 32 {
		return nil
	}
	return &signKey{id: keyIDOf(b), key: b}
}

// signingKey は、署名に使う鍵を返す。無い・この PC で開けないときは作り直して保存する。
func (m *Manager) signingKey() (*signKey, error) {
	if k := m.existingKey(); k != nil {
		return k, nil
	}
	m.protMu.Lock()
	defer m.protMu.Unlock()
	p, err := readProtection(m.dataDir)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	sealed, err := secretbox.SealFor(purposeSigningKey, b)
	if err != nil {
		return nil, err
	}
	p.KeySealed, p.KeyID = sealed, keyIDOf(b)
	if err := writeProtection(m.dataDir, p); err != nil {
		return nil, err
	}
	return &signKey{id: p.KeyID, key: b}, nil
}
