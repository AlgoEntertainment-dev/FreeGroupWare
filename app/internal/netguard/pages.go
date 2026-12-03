package netguard

import (
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
)

// 画面・API で返す識別子（画面側が分岐に使う）。
const (
	// CodeOutside は、許可していない接続元からの要求。
	CodeOutside = "outside_local_network"
	// CodeUnknownHost は、登録していない名前（Host）での要求。
	CodeUnknownHost = "unknown_host"
)

func isAPIPath(p string) bool { return p == "/api" || strings.HasPrefix(p, "/api/") }

type outsideData struct {
	IP        string
	At        string
	LinkLocal bool
	// LANOff は、管理者が社内 LAN への公開を止めた（この親機の中からだけ使える）ために断ったか。
	LANOff bool
}

type hostData struct {
	Host string
	At   string
}

// writeOutside は、許可していない接続元に、何をすればよいかを返す（画面は HTML・API は JSON）。
func (g *Guard) writeOutside(w http.ResponseWriter, r *http.Request, ip string, lanOff bool) {
	if isAPIPath(r.URL.Path) {
		remedy := "社外から使うときは、会社の VPN につないでから開き直してください。" +
			"VPN につないでいるのに使えないときは、管理者に「接続元 " + ip + "」と伝えてください。"
		if lanOff {
			remedy = "いまは、親機の中からだけ使える設定です。管理者にお問い合わせください（接続元 " + ip + "）。"
		}
		httpx.WriteError(w, r, &httpx.APIError{
			Status:  http.StatusForbidden,
			Code:    CodeOutside,
			Message: "この端末からは使えない設定です。",
			Remedy:  remedy,
		})
		return
	}
	a, _ := parseIP(ip)
	g.writePage(w, http.StatusForbidden, outsidePage, outsideData{
		IP: ip, At: g.now().Format("2006/01/02 15:04"), LinkLocal: a.IsValid() && a.IsLinkLocalUnicast(), LANOff: lanOff,
	})
}

// writeUnknownHost は、登録していない名前で開いた人に、何をすればよいかを返す（画面は HTML・API は JSON）。
//
// 親機の名前やアドレスは書かない（DNS リバインディングを試す相手に、親機のことを教えないため）。
func (g *Guard) writeUnknownHost(w http.ResponseWriter, r *http.Request, host string) {
	if isAPIPath(r.URL.Path) {
		httpx.WriteError(w, r, &httpx.APIError{
			Status:  http.StatusMisdirectedRequest,
			Code:    CodeUnknownHost,
			Message: "この名前（" + host + "）では開けません。",
			Remedy:  "管理者から案内されたアドレスで開き直してください。管理者は「接続設定」の「使ってよい名前」に登録できます。",
		})
		return
	}
	g.writePage(w, http.StatusMisdirectedRequest, unknownHostPage, hostData{Host: host, At: g.now().Format("2006/01/02 15:04")})
}

func (g *Guard) writePage(w http.ResponseWriter, status int, t *template.Template, data any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := t.Execute(w, data); err != nil {
		slog.Error("接続を断った案内の画面を表示できませんでした", "error", err)
	}
}

// 画面は外部のファイル・スクリプトを読まない（防御の見出しの CSP のまま表示できる）。
const pageStyle = `<style>
  body{margin:0;font-family:"Yu Gothic UI","Hiragino Sans","Meiryo",sans-serif;font-size:16px;line-height:1.8;color:#222;background:#f4f6f5}
  main{max-width:40rem;margin:6vh auto;padding:24px 28px;background:#fff;border:1px solid #d8dfdb;border-radius:12px}
  h1{font-size:1.4rem;margin:0 0 12px}
  h2{font-size:1.05rem;margin:22px 0 6px;padding-top:12px;border-top:1px solid #e4e9e6}
  .box{display:inline-block;margin:4px 0;padding:4px 12px;border-radius:8px;background:#f2f4f3;border:1px solid #c9d2cd;font-size:1.15rem;font-weight:700;word-break:break-all}
  .hint{padding:10px 12px;border-radius:8px;background:#fff4d6;border:1px solid #e0b84a}
  ol,ul{padding-left:1.3em;margin:6px 0}
  small{color:#555}
</style>`

var outsidePage = template.Must(template.New("outside").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>この端末からは使えない設定です</title>
` + pageStyle + `</head>
<body><main>
<h1>この端末からは使えない設定です</h1>
{{if .LANOff}}<p>この親機は、いま、親機の中からだけ使える設定になっています（管理者が、社内 LAN への公開を止めています）。</p>
{{else}}<p>この親機は、社内のネットワークと、管理者が許可した VPN からの接続だけを受け付けています。いまの接続元は、そのどちらにも入っていません。</p>
{{end}}<p>この端末の接続元：<br><span class="box">{{.IP}}</span><br><small>表示した日時：{{.At}}</small></p>
{{if .LinkLocal}}<p class="hint">親機の名前で開いたときに、この形の接続元（fe80: で始まる番号）になることがあります。管理者から案内された、http://192.168.1.20:8765 のような数字のアドレスで開き直してください。</p>{{end}}
<h2>社員の方へ</h2>
<ol>
{{if not .LANOff}}<li>社外や別の事務所から使うときは、先に会社の VPN につないでから、この画面を開き直してください。</li>
{{end}}<li>{{if .LANOff}}この画面が出たら、{{else}}VPN につないでいるのにこの画面が出るときは、{{end}}管理者に次の 3 つを伝えてください。
<ul><li>「この端末からは使えない設定です」と出たこと</li><li>接続元：{{.IP}}</li><li>表示した日時：{{.At}}</li></ul></li>
</ol>
<h2>管理者の方へ</h2>
{{if .LANOff}}<p>親機で「設定」→「接続設定」を開き、「公開範囲」を社内 LAN に戻すと、ふたたび子機・VPN から使えます（ログインと権限の確かめはそのままです）。</p>
{{else}}<p>親機で「設定」→「接続設定」を開き、「VPN の接続元」に、この接続元を含む VPN の範囲を登録すると、ログインの画面を開けるようになります（登録しても、ログインと権限の確かめはそのままです）。心当たりのない接続元は登録しないでください。</p>
{{end}}</main></body></html>
`))

var unknownHostPage = template.Must(template.New("host").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>この名前では開けません</title>
` + pageStyle + `</head>
<body><main>
<h1>この名前では開けません</h1>
<p>開こうとした名前：<br><span class="box">{{.Host}}</span><br><small>表示した日時：{{.At}}</small></p>
<p>この親機は、安全のため、数字のアドレス（IP アドレス）と、登録された名前でだけ開けるようにしています。</p>
<h2>社員の方へ</h2>
<p>管理者から案内されたアドレス（例：http://192.168.1.20:8765）で開き直してください。ブックマークから開いたときは、ブックマークのアドレスが古い場合があります。</p>
<h2>管理者の方へ</h2>
<p>この名前で開けるようにするには、親機で「設定」→「接続設定」を開き、「使ってよい名前」に上の名前を登録してください。心当たりのない名前は登録しないでください（別のサイトから、この親機を操作されるおそれがあります）。</p>
</main></body></html>
`))
