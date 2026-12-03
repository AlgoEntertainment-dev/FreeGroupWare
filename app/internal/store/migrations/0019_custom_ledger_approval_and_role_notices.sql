-- =============================================================================
-- 0019 自社の台帳: 承認の決まり（AI の set_approval_route）と、役割あての期限の通知（open-issues P5-9 / P5-10）
--
--   * 承認の決まりは台帳の定義（custom_schema_version。版で残る）に持つ。承認エンジンには、
--     申請するときに定義から「決まったルート」（is_active = 0。自動の選択では選ばれない）を作って渡す
--   * 同じ内容の決まりは同じルートを使い回す（approval_fixed_route。キーは内容から作る）。
--     申請した後に定義を変えても・元に戻しても、申請はそのときのルートのまま進む
--   * 記録は承認を待っているあいだ、承認されたらなる状態（pending_status）と申請を持つ。直す・状態を変える・消すはできない
--   * 期限の通知の「役割あて」は、その役割の人のうち、元の記録を見られる人にだけ届ける（recipient_roles）
-- =============================================================================

-- 承認の対象「自社の台帳の状態の変更」（決まりは「AI で画面を作る」で変える。「承認設定」の画面では変えない）
INSERT OR IGNORE INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at) VALUES
 ('custom_record', 'aicustomize', '自社の台帳の状態の変更',
  'AI で決めた承認の決まりで、自社の台帳の記録を決まった状態にする前に承認をもらう（決まりは「AI で画面を作る」で変えます）',
  1, 90, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 決まったルート（呼び出し側が内容から作ったキーで引く。ルートの行は消さない）
CREATE TABLE approval_fixed_route (
    fixed_key  TEXT    PRIMARY KEY,
    route_id   INTEGER NOT NULL REFERENCES approval_route(id),
    created_at TEXT    NOT NULL
);

-- 記録の承認待ち: 承認されたらこの状態にする（空なら承認待ちではない）と、その申請
ALTER TABLE custom_record ADD COLUMN pending_status TEXT NOT NULL DEFAULT '';
ALTER TABLE custom_record ADD COLUMN pending_request_id INTEGER REFERENCES approval_request(id);

-- 期限の 1 件を知らせる役割（通知の決まりの「役割あて」。役割のコードをカンマでつなぐ）
ALTER TABLE deadline_item ADD COLUMN recipient_roles TEXT NOT NULL DEFAULT '';
