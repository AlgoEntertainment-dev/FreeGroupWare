-- gyomu:change=compatible
-- =============================================================================
-- 0071: 承認待ち・36 協定などの社外通知（利用者の依頼 §17。docs/adr/0057）
--
-- 方針
--   * 既定で無効。会社管理者が有効にし、宛先（社員に登録してある業務用のメールアドレス）を確かめ、
--     試験送信をして、いつでも止められる
--   * 中身は最小限。件名は種類の短い見出しだけで、金額・氏名・件名などの中身は入れない。
--     本文にはログインの画面への案内だけを入れ、メールから直接承認・変更できる仕掛け（合言葉つきのリンク）は入れない
--   * 送る元は、アプリの中のお知らせ（notification）。届いた人ごとに、その人の宛先へ 1 通だけ送る
--     （同じお知らせ・同じ人には二度送らない＝outbound_notice_log の一意の組）
--   * outbound_notice_cursor: どこまで中継したか（起動のたびに古いお知らせを送り直さないため）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 社外通知の設定（1 行だけ。既定は無効）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_notice_setting (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    -- 0 なら社外通知を一切送らない（既定）
    enabled        INTEGER NOT NULL DEFAULT 0,
    -- 1 人あたりの 1 日の上限（多すぎる通知で迷惑メール扱いにならないように）
    per_user_daily INTEGER NOT NULL DEFAULT 20,
    -- 本文に載せる「ログインの画面」の場所（空なら載せない）。ここから先は必ずログインが要る。
    -- メールから直接承認・変更できる仕掛け（合言葉つきのリンク）は作らない
    login_url      TEXT    NOT NULL DEFAULT '',
    enabled_at     TEXT,
    enabled_by     INTEGER REFERENCES app_user(id),
    stopped_at     TEXT,
    stopped_by     INTEGER REFERENCES app_user(id),
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER REFERENCES app_user(id),
    version        INTEGER NOT NULL DEFAULT 1
);

-- -----------------------------------------------------------------------------
-- 種類ごとの入り切り（種類の一覧はコード側が持つ。ここには選んだ結果だけ）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_notice_category (
    code       TEXT    PRIMARY KEY,
    enabled    INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER REFERENCES app_user(id)
);

-- -----------------------------------------------------------------------------
-- 宛先（登録済みの業務用メールアドレス。確かめてからでないと送らない）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_notice_recipient (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id      INTEGER NOT NULL REFERENCES app_user(id),
    address      TEXT    NOT NULL,
    -- pending（確かめ待ち。送らない）/ confirmed（確かめた）/ stopped（止めた）
    status       TEXT    NOT NULL DEFAULT 'pending'
                         CHECK (status IN ('pending','confirmed','stopped')),
    confirmed_at TEXT,
    confirmed_by INTEGER REFERENCES app_user(id),
    stopped_at   TEXT,
    stopped_by   INTEGER REFERENCES app_user(id),
    created_at   TEXT    NOT NULL,
    created_by   INTEGER REFERENCES app_user(id),
    updated_at   TEXT    NOT NULL,
    UNIQUE (user_id)
);
CREATE INDEX ix_outbound_notice_recipient_status ON outbound_notice_recipient(status);

-- -----------------------------------------------------------------------------
-- 送った記録（同じお知らせ・同じ人には二度送らない）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_notice_log (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    notification_id INTEGER NOT NULL,
    user_id         INTEGER NOT NULL REFERENCES app_user(id),
    category        TEXT    NOT NULL DEFAULT '',
    address         TEXT    NOT NULL DEFAULT '',
    -- sent（送った）/ failed（送れなかった）/ skipped（送らなかった。理由は note）
    status          TEXT    NOT NULL DEFAULT 'sent'
                            CHECK (status IN ('sent','failed','skipped')),
    note            TEXT    NOT NULL DEFAULT '',
    message_id      INTEGER REFERENCES outbound_message(id),
    created_at      TEXT    NOT NULL,
    UNIQUE (notification_id, user_id)
);
CREATE INDEX ix_outbound_notice_log_user ON outbound_notice_log(user_id, created_at);

-- -----------------------------------------------------------------------------
-- どこまで中継したか（1 行だけ）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_notice_cursor (
    id                   INTEGER PRIMARY KEY CHECK (id = 1),
    last_notification_id INTEGER NOT NULL DEFAULT 0,
    updated_at           TEXT    NOT NULL
);
