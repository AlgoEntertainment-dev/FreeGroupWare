-- gyomu:change=compatible
-- =============================================================================
-- 0072: 帳票の社外送信と社外通知の権限の既定（docs/adr/0057）
--
-- 方針
--   * 管理者の役割にだけ入れる（範囲は全社）。ほかの役割には入れない
--     （取引先へ送るのは会社にとって強い操作のため、必要な人に管理者が付ける）
--   * 0070・0071 で作った表とは別のマイグレーションにして、すでに当てた版の中身を変えない
--   * 変わり方: 行を足すだけ（compatible）
-- =============================================================================

INSERT OR IGNORE INTO role_permission (role_id, permission, scope) VALUES
    ((SELECT id FROM role WHERE code = 'admin'), 'outbound.mail:send',     'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'outbound.mail:history',  'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'outbound.mail:manage',   'all'),
    ((SELECT id FROM role WHERE code = 'admin'), 'outbound.notice:manage', 'all');
