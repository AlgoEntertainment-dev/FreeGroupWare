-- =============================================================================
-- 0005 採番の期ごとカウンターと、販売の二重計上を防ぐ DB レベルの歯止め
--
-- アプリ側でも同じ検査をしているが、ここで DB にも同じ規則を持たせる。
-- アプリの不具合や将来の改修で検査が抜けても、壊れたデータを作らせないため。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 採番カウンターを「期」ごとに持つ
--
-- 以前は numbering_rule に「現在の期」1 つだけを持っていた。そのため
-- 過去の日付の伝票を登録すると期が切り替わり、現在の期の番号が 1 から
-- 振り直されて衝突した。期ごとにカウンターを分けてこれを防ぐ。
-- -----------------------------------------------------------------------------
CREATE TABLE numbering_counter (
    code       TEXT    NOT NULL,
    period     TEXT    NOT NULL,
    next_seq   INTEGER NOT NULL DEFAULT 1 CHECK (next_seq >= 1),
    updated_at TEXT    NOT NULL,
    version    INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (code, period)
);

INSERT INTO numbering_counter (code, period, next_seq, updated_at)
SELECT code, current_period, next_seq, updated_at
FROM numbering_rule
WHERE next_seq > 1;

-- -----------------------------------------------------------------------------
-- 再送の控え
--
-- 二重クリックや通信の再試行で、同じ登録が 2 回届くことがある。
-- 画面は登録ごとに一意のキーを送り、同じキーが再び届いたら
-- 新しく作らずに最初の結果を返す（納品・入金の二重計上を防ぐ）。
-- -----------------------------------------------------------------------------
CREATE TABLE request_key (
    key           TEXT    PRIMARY KEY,
    resource_type TEXT    NOT NULL,
    resource_id   INTEGER NOT NULL,
    created_by    INTEGER,
    created_at    TEXT    NOT NULL
);

-- -----------------------------------------------------------------------------
-- 見積 1 件から作れる有効な受注は 1 件
-- （取消した受注は数えない。取り消せば作り直せる）
-- -----------------------------------------------------------------------------
CREATE UNIQUE INDEX ux_order_source_quote ON sales_order(source_quote_id)
    WHERE source_quote_id IS NOT NULL AND status <> 'cancelled' AND deleted_at IS NULL;

-- -----------------------------------------------------------------------------
-- 過剰納品の防止
-- 納品済み数量は 0 以上、受注数量以下でなければならない
-- -----------------------------------------------------------------------------
CREATE TRIGGER order_line_delivered_range_on_update
BEFORE UPDATE OF delivered_milli, quantity_milli ON order_line
WHEN NEW.delivered_milli < 0 OR NEW.delivered_milli > NEW.quantity_milli
BEGIN
    SELECT RAISE(ABORT, 'over_delivery');
END;

CREATE TRIGGER order_line_delivered_range_on_insert
BEFORE INSERT ON order_line
WHEN NEW.delivered_milli < 0 OR NEW.delivered_milli > NEW.quantity_milli
BEGIN
    SELECT RAISE(ABORT, 'over_delivery');
END;

-- -----------------------------------------------------------------------------
-- 同じ納品明細を二重に請求しない（取消済みの請求書は除く）
-- -----------------------------------------------------------------------------
CREATE TRIGGER invoice_line_no_double_billing
BEFORE INSERT ON invoice_line
WHEN NEW.delivery_line_id IS NOT NULL AND EXISTS (
    SELECT 1
    FROM invoice_line il
    JOIN invoice i ON i.id = il.invoice_id
    WHERE il.delivery_line_id = NEW.delivery_line_id
      AND i.status <> 'cancelled'
      AND i.deleted_at IS NULL
)
BEGIN
    SELECT RAISE(ABORT, 'double_billing');
END;

-- -----------------------------------------------------------------------------
-- 入金の取消
-- 行は消さずに取消の印を付ける（いつ・なぜ取り消したかを残す）
-- -----------------------------------------------------------------------------
ALTER TABLE payment ADD COLUMN cancelled_at TEXT;
ALTER TABLE payment ADD COLUMN cancel_reason TEXT NOT NULL DEFAULT '';

-- 請求額を超える充当（消込）をさせない
CREATE TRIGGER payment_allocation_not_over_invoice
BEFORE INSERT ON payment_allocation
WHEN NEW.amount <= 0 OR (
    SELECT COALESCE(SUM(pa.amount), 0)
    FROM payment_allocation pa
    JOIN payment p ON p.id = pa.payment_id
    WHERE pa.invoice_id = NEW.invoice_id
      AND p.cancelled_at IS NULL
      AND p.deleted_at IS NULL
) + NEW.amount > (SELECT total FROM invoice WHERE id = NEW.invoice_id)
BEGIN
    SELECT RAISE(ABORT, 'over_allocation');
END;

-- -----------------------------------------------------------------------------
-- 売上集計（期間指定）を速くするための索引
-- -----------------------------------------------------------------------------
CREATE INDEX ix_order_ordered_on      ON sales_order(ordered_on);
CREATE INDEX ix_delivery_delivered_on ON delivery(delivered_on);
CREATE INDEX ix_invoice_invoiced_on   ON invoice(invoiced_on);
