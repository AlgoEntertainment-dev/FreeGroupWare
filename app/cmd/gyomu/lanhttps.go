package main

// 社内 LAN の HTTPS の組み立て（親機の中だけの認証局）。
//
//   - 認証局の置き場（業務データの場所の lan-https。秘密鍵は DPAPI で封をする）は、HTTPS を使わないときも用意する
//     （画面から、先に子機へ配る公開の証明書を取り出せるように）
//   - 社内 LAN へ公開していて HTTPS を使うと決めていれば、認証局とサーバーの証明書を用意し、同じポートで TLS と平文を分けて待ち受ける
//     （この端末の http://localhost はそのまま。社内 LAN からの平文には、https の案内だけを返す）
//   - 用意できなければ、平文のまま社内 LAN に出さない（社内 LAN からは案内だけ。管理者へ知らせる）

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"gyomu/app/internal/config"
	"gyomu/app/internal/lantls"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/secretbox"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
)

// initLANTLS は、社内 LAN の HTTPS の認証局と、サーバーの証明書を用意して lt に入れる（server.New のあと。使ってよい名前を読んでから）。
func initLANTLS(ctx context.Context, cfg config.Config, db *store.DB, guard *netguard.Guard, lt *server.LANTLS) {
	lt.Store = lantls.Store{Dir: filepath.Join(cfg.Storage.DataDir, lantls.DirName), Seal: secretbox.SealFor, Open: secretbox.OpenFor}
	lt.DisplayName = cfg.Brand.DisplayName
	if !cfg.LANHTTPS() {
		return
	}
	names := server.LANNames(guard)
	ca, created, reason, err := lt.Store.Ensure(cfg.Brand.DisplayName, names, time.Now())
	if err != nil {
		lt.Problem = "社内 LAN の HTTPS の認証局を用意できません（" + err.Error() + "）。社内 LAN からは、https の案内だけを返します（業務の画面は出しません）。"
		slog.Error("社内 LAN の HTTPS の認証局を用意できません", "error", err)
		notifyLANTLS(ctx, db, notify.SeverityCritical, "社内 LAN の HTTPS を始められません", lt.Problem)
		return
	}
	m := lantls.NewManager(ca, nil)
	if _, err := m.Update(server.LANIPs(cfg.Network.Port), names); err != nil {
		lt.Problem = "社内 LAN の HTTPS の証明書を作れません（" + err.Error() + "）。社内 LAN からは、https の案内だけを返します（業務の画面は出しません）。"
		slog.Error("社内 LAN の HTTPS の証明書を作れません", "error", err)
		notifyLANTLS(ctx, db, notify.SeverityCritical, "社内 LAN の HTTPS を始められません", lt.Problem)
		return
	}
	lt.Manager, lt.Active = m, true
	slog.Info("社内 LAN の待ち受けを HTTPS にしました（この端末の http://localhost はそのまま）", "ca_fingerprint", ca.Fingerprint())
	if created {
		notifyLANTLS(ctx, db, notify.SeverityInfo, "社内 LAN の HTTPS の認証局を用意しました（子機に入れてください）",
			reason+"。「接続設定」の「社内 LAN の HTTPS」から、親機の認証局の公開の証明書を取り出し、子機の「信頼されたルート証明機関」に入れてください。"+
				"入れる前に、証明書の指紋が画面と同じかを見比べてください（指紋: "+ca.Fingerprint()+"）。")
	}
}

// notifyLANTLS は、社内 LAN の HTTPS のことを管理者へ知らせる。
func notifyLANTLS(ctx context.Context, db *store.DB, sev, title, body string) {
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind: notify.KindSystem, Severity: sev, Title: title, Body: truncateForNotice(body),
		LinkPath: "/settings/network", SourceModule: "network", RoleCodes: []string{rbac.RoleCodeAdmin},
	})
}

// startLANTLSRefresh は、親機のアドレス・名前が変わったら・期限が近づいたら、サーバーの証明書を作り直す（1 分ごとに確かめる）。
func startLANTLSRefresh(ctx context.Context, cfg config.Config, guard *netguard.Guard, lt *server.LANTLS) func() {
	if lt == nil || !lt.Active || lt.Manager == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				changed, err := lt.Manager.Update(server.LANIPs(cfg.Network.Port), server.LANNames(guard))
				switch {
				case err != nil:
					slog.Warn("社内 LAN の HTTPS の証明書を作り直せませんでした（前の証明書のまま）", "error", err)
				case changed:
					in := lt.Manager.Issued()
					slog.Info("社内 LAN の HTTPS の証明書を作り直しました（親機のアドレス・名前が変わった・期限が近い）", "names", in.DNSNames, "ips", in.IPs)
				}
			}
		}
	}()
	return cancel
}

// serveHTTP は待ち受けを始める。社内 LAN の HTTPS を使うときは、同じポートで TLS と平文を分け（lantls.Split）、
// TLS は HTTPS のサーバーへ、平文は httpServer（この端末からはそのまま・社内 LAN からは https の案内だけ）へ渡す。
// HTTPS のサーバー（使わないときは nil）を返す。
func serveHTTP(cfg config.Config, httpServer *http.Server, handler http.Handler, lt *server.LANTLS, errCh chan<- error) (*http.Server, error) {
	// 待ち受けの口は、ここで開いてから返す（開けなければ、起動できなかった理由として返す。開けたら、ブラウザで開いてよい）
	ln, err := net.Listen("tcp", cfg.ListenAddress())
	if err != nil {
		return nil, fmt.Errorf("待ち受けを開始できません (%s): %w", cfg.ListenAddress(), err)
	}
	if lt == nil || !lt.Active || lt.Manager == nil {
		go func() {
			if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				errCh <- fmt.Errorf("待ち受けを続けられません (%s): %w", cfg.ListenAddress(), err)
			}
		}()
		return nil, nil
	}
	tlsL, plainL := lantls.Split(ln)
	httpsServer := &http.Server{
		Handler:           handler,
		TLSConfig:         lt.Manager.TLSConfig(),
		ReadHeaderTimeout: httpServer.ReadHeaderTimeout,
		WriteTimeout:      httpServer.WriteTimeout,
		IdleTimeout:       httpServer.IdleTimeout,
		// 認証局を入れていない子機の TLS の握手の失敗などは、ふだんのログに出さない（詳しいログのときだけ）
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	go func() {
		if err := httpsServer.ServeTLS(tlsL, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			errCh <- fmt.Errorf("HTTPS の待ち受けを続けられません (%s): %w", cfg.ListenAddress(), err)
		}
	}()
	go func() {
		if err := httpServer.Serve(plainL); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			errCh <- fmt.Errorf("待ち受けを続けられません (%s): %w", cfg.ListenAddress(), err)
		}
	}()
	return httpsServer, nil
}
