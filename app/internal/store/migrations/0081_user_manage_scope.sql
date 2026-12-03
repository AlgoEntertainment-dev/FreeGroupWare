-- gyomu:change=compatible
-- =============================================================================
-- 0081: 個別に任せた「ユーザーの管理」に、はっきりした範囲を持たせる（docs/adr/0060）
--
-- 背景
--   * 個別に任せた権限の範囲は、役割から推し量っていた（rbac.DeriveScopes）。役割に「ユーザー」の権限が
--     無い人へユーザーの管理だけを任せると、範囲が「自分のみ」になり、任された人が自分以外を扱えなかった。
--     そのため、ユーザーの変更・削除・パスワードの再設定には範囲を当てられなかった（ADR-0044 §6 の「残り」）
--   * ここで、範囲を「任せるときに選んで持たせる」ものにする。
--     全社（all）・指定部署（departments）・自部署（own_department / own_department_tree）・指定利用者（users）
--
-- 決め
--   * 役割の設定を引き継ぐ人には行を作らない（これまでどおり役割の範囲で決まる）。管理者の役割の人も作らない（いつも全社）
--   * 行の無い「個別に設定した人」は、いちばん狭い範囲（自分だけ）として扱う（開けっ放しにしない）
--   * いまいる「個別に設定した人」の引き継ぎは、起動したときに Go で行う（rbac.BackfillManageScopes）。
--     だれが任せたか・これまで実際に何を操作してきたかを操作履歴から調べるため、SQL ではなくアプリ側で決める。
--     安全に決められない分は needs_confirm = 1 にして、管理者が画面で確かめるまで、いちばん狭い範囲で動かす
--   * 変わり方: 新しい表と一意でない索引を足すだけ（compatible）
-- =============================================================================

CREATE TABLE user_manage_scope (
    user_id       INTEGER NOT NULL PRIMARY KEY REFERENCES app_user(id) ON DELETE CASCADE,
    -- all / departments / own_department / own_department_tree / users / none
    kind          TEXT    NOT NULL,
    -- 任せた人（分かるときだけ。操作履歴から引き継いだ分を含む）
    granted_by    INTEGER,
    granted_at    TEXT    NOT NULL,
    -- 1 = 引き継ぎで安全に決められず、管理者の確かめを待っている
    needs_confirm INTEGER NOT NULL DEFAULT 0,
    -- なぜこの範囲にしたか（確かめの画面に出す覚え書き）
    note          TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE user_manage_scope_target (
    user_id     INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    -- department = 扱ってよい部署（配下も含む）・user = 名指しで扱ってよい利用者
    target_kind TEXT    NOT NULL,
    target_id   INTEGER NOT NULL,
    PRIMARY KEY (user_id, target_kind, target_id)
);

CREATE INDEX ix_user_manage_scope_confirm ON user_manage_scope(needs_confirm);
