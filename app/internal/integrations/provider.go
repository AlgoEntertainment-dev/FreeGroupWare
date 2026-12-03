package integrations

// ---------------------------------------------------------------------------
// つなぎ先（相手のサービス）の定義（利用者の依頼 §13・§15）
// ---------------------------------------------------------------------------
//
// **アダプターを作るのは、公開された開発者向け API があると確かめられた相手だけ。**
//
//	freee 人事労務 / freee 会計   … 公開。OAuth 2.0（freee 共通の認可基盤）
//	マネーフォワード クラウド会計 … 公開（既存の契約者向け）。OAuth 2.0 のみ
//	マネーフォワード クラウド給与 … 連携パートナー限定で一般開放なし → アダプターを作らない
//	弥生 / 奉行                   … 公開の開発者向け API が見当たらない・要契約 → アダプターを作らない
//
// どの相手も、**本物の接続はまだ確かめていない**（開発者登録とテスト事業所の作成は利用者にしかできない）。
// 画面と説明には「連携の準備（本物の接続は未確認）」と書く。

// つなぎ先のコード。
const (
	ProviderFreeeHR   = "freee_hr"
	ProviderFreeeAcc  = "freee_accounting"
	ProviderMFAcc     = "mf_accounting"
	ProviderMFPayroll = "mf_payroll" // アダプターは作らない（案内だけ）
	ProviderYayoi     = "yayoi"      // アダプターは作らない（案内だけ）
	ProviderBugyo     = "bugyo"      // アダプターは作らない（案内だけ）
)

// ProviderDef は 1 つのつなぎ先の決まり。
type ProviderDef struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// Kind は payroll（給与）/ accounting（会計）
	Kind string `json:"kind"`
	// Available が false なら、アダプターを作らない（公式の条件の確認待ち）
	Available bool `json:"available"`
	// Status は画面に出す状態の文（正直に書く）
	Status string `json:"status"`
	// AuthBase・TokenURL・RevokeURL・APIBase は既定の入口（試験では模擬サーバーに差し替える）
	AuthBase  string `json:"auth_base"`
	TokenURL  string `json:"token_url"`
	RevokeURL string `json:"revoke_url"`
	APIBase   string `json:"api_base"`
	// Scopes は最小限の権限
	Scopes string `json:"scopes"`
	// APIVersion は、この設定を作ったときに見ていた相手の仕様の版
	APIVersion string `json:"api_version"`
	// DocsURL は相手の開発者向けページ
	DocsURL string `json:"docs_url"`
	// Notes は、利用者が自分でしなければならないこと
	Notes []string `json:"notes"`
	// TokenLife は、トークンの寿命についての説明（相手の公開情報）
	TokenLife string `json:"token_life"`
}

// providers はつなぎ先の一覧。
var providers = []ProviderDef{
	{
		Code: ProviderFreeeHR, Name: "freee人事労務", Kind: "payroll", Available: true,
		Status:    "連携の準備（本物の接続は未確認）",
		AuthBase:  "https://accounts.secure.freee.co.jp/public_api/authorize",
		TokenURL:  "https://accounts.secure.freee.co.jp/public_api/token",
		RevokeURL: "https://accounts.secure.freee.co.jp/public_api/revoke",
		APIBase:   "https://api.freee.co.jp",
		Scopes:    "read write", APIVersion: "hr/v1（2026-09 時点）",
		DocsURL:   "https://developer.freee.co.jp/docs/hr/reference",
		TokenLife: "アクセストークンは 6 時間、リフレッシュトークンは 90 日。リフレッシュトークンは 1 回使うと失効し、そのつど新しいものに置き換わります。",
		Notes: []string{
			"freee の開発者サイトでアプリを作り、クライアント ID とシークレット、リダイレクト URI を用意してください（提供元では作れません）。",
			"無料の「開発用テスト事業所」で試してから、本番の事業所につないでください。",
			"社員番号を freee 側の従業員番号と一致させてください。",
		},
	},
	{
		Code: ProviderFreeeAcc, Name: "freee会計", Kind: "accounting", Available: true,
		Status:    "連携の準備（本物の接続は未確認）",
		AuthBase:  "https://accounts.secure.freee.co.jp/public_api/authorize",
		TokenURL:  "https://accounts.secure.freee.co.jp/public_api/token",
		RevokeURL: "https://accounts.secure.freee.co.jp/public_api/revoke",
		APIBase:   "https://api.freee.co.jp",
		Scopes:    "read write", APIVersion: "api/1（2026-09 時点）",
		DocsURL:   "https://developer.freee.co.jp/reference/accounting/reference",
		TokenLife: "アクセストークンは 6 時間、リフレッシュトークンは 90 日（1 回使うと失効します）。",
		Notes: []string{
			"freee の開発者サイトでアプリを作り、クライアント ID とシークレット、リダイレクト URI を用意してください。",
			"勘定科目・取引先・部門の名前は、対応表で必ず人が決めてください（相手側で自動で作られないようにするためです）。",
		},
	},
	{
		Code: ProviderMFAcc, Name: "マネーフォワード クラウド会計", Kind: "accounting", Available: true,
		Status:   "連携の準備（本物の接続は未確認）",
		AuthBase: "https://api.biz.moneyforward.com/authorize",
		TokenURL: "https://api.biz.moneyforward.com/token",
		APIBase:  "https://api.biz.moneyforward.com",
		Scopes:   "mfc/invoice/data.write", APIVersion: "（2026-09 時点・要確認）",
		DocsURL:   "https://biz.moneyforward.com/support/account/guide/others/ot09.html",
		TokenLife: "公開ページに記載を見つけられませんでした（相手の答えに従います）。",
		Notes: []string{
			"クラウド会計／確定申告の契約と、「全権管理」権限での「アプリポータル」の有効化・アプリ登録が要ります。",
			"認証は OAuth 2.0 だけで、API キーには対応していません。",
			"入口（認可・トークン・API）の正確な URL は、アプリ登録のときに相手の画面で確かめて、この設定に入れてください。",
		},
	},
	{
		Code: ProviderMFPayroll, Name: "マネーフォワード クラウド給与", Kind: "payroll", Available: false,
		Status:  "公式の条件の確認待ち（アダプターは作っていません）",
		DocsURL: "https://payroll.moneyforward.com/api/v2/document",
		Notes: []string{
			"クラウド給与の API は連携パートナー向けで、一般には開放されていません（接続元 IP の事前登録と、相手が発行する識別子が要ります）。",
			"いまは CSV でお渡しください（「サンプル CSV の見出しを読み込む」で会社ごとのひな型を作れます）。",
		},
	},
	{
		Code: ProviderYayoi, Name: "弥生給与 Next・弥生会計", Kind: "both", Available: false,
		Status:  "公式の条件の確認待ち（アダプターは作っていません）",
		DocsURL: "https://support.yayoi-kk.co.jp/",
		Notes: []string{
			"第三者が自由に使える公開の API が見つかりませんでした（勤怠は決まった連携先だけ、会計は銀行との個別の連携だけ）。",
			"いまは CSV でお渡しください。",
		},
	},
	{
		Code: ProviderBugyo, Name: "給与奉行クラウド・勘定奉行クラウド", Kind: "both", Available: false,
		Status:  "公式の条件の確認待ち（アダプターは作っていません）",
		DocsURL: "https://www.obc.co.jp/bugyo-cloud/apiservice",
		Notes: []string{
			"「奉行APIコネクトサービス」は契約制で、認証方式・エンドポイントが公開されていません（申し込みと初期費用が要ります）。",
			"いまは「汎用データ受入」の CSV でお渡しください。",
		},
	},
}

// Providers はつなぎ先の一覧を返す。
func Providers() []ProviderDef { return append([]ProviderDef(nil), providers...) }

// Provider はコードからつなぎ先を返す。
func Provider(code string) (ProviderDef, bool) {
	for _, p := range providers {
		if p.Code == code {
			return p, true
		}
	}
	return ProviderDef{}, false
}

// ProviderName はつなぎ先の名前（分からなければコードをそのまま）。
func ProviderName(code string) string {
	if p, ok := Provider(code); ok {
		return p.Name
	}
	return code
}

// PreparationNotice は、画面・説明に必ず添える文（本物の接続を確かめていないこと）。
const PreparationNotice = "連携の準備（本物の接続は未確認）。" +
	"相手のサービスの開発者登録とテスト環境の用意は、会社の方にしかできません。" +
	"提供元では、相手の公開された仕様に合わせた作りと、模擬のサーバーでの試験までを済ませています。"
