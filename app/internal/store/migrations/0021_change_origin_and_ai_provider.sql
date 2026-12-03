-- =============================================================================
-- 0021: 自社の台帳の定義の変更に「だれが作った変更か（AI・手動）」と「どの AI が作った案か」を残す
--   ・origin: ai（AI が作った案）/ manual（管理者が画面で決めた変更。承認の決まりの手動の管理など）
--     手動の変更も、AI の変更と同じ検証（DSL の形・customledger.Apply）・同じ版の管理（custom_schema_version）・
--     同じ「元に戻す」を通る（docs/ai-dsl.md §3.3）
--   ・ai_provider: 案を作った AI の提供元（claude / mock）。mock は開発・デモ用の模擬で、料金はかからない
--   ・既存の行はそのまま（origin は ai、ai_provider は空）。行は消さない
--   ・承認の対象「自社の台帳の状態の変更」の説明を、手動でも変えられることに合わせる（0019 の文言を直す）
-- =============================================================================

ALTER TABLE ai_change_set ADD COLUMN origin TEXT NOT NULL DEFAULT 'ai' CHECK (origin IN ('ai','manual'));
ALTER TABLE ai_change_set ADD COLUMN ai_provider TEXT NOT NULL DEFAULT '';

UPDATE approval_target_type
   SET description = '台帳ごとの承認の決まりで、自社の台帳の記録を決まった状態にする前に承認をもらう（決まりは「承認設定」の「自社の台帳の承認」か「AI で画面を作る」で変えます）',
       updated_at  = strftime('%Y-%m-%dT%H:%M:%SZ','now')
 WHERE code = 'custom_record';
