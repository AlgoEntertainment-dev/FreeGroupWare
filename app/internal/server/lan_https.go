package server

// 社内 LAN の HTTPS（親機の中だけの認証局）: 入口の決まりと、「接続設定」の画面の API。
//
//	GET  /api/network/https                  状態（使うか・いま HTTPS か・認証局の指紋と期限・サーバーの証明書の名前と期限・https の URL）
//	PUT  /api/network/https                  使うかを保存する（次の起動から。社内 LAN へ公開しているときだけ効く）
//	GET  /api/network/https/ca-certificate   親機の認証局の公開の証明書（.cer。子機の「信頼されたルート証明機関」に入れる。秘密鍵は入らない）
//	POST /api/network/https/regenerate-ca    認証局を作り直す（前のものは使えなくなる。子機に入れ直してもらう）
//
// 入口の決まり（lanTLSGate）: TLS で届いた要求は Cookie に Secure を付ける。この端末（ループバック）からの平文はそのまま
// （親機の画面・はじめての設定を使えなくしない）。社内 LAN からの平文は、業務の画面・API を出さず、https の同じ場所を案内するだけ。
// 接続元・名前（netguard）・Origin・CSRF の確かめは、HTTPS でもこれまでどおり。HSTS は付けない（証明書を入れていない子機が開けなくなるため）。

import (
	"database/sql"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/config"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/lantls"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
)

const settingNetworkHTTPS = "network.https_enabled"

// LANTLS は、社内 LAN の HTTPS の状態（起動の組み立て〈cmd/gyomu〉が、server.New のあとで中身を入れる）。
type LANTLS struct {
	// Store は認証局の置き場（業務データの場所の lan-https）。HTTPS を使っていないときも、公開の証明書を先に子機へ配るために使う
	Store lantls.Store
	// DisplayName は製品の表示名（認証局の名前に入れる。会社名・人名は入れない）
	DisplayName string
	// Manager は、動いているサーバーの証明書（HTTPS を使っていない・用意できなかったときは nil）
	Manager *lantls.Manager
	// Active は、いま社内 LAN の待ち受けを HTTPS にしていること
	Active bool
	// Problem は、HTTPS を使うと決めているのに用意できなかった理由（社内 LAN からの平文の要求には、案内だけを返す）
	Problem string

	// mu は、認証局を作る・作り直すことを 1 つずつにする
	mu sync.Mutex
}

// LANNames は、サーバーの証明書と、認証局の名前の制約に入れる名前（親機の名前と、管理者が登録した使ってよい名前）。
func LANNames(g *netguard.Guard) []string {
	if g == nil {
		return nil
	}
	return append(g.MachineNames(), g.HostNames()...)
}

// LANIPs は、サーバーの証明書に入れるアドレス（社内 LAN と、親機が入っている VPN のアドレス）。
func LANIPs(port int) []net.IP {
	lan, _ := netguard.ConnectionURLs(port)
	vpn, _ := netguard.VPNConnectionURLs(port)
	var out []net.IP
	for _, it := range append(lan, vpn...) {
		if ip := net.ParseIP(it.IP); ip != nil {
			out = append(out, ip)
		}
	}
	return out
}

func (s *Server) lanTLSActive() bool { return s.lanTLS != nil && s.lanTLS.Active }

// lanTLSGate は、社内 LAN の HTTPS を使うとき（社内 LAN へ公開していて、HTTPS を使うと決めている）の入口。
func (s *Server) lanTLSGate(next http.Handler) http.Handler {
	if s.lanTLS == nil || !s.cfg.LANHTTPS() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.TLS != nil:
			// Origin の確かめは、これまでどおり Host と比べる
			next.ServeHTTP(w, r.WithContext(httpx.WithPolicy(r.Context(), httpx.Policy{SecureCookies: true})))
		case isLoopbackRemote(r):
			next.ServeHTTP(w, r)
		default:
			writeHTTPSRequired(w, r, s.cfg.Brand.DisplayName)
		}
	})
}

// isLoopbackRemote は、この端末（親機）からの接続かを返す（接続元のアドレスだけで決める。見出しは信じない）。
func isLoopbackRemote(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

var httpsRequiredPage = template.Must(template.New("https").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Product}}：https で開いてください</title>
<style>body{font-family:system-ui,sans-serif;max-width:40rem;margin:3rem auto;padding:0 1rem;line-height:1.7;color:#222}
a{font-size:1.1rem}.note{background:#fff7e6;border:1px solid #f0c36d;padding:.8rem 1rem;border-radius:6px}</style></head>
<body><h1>{{.Product}}は https で開きます</h1>
<p>この親機は、社内 LAN からの接続を暗号化（HTTPS）しています。次のアドレスで開き直してください。</p>
<p><a href="{{.URL}}">{{.URL}}</a></p>
<p class="note">「この接続ではプライバシーが保護されません」などの警告が出たときは、<strong>先へ進まずに</strong>、会社の管理者に連絡してください。
この端末に、親機の認証局の証明書を入れる必要があります（管理者が「接続設定」の画面から取り出して配ります）。</p>
</body></html>
`))

// writeHTTPSRequired は、社内 LAN からの平文の要求に、https の同じ場所を案内するだけの答えを返す（業務の画面・API は出さない）。
// Host は、接続元・名前の確かめ（netguard）を通ったものだけが届く。
func writeHTTPSRequired(w http.ResponseWriter, r *http.Request, product string) {
	target := "https://" + r.Host + r.URL.RequestURI()
	if strings.HasPrefix(r.URL.Path, "/api/") || r.Method != http.MethodGet {
		httpx.WriteError(w, r, &httpx.APIError{Status: http.StatusForbidden, Code: "https_required",
			Message: "社内 LAN からは https で開いてください（" + target + "）。",
			Remedy:  "証明書の警告が出るときは、先へ進まずに、会社の管理者に連絡してください（親機の認証局の証明書を、この端末に入れる必要があります）。"})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = httpsRequiredPage.Execute(w, map[string]string{"Product": product, "URL": target})
}

// lanCAView は、画面に出す認証局（公開の情報だけ。秘密鍵は出さない）。
type lanCAView struct {
	Fingerprint string    `json:"fingerprint_sha256"`
	Subject     string    `json:"subject"`
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
}

func caView(ca *lantls.CA) *lanCAView {
	if ca == nil {
		return nil
	}
	return &lanCAView{Fingerprint: ca.Fingerprint(), Subject: ca.Cert.Subject.CommonName, NotBefore: ca.Cert.NotBefore, NotAfter: ca.Cert.NotAfter}
}

// currentLANCA は、いまの認証局を返す（動いていれば動いているもの。動いていなければ置き場から読むだけで、作らない）。
func (s *Server) currentLANCA() (*lantls.CA, error) {
	if s.lanTLS == nil {
		return nil, nil
	}
	if s.lanTLS.Manager != nil {
		return s.lanTLS.Manager.CA(), nil
	}
	return s.lanTLS.Store.Load()
}

func (s *Server) handleGetLANHTTPS(w http.ResponseWriter, r *http.Request) error {
	saved, err := netSettingValue(r.Context(), s.db.Read(), settingNetworkHTTPS)
	if err != nil {
		return err
	}
	port := s.cfg.Network.Port
	out := map[string]any{
		"available":        s.lanTLS != nil,
		"enabled":          s.cfg.Network.HTTPSEnabled,
		"saved":            saved,
		"expose_lan":       s.cfg.Network.Expose == config.ExposeLAN,
		"active":           s.lanTLSActive(),
		"restart_required": saved != "" && (saved == "true") != s.cfg.Network.HTTPSEnabled,
		"port":             port,
		"local_url":        fmt.Sprintf("http://localhost:%d", port),
		"hsts":             false,
	}
	urls := []string{}
	for _, ip := range LANIPs(port) {
		urls = append(urls, "https://"+net.JoinHostPort(ip.String(), strconv.Itoa(port)))
	}
	out["https_urls"] = urls
	if s.lanTLS != nil {
		if s.lanTLS.Problem != "" {
			out["problem"] = s.lanTLS.Problem
		}
		ca, err := s.currentLANCA()
		switch {
		case err != nil:
			out["ca_problem"] = "置いてある認証局を、この PC では開けません（別の PC から移した・Windows を入れ直した可能性があります）。作り直してください。"
		case ca != nil:
			out["ca"] = caView(ca)
		}
		if s.lanTLS.Manager != nil {
			out["server_certificate"] = s.lanTLS.Manager.Issued()
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

type updateLANHTTPSRequest struct {
	Enabled *bool `json:"enabled"`
}

// handleUpdateLANHTTPS は、社内 LAN の HTTPS を使うかを保存する（待ち受けは起動のときに決まるため、次の起動から効く）。
func (s *Server) handleUpdateLANHTTPS(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req updateLANHTTPSRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Enabled == nil {
		return httpx.BadRequest("enabled（使うか）を指定してください。", "true か false を送ってください。")
	}
	value := strconv.FormatBool(*req.Enabled)
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		before, err := netSettingValue(ctx, tx, settingNetworkHTTPS)
		if err != nil {
			return err
		}
		if err := putNetSetting(ctx, tx, settingNetworkHTTPS, value); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionNetworkUpdate
		e.TargetType = "app_setting"
		e.Summary = "社内 LAN の HTTPS を使わないことにしました（次の起動から）"
		if *req.Enabled {
			e.Summary = "社内 LAN の HTTPS を使うことにしました（次の起動から）"
		}
		e.Detail = map[string]any{"setting": settingNetworkHTTPS, "before": before, "after": value}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	restart := *req.Enabled != s.cfg.Network.HTTPSEnabled
	msg := "保存しました。"
	switch {
	case restart:
		msg += "アプリを起動し直すと効きます。"
	case *req.Enabled && s.cfg.Network.Expose != config.ExposeLAN:
		msg += "社内 LAN へ公開したときに効きます（この端末の http://localhost はそのままです）。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "saved": value, "restart_required": restart, "message": msg})
	return nil
}

// handleDownloadLANCA は、親機の認証局の公開の証明書（DER の .cer）を返す。まだ無ければ作る（HTTPS を始める前に子機へ配れるように）。
// 秘密鍵は、どの経路からも出さない。
func (s *Server) handleDownloadLANCA(w http.ResponseWriter, r *http.Request) error {
	if s.lanTLS == nil {
		return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "lan_https_unavailable", Message: "社内 LAN の HTTPS は、この起動では使えません。"}
	}
	ca, created, err := s.ensureLANCA(time.Now())
	if err != nil {
		return err
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = "lan_https_ca"
	e.Summary = "社内 LAN の HTTPS の、親機の認証局の公開の証明書を取り出しました（指紋 " + ca.Fingerprint() + "）"
	if created {
		e.Summary = "社内 LAN の HTTPS の、親機の認証局を作り、公開の証明書を取り出しました（指紋 " + ca.Fingerprint() + "）"
	}
	e.Detail = map[string]any{"fingerprint_sha256": ca.Fingerprint(), "created": created}
	audit.Record(r.Context(), s.db.Write(), e)

	h := w.Header()
	h.Set("Content-Type", "application/pkix-cert")
	h.Set("Content-Length", strconv.Itoa(len(ca.DER)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", contentDisposition(s.cfg.Brand.DisplayName+"-親機の認証局.cer"))
	_, _ = w.Write(ca.DER)
	return nil
}

// ensureLANCA は、動いている認証局を返す。動いていなければ置き場から読み、無い・開けないときは作る（作ったら true）。
func (s *Server) ensureLANCA(now time.Time) (*lantls.CA, bool, error) {
	lt := s.lanTLS
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.Manager != nil {
		return lt.Manager.CA(), false, nil
	}
	ca, created, reason, err := lt.Store.Ensure(lt.DisplayName, LANNames(s.guard), now)
	if err != nil {
		return nil, false, fmt.Errorf("社内 LAN の HTTPS の認証局を用意できません: %w", err)
	}
	if created {
		slog.Info("社内 LAN の HTTPS の認証局を用意しました", "reason", reason, "fingerprint", ca.Fingerprint())
	}
	return ca, created, nil
}

// handleRegenerateLANCA は、認証局を作り直す（前のものは使えなくなる。すでに入れた子機には、入れ直してもらう）。
func (s *Server) handleRegenerateLANCA(w http.ResponseWriter, r *http.Request) error {
	if s.lanTLS == nil {
		return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "lan_https_unavailable", Message: "社内 LAN の HTTPS は、この起動では使えません。"}
	}
	ctx := r.Context()
	lt := s.lanTLS
	lt.mu.Lock()
	var before string
	if old, err := s.currentLANCA(); err == nil && old != nil {
		before = old.Fingerprint()
	}
	names := LANNames(s.guard)
	ca, err := lt.Store.Regenerate(lt.DisplayName, names, time.Now())
	if err == nil && lt.Manager != nil {
		lt.Manager.SetCA(ca)
		_, err = lt.Manager.Update(LANIPs(s.cfg.Network.Port), names)
	}
	lt.mu.Unlock()
	if err != nil {
		return fmt.Errorf("認証局を作り直せません: %w", err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionNetworkUpdate
	e.TargetType = "lan_https_ca"
	e.Summary = "社内 LAN の HTTPS の認証局を作り直しました（新しい指紋 " + ca.Fingerprint() + "。子機に入れ直してください）"
	e.Detail = map[string]any{"before": before, "after": ca.Fingerprint(), "active": lt.Active}
	audit.Record(ctx, s.db.Write(), e)
	_, _ = notify.Create(ctx, s.db.Write(), notify.New{
		Kind: notify.KindSystem, Severity: notify.SeverityWarn,
		Title: "社内 LAN の HTTPS の認証局を作り直しました（子機に入れ直してください）",
		Body: "前の認証局は使えなくなりました。「接続設定」の「社内 LAN の HTTPS」から新しい公開の証明書を取り出し、子機に入れ直してください" +
			"（入れる前に、指紋が画面と同じかを見比べてください。新しい指紋: " + ca.Fingerprint() + "）。",
		LinkPath: "/settings/network", SourceModule: "network", RoleCodes: []string{rbac.RoleCodeAdmin},
	})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "ca": caView(ca),
		"message": "認証局を作り直しました。子機に、新しい公開の証明書を入れ直してください（前のものを入れた子機は、入れ直すまで HTTPS で開けません）。"})
	return nil
}
