-- =============================================================================
-- 0003 全データエクスポートとデモデータの権限を追加
--
--   * core.export:all  … 全データの一括エクスポート（管理者のみ）
--   * core.demo:manage … デモデータの投入・削除（管理者のみ）
--
-- どちらも影響が大きいため、初期状態では管理者ロールにのみ付与する。
-- =============================================================================

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'core.export:all'  AS permission UNION ALL
    SELECT 'core.demo:manage'
) p
WHERE r.code = 'admin';

-- デモデータの投入状態を記録する設定
INSERT OR IGNORE INTO app_setting (key, value, updated_at)
VALUES ('demo.seeded', 'false', strftime('%Y-%m-%dT%H:%M:%SZ','now'));
