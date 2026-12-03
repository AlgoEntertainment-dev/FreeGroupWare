-- =============================================================================
-- 0013 お知らせの宛先の設定（open-issues P1-6 / P4-3 / P5-10）
--
-- お知らせの種類（期限の通知の連携元ごと・バックアップの失敗など）ごとに、
-- 「いつも届く人」（担当の人・管理者）に加えて届ける宛先（役割・部署・特定の人）を持つ。
--
--   * 宛先は送るときに実際の人へ広げる（役割・部署の顔ぶれが変わっても設定を直さずに済む）
--   * 見る権限の無い人・無効なユーザー・使っていない機能のお知らせは届けない（internal/notifyrule）
--   * 宛先を外したときは deleted_at を入れる（論理削除。だれがいつ外したかを残す）
--   * 版（version）は種類ごとに持つ（同じ種類を 2 人が同時に直したら 409）
-- =============================================================================

CREATE TABLE notification_rule (
    category   TEXT    PRIMARY KEY,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER,
    version    INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE notification_rule_target (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    category         TEXT    NOT NULL REFERENCES notification_rule(category),
    -- role（役割を持つ人）/ department（部署の人）/ user（特定の人）
    target_kind      TEXT    NOT NULL CHECK (target_kind IN ('role','department','user')),
    role_id          INTEGER REFERENCES role(id),
    department_id    INTEGER REFERENCES department(id),
    -- 部署のとき、配下の部署の人も含めるか
    include_children INTEGER NOT NULL DEFAULT 0 CHECK (include_children IN (0,1)),
    user_id          INTEGER REFERENCES app_user(id),
    created_at       TEXT    NOT NULL,
    created_by       INTEGER,
    deleted_at       TEXT,
    deleted_by       INTEGER,
    CHECK (
        (target_kind = 'role'       AND role_id       IS NOT NULL AND department_id IS NULL AND user_id IS NULL) OR
        (target_kind = 'department' AND department_id IS NOT NULL AND role_id       IS NULL AND user_id IS NULL) OR
        (target_kind = 'user'       AND user_id       IS NOT NULL AND role_id       IS NULL AND department_id IS NULL)
    )
);
CREATE INDEX ix_notification_rule_target ON notification_rule_target(category, deleted_at);

-- 宛先の設定は管理者だけ（役割と権限の画面で、ほかの役割にも付けられる）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT id, 'notification.rule:manage', 'all' FROM role WHERE code = 'admin';
