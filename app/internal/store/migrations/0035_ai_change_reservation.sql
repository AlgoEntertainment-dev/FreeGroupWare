-- =============================================================================
-- 0035 AI の案ごとの予約（取り置いた額）と、予約の解除の送り状況（docs/adr/0034）
--
--   * ai_change_set に、案を作るときにクラウドが取り置いた額（reserved_yen。整数の円）と予約の期限（reservation_expires_at）、
--     使わなくなった案の予約の解除をクラウドへ送る状況（release_status: '' 送らない / pending 送る〈届くまで 10 分ごとに送り直す〉/
--     done 送った）・解除の理由（release_reason: discarded・not_applicable・auto_rolled_back）・送れなかった理由（release_error）を足す
--   * これまでの行は既定値のまま（予約なし）。業務の記録・定義の版には触らない
-- =============================================================================

ALTER TABLE ai_change_set ADD COLUMN reserved_yen INTEGER NOT NULL DEFAULT 0 CHECK (typeof(reserved_yen) = 'integer' AND reserved_yen >= 0);
ALTER TABLE ai_change_set ADD COLUMN reservation_expires_at TEXT NOT NULL DEFAULT '';
ALTER TABLE ai_change_set ADD COLUMN release_status TEXT NOT NULL DEFAULT '' CHECK (release_status IN ('', 'pending', 'done'));
ALTER TABLE ai_change_set ADD COLUMN release_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE ai_change_set ADD COLUMN release_error TEXT NOT NULL DEFAULT '';
