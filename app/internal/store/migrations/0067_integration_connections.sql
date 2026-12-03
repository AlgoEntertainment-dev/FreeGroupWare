-- gyomu:change=transforming
-- =============================================================================
-- 0067: 給与・会計ソフトとの API 連携（利用者の依頼 §13・§15。docs/adr/0056）
--
-- 方針
--   * integration_connection: つなぎ先 1 つ分の設定（freee 人事労務・freee 会計・マネーフォワード クラウド会計）。
--     ID とパスワードは預からない。相手の公式の認証（OAuth 2.0 認可コード + PKCE）だけを使う。
--     クライアントの秘密・アクセストークン・リフレッシュトークンは、封をして（DPAPI・クラウドの秘密の置き場）保存する
--   * verified: 本物の相手につないで確かめたか。模擬サーバーだけのときは 0 のまま（画面にも
--     「連携の準備（本物の接続は未確認）」と出す）
--   * integration_auth_request: 認可の途中（state と PKCE の検証子）。短命で、1 回使ったら使えない
--   * integration_employee_map: 社員コードの対応付け（このアプリの社員 → 相手側の従業員）
--   * integration_batch / _item: 1 回の送信と、その中の 1 件ずつ。冪等の鍵で二重送信を防ぎ、
--     部分失敗はそれぞれの行に理由を残す。取消・再送も同じ表に残る
--   * 変わり方: いまある表・列は変えないが、つなぎ先と冪等の鍵の一意の索引を足すため transforming
--     （二重送信を DB でも止めるため、索引は外さない。ADR-0048 §6）
-- =============================================================================

CREATE TABLE integration_connection (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    -- freee_hr（freee 人事労務）/ freee_accounting（freee 会計）/ mf_accounting（マネーフォワード クラウド会計）
    provider             TEXT    NOT NULL,
    name                 TEXT    NOT NULL DEFAULT '',
    -- setup（設定中）/ authorizing（認可の途中）/ connected（つないだ）/ expired（期限切れ）/
    -- revoked（解除した）/ error（失敗）
    status               TEXT    NOT NULL DEFAULT 'setup'
                                 CHECK (status IN ('setup','authorizing','connected','expired','revoked','error')),
    -- 相手側の事業所・会社
    remote_office_id     TEXT    NOT NULL DEFAULT '',
    remote_office_name   TEXT    NOT NULL DEFAULT '',
    -- 認可の設定。client_id は秘密ではない。secret とトークンは封をして保存する
    client_id            TEXT    NOT NULL DEFAULT '',
    client_secret_sealed TEXT    NOT NULL DEFAULT '',
    redirect_uri         TEXT    NOT NULL DEFAULT '',
    -- つなぎ先の入口（試験では模擬サーバーを指す。空なら提供者の既定）
    auth_base            TEXT    NOT NULL DEFAULT '',
    api_base             TEXT    NOT NULL DEFAULT '',
    scopes               TEXT    NOT NULL DEFAULT '',
    access_token_sealed  TEXT    NOT NULL DEFAULT '',
    refresh_token_sealed TEXT    NOT NULL DEFAULT '',
    access_expires_at    TEXT,
    refresh_expires_at   TEXT,
    -- 相手の API の版（相手の仕様が変わったときに、どの版で作った設定かが分かる）
    api_version          TEXT    NOT NULL DEFAULT '',
    last_checked_at      TEXT,
    last_error           TEXT    NOT NULL DEFAULT '',
    -- 本物の相手につないで確かめたか（模擬サーバーだけなら 0）
    verified             INTEGER NOT NULL DEFAULT 0,
    connected_at         TEXT,
    connected_by         INTEGER REFERENCES app_user(id),
    revoked_at           TEXT,
    revoked_by           INTEGER REFERENCES app_user(id),
    revoke_reason        TEXT    NOT NULL DEFAULT '',
    note                 TEXT    NOT NULL DEFAULT '',
    created_at           TEXT    NOT NULL,
    created_by           INTEGER REFERENCES app_user(id),
    updated_at           TEXT    NOT NULL,
    updated_by           INTEGER REFERENCES app_user(id),
    deleted_at           TEXT,
    version              INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_integration_provider ON integration_connection(provider) WHERE deleted_at IS NULL;

CREATE TABLE integration_auth_request (
    state           TEXT    PRIMARY KEY,
    connection_id   INTEGER NOT NULL REFERENCES integration_connection(id) ON DELETE CASCADE,
    -- PKCE の検証子（封をして保存する）
    verifier_sealed TEXT    NOT NULL,
    redirect_uri    TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL,
    expires_at      TEXT    NOT NULL,
    used_at         TEXT,
    created_by      INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_integration_auth_expires ON integration_auth_request(expires_at);

CREATE TABLE integration_employee_map (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    connection_id INTEGER NOT NULL REFERENCES integration_connection(id) ON DELETE CASCADE,
    employee_id   INTEGER NOT NULL REFERENCES employee(id),
    remote_id     TEXT    NOT NULL DEFAULT '',
    remote_no     TEXT    NOT NULL DEFAULT '',
    remote_name   TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER REFERENCES app_user(id),
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER REFERENCES app_user(id),
    UNIQUE (connection_id, employee_id)
);

CREATE TABLE integration_batch (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    connection_id   INTEGER NOT NULL REFERENCES integration_connection(id),
    -- payroll（勤怠サマリー）/ journal（仕訳）
    kind            TEXT    NOT NULL CHECK (kind IN ('payroll','journal')),
    period          TEXT    NOT NULL DEFAULT '',
    -- 冪等の鍵。同じ鍵の送信は 1 回だけ（押し直し・再試行で二重に送らない）
    idempotency_key TEXT    NOT NULL,
    -- preview（送信前の確認）/ sending（送信中）/ done（全部成功）/ partial（一部失敗）/
    -- failed（全部失敗）/ cancelled（取り消した）
    status          TEXT    NOT NULL DEFAULT 'preview'
                            CHECK (status IN ('preview','sending','done','partial','failed','cancelled')),
    total_count     INTEGER NOT NULL DEFAULT 0,
    ok_count        INTEGER NOT NULL DEFAULT 0,
    ng_count        INTEGER NOT NULL DEFAULT 0,
    attempt         INTEGER NOT NULL DEFAULT 0,
    started_at      TEXT,
    finished_at     TEXT,
    message         TEXT    NOT NULL DEFAULT '',
    -- 模擬サーバーへ送ったか（本物の連携ではない）
    mock            INTEGER NOT NULL DEFAULT 0,
    note            TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL,
    created_by      INTEGER REFERENCES app_user(id),
    version         INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_integration_batch_key ON integration_batch(connection_id, idempotency_key);
CREATE        INDEX ix_integration_batch     ON integration_batch(connection_id, created_at);

CREATE TABLE integration_batch_item (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    batch_id    INTEGER NOT NULL REFERENCES integration_batch(id) ON DELETE CASCADE,
    -- employee（勤怠サマリー 1 人分）/ journal（仕訳 1 件）
    target_kind TEXT    NOT NULL CHECK (target_kind IN ('employee','journal')),
    target_id   INTEGER NOT NULL,
    label       TEXT    NOT NULL DEFAULT '',
    -- pending（未送信）/ ok（受け付けられた）/ failed（失敗）/ skipped（送らなかった）/ cancelled（取り消した）
    status      TEXT    NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','ok','failed','skipped','cancelled')),
    remote_id   TEXT    NOT NULL DEFAULT '',
    http_status INTEGER NOT NULL DEFAULT 0,
    error_code  TEXT    NOT NULL DEFAULT '',
    error_text  TEXT    NOT NULL DEFAULT '',
    attempt     INTEGER NOT NULL DEFAULT 0,
    sent_at     TEXT,
    UNIQUE (batch_id, target_kind, target_id)
);
CREATE INDEX ix_integration_batch_item ON integration_batch_item(batch_id, status);
