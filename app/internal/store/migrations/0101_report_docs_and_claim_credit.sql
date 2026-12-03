-- gyomu:change=compatible
-- =============================================================================
-- 0101: 営業日報 → 見積・受注、クレーム → 返還請求書（2026-09-25 の持ち主の指示 §4-④⑥）
--
-- どちらも型は「**結ぶ**」。**値は写さない。**
--   結んだからといって、金額や日付が相手へ流れることはない。
--   相手をあとから直しても、結びはそのまま（たどれるだけ）。
--
-- --- ④ 営業日報 → 見積・受注 ------------------------------------------------
--
-- 結ぶ先を**日報の明細ではなく、顧客の活動記録にする**。
--   日報を保存し直すと、明細は作り直される（id が変わる）。
--   活動記録は作り直されないので、そちらに結べば、日報を直しても結びが切れない。
--   活動記録は日報の明細の**実体**なので、日報の画面からも顧客の画面からも同じものが見える。
--
-- --- ⑥ クレーム → 返還請求書 ------------------------------------------------
--
-- クレームから返還請求書（適格返還請求書）を出したときに、どのクレームからかを残す。
-- **返還請求書の中身は変えない。**金額・税・在庫戻しは、これまでどおり返還請求書の側の決まり。
-- クレームには、すでに受注・案件を結ぶ列がある（order_id・project_id）ので、それは作り直さない。
--
-- 変わり方: 表と列を足すだけ（compatible）
-- =============================================================================

-- --- ④ 活動記録 ⇄ 見積・受注 ------------------------------------------------

CREATE TABLE activity_doc_link (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 顧客の活動記録（営業日報の明細の実体）
    activity_id INTEGER NOT NULL REFERENCES customer_activity(id) ON DELETE CASCADE,
    -- quote（見積）/ order（受注）
    doc_type    TEXT    NOT NULL CHECK (doc_type IN ('quote','order')),
    doc_id      INTEGER NOT NULL,
    created_at  TEXT    NOT NULL,
    created_by  INTEGER
);
-- 同じ活動記録と同じ書類は 1 回だけ（押し直しても増えない）
CREATE INDEX ix_activity_doc_activity ON activity_doc_link(activity_id);
CREATE INDEX ix_activity_doc_doc      ON activity_doc_link(doc_type, doc_id);

-- --- ⑥ クレーム → 返還請求書 ------------------------------------------------

-- どのクレームから出した返還請求書か（たどれるようにするだけ。金額は追いかけない）
ALTER TABLE credit_note ADD COLUMN claim_id INTEGER;
CREATE INDEX ix_credit_note_claim ON credit_note(claim_id) WHERE claim_id IS NOT NULL;

-- 承認が要る設定の会社では、申請を通ってから発行する。申請にも同じ結びを持たせる
-- （持たせないと、承認の道を通った会社だけ結びが落ちてしまう）
ALTER TABLE credit_note_request ADD COLUMN claim_id INTEGER;

-- --- 連携の設定（**既定は「使わない」**） -----------------------------------

INSERT OR IGNORE INTO integration_setting
    (code, name, description, from_module, to_module, enabled, default_on, sort_order, updated_at) VALUES
 ('report_quote', '営業日報と見積・受注を結ぶ',
  '日報の訪問・連絡の記録に、その場で出した見積や受注を結びます。あとから「この訪問がどうなったか」をたどれます。金額は写しません。',
  'sales_report', 'quote', 0, 0, 50, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('claim_credit', 'クレームから返品・返還請求につなぐ',
  'クレームの画面から、その顧客の請求書を選んで返還請求書（返品・値引き）を出せます。出した返還請求書はクレームに並びます。',
  'claim', 'invoice', 0, 0, 60, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
