-- gyomu:change=transforming
-- =============================================================================
-- 0096: 購買（発注 → 承認 → 発注書発行 → 入荷・検収 → 仕入計上 → 買掛・支払予定 → 支払記録）
--
-- 背景（2026-09-25 に持ち主が決めた）
--
-- **販売の裏返しでは済まない**。買う側にしか無い決まりを、先に書いておく。
--
--   1. 分けて数える単位が 3 つある
--      発注（頼んだ量）・入荷（届いた量）・仕入（金額として計上した量）は、
--      それぞれ別の日に別の量で起きる。部分入荷が当たり前で、
--      「頼んだけど来ない残り（未入荷残）」を持ち続ける必要がある。
--      売る側の納品は自社が出す側なので、ここまでずれない。
--
--   2. 検収が入る
--      届いた（入荷）と、受け取ってよい（検収）は別。検収で数が減ることがある
--      （不良・員数違い）。**仕入に計上するのは検収した量**。
--
--   3. 相手の請求書が来る
--      自社が作る請求書と違い、金額は相手が決める。発注額と相手の請求額が
--      食い違うことがあるので、**両方を持って差を見せる**（purchase.order_amount）。
--
--   4. 支払は「何に対して」が 1 対 1 でない
--      1 回の振込で複数の買掛をまとめて払う・1 つの買掛を分けて払う、の両方がある。
--      充当（supplier_payment_allocation）を別の表にして、
--      **買掛ごとの充当合計が、その買掛の金額を超えない**ようにする。
--
--   5. 経費精算と二重計上しやすい
--      同じ支出を「経費精算」と「購買」の両方から入れられると、原価が二重になる。
--      役割を分ける:
--        購買   … 会社が仕入先へ支払うもの（買掛が立つ）
--        経費精算 … 社員が立て替えたものを会社が本人へ返すもの（買掛は立たない）
--      仕入の行に expense_claim_id を持たせ、**立て替えから起票した仕入は
--      買掛を作らない**（払う相手が仕入先ではなく社員のため）。
--
-- **在庫を二重に増減させない**
--   stock_move は追記専用なので、取り消しは「逆の記録」で行う。
--   検収 1 行につき在庫の増減は 1 回だけ、を UNIQUE で担保する
--   （stock_move.source_type + source_id）。やり直しても 2 回入らない。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 0) 在庫の増減に「どこから来たか」を持たせる（二重計上を止める要）
-- -----------------------------------------------------------------------------
ALTER TABLE stock_move ADD COLUMN source_type TEXT NOT NULL DEFAULT '';
ALTER TABLE stock_move ADD COLUMN source_id   INTEGER;
-- 同じもとからの増減は 1 回だけ
CREATE UNIQUE INDEX ux_stock_move_source
    ON stock_move(source_type, source_id) WHERE source_type <> '' AND source_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- 1) 発注
-- -----------------------------------------------------------------------------
CREATE TABLE purchase_order (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    order_no      TEXT    NOT NULL,
    supplier_id   INTEGER NOT NULL REFERENCES supplier(id),
    ordered_on    TEXT    NOT NULL,
    -- 希望納期
    due_on        TEXT,
    -- draft: 作成中 / pending: 承認待ち / approved: 承認済（まだ出していない） /
    -- issued: 発注書を出した / closed: 完了（全部入荷した・締めた） / cancelled: 取消
    status        TEXT    NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft','pending','approved','issued','closed','cancelled')),
    subtotal      INTEGER NOT NULL DEFAULT 0,
    tax_total     INTEGER NOT NULL DEFAULT 0,
    total         INTEGER NOT NULL DEFAULT 0,
    -- 自社の担当・部署・案件
    staff_employee_id INTEGER REFERENCES employee(id),
    department_id     INTEGER REFERENCES department(id),
    project_id        INTEGER REFERENCES project(id),
    -- 届け先（自社の住所と違う場合）
    ship_to       TEXT    NOT NULL DEFAULT '',
    note          TEXT    NOT NULL DEFAULT '',
    -- 発注書を出した記録
    issued_at     TEXT,
    issue_count   INTEGER NOT NULL DEFAULT 0,
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_purchase_order_no ON purchase_order(order_no);
CREATE INDEX ix_purchase_order_supplier ON purchase_order(supplier_id, ordered_on DESC);
CREATE INDEX ix_purchase_order_status   ON purchase_order(status, ordered_on DESC);
CREATE INDEX ix_purchase_order_project  ON purchase_order(project_id) WHERE project_id IS NOT NULL;

CREATE TABLE purchase_order_line (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    purchase_order_id INTEGER NOT NULL REFERENCES purchase_order(id) ON DELETE CASCADE,
    line_no          INTEGER NOT NULL,
    -- 在庫品なら item を指す。NULL は在庫を動かさない購買（サービス・経費）
    item_id          INTEGER REFERENCES item(id),
    item_name        TEXT    NOT NULL,
    spec             TEXT    NOT NULL DEFAULT '',
    quantity_milli   INTEGER NOT NULL DEFAULT 1000 CHECK (quantity_milli > 0),
    unit             TEXT    NOT NULL DEFAULT '個',
    unit_price       INTEGER NOT NULL DEFAULT 0 CHECK (unit_price >= 0),
    tax_rate         INTEGER NOT NULL DEFAULT 10 CHECK (tax_rate IN (0,8,10)),
    amount           INTEGER NOT NULL DEFAULT 0,
    -- 検収した量の合計（goods_receipt_line から積む。未入荷残 = quantity_milli - accepted_milli）
    accepted_milli   INTEGER NOT NULL DEFAULT 0 CHECK (accepted_milli >= 0),
    -- 経費の区分（在庫を動かさない購買で、原価・会計の振り分けに使う）
    expense_category TEXT    NOT NULL DEFAULT '',
    note             TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_purchase_order_line ON purchase_order_line(purchase_order_id, line_no);
CREATE INDEX ix_purchase_order_line_item  ON purchase_order_line(item_id) WHERE item_id IS NOT NULL;

-- 発注書の発行・取消の記録（追記専用）
CREATE TABLE purchase_order_log (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    purchase_order_id INTEGER NOT NULL REFERENCES purchase_order(id) ON DELETE CASCADE,
    action            TEXT    NOT NULL CHECK (action IN ('issue','reissue','cancel','close','reopen')),
    reason            TEXT    NOT NULL DEFAULT '',
    acted_at          TEXT    NOT NULL,
    acted_by          INTEGER
);
CREATE INDEX ix_purchase_order_log ON purchase_order_log(purchase_order_id, id DESC);
CREATE TRIGGER purchase_order_log_no_update BEFORE UPDATE ON purchase_order_log
BEGIN
    SELECT RAISE(ABORT, 'purchase_order_log is append-only');
END;

-- -----------------------------------------------------------------------------
-- 2) 入荷・検収
--    「届いた量」と「受け取ってよい量」を分けて持つ。仕入に載るのは検収した量。
-- -----------------------------------------------------------------------------
CREATE TABLE goods_receipt (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    receipt_no        TEXT    NOT NULL,
    purchase_order_id INTEGER NOT NULL REFERENCES purchase_order(id),
    supplier_id       INTEGER NOT NULL REFERENCES supplier(id),
    received_on       TEXT    NOT NULL,
    -- draft: 入力中 / confirmed: 検収した（在庫が動く） / cancelled: 取り消した
    status            TEXT    NOT NULL DEFAULT 'draft'
                              CHECK (status IN ('draft','confirmed','cancelled')),
    inspected_by      INTEGER REFERENCES app_user(id),
    inspected_at      TEXT,
    note              TEXT    NOT NULL DEFAULT '',
    cancelled_at      TEXT,
    cancel_reason     TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    version           INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_goods_receipt_no ON goods_receipt(receipt_no);
CREATE INDEX ix_goods_receipt_po       ON goods_receipt(purchase_order_id, received_on);
CREATE INDEX ix_goods_receipt_supplier ON goods_receipt(supplier_id, received_on DESC);

CREATE TABLE goods_receipt_line (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    goods_receipt_id      INTEGER NOT NULL REFERENCES goods_receipt(id) ON DELETE CASCADE,
    purchase_order_line_id INTEGER NOT NULL REFERENCES purchase_order_line(id),
    -- 届いた量
    received_milli        INTEGER NOT NULL CHECK (received_milli > 0),
    -- 受け取ってよい量（不良・員数違いを引いたもの）。0 は全数を返す
    accepted_milli        INTEGER NOT NULL CHECK (accepted_milli >= 0),
    -- 受け取らなかった理由
    reject_reason         TEXT   NOT NULL DEFAULT '',
    note                  TEXT   NOT NULL DEFAULT '',
    CHECK (accepted_milli <= received_milli)
);
CREATE INDEX ix_goods_receipt_line     ON goods_receipt_line(goods_receipt_id);
CREATE INDEX ix_goods_receipt_line_pol ON goods_receipt_line(purchase_order_line_id);

-- -----------------------------------------------------------------------------
-- 3) 仕入計上（買掛のもと）
--    kind = 'purchase' は仕入、'return' は仕入返品（金額は負で持たず、kind で向きを示す）
-- -----------------------------------------------------------------------------
CREATE TABLE purchase (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    purchase_no       TEXT    NOT NULL,
    supplier_id       INTEGER NOT NULL REFERENCES supplier(id),
    -- もとになった入荷（無しでも作れる。サービス・経費の仕入）
    goods_receipt_id  INTEGER REFERENCES goods_receipt(id),
    purchase_order_id INTEGER REFERENCES purchase_order(id),
    purchased_on      TEXT    NOT NULL,
    kind              TEXT    NOT NULL DEFAULT 'purchase'
                              CHECK (kind IN ('purchase','return')),
    -- draft: 作成中 / confirmed: 計上した（買掛が立つ） / cancelled: 取り消した
    status            TEXT    NOT NULL DEFAULT 'draft'
                              CHECK (status IN ('draft','confirmed','cancelled')),
    subtotal          INTEGER NOT NULL DEFAULT 0,
    tax_total         INTEGER NOT NULL DEFAULT 0,
    total             INTEGER NOT NULL DEFAULT 0,
    -- **発注のときの金額**（相手の請求額との差を見せるために控える）
    order_amount      INTEGER NOT NULL DEFAULT 0,
    -- 相手の請求書の番号（元ファイルは電子取引データ保存へ、
    -- electronic_transaction_link で紐づける。別の紐づけ方を作らない）
    supplier_invoice_no TEXT  NOT NULL DEFAULT '',
    -- 立て替え（経費精算）から起票したものは、**買掛を作らない**
    expense_claim_id  INTEGER REFERENCES expense_claim(id),
    note              TEXT    NOT NULL DEFAULT '',
    confirmed_at      TEXT,
    cancelled_at      TEXT,
    cancel_reason     TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    version           INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_purchase_no       ON purchase(purchase_no);
CREATE INDEX ix_purchase_supplier        ON purchase(supplier_id, purchased_on DESC);
CREATE INDEX ix_purchase_status          ON purchase(status, purchased_on DESC);
CREATE INDEX ix_purchase_receipt         ON purchase(goods_receipt_id) WHERE goods_receipt_id IS NOT NULL;
CREATE INDEX ix_purchase_expense         ON purchase(expense_claim_id) WHERE expense_claim_id IS NOT NULL;
-- 同じ立て替えから仕入を 2 回起票しない
CREATE UNIQUE INDEX ux_purchase_expense  ON purchase(expense_claim_id) WHERE expense_claim_id IS NOT NULL;

CREATE TABLE purchase_line (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    purchase_id            INTEGER NOT NULL REFERENCES purchase(id) ON DELETE CASCADE,
    line_no                INTEGER NOT NULL,
    purchase_order_line_id INTEGER REFERENCES purchase_order_line(id),
    item_id                INTEGER REFERENCES item(id),
    item_name              TEXT    NOT NULL,
    spec                   TEXT    NOT NULL DEFAULT '',
    quantity_milli         INTEGER NOT NULL DEFAULT 1000 CHECK (quantity_milli > 0),
    unit                   TEXT    NOT NULL DEFAULT '個',
    unit_price             INTEGER NOT NULL DEFAULT 0 CHECK (unit_price >= 0),
    tax_rate               INTEGER NOT NULL DEFAULT 10 CHECK (tax_rate IN (0,8,10)),
    amount                 INTEGER NOT NULL DEFAULT 0,
    expense_category       TEXT    NOT NULL DEFAULT '',
    note                   TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_purchase_line ON purchase_line(purchase_id, line_no);

-- -----------------------------------------------------------------------------
-- 4) 買掛（支払予定）
--    仕入 1 件につき 1 つ立てる。支払は充当で減らす（この表の金額は書き換えない）
-- -----------------------------------------------------------------------------
CREATE TABLE payable (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    supplier_id  INTEGER NOT NULL REFERENCES supplier(id),
    purchase_id  INTEGER NOT NULL REFERENCES purchase(id),
    -- 締めの日と、そこから決まる支払期日
    closed_on    TEXT,
    due_on       TEXT    NOT NULL,
    -- 金額（税込）。仕入なら正、仕入返品なら負
    amount       INTEGER NOT NULL,
    -- open: 未払い / partial: 一部払い / paid: 払い終わった / cancelled: 取り消した
    status       TEXT    NOT NULL DEFAULT 'open'
                         CHECK (status IN ('open','partial','paid','cancelled')),
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL,
    version      INTEGER NOT NULL DEFAULT 1
);
-- 仕入 1 件に買掛は 1 つだけ（二重計上を止める）
CREATE UNIQUE INDEX ux_payable_purchase ON payable(purchase_id);
CREATE INDEX ix_payable_supplier ON payable(supplier_id, due_on);
CREATE INDEX ix_payable_due      ON payable(status, due_on);

-- -----------------------------------------------------------------------------
-- 5) 支払の記録と、買掛への充当
--    **銀行への振込は行わない。**払ったことを記録するだけ。
-- -----------------------------------------------------------------------------
CREATE TABLE supplier_payment (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    payment_no   TEXT    NOT NULL,
    supplier_id  INTEGER NOT NULL REFERENCES supplier(id),
    paid_on      TEXT    NOT NULL,
    amount       INTEGER NOT NULL CHECK (amount > 0),
    method       TEXT    NOT NULL DEFAULT 'bank'
                         CHECK (method IN ('bank','cash','note','debit','other')),
    -- 振込手数料など（当方負担のとき、充当の合計と金額の差になる）
    fee          INTEGER NOT NULL DEFAULT 0 CHECK (fee >= 0),
    note         TEXT    NOT NULL DEFAULT '',
    status       TEXT    NOT NULL DEFAULT 'confirmed'
                         CHECK (status IN ('confirmed','cancelled')),
    cancelled_at TEXT,
    cancel_reason TEXT   NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL,
    created_by   INTEGER,
    updated_at   TEXT    NOT NULL,
    updated_by   INTEGER,
    version      INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_supplier_payment_no ON supplier_payment(payment_no);
CREATE INDEX ix_supplier_payment ON supplier_payment(supplier_id, paid_on DESC);

CREATE TABLE supplier_payment_allocation (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    supplier_payment_id INTEGER NOT NULL REFERENCES supplier_payment(id) ON DELETE CASCADE,
    payable_id          INTEGER NOT NULL REFERENCES payable(id),
    amount              INTEGER NOT NULL CHECK (amount <> 0),
    created_at          TEXT    NOT NULL
);
-- 1 回の支払から同じ買掛へ 2 行足さない（まとめるときは 1 行にする）
CREATE UNIQUE INDEX ux_payment_alloc ON supplier_payment_allocation(supplier_payment_id, payable_id);
CREATE INDEX ix_payment_alloc_payable ON supplier_payment_allocation(payable_id);

-- -----------------------------------------------------------------------------
-- 6) 採番の決まり
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at) VALUES
 ('purchase_order',   '発注番号',   'PO-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('goods_receipt',    '入荷番号',   'GR-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('purchase',         '仕入番号',   'PU-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('supplier_payment', '支払番号',   'SP-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 7) 承認の対象（発注。**既定は「承認が要る」**）
--     金額の大きい買い物は、もう 1 人の目を通すのがふつうのため
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
VALUES ('purchase_order', 'purchase', '発注',
        '仕入先へ発注する前に承認をもらう。承認されるまで発注書を出せません',
        1, 95, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 8) 電子取引データ保存のリンクに、買う側の種類を足す
--
--    仕入先から受け取った請求書・納品書を、**既存の保存の仕組みにそのまま
--    紐づける**（別の保存先を作らない）。CHECK は変えられないので、表を作り直す。
-- -----------------------------------------------------------------------------
CREATE TABLE electronic_transaction_link_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    etrans_id  INTEGER NOT NULL REFERENCES electronic_transaction(id),
    -- 相手の種類。売る側 + 買う側
    doc_type   TEXT    NOT NULL CHECK (doc_type IN
                   ('customer','quote','sales_order','delivery','invoice','credit_note','payment',
                    'supplier','purchase_order','purchase','supplier_payment')),
    doc_id     INTEGER NOT NULL,
    doc_no     TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL,
    created_by INTEGER
);
INSERT INTO electronic_transaction_link_new (id, etrans_id, doc_type, doc_id, doc_no, created_at, created_by)
SELECT id, etrans_id, doc_type, doc_id, doc_no, created_at, created_by FROM electronic_transaction_link;
DROP TABLE electronic_transaction_link;
ALTER TABLE electronic_transaction_link_new RENAME TO electronic_transaction_link;
CREATE UNIQUE INDEX ux_etrans_link     ON electronic_transaction_link(etrans_id, doc_type, doc_id);
CREATE        INDEX ix_etrans_link_doc ON electronic_transaction_link(doc_type, doc_id);
CREATE        INDEX ix_etrans_link_no  ON electronic_transaction_link(doc_no);
