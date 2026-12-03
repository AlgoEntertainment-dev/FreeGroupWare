-- gyomu:change=compatible
-- =============================================================================
-- 0097: 営業日報・定期請求・仕入先・購買管理の権限の既定（2026-09-25 の持ち主の指示）
--
-- なぜ要るか
--   0093〜0096 で表と機能は足したが、**役割に権限を入れていなかった**ため、
--   機能を「使う」にしても画面が「この画面を使う権限がありません」になっていた。
--   実機で動かして見つけた（コードにあるだけでは使えない、の実例）。
--
-- 方針
--   * 管理者   … すべて（範囲は全社）
--   * 承認者   … 見るもの全部と、営業日報の確認・差し戻し
--                （発注の承認そのものは承認の仕組みの権限で行うので、ここには入れない）
--   * 一般社員 … 自分の営業日報（範囲は self）と、購買の「見る・作る」まで。
--                **お金が出る操作は入れない**（発注書を出す・取り消す・仕入を計上する・
--                支払を記録する）。必要な人には、管理者が役割か個人の設定で付ける
--   * 閲覧専用 … 見るだけ
--
--   すでに役割の権限を会社で直していても、行を足すだけなので、
--   外した権限が勝手に戻ることはない（INSERT OR IGNORE で、同じ行があれば何もしない）。
--
-- 変わり方: 行を足すだけ（compatible）。0072 と同じ書き方にそろえる
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 管理者: 4 つの機能のすべて
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.dailyreport:read',     'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.dailyreport:write',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.dailyreport:read_all', 'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.dailyreport:review',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.recurring:read',       'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.recurring:write',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'sales.recurring:run',        'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.supplier:read',     'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.supplier:create',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.supplier:update',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.supplier:delete',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.order:read',        'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.order:create',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.order:issue',       'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.order:cancel',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.receipt:read',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.receipt:create',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.receipt:cancel',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.purchase:read',     'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.purchase:create',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.purchase:confirm',  'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.purchase:cancel',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.payable:read',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.payment:create',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'purchase.payment:cancel',    'all');

-- -----------------------------------------------------------------------------
-- 承認者: 見るもの全部と、営業日報の確認・差し戻し
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'approver'), 'sales.dailyreport:read',     'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'sales.dailyreport:write',    'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'sales.dailyreport:read_all', 'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'sales.dailyreport:review',   'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'sales.recurring:read',       'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'purchase.supplier:read',     'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'purchase.order:read',        'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'purchase.receipt:read',      'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'purchase.purchase:read',     'all'),
    ((SELECT id FROM role WHERE code = 'approver'), 'purchase.payable:read',      'all');

-- -----------------------------------------------------------------------------
-- 一般社員: 自分の営業日報（self）と、購買の「見る・作る」まで
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'employee'), 'sales.dailyreport:read',   'self'),
    ((SELECT id FROM role WHERE code = 'employee'), 'sales.dailyreport:write',  'self'),
    ((SELECT id FROM role WHERE code = 'employee'), 'sales.recurring:read',     'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.supplier:read',   'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.order:read',      'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.order:create',    'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.receipt:read',    'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.receipt:create',  'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.purchase:read',   'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.purchase:create', 'all'),
    ((SELECT id FROM role WHERE code = 'employee'), 'purchase.payable:read',    'all');

-- -----------------------------------------------------------------------------
-- 閲覧専用: 見るだけ
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'viewer'), 'sales.dailyreport:read', 'self'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'sales.recurring:read',   'all'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'purchase.supplier:read', 'all'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'purchase.order:read',    'all'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'purchase.receipt:read',  'all'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'purchase.purchase:read', 'all'),
    ((SELECT id FROM role WHERE code = 'viewer'), 'purchase.payable:read',  'all');
