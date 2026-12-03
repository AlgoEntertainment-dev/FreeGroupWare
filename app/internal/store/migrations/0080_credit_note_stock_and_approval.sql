-- gyomu:change=transforming
-- =============================================================================
-- 0080 返品の在庫の扱いと、返還請求書の承認（docs/adr/0059 §6・§7）
--
--   * credit_note_stock: 返還請求書（返品）のあとの、品物の扱いを 1 件ずつ記録する。
--     返還請求書そのものは在庫を動かさない。動かすのは、この記録を作ったときだけ
--     （良品として在庫に戻す・不良品として別の置き場へ・廃棄・在庫は動かさない〈金額だけの値引き・
--     役務の取消・返金だけ〉）。品目・数量・置き場・ロットを確かめて残し、process_key（処理の番号）の
--     一意の索引で、同じ処理を二度は行えないようにする
--   * credit_note_request・credit_note_request_line: 返還請求書の申請（承認が要る設定のとき）。
--     承認されるまで返還請求書は作らない（番号も採らない・売上も在庫も動かない）。承認された時点で
--     返還請求書を発行する
--   * 承認の対象 credit_note_issue（会社ごとに「承認が要る」を切り替える。既定は要らない）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 返品のあとの品物の扱い
-- -----------------------------------------------------------------------------
CREATE TABLE credit_note_stock (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    credit_note_id      INTEGER NOT NULL REFERENCES credit_note(id),
    -- どの明細の品物か（明細に結びつかない扱いもある）
    credit_note_line_id INTEGER REFERENCES credit_note_line(id),
    -- to_stock（良品として在庫に戻す）/ to_defective（不良品として別の置き場へ。使える在庫には戻さない）/
    -- scrap（廃棄）/ none（在庫は動かさない）
    disposition         TEXT    NOT NULL CHECK (disposition IN ('to_stock','to_defective','scrap','none')),
    -- none のときの理由: money_discount（金額だけの値引き）/ service_cancelled（役務の取消）/
    -- refund_only（返金だけで品物の動きなし）/ not_returned（品物は返ってきていない）/ other
    reason_kind         TEXT    NOT NULL DEFAULT '',
    -- 動かす品物（在庫の品目）。none のときは空でよい
    item_id             INTEGER REFERENCES item(id),
    quantity_milli      INTEGER NOT NULL DEFAULT 0 CHECK (quantity_milli >= 0),
    -- 置き場とロット（確かめた内容をそのまま残す）
    location            TEXT    NOT NULL DEFAULT '',
    lot_no              TEXT    NOT NULL DEFAULT '',
    -- 処理の番号（同じ処理を二度行わないための鍵。アプリが決める）
    process_key         TEXT    NOT NULL,
    -- 実際に動かした在庫の記録（動かさないときは NULL）
    stock_move_id       INTEGER REFERENCES stock_move(id),
    note                TEXT    NOT NULL DEFAULT '',
    created_at          TEXT    NOT NULL,
    created_by          INTEGER
);
-- 同じ処理は 1 回だけ（二重に在庫が増えないための、DB の側の歯止め）
CREATE UNIQUE INDEX ux_credit_note_stock_process ON credit_note_stock(process_key);
-- 1 つの明細の扱いは 1 回だけ
CREATE UNIQUE INDEX ux_credit_note_stock_line ON credit_note_stock(credit_note_line_id) WHERE credit_note_line_id IS NOT NULL;
CREATE UNIQUE INDEX ux_credit_note_stock_move ON credit_note_stock(stock_move_id) WHERE stock_move_id IS NOT NULL;
CREATE        INDEX ix_credit_note_stock_note ON credit_note_stock(credit_note_id);
CREATE        INDEX ix_credit_note_stock_by   ON credit_note_stock(created_by);

-- 扱いの記録は、あとから変えない・消さない（在庫を動かした証跡のため）
CREATE TRIGGER credit_note_stock_no_update BEFORE UPDATE ON credit_note_stock
BEGIN
    SELECT RAISE(ABORT, 'credit_note_stock is append-only');
END;
CREATE TRIGGER credit_note_stock_no_delete BEFORE DELETE ON credit_note_stock
BEGIN
    SELECT RAISE(ABORT, 'credit_note_stock is append-only');
END;
-- 在庫を動かす扱い（良品として戻す）には、品目と数量が要る
CREATE TRIGGER credit_note_stock_needs_item BEFORE INSERT ON credit_note_stock
WHEN NEW.disposition = 'to_stock' AND (NEW.item_id IS NULL OR NEW.quantity_milli <= 0)
BEGIN
    SELECT RAISE(ABORT, 'credit_note_stock_needs_item');
END;

-- -----------------------------------------------------------------------------
-- 2) 返還請求書の申請（承認が要る設定のとき）
-- -----------------------------------------------------------------------------
CREATE TABLE credit_note_request (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id     INTEGER NOT NULL REFERENCES invoice(id),
    customer_id    INTEGER NOT NULL REFERENCES customer(id),
    department_id  INTEGER REFERENCES department(id),
    kind           TEXT    NOT NULL CHECK (kind IN ('return','discount','rebate','other')),
    credited_on    TEXT    NOT NULL,
    reason         TEXT    NOT NULL DEFAULT '',
    note           TEXT    NOT NULL DEFAULT '',
    -- 申請した時点の見込みの金額（発行のときに計算し直す）
    subtotal       INTEGER NOT NULL DEFAULT 0,
    tax_total      INTEGER NOT NULL DEFAULT 0,
    total          INTEGER NOT NULL DEFAULT 0,
    -- draft（申請前）/ pending（承認待ち）/ issued（承認され、返還請求書を発行した）/
    -- returned（差戻し）/ rejected（却下）/ withdrawn（取下げ）
    status         TEXT    NOT NULL DEFAULT 'draft'
                   CHECK (status IN ('draft','pending','issued','returned','rejected','withdrawn')),
    -- 承認されて発行した返還請求書
    credit_note_id INTEGER REFERENCES credit_note(id),
    issued_at      TEXT,
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER,
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_credit_note_request_invoice ON credit_note_request(invoice_id, status);
CREATE INDEX ix_credit_note_request_by      ON credit_note_request(created_by);
-- 同じ請求書で、決まっていない申請は 1 つだけ
CREATE UNIQUE INDEX ux_credit_note_request_open ON credit_note_request(invoice_id)
    WHERE status IN ('draft','pending','returned') AND deleted_at IS NULL;

CREATE TABLE credit_note_request_line (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id      INTEGER NOT NULL REFERENCES credit_note_request(id) ON DELETE CASCADE,
    line_no         INTEGER NOT NULL,
    invoice_line_id INTEGER NOT NULL REFERENCES invoice_line(id),
    -- 返品の数量 × 1000（値引き・割戻しは 0）
    quantity_milli  INTEGER NOT NULL DEFAULT 0,
    -- 値引き・割戻しの金額（税抜）
    amount          INTEGER NOT NULL DEFAULT 0,
    note            TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_credit_note_request_line ON credit_note_request_line(request_id, line_no);

-- -----------------------------------------------------------------------------
-- 3) 承認の対象（会社ごとに切り替える。既定は「承認は要らない」）
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
VALUES ('credit_note_issue', 'invoice', '返還請求書の発行',
        '返品・値引き（適格返還請求書）を発行する前に承認をもらう。承認されるまで発行せず、売上も在庫も動かしません',
        0, 55, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));
