-- =============================================================================
-- 0004 Phase 2: 販売（顧客 → 見積 → 受注 → 納品 → 請求 → 入金）
--
-- 金額の扱い
--   * 金額はすべて「円」の整数。REAL を使わない
--   * 数量は 1/1000 単位の整数（quantity_milli）。1.5 個なら 1500
--     小数を扱いつつ、浮動小数の誤差を避けるため
--   * 税は税率ごとに集計し、document_tax_summary に「発行時点の内訳」を残す
--
-- 変換の追跡
--   見積明細 → 受注明細 → 納品明細 → 請求明細 を ID でたどれるようにする。
--   同じ内容を再入力させないため、また金額の根拠を追えるようにするため。
--
-- 採番
--   番号列には UNIQUE 制約を張る。採番ロジックが破れても重複を作らせない
--   （internal/numbering との二段構え）。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 顧客
-- -----------------------------------------------------------------------------
CREATE TABLE customer (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    code                 TEXT    NOT NULL,
    name                 TEXT    NOT NULL,
    name_kana            TEXT    NOT NULL DEFAULT '',
    -- 法人 / 個人 / その他
    customer_type        TEXT    NOT NULL DEFAULT 'corporate'
                                 CHECK (customer_type IN ('corporate','individual','other')),
    postal_code          TEXT    NOT NULL DEFAULT '',
    address1             TEXT    NOT NULL DEFAULT '',
    address2             TEXT    NOT NULL DEFAULT '',
    phone                TEXT    NOT NULL DEFAULT '',
    fax                  TEXT    NOT NULL DEFAULT '',
    email                TEXT    NOT NULL DEFAULT '',
    -- 先方の担当部署
    contact_department   TEXT    NOT NULL DEFAULT '',
    -- 自社の担当者
    staff_employee_id    INTEGER REFERENCES employee(id),
    -- 締日（31 = 月末）。請求書の締めに使う
    closing_day          INTEGER NOT NULL DEFAULT 31 CHECK (closing_day BETWEEN 1 AND 31),
    -- 入金予定日: 締め日から何か月後の何日か
    payment_month_offset INTEGER NOT NULL DEFAULT 1 CHECK (payment_month_offset BETWEEN 0 AND 6),
    payment_day          INTEGER NOT NULL DEFAULT 31 CHECK (payment_day BETWEEN 1 AND 31),
    note                 TEXT    NOT NULL DEFAULT '',
    is_active            INTEGER NOT NULL DEFAULT 1,
    created_at           TEXT    NOT NULL,
    created_by           INTEGER,
    updated_at           TEXT    NOT NULL,
    updated_by           INTEGER,
    deleted_at           TEXT,
    version              INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_customer_code ON customer(code) WHERE deleted_at IS NULL;
CREATE        INDEX ix_customer_name ON customer(name);
CREATE        INDEX ix_customer_kana ON customer(name_kana);
CREATE        INDEX ix_customer_staff ON customer(staff_employee_id);

-- 先方の担当者
CREATE TABLE customer_contact (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    customer_id INTEGER NOT NULL REFERENCES customer(id),
    name        TEXT    NOT NULL,
    name_kana   TEXT    NOT NULL DEFAULT '',
    title       TEXT    NOT NULL DEFAULT '',
    department  TEXT    NOT NULL DEFAULT '',
    phone       TEXT    NOT NULL DEFAULT '',
    mobile      TEXT    NOT NULL DEFAULT '',
    email       TEXT    NOT NULL DEFAULT '',
    is_primary  INTEGER NOT NULL DEFAULT 0,
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_customer_contact ON customer_contact(customer_id);

-- 対応履歴
CREATE TABLE customer_activity (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    customer_id INTEGER NOT NULL REFERENCES customer(id),
    contact_id  INTEGER REFERENCES customer_contact(id),
    occurred_on TEXT    NOT NULL,
    kind        TEXT    NOT NULL DEFAULT 'other'
                        CHECK (kind IN ('visit','call','email','meeting','other')),
    summary     TEXT    NOT NULL,
    detail      TEXT    NOT NULL DEFAULT '',
    employee_id INTEGER REFERENCES employee(id),
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_customer_activity ON customer_activity(customer_id, occurred_on);

-- -----------------------------------------------------------------------------
-- 税の内訳（発行時点の内訳を残す）
--
-- 適格請求書では税率ごとの対価の額と消費税額の記載が必要。
-- あとから税率マスターが変わっても、発行済み伝票の内訳が変わらないようにする。
-- -----------------------------------------------------------------------------
CREATE TABLE document_tax_summary (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    doc_type       TEXT    NOT NULL CHECK (doc_type IN ('quote','order','delivery','invoice')),
    doc_id         INTEGER NOT NULL,
    -- 税率（%）。10 / 8 / 0
    tax_rate       INTEGER NOT NULL,
    -- 税抜の対価の合計
    taxable_amount INTEGER NOT NULL DEFAULT 0,
    tax_amount     INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX ux_document_tax ON document_tax_summary(doc_type, doc_id, tax_rate);

-- -----------------------------------------------------------------------------
-- 見積
-- -----------------------------------------------------------------------------
CREATE TABLE quote (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    quote_no          TEXT    NOT NULL,
    customer_id       INTEGER NOT NULL REFERENCES customer(id),
    contact_id        INTEGER REFERENCES customer_contact(id),
    subject           TEXT    NOT NULL,
    quoted_on         TEXT    NOT NULL,
    valid_until       TEXT,
    -- draft(作成中) / pending(承認待ち) / confirmed(確定) / lost(失注) / expired(期限切れ)
    status            TEXT    NOT NULL DEFAULT 'draft'
                              CHECK (status IN ('draft','pending','confirmed','lost','expired')),
    -- 改訂: 元の見積を parent_quote_id で指す。revision は 0 から
    revision          INTEGER NOT NULL DEFAULT 0,
    parent_quote_id   INTEGER REFERENCES quote(id),
    staff_employee_id INTEGER REFERENCES employee(id),
    -- 金額（すべて円の整数）
    subtotal          INTEGER NOT NULL DEFAULT 0,
    discount          INTEGER NOT NULL DEFAULT 0,
    tax_total         INTEGER NOT NULL DEFAULT 0,
    total             INTEGER NOT NULL DEFAULT 0,
    note              TEXT    NOT NULL DEFAULT '',
    internal_note     TEXT    NOT NULL DEFAULT '',
    lost_reason       TEXT    NOT NULL DEFAULT '',
    confirmed_at      TEXT,
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_quote_no       ON quote(quote_no);
CREATE        INDEX ix_quote_customer ON quote(customer_id, quoted_on);
CREATE        INDEX ix_quote_status   ON quote(status);

CREATE TABLE quote_line (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    quote_id       INTEGER NOT NULL REFERENCES quote(id) ON DELETE CASCADE,
    line_no        INTEGER NOT NULL,
    item_name      TEXT    NOT NULL,
    spec           TEXT    NOT NULL DEFAULT '',
    -- 数量 × 1000（1.5 個 → 1500）
    quantity_milli INTEGER NOT NULL DEFAULT 1000,
    unit           TEXT    NOT NULL DEFAULT '式',
    unit_price     INTEGER NOT NULL DEFAULT 0,
    tax_rate       INTEGER NOT NULL DEFAULT 10,
    -- 明細金額（税抜）= unit_price × quantity_milli / 1000 を四捨五入したもの
    amount         INTEGER NOT NULL DEFAULT 0,
    note           TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_quote_line ON quote_line(quote_id, line_no);

-- -----------------------------------------------------------------------------
-- 受注
--   order は SQL の予約語のため sales_order とする
-- -----------------------------------------------------------------------------
CREATE TABLE sales_order (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    order_no          TEXT    NOT NULL,
    customer_id       INTEGER NOT NULL REFERENCES customer(id),
    contact_id        INTEGER REFERENCES customer_contact(id),
    subject           TEXT    NOT NULL,
    ordered_on        TEXT    NOT NULL,
    due_on            TEXT,
    -- open(受注済) / delivering(納品中) / delivered(納品完了) / closed(完了) / cancelled(取消)
    status            TEXT    NOT NULL DEFAULT 'open'
                              CHECK (status IN ('open','delivering','delivered','closed','cancelled')),
    source_quote_id   INTEGER REFERENCES quote(id),
    staff_employee_id INTEGER REFERENCES employee(id),
    subtotal          INTEGER NOT NULL DEFAULT 0,
    discount          INTEGER NOT NULL DEFAULT 0,
    tax_total         INTEGER NOT NULL DEFAULT 0,
    total             INTEGER NOT NULL DEFAULT 0,
    note              TEXT    NOT NULL DEFAULT '',
    cancelled_at      TEXT,
    cancel_reason     TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_order_no       ON sales_order(order_no);
CREATE        INDEX ix_order_customer ON sales_order(customer_id, ordered_on);
CREATE        INDEX ix_order_status   ON sales_order(status);
CREATE        INDEX ix_order_quote    ON sales_order(source_quote_id);

CREATE TABLE order_line (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id             INTEGER NOT NULL REFERENCES sales_order(id) ON DELETE CASCADE,
    line_no              INTEGER NOT NULL,
    source_quote_line_id INTEGER REFERENCES quote_line(id),
    item_name            TEXT    NOT NULL,
    spec                 TEXT    NOT NULL DEFAULT '',
    quantity_milli       INTEGER NOT NULL DEFAULT 1000,
    unit                 TEXT    NOT NULL DEFAULT '式',
    unit_price           INTEGER NOT NULL DEFAULT 0,
    tax_rate             INTEGER NOT NULL DEFAULT 10,
    amount               INTEGER NOT NULL DEFAULT 0,
    -- 納品済みの数量（分納の進捗）。納品の登録・取消で増減する
    delivered_milli      INTEGER NOT NULL DEFAULT 0,
    note                 TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_order_line ON order_line(order_id, line_no);

-- -----------------------------------------------------------------------------
-- 納品
-- -----------------------------------------------------------------------------
CREATE TABLE delivery (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    delivery_no   TEXT    NOT NULL,
    customer_id   INTEGER NOT NULL REFERENCES customer(id),
    order_id      INTEGER REFERENCES sales_order(id),
    delivered_on  TEXT    NOT NULL,
    -- issued(発行済) / cancelled(取消)
    status        TEXT    NOT NULL DEFAULT 'issued'
                          CHECK (status IN ('issued','cancelled')),
    subtotal      INTEGER NOT NULL DEFAULT 0,
    tax_total     INTEGER NOT NULL DEFAULT 0,
    total         INTEGER NOT NULL DEFAULT 0,
    note          TEXT    NOT NULL DEFAULT '',
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_delivery_no       ON delivery(delivery_no);
CREATE        INDEX ix_delivery_customer ON delivery(customer_id, delivered_on);
CREATE        INDEX ix_delivery_order    ON delivery(order_id);

CREATE TABLE delivery_line (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    delivery_id    INTEGER NOT NULL REFERENCES delivery(id) ON DELETE CASCADE,
    line_no        INTEGER NOT NULL,
    order_line_id  INTEGER REFERENCES order_line(id),
    item_name      TEXT    NOT NULL,
    spec           TEXT    NOT NULL DEFAULT '',
    quantity_milli INTEGER NOT NULL DEFAULT 1000,
    unit           TEXT    NOT NULL DEFAULT '式',
    unit_price     INTEGER NOT NULL DEFAULT 0,
    tax_rate       INTEGER NOT NULL DEFAULT 10,
    amount         INTEGER NOT NULL DEFAULT 0,
    -- 請求済みかどうか。合算請求で二重に請求しないための印
    invoiced       INTEGER NOT NULL DEFAULT 0,
    note           TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_delivery_line     ON delivery_line(delivery_id, line_no);
CREATE        INDEX ix_delivery_line_ord ON delivery_line(order_line_id);
CREATE        INDEX ix_delivery_line_inv ON delivery_line(invoiced);

-- -----------------------------------------------------------------------------
-- 請求
-- -----------------------------------------------------------------------------
CREATE TABLE invoice (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_no        TEXT    NOT NULL,
    customer_id       INTEGER NOT NULL REFERENCES customer(id),
    invoiced_on       TEXT    NOT NULL,
    -- 締め請求の対象期間
    period_from       TEXT,
    period_to         TEXT,
    payment_due_on    TEXT,
    -- draft(作成中) / pending(承認待ち) / issued(発行済) / cancelled(取消)
    status            TEXT    NOT NULL DEFAULT 'draft'
                              CHECK (status IN ('draft','pending','issued','cancelled')),
    subtotal          INTEGER NOT NULL DEFAULT 0,
    discount          INTEGER NOT NULL DEFAULT 0,
    tax_total         INTEGER NOT NULL DEFAULT 0,
    total             INTEGER NOT NULL DEFAULT 0,
    -- 入金済額。payment_allocation の合計をここへ反映する（一覧表示を速くするため）
    paid_amount       INTEGER NOT NULL DEFAULT 0,
    -- 発行時点の自社情報（あとで会社情報を変えても、発行済みの請求書は変わらない）
    issuer_name       TEXT    NOT NULL DEFAULT '',
    issuer_address    TEXT    NOT NULL DEFAULT '',
    issuer_tel        TEXT    NOT NULL DEFAULT '',
    issuer_reg_no     TEXT    NOT NULL DEFAULT '',
    issued_at         TEXT,
    issue_count       INTEGER NOT NULL DEFAULT 0,
    note              TEXT    NOT NULL DEFAULT '',
    cancelled_at      TEXT,
    cancel_reason     TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_invoice_no       ON invoice(invoice_no);
CREATE        INDEX ix_invoice_customer ON invoice(customer_id, invoiced_on);
CREATE        INDEX ix_invoice_status   ON invoice(status);
CREATE        INDEX ix_invoice_due      ON invoice(payment_due_on);

CREATE TABLE invoice_line (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id       INTEGER NOT NULL REFERENCES invoice(id) ON DELETE CASCADE,
    line_no          INTEGER NOT NULL,
    delivery_line_id INTEGER REFERENCES delivery_line(id),
    order_id         INTEGER REFERENCES sales_order(id),
    item_name        TEXT    NOT NULL,
    spec             TEXT    NOT NULL DEFAULT '',
    quantity_milli   INTEGER NOT NULL DEFAULT 1000,
    unit             TEXT    NOT NULL DEFAULT '式',
    unit_price       INTEGER NOT NULL DEFAULT 0,
    tax_rate         INTEGER NOT NULL DEFAULT 10,
    amount           INTEGER NOT NULL DEFAULT 0,
    note             TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_invoice_line     ON invoice_line(invoice_id, line_no);
CREATE        INDEX ix_invoice_line_dl  ON invoice_line(delivery_line_id);

-- 発行・取消・再発行の履歴（追記専用）
CREATE TABLE invoice_issue_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id INTEGER NOT NULL REFERENCES invoice(id) ON DELETE CASCADE,
    action     TEXT    NOT NULL CHECK (action IN ('issue','cancel','reissue')),
    acted_at   TEXT    NOT NULL,
    acted_by   INTEGER REFERENCES app_user(id),
    note       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX ix_invoice_issue_log ON invoice_issue_log(invoice_id, acted_at);

CREATE TRIGGER invoice_issue_log_no_update BEFORE UPDATE ON invoice_issue_log
BEGIN
    SELECT RAISE(ABORT, 'invoice_issue_log is append-only');
END;

CREATE TRIGGER invoice_issue_log_no_delete BEFORE DELETE ON invoice_issue_log
BEGIN
    SELECT RAISE(ABORT, 'invoice_issue_log is append-only');
END;

-- -----------------------------------------------------------------------------
-- 入金
-- -----------------------------------------------------------------------------
CREATE TABLE payment (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    customer_id INTEGER NOT NULL REFERENCES customer(id),
    paid_on     TEXT    NOT NULL,
    amount      INTEGER NOT NULL,
    method      TEXT    NOT NULL DEFAULT 'transfer'
                        CHECK (method IN ('transfer','cash','check','offset','other')),
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_payment_customer ON payment(customer_id, paid_on);
CREATE INDEX ix_payment_date     ON payment(paid_on);

-- 入金の請求への充当（消込）
--
-- 売上の「入金日ベース」集計はこの表を使う。
-- 請求書単位で数えると、分割入金のときに二重計上になるため。
CREATE TABLE payment_allocation (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    payment_id INTEGER NOT NULL REFERENCES payment(id) ON DELETE CASCADE,
    invoice_id INTEGER NOT NULL REFERENCES invoice(id),
    amount     INTEGER NOT NULL,
    created_at TEXT    NOT NULL,
    created_by INTEGER
);
CREATE UNIQUE INDEX ux_payment_allocation ON payment_allocation(payment_id, invoice_id);
CREATE        INDEX ix_alloc_invoice      ON payment_allocation(invoice_id);

-- -----------------------------------------------------------------------------
-- 採番規則の追加
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at)
VALUES ('customer', '顧客コード', 'C', 4, 'none', '', 1,
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 権限
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'sales.customer:read'    AS permission UNION ALL
    SELECT 'sales.customer:create'  UNION ALL
    SELECT 'sales.customer:update'  UNION ALL
    SELECT 'sales.customer:delete'  UNION ALL
    SELECT 'sales.quote:read'       UNION ALL
    SELECT 'sales.quote:create'     UNION ALL
    SELECT 'sales.quote:update'     UNION ALL
    SELECT 'sales.quote:delete'     UNION ALL
    SELECT 'sales.order:read'       UNION ALL
    SELECT 'sales.order:create'     UNION ALL
    SELECT 'sales.order:update'     UNION ALL
    SELECT 'sales.order:cancel'     UNION ALL
    SELECT 'sales.delivery:read'    UNION ALL
    SELECT 'sales.delivery:create'  UNION ALL
    SELECT 'sales.delivery:cancel'  UNION ALL
    SELECT 'sales.invoice:read'     UNION ALL
    SELECT 'sales.invoice:create'   UNION ALL
    SELECT 'sales.invoice:issue'    UNION ALL
    SELECT 'sales.invoice:cancel'   UNION ALL
    SELECT 'sales.payment:read'     UNION ALL
    SELECT 'sales.payment:create'   UNION ALL
    SELECT 'sales.payment:delete'   UNION ALL
    SELECT 'sales.report:read'
) p
WHERE r.code = 'admin';

-- 承認者: 参照と、承認に必要なもの
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'sales.customer:read' AS permission UNION ALL
    SELECT 'sales.quote:read'    UNION ALL
    SELECT 'sales.order:read'    UNION ALL
    SELECT 'sales.delivery:read' UNION ALL
    SELECT 'sales.invoice:read'  UNION ALL
    SELECT 'sales.payment:read'  UNION ALL
    SELECT 'sales.report:read'
) p
WHERE r.code = 'approver';

-- 一般社員: 販売業務を行える（取消・発行は除く）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'sales.customer:read'   AS permission UNION ALL
    SELECT 'sales.customer:create' UNION ALL
    SELECT 'sales.customer:update' UNION ALL
    SELECT 'sales.quote:read'      UNION ALL
    SELECT 'sales.quote:create'    UNION ALL
    SELECT 'sales.quote:update'    UNION ALL
    SELECT 'sales.order:read'      UNION ALL
    SELECT 'sales.order:create'    UNION ALL
    SELECT 'sales.order:update'    UNION ALL
    SELECT 'sales.delivery:read'   UNION ALL
    SELECT 'sales.delivery:create' UNION ALL
    SELECT 'sales.invoice:read'    UNION ALL
    SELECT 'sales.invoice:create'  UNION ALL
    SELECT 'sales.payment:read'
) p
WHERE r.code = 'employee';

-- 閲覧専用: 参照のみ
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'sales.customer:read' AS permission UNION ALL
    SELECT 'sales.quote:read'    UNION ALL
    SELECT 'sales.order:read'    UNION ALL
    SELECT 'sales.delivery:read' UNION ALL
    SELECT 'sales.invoice:read'  UNION ALL
    SELECT 'sales.payment:read'  UNION ALL
    SELECT 'sales.report:read'
) p
WHERE r.code = 'viewer';
