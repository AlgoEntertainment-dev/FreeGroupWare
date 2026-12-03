-- gyomu:change=compatible
-- =============================================================================
-- 0070: 確定した帳票の社外送信（利用者の依頼 §16。docs/adr/0057）
--
-- 方針
--   * 社内メール（mail_*）とは別の仕組み。社内メールは社内専用のまま、この表とは混ざらない
--   * outbound_setting: 送り方 1 つ分の設定（1 行だけ）。既定は none（何も設定していない＝送れない）。
--     SMTP の合言葉は封をして（DPAPI）保存する。Cloud 版は relay（提供元の送信基盤。会社側では設定しない）
--   * outbound_message: 送った（送ろうとした）1 通。宛先は 1 件だけ（CC・BCC は持たない）。
--     添付した帳票は、発行の時点で固定した写し（sales_document_snapshot）の版で、その SHA-256 を残す。
--     再送は resend_of に元の 1 通を指す（前の記録は消さない）
--   * outbound_address_change: 宛先を、お客様に登録してある宛先と違う宛先へ変えて送ったこと（宛先変更履歴）
--   * outbound_suppression: これ以上送らない宛先（宛先不明で戻ってきた・迷惑メールの申告・先方からの停止の求め）。
--     解除も記録に残す（released_at）
--   * 記録は消さない（送ったことの証跡）。本文は送った本文をそのまま残す（帳票の PDF の実体は残さず、
--     いつでも写しから同じものを作り直せる）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 送り方の設定（1 行だけ）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_setting (
    id                 INTEGER PRIMARY KEY CHECK (id = 1),
    -- none（設定していない＝送れない）/ smtp（会社の SMTP）/ relay（Cloud 版。提供元の送信基盤）
    mode               TEXT    NOT NULL DEFAULT 'none' CHECK (mode IN ('none','smtp','relay')),
    host               TEXT    NOT NULL DEFAULT '',
    port               INTEGER NOT NULL DEFAULT 587,
    -- starttls（587 など。平文で始めて必ず暗号化する）/ tls（465 など。最初から暗号化する）。暗号化しない送信は無い
    security           TEXT    NOT NULL DEFAULT 'starttls' CHECK (security IN ('starttls','tls')),
    username           TEXT    NOT NULL DEFAULT '',
    -- 合言葉は封をして保存する（平文では持たない。画面へも返さない）
    password_sealed    TEXT    NOT NULL DEFAULT '',
    from_address       TEXT    NOT NULL DEFAULT '',
    from_name          TEXT    NOT NULL DEFAULT '',
    reply_to           TEXT    NOT NULL DEFAULT '',
    -- 送信そのものの停止（1 なら、帳票も通知も送らない。いちばん外側の止め方）
    stopped            INTEGER NOT NULL DEFAULT 0,
    stopped_reason     TEXT    NOT NULL DEFAULT '',
    -- レート制限（1 時間あたり・お客様ごとの 1 日あたり）
    per_user_hourly    INTEGER NOT NULL DEFAULT 20,
    per_company_hourly INTEGER NOT NULL DEFAULT 60,
    per_customer_daily INTEGER NOT NULL DEFAULT 10,
    -- 本物の送信サーバーにつないで確かめたか（設定しただけ・模擬のサーバーだけなら 0）
    verified           INTEGER NOT NULL DEFAULT 0,
    last_checked_at    TEXT,
    last_error         TEXT    NOT NULL DEFAULT '',
    created_at         TEXT    NOT NULL,
    updated_at         TEXT    NOT NULL,
    updated_by         INTEGER REFERENCES app_user(id),
    version            INTEGER NOT NULL DEFAULT 1
);

-- -----------------------------------------------------------------------------
-- 送った 1 通（宛先は 1 件。CC・BCC は持たない）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_message (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 送るもの: document（確定した帳票）/ notice（社外通知）/ test（宛先の確かめの試験送信）
    purpose           TEXT    NOT NULL DEFAULT 'document'
                              CHECK (purpose IN ('document','notice','test')),
    -- 帳票の種類（quote / delivery / invoice / credit_note）と ID・番号。通知・試験送信では空
    doc_type          TEXT    NOT NULL DEFAULT '',
    doc_id            INTEGER,
    doc_no            TEXT    NOT NULL DEFAULT '',
    -- 添付した帳票の版＝発行の時点で固定した写しの中身の SHA-256（sales_document_snapshot.payload_sha256）
    snapshot_sha256   TEXT    NOT NULL DEFAULT '',
    -- 添付そのものの名前・大きさ・SHA-256（同じ写しからは同じ PDF ができる）
    attachment_name   TEXT    NOT NULL DEFAULT '',
    attachment_bytes  INTEGER NOT NULL DEFAULT 0,
    attachment_sha256 TEXT    NOT NULL DEFAULT '',
    customer_id       INTEGER REFERENCES customer(id),
    -- 宛先（小文字にそろえて入れる）と、そのときのお客様の登録の宛先
    to_address        TEXT    NOT NULL,
    customer_address  TEXT    NOT NULL DEFAULT '',
    subject           TEXT    NOT NULL,
    body              TEXT    NOT NULL DEFAULT '',
    -- 送り方（smtp / relay）と差出人
    transport         TEXT    NOT NULL DEFAULT '',
    from_address      TEXT    NOT NULL DEFAULT '',
    -- queued（受け付けた）/ sent（送った）/ failed（送れなかった）
    status            TEXT    NOT NULL DEFAULT 'queued'
                              CHECK (status IN ('queued','sent','failed')),
    error_code        TEXT    NOT NULL DEFAULT '',
    error_text        TEXT    NOT NULL DEFAULT '',
    sent_at           TEXT,
    -- 再送のときの、元の 1 通
    resend_of         INTEGER REFERENCES outbound_message(id),
    created_at        TEXT    NOT NULL,
    created_by        INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_outbound_message_doc      ON outbound_message(doc_type, doc_id);
CREATE INDEX ix_outbound_message_customer ON outbound_message(customer_id, created_at);
CREATE INDEX ix_outbound_message_created  ON outbound_message(created_at);
CREATE INDEX ix_outbound_message_actor    ON outbound_message(created_by, created_at);

-- -----------------------------------------------------------------------------
-- 宛先変更履歴（登録してある宛先と違う宛先へ送ったこと）
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_address_change (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    customer_id   INTEGER REFERENCES customer(id),
    message_id    INTEGER REFERENCES outbound_message(id),
    doc_type      TEXT    NOT NULL DEFAULT '',
    doc_id        INTEGER,
    -- お客様に登録してある宛先（空なら登録が無かった）と、実際に送った宛先
    from_address  TEXT    NOT NULL DEFAULT '',
    to_address    TEXT    NOT NULL,
    reason        TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_outbound_address_change_customer ON outbound_address_change(customer_id, created_at);

-- -----------------------------------------------------------------------------
-- これ以上送らない宛先
-- -----------------------------------------------------------------------------
CREATE TABLE outbound_suppression (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    address     TEXT    NOT NULL,
    -- bounce（宛先不明で戻ってきた）/ complaint（迷惑メールの申告）/ unsubscribe（先方からの停止の求め）/ manual（手で止めた）
    reason      TEXT    NOT NULL DEFAULT 'manual'
                        CHECK (reason IN ('bounce','complaint','unsubscribe','manual')),
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER REFERENCES app_user(id),
    released_at TEXT,
    released_by INTEGER REFERENCES app_user(id),
    UNIQUE (address, created_at)
);
CREATE INDEX ix_outbound_suppression_address ON outbound_suppression(address, released_at);
