-- =============================================================================
-- 0002 Phase 1: 初期データ
--   初期ロールと権限、承認対象の種別、採番規則の既定値。
--
--   モジュール一覧はコード側の registry を正としてアプリ起動時に同期するため、
--   ここでは投入しない（新しいモジュールを追加してもマイグレーションが不要になる）。
--
--   会社・管理者ユーザーは初回セットアップ画面で作成するため、ここでは作らない
--   （既定パスワードを埋め込まないため。docs/threat-model.md T-01）。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 初期ロール（is_system=1 は削除・コード変更を禁止）
-- -----------------------------------------------------------------------------
INSERT INTO role (code, name, description, is_system, sort_order, created_at, updated_at) VALUES
 ('admin',    '管理者',     '設定・ユーザー・監査ログを含むすべての操作ができます。',           1, 10, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('approver', '承認者',     '自部署とその配下の申請を承認できます。部門長向けです。',           1, 20, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('employee', '一般社員',   '自分の申請と、自部署の業務データを扱えます。',                     1, 30, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('viewer',   '閲覧専用',   '参照だけができます。登録・変更・承認はできません。',               1, 40, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 管理者: Phase 1 のすべての権限（scope=all）
-- -----------------------------------------------------------------------------
INSERT INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'core.dashboard:read'            AS permission UNION ALL
    SELECT 'core.company:read'              UNION ALL
    SELECT 'core.company:update'            UNION ALL
    SELECT 'core.department:read'           UNION ALL
    SELECT 'core.department:create'         UNION ALL
    SELECT 'core.department:update'         UNION ALL
    SELECT 'core.department:delete'         UNION ALL
    SELECT 'core.employee:read'             UNION ALL
    SELECT 'core.employee:create'           UNION ALL
    SELECT 'core.employee:update'           UNION ALL
    SELECT 'core.employee:delete'           UNION ALL
    SELECT 'core.employee.confidential:read'UNION ALL
    SELECT 'core.user:read'                 UNION ALL
    SELECT 'core.user:create'               UNION ALL
    SELECT 'core.user:update'               UNION ALL
    SELECT 'core.user:delete'               UNION ALL
    SELECT 'core.user:reset_password'       UNION ALL
    SELECT 'core.role:read'                 UNION ALL
    SELECT 'core.role:create'               UNION ALL
    SELECT 'core.role:update'               UNION ALL
    SELECT 'core.role:delete'               UNION ALL
    SELECT 'core.setting:read'              UNION ALL
    SELECT 'core.setting:update'            UNION ALL
    SELECT 'core.module:read'               UNION ALL
    SELECT 'core.module:update'             UNION ALL
    SELECT 'core.network:read'              UNION ALL
    SELECT 'core.network:update'            UNION ALL
    SELECT 'audit.log:read'                 UNION ALL
    SELECT 'approval.request:read'          UNION ALL
    SELECT 'approval.request:submit'        UNION ALL
    SELECT 'approval.request:approve'       UNION ALL
    SELECT 'approval.request:withdraw'      UNION ALL
    SELECT 'approval.route:read'            UNION ALL
    SELECT 'approval.route:update'          UNION ALL
    SELECT 'approval.delegation:read'       UNION ALL
    SELECT 'approval.delegation:update'     UNION ALL
    SELECT 'notification.item:read'         UNION ALL
    SELECT 'attachment.file:read'           UNION ALL
    SELECT 'attachment.file:create'         UNION ALL
    SELECT 'attachment.file:delete'         UNION ALL
    SELECT 'backup.archive:read'            UNION ALL
    SELECT 'backup.archive:create'          UNION ALL
    SELECT 'backup.archive:restore'
) p
WHERE r.code = 'admin';

-- -----------------------------------------------------------------------------
-- 承認者: 自部署ツリーの参照と承認
-- -----------------------------------------------------------------------------
INSERT INTO role_permission (role_id, permission, scope)
SELECT r.id, v.permission, v.scope
FROM role r
CROSS JOIN (
    SELECT 'core.dashboard:read'        AS permission, 'all'             AS scope UNION ALL
    SELECT 'core.company:read',              'all'             UNION ALL
    SELECT 'core.department:read',           'all'             UNION ALL
    SELECT 'core.employee:read',             'department_tree' UNION ALL
    SELECT 'core.user:read',                 'department_tree' UNION ALL
    SELECT 'approval.request:read',          'department_tree' UNION ALL
    SELECT 'approval.request:approve',       'department_tree' UNION ALL
    SELECT 'approval.request:submit',        'self'            UNION ALL
    SELECT 'approval.request:withdraw',      'self'            UNION ALL
    SELECT 'approval.delegation:read',       'self'            UNION ALL
    SELECT 'notification.item:read',         'self'            UNION ALL
    SELECT 'attachment.file:read',           'department_tree' UNION ALL
    SELECT 'attachment.file:create',         'self'
) v
WHERE r.code = 'approver';

-- -----------------------------------------------------------------------------
-- 一般社員: 自分の申請と自部署の参照
-- -----------------------------------------------------------------------------
INSERT INTO role_permission (role_id, permission, scope)
SELECT r.id, v.permission, v.scope
FROM role r
CROSS JOIN (
    SELECT 'core.dashboard:read'        AS permission, 'all'        AS scope UNION ALL
    SELECT 'core.company:read',              'all'        UNION ALL
    SELECT 'core.department:read',           'all'        UNION ALL
    SELECT 'core.employee:read',             'department' UNION ALL
    SELECT 'approval.request:read',          'self'       UNION ALL
    SELECT 'approval.request:submit',        'self'       UNION ALL
    SELECT 'approval.request:withdraw',      'self'       UNION ALL
    SELECT 'notification.item:read',         'self'       UNION ALL
    SELECT 'attachment.file:read',           'self'       UNION ALL
    SELECT 'attachment.file:create',         'self'
) v
WHERE r.code = 'employee';

-- -----------------------------------------------------------------------------
-- 閲覧専用: 参照のみ（登録・変更・承認の権限を一切与えない）
-- -----------------------------------------------------------------------------
INSERT INTO role_permission (role_id, permission, scope)
SELECT r.id, v.permission, v.scope
FROM role r
CROSS JOIN (
    SELECT 'core.dashboard:read'        AS permission, 'all'  AS scope UNION ALL
    SELECT 'core.company:read',              'all'  UNION ALL
    SELECT 'core.department:read',           'all'  UNION ALL
    SELECT 'core.employee:read',             'all'  UNION ALL
    SELECT 'approval.request:read',          'all'  UNION ALL
    SELECT 'notification.item:read',         'self' UNION ALL
    SELECT 'attachment.file:read',           'all'
) v
WHERE r.code = 'viewer';

-- -----------------------------------------------------------------------------
-- 承認を設定できる対象（初期状態）
--   enabled=1 は最初から承認が必要な対象。管理者が変更できる。
--   対応するモジュールが無効のうちは画面に出ない。
-- -----------------------------------------------------------------------------
INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at) VALUES
 ('leave_request',          'leave',      '休暇申請',     '有給・特別休暇・代休などの申請',               1, 10, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('attendance_correction',  'attendance', '勤怠修正申請', '打刻漏れ・打刻誤りの修正',                     1, 20, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('quote_confirm',          'quote',      '見積確定',     '見積を確定して顧客へ提出できる状態にする',     0, 30, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('invoice_issue',          'invoice',    '請求書発行',   '請求書を発行する',                             0, 40, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('invoice_cancel',         'invoice',    '請求書取消',   '発行済みの請求書を取り消す（影響が大きい）',   1, 50, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('expense_request',        'expense',    '経費申請',     '諸経費の申請',                                 1, 60, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('stock_adjustment',       'inventory',  '在庫調整',     '棚卸差異などによる在庫の調整',                 1, 70, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('board_post',             'board',      '掲示板投稿',   '掲示板への投稿（任意設定）',                   0, 80, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 採番規則の既定値（Phase 2 以降で使用。年度リセット）
-- -----------------------------------------------------------------------------
INSERT INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at) VALUES
 ('quote',    '見積番号',   'Q-',  4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('order',    '受注番号',   'O-',  4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('delivery', '納品番号',   'D-',  4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('invoice',  '請求番号',   'I-',  4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('project',  '案件番号',   'P-',  4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('claim',    'クレーム番号','C-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('employee', '社員番号',   '',    4, 'none',        '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- アプリ設定の既定値
-- -----------------------------------------------------------------------------
INSERT INTO app_setting (key, value, updated_at) VALUES
 ('setup.completed',           'false', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('network.expose',            'localhost', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('network.lan_acknowledged',  'false', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('os.firewall_rule_name',     '', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('os.autostart_task_name',    '', strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('os.autostart_enabled',      'false', strftime('%Y-%m-%dT%H:%M:%SZ','now'));
