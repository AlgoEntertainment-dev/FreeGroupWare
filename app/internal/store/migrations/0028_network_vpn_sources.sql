-- 接続設定: VPN の接続元の範囲・使ってよい名前・ファイアウォールの受け付ける接続元（docs/remote-access.md）。
--
-- network.expose: これまで画面で保存しても使われていなかった（待ち受けは config.yaml だけで決まっていた）。
-- この版から、画面で保存した値を起動のときに使う（優先順位は 環境変数 GYOMU_EXPOSE ＞ 画面で保存した値 ＞ config.yaml ＞ 既定値）。
-- 更新しただけで公開範囲がひとりでに変わらないよう、これまでの値は「まだ保存していない」（空）に戻す。
-- いまの動き（config.yaml の値）はそのまま続き、画面で保存し直したときから、その値を使う。
UPDATE app_setting SET value = '' WHERE key = 'network.expose';

-- network.vpn_sources:   {"rev": 版, "items": [{"cidr": "100.64.0.0/10", "label": "Tailscale"}]}（空は未登録）
-- network.allowed_hosts: {"rev": 版, "items": [{"name": "office-pc.tail1234.ts.net", "label": "Tailscale の名前"}]}
-- os.firewall_remote_ips: アプリが最後に設定したファイアウォールの規則の remoteip（例 LocalSubnet,100.64.0.0/10）
INSERT OR IGNORE INTO app_setting (key, value, updated_at) VALUES
 ('network.vpn_sources',    '', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('network.allowed_hosts',  '', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('os.firewall_remote_ips', '', strftime('%Y-%m-%dT%H:%M:%SZ','now'));
