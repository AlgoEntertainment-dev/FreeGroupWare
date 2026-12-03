-- =============================================================================
-- 0009: Phase 5 クラウド連携（企業環境の有効化・ライセンス確認）
--   ・親機からクラウドへ送ってよい項目は docs/data-boundaries.md に限る（送る型は contract モジュール）
--   ・通信できないことを理由に業務を止めない。止めるのは、クラウドがライセンスの停止・取り消しを
--     返したときの書き込みだけ（参照・エクスポート・バックアップはいつでもできる）
-- =============================================================================

CREATE TABLE cloud_link (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    -- 初回に親機で作る識別子（UUID）。クラウドへ送る
    install_id          TEXT    NOT NULL,
    -- 広告の匿名 ID を作るための鍵（16 進）。クラウドへは送らない
    install_secret      TEXT    NOT NULL,
    -- 管理者が画面で決めた接続先（環境変数 GYOMU_CLOUD_BASE_URL があればそちらを使う）
    base_url            TEXT    NOT NULL DEFAULT '',
    company_id          TEXT    NOT NULL DEFAULT '',
    -- クラウドとの通信の認証に使う秘密。DPAPI で暗号化した値（平文は保存しない）
    credential_sealed   TEXT    NOT NULL DEFAULT '',
    activated_at        TEXT,
    license_status      TEXT    NOT NULL DEFAULT 'unregistered'
                                CHECK (license_status IN ('unregistered','active','suspended','revoked')),
    license_reason      TEXT    NOT NULL DEFAULT '',
    -- 最後に受け取ったライセンスの状態（広告・AI の方針・お知らせ）
    license_json        TEXT    NOT NULL DEFAULT '{}',
    last_attempt_at     TEXT,
    last_success_at     TEXT,
    last_error          TEXT    NOT NULL DEFAULT '',
    -- 猶予を過ぎたことを管理者へ知らせた時刻（同じ知らせを繰り返さない。つながったら空に戻す）
    expired_notified_at TEXT,
    -- 広告のパーソナライズ（匿名 ID を送る）。管理者が止められる
    ads_personalized    INTEGER NOT NULL DEFAULT 1,
    updated_at          TEXT    NOT NULL
);

-- 権限: クラウド連携の状態を見る・設定する（管理者）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'core.cloud:read' AS permission UNION ALL
    SELECT 'core.cloud:manage'
) p
WHERE r.code = 'admin';
