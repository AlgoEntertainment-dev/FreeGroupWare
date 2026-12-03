-- gyomu:change=transforming
-- =============================================================================
-- 0044 発行した帳票を発行の時点で固定する（docs/adr/0051）
--
--   * sales_document_snapshot: 見積（確定）・納品（登録）・請求書（発行）・返還請求書（発行）の時点で、帳票に載せる内容
--     （発行者・宛先・担当者・件名・明細・税率ごとの合計と消費税額・端数処理・日付・振込先・備考・関連する番号）を
--     JSON で 1 回だけ書く。発行済みの帳票の画面・PDF・Excel・再ダウンロードは、これだけから作る
--     （あとでお客様・会社の情報を変えても、発行済みの帳票は変わらない）。変更・削除は trigger で断る
--   * sales_document_link: 帳票どうしの関連（訂正版〈修正インボイス〉が、どの帳票を訂正したか）。追記だけ
--   * 発行済みの帳票（確定した見積・納品・発行した請求書）と、その明細・税率ごとの内訳は、行の削除とごみ箱への移動
--     （deleted_at）を断る。完全削除の権限でも消せない（ADR-0042 の「取消」の種類。代わりに取消・訂正版・返還請求書で扱う）
--   * この仕組みの前に発行した帳票には、写しを自動では作らない（今のお客様の情報を「発行時点」として書かない）。
--     画面・PDF に「発行時点の内容を保存する前の帳票」と示す。管理者が明示して「移行時点の情報で固定」したものだけ
--     basis = 'migration' で残す
-- =============================================================================

CREATE TABLE sales_document_snapshot (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    doc_type       TEXT    NOT NULL CHECK (doc_type IN ('quote','delivery','invoice','credit_note')),
    doc_id         INTEGER NOT NULL,
    -- issue（発行の時点で固定）/ migration（この仕組みの前の帳票を、あとから移行時点の情報で固定。発行時点ではない）
    basis          TEXT    NOT NULL CHECK (basis IN ('issue','migration')),
    -- 中身の形の版（sales.SnapshotFormat）
    format         INTEGER NOT NULL,
    payload        TEXT    NOT NULL,
    -- payload の SHA-256（読むたびに確かめる）
    payload_sha256 TEXT    NOT NULL,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER
);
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

-- 帳票どうしの関連（from が to を訂正した、など）。両方向からたどる
CREATE TABLE sales_document_link (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    from_type  TEXT    NOT NULL CHECK (from_type IN ('quote','delivery','invoice','credit_note')),
    from_id    INTEGER NOT NULL,
    relation   TEXT    NOT NULL CHECK (relation IN ('corrects')),
    to_type    TEXT    NOT NULL CHECK (to_type IN ('quote','delivery','invoice','credit_note')),
    to_id      INTEGER NOT NULL,
    reason     TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL,
    created_by INTEGER
);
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
-- 発行済みの帳票を消させない（行の削除・ごみ箱への移動）
-- -----------------------------------------------------------------------------
CREATE TRIGGER quote_confirmed_no_delete BEFORE DELETE ON quote
WHEN OLD.confirmed_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER quote_confirmed_no_trash BEFORE UPDATE OF deleted_at ON quote
WHEN OLD.confirmed_at IS NOT NULL AND NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER quote_line_confirmed_no_delete BEFORE DELETE ON quote_line
WHEN (SELECT confirmed_at FROM quote WHERE id = OLD.quote_id) IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER delivery_no_delete BEFORE DELETE ON delivery
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER delivery_no_trash BEFORE UPDATE OF deleted_at ON delivery
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER delivery_line_no_delete BEFORE DELETE ON delivery_line
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER invoice_issued_no_delete BEFORE DELETE ON invoice
WHEN OLD.issued_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER invoice_issued_no_trash BEFORE UPDATE OF deleted_at ON invoice
WHEN OLD.issued_at IS NOT NULL AND NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER invoice_line_issued_no_delete BEFORE DELETE ON invoice_line
WHEN (SELECT issued_at FROM invoice WHERE id = OLD.invoice_id) IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER document_tax_summary_issued_no_delete BEFORE DELETE ON document_tax_summary
WHEN OLD.doc_type = 'delivery'
  OR (OLD.doc_type = 'invoice' AND (SELECT issued_at FROM invoice WHERE id = OLD.doc_id) IS NOT NULL)
  OR (OLD.doc_type = 'quote' AND (SELECT confirmed_at FROM quote WHERE id = OLD.doc_id) IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER document_tax_summary_issued_no_update BEFORE UPDATE ON document_tax_summary
WHEN OLD.doc_type = 'delivery'
  OR (OLD.doc_type = 'invoice' AND (SELECT issued_at FROM invoice WHERE id = OLD.doc_id) IS NOT NULL)
  OR (OLD.doc_type = 'quote' AND (SELECT confirmed_at FROM quote WHERE id = OLD.doc_id) IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;
