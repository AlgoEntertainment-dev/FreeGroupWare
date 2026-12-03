package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/config"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/winenv"
)

// ---------------------------------------------------------------------------
// 接続設定（社内 LAN への公開・VPN の接続元・使ってよい名前・Windows ファイアウォール）
//
// 方針
//   - VPN の接続元の範囲・使ってよい名前の変更は、すぐに効く（再起動はいらない）
//   - 待ち受ける場所（公開範囲）は起動のときに決まる。画面で「社内LAN」にしたら起動し直す。
//     「この端末のみ」に戻したときは、再起動を待たずに、親機自身からの接続だけを受け付ける
//   - 範囲・名前を登録しても、ログイン・使える機能・部署の範囲・承認の権限の確かめは、そのまま（入口の絞り込みだけ）
//   - どの変更も操作履歴に残す
// ---------------------------------------------------------------------------

// app_setting のキー
const (
	settingNetworkExpose   = "network.expose"
	settingNetworkLANAck   = "network.lan_acknowledged"
	settingVPNSources      = "network.vpn_sources"
	settingAllowedHosts    = "network.allowed_hosts"
	settingFirewallRule    = "os.firewall_rule_name"
	settingFirewallRemotes = "os.firewall_remote_ips"
)

// sourceItem は VPN の接続元の範囲 1 つ分（保存・画面とのやりとりの形）。
type sourceItem struct {
	CIDR  string `json:"cidr"`
	Label string `json:"label"`
}

// hostItem は使ってよい名前 1 つ分。
type hostItem struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// storedSources・storedHosts は app_setting に JSON で置く形。Rev は保存するたびに 1 増やす
// （ほかの管理者の変更を、読んだ後に黙って上書きしないため）。
type storedSources struct {
	Rev   int          `json:"rev"`
	Items []sourceItem `json:"items"`
}

type storedHosts struct {
	Rev   int        `json:"rev"`
	Items []hostItem `json:"items"`
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type execQueryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// netSettingValue は app_setting の値を読む（無ければ空）。
func netSettingValue(ctx context.Context, q rowQueryer, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// putNetSetting は app_setting に値を置く（無ければ作る）。
func putNetSetting(ctx context.Context, q execQueryer, key, value string) error {
	_, err := q.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, timeutil.NowString())
	return err
}

func readVPNSources(ctx context.Context, q rowQueryer) (storedSources, error) {
	var st storedSources
	raw, err := netSettingValue(ctx, q, settingVPNSources)
	if err != nil || raw == "" {
		return st, err
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return storedSources{}, fmt.Errorf("VPN の接続元の範囲の保存の形が正しくありません: %w", err)
	}
	return st, nil
}

func readAllowedHosts(ctx context.Context, q rowQueryer) (storedHosts, error) {
	var st storedHosts
	raw, err := netSettingValue(ctx, q, settingAllowedHosts)
	if err != nil || raw == "" {
		return st, err
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return storedHosts{}, fmt.Errorf("使ってよい名前の保存の形が正しくありません: %w", err)
	}
	return st, nil
}

// validSources は、保存してある範囲を、いまの決まりで確かめ直す（合わない行は使わずに、ログに残す）。
func validSources(items []sourceItem) []netguard.Source {
	out := make([]netguard.Source, 0, len(items))
	for _, it := range items {
		p, err := netguard.ParseSource(it.CIDR)
		if err != nil {
			slog.Warn("保存してある VPN の接続元の範囲が、いまの決まりに合わないため使いません", "cidr", it.CIDR, "reason", err.Error())
			continue
		}
		out = append(out, netguard.Source{Prefix: p, Label: it.Label})
	}
	return out
}

// validHosts は、保存してある名前を、いまの決まりで確かめ直す。
func validHosts(items []hostItem) []hostItem {
	out := make([]hostItem, 0, len(items))
	for _, it := range items {
		name, err := netguard.ParseHostName(it.Name)
		if err != nil {
			slog.Warn("保存してある使ってよい名前が、いまの決まりに合わないため使いません", "name", it.Name, "reason", err.Error())
			continue
		}
		out = append(out, hostItem{Name: name, Label: it.Label})
	}
	return out
}

func hostNames(items []hostItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}
	return out
}

// loadNetworkSettings は、保存してある VPN の接続元の範囲と使ってよい名前を、接続元の確かめ（guard）に入れる（起動のとき）。
//
// 読めないときは入れずに続ける（入口が広がる方には倒さない）。管理者は画面で確かめて保存し直せる。
func (s *Server) loadNetworkSettings(ctx context.Context) {
	if st, err := readVPNSources(ctx, s.db.Read()); err != nil {
		slog.Warn("VPN の接続元の範囲を読めませんでした（登録した範囲からの接続は、画面で保存し直すまで断ります）", "error", err)
	} else {
		s.guard.SetSources(validSources(st.Items))
	}
	if st, err := readAllowedHosts(ctx, s.db.Read()); err != nil {
		slog.Warn("使ってよい名前を読めませんでした（登録した名前での接続は、画面で保存し直すまで断ります）", "error", err)
	} else {
		s.guard.SetHostNames(hostNames(validHosts(st.Items)))
	}
}

// networkWarnings は、社内 LAN へ公開する前に必ず読ませる注意書き。
var networkWarnings = []string{
	"社内LANへ公開すると、同じネットワークにつながっている端末と、管理者が許可した VPN の範囲から、ログインの画面を開けるようになります（使うにはログインが必要です）。",
	"通信は暗号化されていません（HTTP）。無線LANの安全性を確認してください。社外・別の事務所からは、必ず会社の VPN を通して使ってください。",
	"ルーターのポート開放で、インターネットへ公開しないでください。",
	"親機のIPアドレスが変わると子機からつながらなくなります。固定IPまたはDHCP予約をおすすめします。",
}

// networkWarningHTTPS は、社内 LAN の HTTPS を使っているときの、暗号化についての注意書き（networkWarnings の 2 つめの代わり）。
const networkWarningHTTPS = "通信は暗号化されています（HTTPS。親機の中の認証局）。子機には、親機の認証局の公開の証明書を入れてください。証明書の警告が出たら、先へ進まずに管理者が確かめてください。社外・別の事務所からは、必ず会社の VPN を通して使ってください。"

// withHTTPS は、子機に案内するアドレスを https にする。
func withHTTPS(in []netguard.Interface) []netguard.Interface {
	out := make([]netguard.Interface, len(in))
	for i, it := range in {
		it.URL = "https://" + strings.TrimPrefix(it.URL, "http://")
		out[i] = it
	}
	return out
}

type sourceView struct {
	CIDR  string `json:"cidr"`
	Label string `json:"label"`
	// OverlapsLAN は、社内 LAN の範囲と重なるか（重なる部分は、登録しなくても受け付けている）。
	OverlapsLAN bool `json:"overlaps_lan"`
}

func (s *Server) handleGetNetwork(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	urls, err := netguard.ConnectionURLs(s.cfg.Network.Port)
	if err != nil {
		return err
	}
	if urls == nil {
		urls = []netguard.Interface{}
	}
	warnings := networkWarnings
	if s.lanTLSActive() {
		// 社内 LAN の HTTPS を使っているとき: 子機に案内するアドレスは https（この端末の http://localhost はそのまま）
		urls = withHTTPS(urls)
		warnings = append([]string{networkWarnings[0], networkWarningHTTPS}, networkWarnings[2:]...)
	}
	out := map[string]any{
		"expose":                   s.cfg.Network.Expose,
		"port":                     s.cfg.Network.Port,
		"restrict_to_local_subnet": s.cfg.Network.RestrictToLocalSubnet,
		"local_url":                fmt.Sprintf("http://localhost:%d", s.cfg.Network.Port),
		"lan_urls":                 urls,
		"lan_https":                s.lanTLSActive(),
		"platform":                 s.osenv.Platform(),
		// 画面に表示する注意書き。設定変更の前に必ず読ませる。
		"warnings": warnings,
	}
	saved, err := netSettingValue(ctx, s.db.Read(), settingNetworkExpose)
	if err != nil {
		return err
	}
	sources, err := readVPNSources(ctx, s.db.Read())
	if err != nil {
		return err
	}
	hosts, err := readAllowedHosts(ctx, s.db.Read())
	if err != nil {
		return err
	}
	vpnURLs, err := netguard.VPNConnectionURLs(s.cfg.Network.Port)
	if err != nil || vpnURLs == nil {
		vpnURLs = []netguard.Interface{}
	}
	if s.lanTLSActive() {
		vpnURLs = withHTTPS(vpnURLs)
	}

	views := []sourceView{}
	for _, src := range s.guard.Sources() {
		views = append(views, sourceView{CIDR: src.Prefix.String(), Label: src.Label, OverlapsLAN: s.guard.OverlapsLocal(src.Prefix)})
	}
	hostList := validHosts(hosts.Items)

	remote := netguard.RemoteIP(r)
	kind, _ := s.guard.Check(remote)

	ruleName := s.cfg.Brand.OSObjectName("")
	firewallOK, _ := s.osenv.FirewallRuleExists(ctx, ruleName)
	spec := s.firewallSpec()
	wanted := winenv.RemoteIPValue(spec.VPNRanges)
	// 規則にいま入っている受け付ける接続元。Windows から読めればその値（管理者が画面のコマンドで直したときも正しく出す）、
	// 読めなければ、アプリが最後に設定した値を使う
	current, _ := netSettingValue(ctx, s.db.Read(), settingFirewallRemotes)
	needsUpdate := firewallOK && current != wanted
	currentRead := false
	if firewallOK {
		if lists, err := s.osenv.FirewallRuleRemoteIPs(ctx, ruleName); err == nil && len(lists) > 0 {
			currentRead = true
			current = strings.Join(winenv.NormalizeRemoteIPs(lists[0]), ",")
			needsUpdate = false
			for _, l := range lists { // 同じ名前の規則が 2 つ以上あれば、どれも合っていること
				if !winenv.SameRemoteIPs(l, winenv.FirewallRemoteIPs(spec.VPNRanges)) {
					needsUpdate = true
				}
			}
		}
	}
	manual := winenv.FirewallCommand(spec)
	if firewallOK {
		manual = winenv.FirewallUpdateCommand(spec)
	}

	out["expose_saved"] = saved
	out["expose_source"] = s.cfg.Network.ExposeSource
	out["lan_off_now"] = s.guard.LoopbackOnly()
	out["restart_required"] = saved != "" && saved != s.cfg.Network.Expose && s.cfg.Network.ExposeSource != config.ExposeFromEnv
	out["client_ip"] = netguard.DisplayIP(remote)
	out["client_kind"] = kind
	out["allowed_ranges"] = s.guard.Ranges()
	out["vpn_sources"] = views
	out["vpn_sources_rev"] = sources.Rev
	out["allowed_hosts"] = hostList
	out["allowed_hosts_rev"] = hosts.Rev
	out["machine_names"] = s.guard.MachineNames()
	out["vpn_urls"] = vpnURLs
	out["recent_rejections"] = s.guard.RecentRejections(20)
	out["firewall_configured"] = firewallOK
	out["firewall_rule_name"] = ruleName
	out["firewall_remote_ips"] = wanted
	out["firewall_remote_applied"] = current
	out["firewall_remote_read"] = currentRead
	// 規則はあるが、受け付ける接続元がいまの範囲と違う（範囲を変えた・導入のときに作った規則・コマンドで直す前）
	out["firewall_needs_update"] = needsUpdate
	out["firewall_command"] = s.osenv.Supported() && !firewallOK
	out["manual_firewall_command"] = manual
	out["manual_firewall_remove_command"] = winenv.FirewallRemoveCommand(ruleName)
	out["is_elevated"] = s.osenv.IsElevated()
	out["limits"] = map[string]int{
		"max_sources":   netguard.MaxSources,
		"min_ipv4_bits": netguard.MinIPv4Bits,
		"min_ipv6_bits": netguard.MinIPv6Bits,
		"max_hosts":     netguard.MaxHosts,
		"max_label":     netguard.MaxLabelRunes,
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

type updateNetworkRequest struct {
	Expose string `json:"expose"`
	// Acknowledged は危険性の説明を読んだことの確認。
	Acknowledged bool `json:"acknowledged"`
}

// handleUpdateNetwork は社内LAN公開の設定を変更する。
//
// 保存した値は、次の起動から待ち受けに使う（稼働中に待ち受けアドレスを変えると、接続中の利用者が切断されるため）。
// 優先順位は 環境変数 GYOMU_EXPOSE ＞ この画面で保存した値 ＞ config.yaml ＞ 既定値（config.ApplyAdminExpose）。
// 社内 LAN へ公開して動いている間に「この端末のみ」を保存したら、再起動を待たずに、親機以外からの接続を断る。
func (s *Server) handleUpdateNetwork(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req updateNetworkRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	switch req.Expose {
	case config.ExposeLocalhost, config.ExposeLAN:
	default:
		return httpx.BadRequest("公開範囲の指定が正しくありません。", "「この端末のみ」または「社内LAN」を選んでください。")
	}
	// 公開へ切り替えるときは、危険性の確認を必須にする
	if req.Expose == config.ExposeLAN && !req.Acknowledged {
		return httpx.UnprocessableEntity("社内LANへ公開する前に、注意事項の確認が必要です。").
			WithField("acknowledged", "注意事項をお読みのうえ、チェックを入れてください。")
	}
	if s.cfg.Network.ExposeSource == config.ExposeFromEnv {
		return &httpx.APIError{
			Status:  http.StatusConflict,
			Code:    "expose_fixed_by_env",
			Message: "公開範囲は、親機の環境変数 GYOMU_EXPOSE で決まっているため、この画面では変えられません。",
			Remedy:  "変えるときは、親機の環境変数 GYOMU_EXPOSE を消すか変えてから、アプリを起動し直してください。",
		}
	}

	before, err := netSettingValue(ctx, s.db.Read(), settingNetworkExpose)
	if err != nil {
		return err
	}
	running := s.cfg.Network.Expose
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := putNetSetting(ctx, tx, settingNetworkExpose, req.Expose); err != nil {
			return err
		}
		if err := putNetSetting(ctx, tx, settingNetworkLANAck, fmt.Sprintf("%t", req.Acknowledged)); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionNetworkUpdate
		e.TargetType = "app_setting"
		e.Summary = fmt.Sprintf("接続の公開範囲を「%s」に変更しました", exposeLabel(req.Expose))
		e.Detail = map[string]any{"setting": settingNetworkExpose, "before": before, "after": req.Expose, "running": running}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	// 社内 LAN へ公開して動いているときは、止める・戻すをすぐに効かせる（待ち受けの変更は起動し直したあと）
	if running == config.ExposeLAN {
		s.guard.SetLoopbackOnly(req.Expose != config.ExposeLAN)
	}

	var msg string
	switch {
	case req.Expose == running && running == config.ExposeLAN:
		msg = "保存しました。社内LANの子機と、許可した VPN の範囲からの接続を受け付けています。"
	case req.Expose == running:
		msg = "保存しました。この親機からだけ使える設定のままです。"
	case req.Expose == config.ExposeLAN:
		msg = "保存しました。親機のアプリを起動し直すと、社内LANの子機（と、許可した VPN の範囲）からつなげるようになります。起動し直すまでは、この親機からだけ使えます。"
	default:
		msg = "保存しました。いまから、この親機以外からの接続を断ります（子機・VPN で開いている画面は、次の操作からつながらなくなります）。親機のアプリを次に起動したときから、待ち受けもこの親機だけになります。"
	}
	resp := map[string]any{
		"ok":               true,
		"restart_required": req.Expose != running,
		"lan_off_now":      s.guard.LoopbackOnly(),
		"message":          msg,
	}
	// 公開をやめたら、ファイアウォールの規則も消す（できるときだけ。できなければ、実行してもらうコマンドを返す）
	if req.Expose == config.ExposeLocalhost {
		if fw := s.removeFirewallIfAny(ctx, r); fw != nil {
			resp["firewall"] = fw
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
	return nil
}

func exposeLabel(expose string) string {
	if expose == config.ExposeLAN {
		return "社内LAN"
	}
	return "この端末のみ"
}

type updateVPNSourcesRequest struct {
	Items []sourceItem `json:"items"`
	// Rev は、画面が読んだときの版（vpn_sources_rev）。いまの版と違えば、ほかの管理者が先に変えている
	Rev int `json:"rev"`
}

// handleUpdateVPNSources は、VPN の接続元の範囲（一覧まるごと）を保存し、すぐに効かせる。
func (s *Server) handleUpdateVPNSources(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req updateVPNSourcesRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in := make([]netguard.SourceInput, len(req.Items))
	for i, it := range req.Items {
		in[i] = netguard.SourceInput{CIDR: it.CIDR, Label: it.Label}
	}
	list, errs := netguard.ValidateSources(in)
	if len(errs) > 0 {
		return listFieldErrors("VPN の接続元の範囲に、直すところがあります。", errs)
	}
	items := make([]sourceItem, len(list))
	for i, src := range list {
		items[i] = sourceItem{CIDR: src.Prefix.String(), Label: src.Label}
	}

	var rev int
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := readVPNSources(ctx, tx)
		if err != nil {
			return err
		}
		if cur.Rev != req.Rev {
			return networkConflict()
		}
		rev = cur.Rev + 1
		raw, err := json.Marshal(storedSources{Rev: rev, Items: items})
		if err != nil {
			return err
		}
		if err := putNetSetting(ctx, tx, settingVPNSources, string(raw)); err != nil {
			return err
		}
		added, removed := diffKeys(sourceKeys(cur.Items), sourceKeys(items))
		e := auditEntryBase(r)
		e.Action = audit.ActionNetworkUpdate
		e.TargetType = "app_setting"
		e.Summary = fmt.Sprintf("VPN の接続元の範囲を変更しました（追加 %d 件・外した %d 件。登録は %d 件）", len(added), len(removed), len(items))
		e.Detail = map[string]any{"setting": settingVPNSources, "added": added, "removed": removed, "after": items}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	// すぐに効かせる（再起動はいらない）。あわせて親機のネットワークも読み直す
	s.guard.SetSources(list)
	if err := s.guard.Refresh(); err != nil {
		slog.Warn("親機のネットワークを読み直せませんでした（前の範囲のまま続けます）", "error", err)
	}

	msg := "保存しました。すぐに効きます（起動し直す必要はありません）。登録した範囲から来た人も、ログインが必要です。"
	if s.cfg.Network.Expose != config.ExposeLAN {
		msg = "保存しました。いまは「この端末のみ」で動いているため、社内LANへ公開して起動し直すまで、VPN からはつなげません。"
	}
	resp := map[string]any{"ok": true, "rev": rev, "vpn_sources": items, "message": msg}
	// ファイアウォールの規則があれば、受け付ける接続元もいまの範囲に直す（できるときだけ）
	if fw := s.syncFirewall(ctx, r); fw != nil {
		resp["firewall"] = fw
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
	return nil
}

type updateAllowedHostsRequest struct {
	Items []hostItem `json:"items"`
	Rev   int        `json:"rev"`
}

// handleUpdateAllowedHosts は、使ってよい名前（VPN の名前など。一覧まるごと）を保存し、すぐに効かせる。
func (s *Server) handleUpdateAllowedHosts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req updateAllowedHostsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in := make([]netguard.HostInput, len(req.Items))
	for i, it := range req.Items {
		in[i] = netguard.HostInput{Name: it.Name, Label: it.Label}
	}
	list, errs := s.guard.ValidateHosts(in)
	if len(errs) > 0 {
		return listFieldErrors("使ってよい名前に、直すところがあります。", errs)
	}
	items := make([]hostItem, len(list))
	for i, h := range list {
		items[i] = hostItem{Name: h.Name, Label: h.Label}
	}

	var rev int
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := readAllowedHosts(ctx, tx)
		if err != nil {
			return err
		}
		if cur.Rev != req.Rev {
			return networkConflict()
		}
		rev = cur.Rev + 1
		raw, err := json.Marshal(storedHosts{Rev: rev, Items: items})
		if err != nil {
			return err
		}
		if err := putNetSetting(ctx, tx, settingAllowedHosts, string(raw)); err != nil {
			return err
		}
		added, removed := diffKeys(hostKeys(cur.Items), hostKeys(items))
		e := auditEntryBase(r)
		e.Action = audit.ActionNetworkUpdate
		e.TargetType = "app_setting"
		e.Summary = fmt.Sprintf("使ってよい名前を変更しました（追加 %d 件・外した %d 件。登録は %d 件）", len(added), len(removed), len(items))
		e.Detail = map[string]any{"setting": settingAllowedHosts, "added": added, "removed": removed, "after": items}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	s.guard.SetHostNames(hostNames(items))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "rev": rev, "allowed_hosts": items,
		"message": "保存しました。すぐに効きます（起動し直す必要はありません）。",
	})
	return nil
}

func sourceKeys(items []sourceItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.CIDR)
	}
	return out
}

func hostKeys(items []hostItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}
	return out
}

// diffKeys は、前と後の一覧で、増えたもの・なくなったものを返す（操作履歴に残す）。
func diffKeys(before, after []string) (added, removed []string) {
	was := map[string]bool{}
	for _, k := range before {
		was[k] = true
	}
	now := map[string]bool{}
	for _, k := range after {
		now[k] = true
		if !was[k] {
			added = append(added, k)
		}
	}
	for _, k := range before {
		if !now[k] {
			removed = append(removed, k)
		}
	}
	return added, removed
}

// listFieldErrors は、一覧の行ごとの誤りを、画面の項目（items.行.項目）に対応づけた応答にする。
func listFieldErrors(message string, errs []netguard.FieldError) error {
	e := httpx.UnprocessableEntity(message)
	for _, fe := range errs {
		key := "items"
		if fe.Index >= 0 {
			key = fmt.Sprintf("items.%d.%s", fe.Index, fe.Field)
		}
		if _, dup := e.Fields[key]; !dup {
			e.WithField(key, fe.Message)
		}
	}
	return e
}

func networkConflict() error {
	return &httpx.APIError{
		Status:  http.StatusConflict,
		Code:    "conflict",
		Message: "ほかの管理者が先に接続設定を変更しました。",
		Remedy:  "画面を読み直して、いまの内容を確かめてから、もう一度保存してください。",
	}
}

// firewallSpec は、ファイアウォールの規則の中身（社内 LAN と、許可した VPN の範囲からの、アプリのポートだけ）。
func (s *Server) firewallSpec() winenv.FirewallSpec {
	var ranges []string
	for _, src := range s.guard.Sources() {
		ranges = append(ranges, src.Prefix.String())
	}
	return winenv.FirewallSpec{Name: s.cfg.Brand.OSObjectName(""), Port: s.cfg.Network.Port, VPNRanges: ranges}
}

func (s *Server) handleConfigureFirewall(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	res, err := s.osenv.EnsureFirewallRule(ctx, s.firewallSpec())
	if err != nil {
		return err
	}
	if res.Applied {
		s.recordFirewall(ctx, r, res)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// syncFirewall は、ファイアウォールの規則があれば、受け付ける接続元をいまの範囲に直す（範囲を変えたとき）。
// 管理者権限が無いなど、自動で直せないときは、実行してもらうコマンドを返す。
func (s *Server) syncFirewall(ctx context.Context, r *http.Request) *winenv.FirewallResult {
	if !s.osenv.Supported() {
		return nil
	}
	if ok, _ := s.osenv.FirewallRuleExists(ctx, s.cfg.Brand.OSObjectName("")); !ok {
		return nil
	}
	res, err := s.osenv.EnsureFirewallRule(ctx, s.firewallSpec())
	if err != nil {
		slog.Warn("ファイアウォールの規則を直せませんでした", "error", err)
		return nil
	}
	if res.Applied {
		s.recordFirewall(ctx, r, res)
	}
	return &res
}

// removeFirewallIfAny は、社内 LAN への公開をやめたときに、ファイアウォールの規則を消す（できるときだけ）。
func (s *Server) removeFirewallIfAny(ctx context.Context, r *http.Request) *winenv.FirewallResult {
	if !s.osenv.Supported() {
		return nil
	}
	name := s.cfg.Brand.OSObjectName("")
	if ok, _ := s.osenv.FirewallRuleExists(ctx, name); !ok {
		return nil
	}
	res, err := s.osenv.RemoveFirewallRule(ctx, name)
	if err != nil {
		slog.Warn("ファイアウォールの規則を消せませんでした", "error", err)
		return nil
	}
	if res.Removed {
		if err := putNetSetting(ctx, s.db.Write(), settingFirewallRemotes, ""); err != nil {
			slog.Warn("ファイアウォールの規則の控えを直せませんでした", "error", err)
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionSettingUpdate
		e.TargetType = "firewall"
		e.Summary = fmt.Sprintf("社内LANへの公開をやめたため、ファイアウォール規則「%s」を消しました", res.RuleName)
		audit.Record(ctx, s.db.Write(), e)
	}
	return &res
}

// recordFirewall は、作った・直した規則の名前と、受け付ける接続元を控え、操作履歴に残す。
// 名前は、製品名が変わったとき旧名の規則を削除するために、接続元は範囲を変えたときに直すために使う。
func (s *Server) recordFirewall(ctx context.Context, r *http.Request, res winenv.FirewallResult) {
	if err := putNetSetting(ctx, s.db.Write(), settingFirewallRule, res.RuleName); err != nil {
		slog.Warn("ファイアウォールの規則の名前を控えられませんでした", "error", err)
	}
	if err := putNetSetting(ctx, s.db.Write(), settingFirewallRemotes, res.RemoteIPs); err != nil {
		slog.Warn("ファイアウォールの規則の接続元を控えられませんでした", "error", err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "firewall"
	e.Summary = fmt.Sprintf("ファイアウォール規則「%s」を設定しました（プライベートネットワーク・受け付ける接続元 %s・ポート %d）",
		res.RuleName, res.RemoteIPs, s.cfg.Network.Port)
	audit.Record(ctx, s.db.Write(), e)
}
