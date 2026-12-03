-- =============================================================================
-- 0037 予定の代理（自分の予定をほかの人に任せる。docs/adr/0040）
--
--   * schedule_delegation: 持ち主（owner_user_id）が代理の人（delegate_user_id）に、自分の予定
--     （持ち主の社員が持ち主で、区分が個人の予定）を任せる。
--       level           … 閲覧のみ（view）・作成と変更（edit）・作成と変更と削除（edit_delete）
--       include_private … 非公開の予定の中身も見せるか（既定は見せない）
--       expires_at      … この時刻から効かない（UTC の RFC3339。画面では日本時間の「この日まで」。NULL なら期限なし）
--     同じ組み合わせは 1 行。持ち主と代理の人は別の人
--   * 効き目は毎回の要求でアプリが確かめる（期限・持ち主と代理の人が有効か・代理の人の予定の権限）。
--     取り消すと行を消す（いつ・だれが・だれに付けて取り消したかは操作履歴に残る）
--   * 全員の代理の一覧と取り消し（schedule.delegation:manage。強い操作）は、管理者の役割に付ける。付けるのは持ち主だけ
--   * 既存の表（schedule_event など）は作り直さない
-- =============================================================================

CREATE TABLE schedule_delegation (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    owner_user_id    INTEGER NOT NULL REFERENCES app_user(id),
    delegate_user_id INTEGER NOT NULL REFERENCES app_user(id),
    level            TEXT    NOT NULL CHECK (level IN ('view', 'edit', 'edit_delete')),
    include_private  INTEGER NOT NULL DEFAULT 0 CHECK (include_private IN (0, 1)),
    expires_at       TEXT,
    created_at       TEXT    NOT NULL,
    created_by       INTEGER,
    updated_at       TEXT    NOT NULL,
    updated_by       INTEGER,
    version          INTEGER NOT NULL DEFAULT 1,
    UNIQUE (owner_user_id, delegate_user_id),
    CHECK (owner_user_id <> delegate_user_id)
);
CREATE INDEX ix_schedule_delegation_delegate ON schedule_delegation(delegate_user_id);

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT id, 'schedule.delegation:manage', 'all' FROM role WHERE code = 'admin';
