-- gyomu:change=compatible
-- =============================================================================
-- 0068: 給与・会計ソフト連携の権限の既定（docs/adr/0056）
--
-- 方針
--   * 管理者の役割に、連携の権限（範囲は全社）を入れる。ほかの役割には入れない
--     （必要なら、管理者が役割・人ごとの設定で付ける）
--   * 0065〜0067 で作った表とは別のマイグレーションにして、すでに当てた版の中身を変えない
--   * 変わり方: 行を足すだけで、表・列・trigger・一意の索引は作らない（compatible）
-- =============================================================================

INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.payroll:export',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.journal:read',      'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.journal:build',     'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.journal:approve',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.journal:export',    'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.template:manage',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.connection:manage', 'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'integration.send:execute',      'all');
