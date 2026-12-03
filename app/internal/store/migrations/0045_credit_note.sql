-- gyomu:change=transforming
-- =============================================================================
-- 0045 返還請求書（適格返還請求書。返品・値引き・割戻し）と、請求書の返還済みの額（docs/adr/0051）
--
--   * credit_note・credit_note_line・credit_note_tax: 発行済みの請求書に対する返品・値引き・割戻しなどの
--     売上げに係る対価の返還等。作ると同時に発行し（帳票の内容は sales_document_snapshot に固定）、あとから変えない。
--     間違えたときは取り消して（記録は残す）作り直す
--   * invoice.credited_amount: その請求書に対して発行した返還請求書（取り消していないもの）の税込の合計。
--     請求書の残高 ＝ 合計 − 入金済み − 返還済み
--   * 請求書の明細ごとに、返還の合計（税抜）が明細の金額を超えないことを DB でも守る
--   * 入金の充当は「請求書の合計 − 返還済み」を超えない（0005 の trigger を置き換える）
--   * 返還請求書・明細・税率ごとの内訳は、削除とごみ箱への移動を断る（発行した帳票として残す）
--   * 採番の規則 credit_note（返還番号。H-）
-- =============================================================================

CREATE TABLE credit_note (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    credit_no     TEXT    NOT NULL,
    invoice_id    INTEGER NOT NULL REFERENCES invoice(id),
    customer_id   INTEGER NOT NULL REFERENCES customer(id),
    -- 担当部署（元の請求書の担当部署を引き継ぐ。見られる範囲は元の請求書と同じ）
    department_id INTEGER REFERENCES department(id),
    -- return（返品）/ discount（値引き）/ rebate（割戻し・販売奨励金）/ other（その他の対価の返還等）
    kind          TEXT    NOT NULL CHECK (kind IN ('return','discount','rebate','other')),
    -- 売上げに係る対価の返還等を行う日
    credited_on   TEXT    NOT NULL,
    -- issued（発行済み）/ cancelled（取消。記録は残る）
    status        TEXT    NOT NULL DEFAULT 'issued' CHECK (status IN ('issued','cancelled')),
    reason        TEXT    NOT NULL DEFAULT '',
    -- 返還等の金額（正の数。税抜の合計・消費税・税込の合計）
    subtotal      INTEGER NOT NULL DEFAULT 0,
    tax_total     INTEGER NOT NULL DEFAULT 0,
    total         INTEGER NOT NULL DEFAULT 0,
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
CREATE UNIQUE INDEX ux_credit_note_no      ON credit_note(credit_no);
CREATE        INDEX ix_credit_note_invoice ON credit_note(invoice_id);
CREATE        INDEX ix_credit_note_customer ON credit_note(customer_id, credited_on);
CREATE        INDEX ix_credit_note_by      ON credit_note(created_by);

CREATE TABLE credit_note_line (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    credit_note_id  INTEGER NOT NULL REFERENCES credit_note(id),
    line_no         INTEGER NOT NULL,
    -- 返還等の基になった請求書の明細
    invoice_line_id INTEGER REFERENCES invoice_line(id),
    -- 返還等の基になった取引の日（元の納品日）
    transaction_on  TEXT    NOT NULL DEFAULT '',
    item_name       TEXT    NOT NULL,
    spec            TEXT    NOT NULL DEFAULT '',
    -- 返品の数量 × 1000（値引き・割戻しは 0）
    quantity_milli  INTEGER NOT NULL DEFAULT 0,
    unit            TEXT    NOT NULL DEFAULT '式',
    unit_price      INTEGER NOT NULL DEFAULT 0,
    tax_rate        INTEGER NOT NULL DEFAULT 10,
    -- 返還等の金額（税抜。正の数）
    amount          INTEGER NOT NULL DEFAULT 0 CHECK (amount > 0),
    note            TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ux_credit_note_line    ON credit_note_line(credit_note_id, line_no);
CREATE        INDEX ix_credit_note_line_il ON credit_note_line(invoice_line_id);

-- 税率ごとの内訳（返還等の税抜の合計と、税率ごとに 1 回の端数処理で計算した消費税額）
CREATE TABLE credit_note_tax (
    credit_note_id INTEGER NOT NULL REFERENCES credit_note(id),
    tax_rate       INTEGER NOT NULL,
    taxable_amount INTEGER NOT NULL DEFAULT 0,
    tax_amount     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (credit_note_id, tax_rate)
);

-- 請求書に対して発行した返還請求書（取り消していないもの）の税込の合計
ALTER TABLE invoice ADD COLUMN credited_amount INTEGER NOT NULL DEFAULT 0;

-- -----------------------------------------------------------------------------
-- 返還請求書を消させない（発行した帳票として残す。直すときは取消と作り直し）
-- -----------------------------------------------------------------------------
CREATE TRIGGER credit_note_no_delete BEFORE DELETE ON credit_note
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_no_trash BEFORE UPDATE OF deleted_at ON credit_note
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_line_no_delete BEFORE DELETE ON credit_note_line
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_line_no_update BEFORE UPDATE ON credit_note_line
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_tax_no_delete BEFORE DELETE ON credit_note_tax
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_tax_no_update BEFORE UPDATE ON credit_note_tax
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

-- 請求書の明細ごとに、返還の合計（取り消した返還請求書を除く）が明細の金額を超えない
CREATE TRIGGER credit_note_line_not_over_invoice_line BEFORE INSERT ON credit_note_line
WHEN NEW.invoice_line_id IS NOT NULL AND (
    SELECT COALESCE(SUM(cl.amount), 0)
    FROM credit_note_line cl JOIN credit_note cn ON cn.id = cl.credit_note_id
    WHERE cl.invoice_line_id = NEW.invoice_line_id AND cn.status <> 'cancelled'
) + NEW.amount > (SELECT amount FROM invoice_line WHERE id = NEW.invoice_line_id)
BEGIN
    SELECT RAISE(ABORT, 'over_credit');
END;

-- -----------------------------------------------------------------------------
-- 入金の充当は「請求書の合計 − 返還済み」を超えない（0005 の trigger を置き換える）
-- -----------------------------------------------------------------------------
DROP TRIGGER IF EXISTS payment_allocation_not_over_invoice;

CREATE TRIGGER payment_allocation_not_over_invoice
BEFORE INSERT ON payment_allocation
WHEN NEW.amount <= 0 OR (
    SELECT COALESCE(SUM(pa.amount), 0)
    FROM payment_allocation pa
    JOIN payment p ON p.id = pa.payment_id
    WHERE pa.invoice_id = NEW.invoice_id
      AND p.cancelled_at IS NULL
      AND p.deleted_at IS NULL
) + NEW.amount > (SELECT total - credited_amount FROM invoice WHERE id = NEW.invoice_id)
BEGIN
    SELECT RAISE(ABORT, 'over_allocation');
END;

-- -----------------------------------------------------------------------------
-- 採番の規則（返還番号）
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at)
VALUES ('credit_note', '返還番号', 'H-', 4, 'fiscal_year', '', 1,
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));
