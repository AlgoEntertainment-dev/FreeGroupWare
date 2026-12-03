-- gyomu:change=transforming
-- =============================================================================
-- 0046 発行した帳票の「ごみ箱への移動（deleted_at）」の歯止めを外す（0044 で足したもの）
--
--   * 0044 で、発行済みの帳票（確定した見積・納品・発行した請求書）に deleted_at を付けることも断るようにしたが、
--     「お試し用データの取り除き」（internal/seed）は、デモの伝票を一覧・ホームの件数・売上の集計から外すために
--     deleted_at を付ける（論理削除だけを行い、行は残す）。この道まで止めてしまうため、deleted_at の歯止めだけを外す
--   * 行そのものの削除（DELETE）・明細・税率ごとの内訳・発行した時点の写し・帳票どうしの関連は、これまでどおり断る
--     （完全削除の権限でも消せない。docs/adr/0051）
--   * ふだんの画面・API には、伝票に deleted_at を付ける道は無い（ごみ箱に入れず、取消・訂正版・返還請求書で扱う。ADR-0042）
-- =============================================================================

DROP TRIGGER IF EXISTS quote_confirmed_no_trash;
DROP TRIGGER IF EXISTS delivery_no_trash;
DROP TRIGGER IF EXISTS invoice_issued_no_trash;
DROP TRIGGER IF EXISTS credit_note_no_trash;
