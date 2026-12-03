-- =============================================================================
-- 0014 代理承認の設定（open-issues P1-7）
--
-- 代理承認の表（approval_delegation）は 0001 からある。ここでは画面から設定するための準備だけをする。
--
--   * 承認者（部門長）が「わたしの代理」を自分で設定できるよう、代理承認を設定する権限（自分のみ）を付ける
--   * 代理の人から引く索引（代理の人の承認待ちの一覧・件数に使う）
--   * 終了は is_active = 0 にする（行は消さない。いつ・だれが終了したかは updated_at / updated_by と操作履歴に残る）
-- =============================================================================

CREATE INDEX IF NOT EXISTS ix_approval_delegation_to ON approval_delegation(to_user_id, is_active);

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT id, 'approval.delegation:update', 'self' FROM role WHERE code = 'approver';
