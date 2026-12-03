-- =============================================================================
-- 0025: 広告は「使う機能の選択」では止められない（docs/adr/0025-ad-free-plan-signed-entitlement.md の 8）
--   ・広告を消せるのは、確かめた広告なしプランの証書だけ。これまでに止めていた会社では、また使う状態に戻す
--   ・戻したことは、次の起動のときに管理者へ 1 回だけ知らせる（その印を app_setting に置き、知らせたら消す）
--   ・新しく作る DB では、モジュールの行は起動のときの同期で作られる（広告は最初から使う状態）
-- =============================================================================

INSERT OR IGNORE INTO app_setting (key, value, updated_at)
SELECT 'ads.module_reenabled', 'pending', strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM module WHERE id = 'ads' AND enabled = 0;

UPDATE module SET enabled = 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = 'ads' AND enabled = 0;
