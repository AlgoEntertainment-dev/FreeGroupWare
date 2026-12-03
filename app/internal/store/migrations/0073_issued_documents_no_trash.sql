-- gyomu:change=transforming
-- =============================================================================
-- 0073 発行した帳票を、ごみ箱へも入れさせない（0046 で外した歯止めを戻す。docs/adr/0059）
--
--   * 0044 は「発行済みの帳票（確定した見積・納品・発行した請求書・返還請求書）は、行の削除も
--     ごみ箱への移動（deleted_at）も断る」を DB の trigger で守っていた。0046 は、お試し用データの
--     取り除き（internal/seed）が論理削除を使っていたため、ごみ箱への移動の歯止めだけを外した
--   * この版で、外した 4 つの trigger を戻す。アプリ（画面・API）も DB も、両方が断る
--   * 「お試しのデータだけは消してよい」という行の目印（is_demo など）は作らない。
--     目印を付け替えられる人が、本物の帳票も消せてしまうため（逃げ道を作らない）
--   * お試し用データの取り除きは、発行済みの帳票に手を触れない（internal/seed/remove.go）。
--     試験のデータはデータベースを作り直して消し、試用環境は環境の初期化（データベースとファイルを
--     まとめて作り直す。gyomu hosted-init -reset）で戻す。ふだんの論理削除の道は使わない
--   * ふだんの画面・API には、伝票に deleted_at を付ける道は無い（ごみ箱に入れず、取消・訂正版・
--     返還請求書で扱う。ADR-0042 の「取消」の種類）
-- =============================================================================

CREATE TRIGGER quote_confirmed_no_trash BEFORE UPDATE OF deleted_at ON quote
WHEN OLD.confirmed_at IS NOT NULL AND NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER delivery_no_trash BEFORE UPDATE OF deleted_at ON delivery
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER invoice_issued_no_trash BEFORE UPDATE OF deleted_at ON invoice
WHEN OLD.issued_at IS NOT NULL AND NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;

CREATE TRIGGER credit_note_no_trash BEFORE UPDATE OF deleted_at ON credit_note
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'issued_document_retained');
END;
