-- gyomu:change=compatible
-- =============================================================================
-- 0099: 購買を案件・原価につなぐ（2026-09-25 の持ち主の指示 §4-①）
--
-- **三重に計上しない。**発注・仕入・支払のうち、案件の実績原価に入るのは
-- **仕入を計上したときだけ**。
--
--   発注 … まだ「頼んだ」だけ。原価に入れず、「発注済み（まだ仕入になっていない）」
--          として**予定**の欄に出す
--   仕入 … 計上した時点で**実績原価**に入る（取り消せば、その場で消える）
--   支払 … お金を払っただけ。すでに仕入で入っているので、原価には入れない
--
-- **在庫品は、購入時ではなく案件へ出したときに入れる。**
--   在庫の品目を指している行（item_id あり）は、購買では原価に入れない。
--   これまでどおり、在庫から案件へ出したとき（stock_move）に材料費として入る。
--   **買ったときと出したときの二重計上を避けるため、どちらか一方に統一する。**
--   在庫を通さないもの（外注・サービス・直送の材料）だけが、仕入で原価に入る。
--
-- 数え方は「写す」のではなく「読む」。
--   原価の表は purchase_line を**その場で読む**（cost_entry へ写さない）。
--   だから、仕入を取り消せば原価からも消え、仕入返品は自動でマイナスに効く。
--   やり直しても二重にならない（写しが無いので、そもそも増えようがない）。
--
-- 変わり方: 列を足すだけ（compatible）
-- =============================================================================

-- 発注の明細に「どの案件のものか」と「原価の区分」
ALTER TABLE purchase_order_line ADD COLUMN project_id INTEGER;
ALTER TABLE purchase_order_line ADD COLUMN cost_category TEXT NOT NULL DEFAULT '';

-- 仕入の明細にも同じものを持つ（発注から引き継ぎ、仕入の画面でも変えられる）
ALTER TABLE purchase_line ADD COLUMN project_id INTEGER;
ALTER TABLE purchase_line ADD COLUMN cost_category TEXT NOT NULL DEFAULT '';

CREATE INDEX ix_po_line_project   ON purchase_order_line(project_id) WHERE project_id IS NOT NULL;
CREATE INDEX ix_purchase_line_proj ON purchase_line(project_id) WHERE project_id IS NOT NULL;

-- 連携の設定（**既定は「使わない」**。既存の会社に黙って原価を動かさない）
INSERT OR IGNORE INTO integration_setting
    (code, name, description, from_module, to_module, enabled, default_on, sort_order, updated_at) VALUES
 ('purchase_cost', '購買を案件の原価につなぐ',
  '発注・仕入の明細に案件を選べるようにします。仕入を計上すると、その案件の実績原価に入ります（発注は予定として別に出ます）。在庫品は、これまでどおり案件へ出したときに入ります。',
  'purchase', 'cost', 0, 0, 20, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
