-- gyomu:change=compatible
-- =============================================================================
-- 0100: 在庫 → 発注、受注 → 発注（2026-09-25 の持ち主の指示 §4-②③）
--
-- どちらも型は「**下書きを作る**」。
--   作るのは**発注の下書き**だけ。作ったあとは別の記録で、元を直しても追いかけない。
--   値を写すのは作るときの 1 回だけ。**双方向に写さない。**
--
-- **手配漏れと二重発注を防ぐ。**
--   在庫から作るときは、発注点を下回った品目に「すでに発注して、まだ届いていない量」を
--   差し引いた不足分を出す。足りている品目は選べない。
--   受注から作るときは、明細ごとに「すでに発注した量」を引いた残りを出す。
--
-- 足す列に外部キーは書かない（0099 と同じ）。前の版の実行ファイルに戻すだけで戻せる
-- ようにするため（docs/adr/0048）。結び付きが切れていないかは、読むときの JOIN で確かめる。
--
-- 変わり方: 列を足すだけ（compatible）
-- =============================================================================

-- --- ② 在庫 → 発注 ----------------------------------------------------------

-- 品目の「いつもの仕入先」。在庫から発注の下書きを作るとき、仕入先ごとにまとめる
ALTER TABLE item ADD COLUMN default_supplier_id INTEGER;

-- 発注の単位（1000 = 1）。0 なら不足分ちょうど。10 個単位でしか買えない品物のため
ALTER TABLE item ADD COLUMN order_lot_milli INTEGER NOT NULL DEFAULT 0;

CREATE INDEX ix_item_supplier ON item(default_supplier_id) WHERE default_supplier_id IS NOT NULL;

-- --- ③ 受注 → 発注 ----------------------------------------------------------

-- どの受注から起こした発注か（たどれるようにするだけ。金額は追いかけない）
ALTER TABLE purchase_order ADD COLUMN source_order_id INTEGER;

-- どの受注明細から起こした行か（**二重発注を防ぐために数える**）
ALTER TABLE purchase_order_line ADD COLUMN source_order_line_id INTEGER;

CREATE INDEX ix_po_source_order  ON purchase_order(source_order_id) WHERE source_order_id IS NOT NULL;
CREATE INDEX ix_po_line_src_line ON purchase_order_line(source_order_line_id) WHERE source_order_line_id IS NOT NULL;

-- --- 連携の設定（**既定は「使わない」**） -----------------------------------

INSERT OR IGNORE INTO integration_setting
    (code, name, description, from_module, to_module, enabled, default_on, sort_order, updated_at) VALUES
 ('stock_purchase', '在庫から発注の下書きを作る',
  '発注点を下回った品目をまとめて選び、仕入先ごとに発注の下書きを作ります。すでに発注してまだ届いていない量は差し引きます。',
  'inventory', 'purchase', 0, 0, 30, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('order_purchase', '受注から発注の下書きを作る',
  '受注の明細を選んで、仕入先への発注の下書きを作ります。明細ごとに、すでに発注した量を差し引きます。',
  'order', 'purchase', 0, 0, 40, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
