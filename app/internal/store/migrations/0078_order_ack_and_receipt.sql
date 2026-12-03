-- gyomu:change=transforming
-- =============================================================================
-- 0078 受注書・注文請書と領収書（docs/adr/0059）
--
--   * order_ack: 受注書（confirmation）・注文請書（acceptance）。受注の内容が決まったことを、お客様に渡す形で残す。
--     発行の時点で内容を固定し（sales_document_snapshot）、あとから変えない。受注の内容が変わったときは、
--     新しい版を発行して前の版を「差し替え」にする（revision・supersedes_id・sales_document_link の supersedes）
--   * receipt: 領収書。入金 1 件につき 1 通を出す（分割の入金は、その回ごとに出す）。但し書き・宛名・
--     発行の時点の内容を固定する。間違えたときは取り消して、作り直す（再発行。reissue_of_id）
--   * 発行した帳票として、行の削除・ごみ箱への移動を断る（0044・0073 と同じ。docs/adr/0051 §3）
--   * sales_document_snapshot・sales_document_link の帳票の種類に order_ack・receipt を足す
--     （CHECK を広げるため、表を作り直して中身を移す。写しの中身は変えない＝確かめの値もそのまま）
--   * 採番の規則 order_ack（受注書番号。A-）・receipt（領収番号。R-）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 発行した時点の写し・帳票どうしの関連に、新しい帳票の種類を足す
-- -----------------------------------------------------------------------------
DROP TRIGGER IF EXISTS sales_document_snapshot_no_update;
DROP TRIGGER IF EXISTS sales_document_snapshot_no_delete;

CREATE TABLE sales_document_snapshot_new (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    doc_type       TEXT    NOT NULL CHECK (doc_type IN ('quote','delivery','invoice','credit_note','order_ack','receipt')),
    doc_id         INTEGER NOT NULL,
    basis          TEXT    NOT NULL CHECK (basis IN ('issue','migration')),
    format         INTEGER NOT NULL,
    payload        TEXT    NOT NULL,
    payload_sha256 TEXT    NOT NULL,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER
);
INSERT INTO sales_document_snapshot_new (id, doc_type, doc_id, basis, format, payload, payload_sha256, note, created_at, created_by)
SELECT id, doc_type, doc_id, basis, format, payload, payload_sha256, note, created_at, created_by FROM sales_document_snapshot;
DROP TABLE sales_document_snapshot;
ALTER TABLE sales_document_snapshot_new RENAME TO sales_document_snapshot;
CREATE UNIQUE INDEX ux_sales_document_snapshot ON sales_document_snapshot(doc_type, doc_id);
CREATE        INDEX ix_sales_document_snapshot_by ON sales_document_snapshot(created_by);

CREATE TRIGGER sales_document_snapshot_no_update BEFORE UPDATE ON sales_document_snapshot
BEGIN
    SELECT RAISE(ABORT, 'issued_document_snapshot_is_immutable');
END;

CREATE TRIGGER sales_document_snapshot_no_delete BEFORE DELETE ON sales_document_snapshot
BEGIN
    SELECT RAISE(ABORT, 'issued_document_snapshot_is_immutable');
END;

DROP TRIGGER IF EXISTS sales_document_link_no_update;
DROP TRIGGER IF EXISTS sales_document_link_no_delete;

CREATE TABLE sales_document_link_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    from_type  TEXT    NOT NULL CHECK (from_type IN ('quote','delivery','invoice','credit_note','order_ack','receipt')),
    from_id    INTEGER NOT NULL,
    -- corrects（訂正した）/ supersedes（新しい版で差し替えた）/ reissues（取り消したものを作り直した）
    relation   TEXT    NOT NULL CHECK (relation IN ('corrects','supersedes','reissues')),
    to_type    TEXT    NOT NULL CHECK (to_type IN ('quote','delivery','invoice','credit_note','order_ack','receipt')),
    to_id      INTEGER NOT NULL,
    reason     TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL,
    created_by INTEGER
);
INSERT INTO sales_document_link_new (id, from_type, from_id, relation, to_type, to_id, reason, created_at, created_by)
SELECT id, from_type, from_id, relation, to_type, to_id, reason, created_at, created_by FROM sales_document_link;
DROP TABLE sales_document_link;
ALTER TABLE sales_document_link_new RENAME TO sales_document_link;
CREATE UNIQUE INDEX ux_sales_document_link ON sales_document_link(from_type, from_id, relation, to_type, to_id);
CREATE        INDEX ix_sales_document_link_to ON sales_document_link(to_type, to_id, relation);
CREATE        INDEX ix_sales_document_link_by ON sales_document_link(created_by);

CREATE TRIGGER sales_document_link_no_update BEFORE UPDATE ON sales_document_link
BEGIN
    SELECT RAISE(ABORT, 'issued_document_link_is_immutable');
END;

CREATE TRIGGER sales_document_link_no_delete BEFORE DELETE ON sales_document_link
BEGIN
    SELECT RAISE(ABORT, 'issued_document_link_is_immutable');
END;

-- -----------------------------------------------------------------------------
-- 2) 受注書・注文請書
-- -----------------------------------------------------------------------------
CREATE TABLE order_ack (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    ack_no         TEXT    NOT NULL,
    order_id       INTEGER NOT NULL REFERENCES sales_order(id),
    customer_id    INTEGER NOT NULL REFERENCES customer(id),
    -- 担当部署（受注から引き継ぐ。見られる範囲は元の受注と同じ）
    department_id  INTEGER REFERENCES department(id),
    -- confirmation（受注書。ご注文を承ったことをこちらから知らせる）/ acceptance（注文請書。お客様の注文書に対する請書）
    kind           TEXT    NOT NULL CHECK (kind IN ('confirmation','acceptance')),
    -- 第何版か（同じ受注で出し直すたびに 1 ずつ増える）と、差し替えた前の版
    revision       INTEGER NOT NULL DEFAULT 1,
    supersedes_id  INTEGER REFERENCES order_ack(id),
    issued_on      TEXT    NOT NULL,
    -- issued（発行済み）/ superseded（新しい版に差し替え）/ cancelled（取消。記録は残る）
    status         TEXT    NOT NULL DEFAULT 'issued' CHECK (status IN ('issued','superseded','cancelled')),
    subject        TEXT    NOT NULL DEFAULT '',
    -- お客様の注文書の番号・日付（注文請書のときに書く）
    customer_po_no TEXT    NOT NULL DEFAULT '',
    customer_po_on TEXT    NOT NULL DEFAULT '',
    -- 納期・お支払い条件（帳票に載せる文。空なら載せない）
    delivery_terms TEXT    NOT NULL DEFAULT '',
    payment_terms  TEXT    NOT NULL DEFAULT '',
    -- 発行した時点の金額（受注をあとで変えても、この帳票の金額は変わらない）
    subtotal       INTEGER NOT NULL DEFAULT 0,
    discount       INTEGER NOT NULL DEFAULT 0,
    tax_total      INTEGER NOT NULL DEFAULT 0,
    total          INTEGER NOT NULL DEFAULT 0,
    note           TEXT    NOT NULL DEFAULT '',
    issued_at      TEXT,
    cancelled_at   TEXT,
    cancel_reason  TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER,
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_order_ack_no       ON order_ack(ack_no);
CREATE UNIQUE INDEX ux_order_ack_revision ON order_ack(order_id, revision);
CREATE        INDEX ix_order_ack_order    ON order_ack(order_id, issued_on);
CREATE        INDEX ix_order_ack_customer ON order_ack(customer_id, issued_on);
CREATE        INDEX ix_order_ack_by       ON order_ack(created_by);

CREATE TRIGGER order_ack_no_delete BEFORE DELETE ON order_ack
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER order_ack_no_trash BEFORE UPDATE OF deleted_at ON order_ack
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

-- -----------------------------------------------------------------------------
-- 3) 領収書
-- -----------------------------------------------------------------------------
CREATE TABLE receipt (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    receipt_no    TEXT    NOT NULL,
    -- 代金を受け取った記録（入金）。分割の入金は、その回ごとに 1 通を出す
    payment_id    INTEGER NOT NULL REFERENCES payment(id),
    customer_id   INTEGER NOT NULL REFERENCES customer(id),
    department_id INTEGER REFERENCES department(id),
    -- 宛名（空ならお客様の名前をそのまま使う。発行の時点の写しに残る）
    addressed_to  TEXT    NOT NULL DEFAULT '',
    -- 但し書き（「〜代として」）
    purpose       TEXT    NOT NULL DEFAULT '',
    issued_on     TEXT    NOT NULL,
    -- 領収した金額（税込。この入金の額）
    amount        INTEGER NOT NULL CHECK (amount > 0),
    -- issued（発行済み）/ cancelled（取消。記録は残る）
    status        TEXT    NOT NULL DEFAULT 'issued' CHECK (status IN ('issued','cancelled')),
    -- 取り消した領収書を作り直したときの、元の領収書
    reissue_of_id INTEGER REFERENCES receipt(id),
    note          TEXT    NOT NULL DEFAULT '',
    issued_at     TEXT,
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_receipt_no       ON receipt(receipt_no);
CREATE        INDEX ix_receipt_payment  ON receipt(payment_id);
CREATE        INDEX ix_receipt_customer ON receipt(customer_id, issued_on);
CREATE        INDEX ix_receipt_by       ON receipt(created_by);

CREATE TRIGGER receipt_no_delete BEFORE DELETE ON receipt
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER receipt_no_trash BEFORE UPDATE OF deleted_at ON receipt
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

-- 同じ入金に、取り消していない領収書を 2 通作らせない（二重発行の歯止め。アプリでも確かめる）
CREATE UNIQUE INDEX ux_receipt_payment_issued ON receipt(payment_id) WHERE status = 'issued' AND deleted_at IS NULL;

-- -----------------------------------------------------------------------------
-- 4) 採番の規則
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at)
VALUES ('order_ack', '受注書番号', 'A-', 4, 'fiscal_year', '', 1,
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
       ('receipt',   '領収番号',   'R-', 4, 'fiscal_year', '', 1,
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));
