package backup

// 復旧の合言葉（バックアップの暗号のパスフレーズ）を、**親機の外へ取り出す**。
//
// なぜ要るか: バックアップを暗号化しているときのパスフレーズは、**その親機の中でしか開けない形に封じてある**
// （backup-protection.json の passphrase_sealed。secretbox.OpenFor）。親機が壊れると、この封じた合言葉も一緒に失う。
// そのため「外付けの媒体にバックアップはある。合言葉は壊れた親機の中だった」＝バックアップが無いのと同じ、になる。
// 親機の外（紙に書いて金庫など）に合言葉を保管しておくことが、**新しい PC へ戻すための条件**になる。
//
// 取り出しは、いちばん危ない操作（**平文の秘密が親機の外へ出る**）なので、次の 4 つを必ず付ける:
//
//  1. 権限の確かめ  … 呼ぶ側（画面の口）が、復元できる人だけに許す
//  2. 再認証        … 画面からは、直前にパスワードを入れ直した人だけ（server の requireFreshAuth）
//  3. 操作の記録    … **誰が・いつ・何を**取り出したかを残す（操作履歴と、この親機の記録）
//  4. 秘密を残さない … **合言葉そのものは、記録にもログにも 1 文字も残さない**（Secret 型が伏せる）
//
// 3 の記録は、あわせて「合言葉を親機の外に保管していない」ことに気づくためにも使う（RecoverySecretEscrow）。

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"gyomu/app/internal/secretbox"
	"gyomu/app/internal/timeutil"
)

// settingSecretExport は、復旧の合言葉を親機の外へ取り出した記録（app_setting。**合言葉そのものは入れない**）。
const settingSecretExport = "backup.recovery_secret_export"

// SecretKindPassphrase は、取り出せるもの（バックアップの暗号のパスフレーズだけ）。
const SecretKindPassphrase = "backup-passphrase"

// Secret は、**ログ・記録・画面の控えに出ない秘密**。
//
// 文字にするとき（%v・%s・JSON・slog）は、いつも伏せる。中身が要るところでだけ Reveal() を呼ぶ
// （呼んだところが目で追えるように、わざと長い名前にしてある）。
type Secret struct{ v string }

// NewSecret は、伏せる秘密を作る。
func NewSecret(v string) Secret { return Secret{v: v} }

// Reveal は、秘密そのものを返す（**ここから先は、書き出す場所に気をつけること**）。
func (s Secret) Reveal() string { return s.v }

// Empty は、秘密が空か。
func (s Secret) Empty() bool { return s.v == "" }

const secretMask = "（伏せています）"

func (s Secret) String() string   { return secretMask }
func (s Secret) GoString() string { return secretMask }

// MarshalJSON は、JSON に伏せた言葉を書く（**うっかり応答や記録に混ぜても、秘密は出ない**）。
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(secretMask) }

// LogValue は、ログに伏せた言葉を書く（slog）。
func (s Secret) LogValue() slog.Value { return slog.StringValue(secretMask) }

// SecretExportRequest は、合言葉を親機の外へ取り出す求め。
//
// **呼ぶ側が、権限の確かめと再認証を済ませてから呼ぶ**（この package は、誰がログインしているかを知らない）。
// 誰が・なぜを空では受け取らない（記録に残せないため）。
type SecretExportRequest struct {
	// Actor は、取り出した人（ログイン ID）
	Actor string
	// ActorID は、その人の番号（画面からのときだけ。記録に残す）
	ActorID int64
	// Reason は、なぜ取り出すか（金庫へ保管する・復旧の練習・新しい PC へ移す など）
	Reason string
	// Where は、どこへ保管するか（金庫 など。**合言葉そのものは書かない**）
	Where string
	// Confirmed は、「平文の秘密が親機の外へ出ること」を承知していること（false なら断る）
	Confirmed bool
}

// SecretExportRecord は、取り出した記録（**合言葉は入っていない**）。
//
// 前の版のクラウド版の記録にある tenant は、読むときに黙って読み飛ばす（このアプリは書かない）。
type SecretExportRecord struct {
	Kind   string `json:"kind"`
	At     string `json:"at"`
	By     string `json:"by"`
	ByID   int64  `json:"by_id,omitempty"`
	Reason string `json:"reason,omitempty"`
	Where  string `json:"where,omitempty"`
	// KeyID は、そのときの真正性の鍵の識別子（鍵そのものではない）
	KeyID string `json:"key_id,omitempty"`
	// PassphraseSetAt は、そのとき使われていたパスフレーズを決めた日時
	// （**決め直したのに取り出し直していない**ことに気づくため）
	PassphraseSetAt string `json:"passphrase_set_at,omitempty"`
}

// ExportedSecret は、取り出した結果。
//
// Passphrase は Secret なので、%v でも JSON でも伏せられる。**書き出すときだけ Reveal() を呼ぶ**。
type ExportedSecret struct {
	Record SecretExportRecord `json:"record"`
	// Passphrase は、バックアップの暗号のパスフレーズ（伏せて持つ）
	Passphrase Secret `json:"passphrase"`
	// Note は、保管のしかたの注意（画面・命令に出す）
	Note string `json:"note"`
}

// ErrNothingToExport は、取り出すものが無いこと（暗号化していない＝パスフレーズが要らない）。
var ErrNothingToExport = errors.New("バックアップを暗号化していないため、取り出す合言葉がありません")

// ExportRecoveryPassphrase は、バックアップの暗号のパスフレーズを親機の外へ取り出し、**取り出した事実だけ**を記録する。
//
// 記録に残すのは「誰が・いつ・何を」だけ。**合言葉そのものは、記録にもログにも残さない**。
// 呼ぶ側は、権限の確かめ・再認証を済ませてから呼び、返した Record を操作履歴にも残すこと。
func (m *Manager) ExportRecoveryPassphrase(ctx context.Context, req SecretExportRequest) (*ExportedSecret, error) {
	actor := strings.TrimSpace(req.Actor)
	reason := strings.TrimSpace(req.Reason)
	switch {
	case !req.Confirmed:
		return nil, &Error{Kind: KindInvalid,
			Message: "合言葉を親機の外へ取り出すことを、承知していません。",
			Remedy:  "取り出した合言葉は、暗号化したバックアップをそのまま開けます。金庫など、親機とは別の安全な場所にだけ保管してください。"}
	case actor == "":
		return nil, &Error{Kind: KindInvalid, Message: "誰が取り出したかを記録できないため、取り出しません。"}
	case reason == "":
		return nil, &Error{Kind: KindInvalid, Message: "なぜ取り出すかを記録できないため、取り出しません。"}
	}

	m.protMu.Lock()
	p, readErr := readProtection(m.dataDir)
	st := m.statusOf(p, readErr)
	m.protMu.Unlock()
	switch {
	case readErr != nil:
		return nil, &Error{Kind: KindBroken, Message: st.Problem, Remedy: st.Remedy}
	case p.PassphraseSealed == "":
		return nil, ErrNothingToExport
	}
	raw, err := secretbox.OpenFor(purposePassphrase, p.PassphraseSealed)
	if err != nil {
		return nil, &Error{Kind: KindNoPassphrase,
			Message: "保存した合言葉を、この親機では開けません（別の PC から移した・封じた鍵が変わった可能性があります）。",
			Remedy:  "「保存・バックアップ設定」の「バックアップの暗号化」で、合言葉を決め直してください。"}
	}

	rec := SecretExportRecord{Kind: SecretKindPassphrase, At: timeutil.NowString(),
		By: actor, ByID: req.ActorID, Reason: reason, Where: strings.TrimSpace(req.Where),
		KeyID: p.KeyID, PassphraseSetAt: p.PassphraseSetAt}
	m.saveSecretExport(ctx, rec)
	// **記録に残すのは、ここまで**（誰が・いつ・何を）。合言葉そのものは、ここから先も残さない
	slog.Info("復旧の合言葉を親機の外へ取り出しました", "kind", rec.Kind, "by", rec.By, "reason", rec.Reason)
	return &ExportedSecret{Record: rec, Passphrase: NewSecret(string(raw)),
		Note: "この合言葉は、暗号化したバックアップをそのまま開けます。画面を閉じると二度と出せません（もう一度取り出すには、" +
			"また再認証が要ります）。紙に書いて金庫に入れるなど、**この親機とは別の場所**に保管してください。" +
			"親機が壊れたときは、外付けの媒体のバックアップとこの合言葉の両方がそろって、はじめて新しい PC へ戻せます。"}, nil
}

// saveSecretExport は、取り出した記録を残す（**合言葉は入れない**）。
func (m *Manager) saveSecretExport(ctx context.Context, rec SecretExportRecord) {
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	m.setSetting(ctx, settingSecretExport, string(b))
}

// LastSecretExport は、最後に合言葉を親機の外へ取り出した記録（まだなら nil）。
func (m *Manager) LastSecretExport(ctx context.Context) *SecretExportRecord {
	raw := m.setting(ctx, settingSecretExport)
	if raw == "" {
		return nil
	}
	var rec SecretExportRecord
	if json.Unmarshal([]byte(raw), &rec) != nil {
		return nil
	}
	return &rec
}

// 合言葉が親機の外にあるか（EscrowStatus.State）。
const (
	// EscrowNotRequired は、暗号化していないため、親機の外に置く合言葉が無い
	EscrowNotRequired = "not_required"
	// EscrowMissing は、暗号化しているのに、1 度も親機の外へ取り出していない（**このままでは、親機が壊れると戻せない**）
	EscrowMissing = "missing"
	// EscrowStale は、取り出したあとに合言葉を決め直した（古い合言葉しか親機の外に無い）
	EscrowStale = "stale"
	// EscrowUnreadable は、封じた合言葉を、この親機で開けない（取り出すこともできない）
	EscrowUnreadable = "unreadable"
	// EscrowOK は、いまの合言葉を親機の外へ取り出してある
	EscrowOK = "ok"
)

// EscrowStatus は、復旧の合言葉が親機の外に保管されているか。
//
// **合言葉そのもの・その一部・長さは入れない**（画面にも記録にも出さない）。
type EscrowStatus struct {
	// Encrypted は、バックアップを暗号化しているか
	Encrypted bool `json:"encrypted"`
	// Required は、親機の外に合言葉を保管する必要があるか（＝暗号化しているか）
	Required bool `json:"required"`
	// Exported は、1 度でも親機の外へ取り出してあるか。At・By は、その最後の記録
	Exported bool   `json:"exported"`
	At       string `json:"at,omitempty"`
	By       string `json:"by,omitempty"`
	Where    string `json:"where,omitempty"`
	// PassphraseSetAt は、いまの合言葉を決めた日時（取り出したあとに決め直していないかを見る）
	PassphraseSetAt string `json:"passphrase_set_at,omitempty"`
	// AtRisk は、**このままでは、親機が壊れたときに戻せない**こと
	AtRisk  bool   `json:"at_risk"`
	State   string `json:"state"`
	Label   string `json:"label"`
	Message string `json:"message,omitempty"`
	Remedy  string `json:"remedy,omitempty"`
}

// RecoverySecretEscrow は、復旧の合言葉が親機の外に保管されているかを返す。
//
// 親機の外に無いことに気づいて知らせるための口（バックアップの画面）。
func (m *Manager) RecoverySecretEscrow(ctx context.Context) EscrowStatus {
	m.protMu.Lock()
	p, readErr := readProtection(m.dataDir)
	st := m.statusOf(p, readErr)
	m.protMu.Unlock()

	es := EscrowStatus{Encrypted: st.Encrypt, Required: st.Encrypt,
		PassphraseSetAt: p.PassphraseSetAt}
	rec := m.LastSecretExport(ctx)
	if rec != nil && rec.At != "" {
		es.Exported, es.At, es.By, es.Where = true, rec.At, rec.By, rec.Where
	}
	switch {
	case !es.Required:
		es.State, es.Label = EscrowNotRequired, "合言葉は要りません"
		es.Message = "バックアップを暗号化していません。バックアップは、そのまま読める形で置かれます。"
		return es
	case st.HasPassphrase && !st.PassphraseReadable:
		es.State, es.Label, es.AtRisk = EscrowUnreadable, "合言葉をこの親機で開けません", true
		es.Message = "バックアップを暗号化すると決めていますが、保存した合言葉をこの親機では開けません。" +
			"このままでは、暗号化したバックアップを**誰も開けません**。"
		es.Remedy = "「保存・バックアップ設定」の「バックアップの暗号化」で、合言葉を決め直してから、親機の外へ取り出してください。"
		return es
	case !es.Exported:
		es.State, es.Label, es.AtRisk = EscrowMissing, "合言葉が親機の外にありません", true
		es.Message = "バックアップを暗号化していますが、**合言葉を 1 度も親機の外へ取り出していません**。" +
			"合言葉はこの親機の中でしか開けない形で封じてあるため、親機が壊れると、外付けの媒体にバックアップがあっても戻せません。"
		es.Remedy = "「復旧の合言葉を取り出す」で取り出し、金庫など、この親機とは別の場所に保管してください。"
		return es
	case p.PassphraseSetAt != "" && rec != nil && rec.PassphraseSetAt != p.PassphraseSetAt:
		es.State, es.Label, es.AtRisk = EscrowStale, "親機の外の合言葉が古いままです", true
		es.Message = "合言葉を取り出したあと（" + es.At + "）に、合言葉を決め直しています（" + p.PassphraseSetAt + "）。" +
			"親機の外にあるのは**古い合言葉**なので、いまのバックアップは開けません。"
		es.Remedy = "いまの合言葉を、もう一度親機の外へ取り出して、保管し直してください。"
		return es
	}
	es.State, es.Label = EscrowOK, "合言葉は親機の外にもあります"
	es.Message = "いまの合言葉を、" + es.At + " に親機の外へ取り出してあります（取り出した人: " + es.By + "）。"
	es.Remedy = "保管した場所から取り出せることを、ときどき確かめてください（復旧の練習）。"
	return es
}
