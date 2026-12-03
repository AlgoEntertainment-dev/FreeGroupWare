-- =============================================================================
-- 0032 AI の変更の安全と、管理者ごとの AI の上限（docs/adr/0028・docs/adr/0029）
--
--   * ai_change_set に、案を作る前に管理者が承認した料金の上限（accepted_max_yen）・反映の前に取った DB の写し（pre_backup）・
--     反映のあとの自動の確かめの結果（checks_json）・参考として送った共有資料（documents_json。名前と形式と CSV の見出しだけ）を足す。
--     これまでの行は既定値のまま（業務の記録・定義の版には触らない）
--   * ai_user_limit: 管理者ごとの AI の 1 回の上限・月の上限・停止（0 は決めていない）
-- =============================================================================

ALTER TABLE ai_change_set ADD COLUMN accepted_max_yen INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ai_change_set ADD COLUMN pre_backup TEXT NOT NULL DEFAULT '';
ALTER TABLE ai_change_set ADD COLUMN checks_json TEXT NOT NULL DEFAULT '';
ALTER TABLE ai_change_set ADD COLUMN documents_json TEXT NOT NULL DEFAULT '';
-- 親機で行った処理（安全の確かめ・反映のあとの自動の確かめ）の回数と時間（課金の確定をやり直すときも同じ値を送る）
ALTER TABLE ai_change_set ADD COLUMN process_json TEXT NOT NULL DEFAULT '';

CREATE TABLE ai_user_limit (
    user_id           INTEGER PRIMARY KEY REFERENCES app_user(id),
    request_limit_yen INTEGER NOT NULL DEFAULT 0 CHECK (request_limit_yen >= 0),
    monthly_limit_yen INTEGER NOT NULL DEFAULT 0 CHECK (monthly_limit_yen >= 0),
    stopped           INTEGER NOT NULL DEFAULT 0 CHECK (stopped IN (0, 1)),
    updated_at        TEXT NOT NULL,
    updated_by        INTEGER REFERENCES app_user(id)
);
