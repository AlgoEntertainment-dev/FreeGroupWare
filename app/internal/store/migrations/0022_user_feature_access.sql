-- 人ごとの使える機能（docs/architecture.md §6.1）
--
-- 会社全体の「使う機能の選択」とは別に、管理者が人ごとに使える機能を選べるようにする。
-- 権限の仕組みは役割と同じ（同じ権限の文字列・同じ範囲の値）。別の仕組みは作らない。
--
--   app_user.access_mode
--     role       = 役割の設定を引き継ぐ（既定。いまの利用者はすべてこれ = いまの権限のまま）
--     individual = この人だけ個別に設定する

ALTER TABLE app_user ADD COLUMN access_mode TEXT NOT NULL DEFAULT 'role'
    CHECK (access_mode IN ('role', 'individual'));

-- 個別に設定した人の、実際の権限（範囲つき）。
--   source: chosen   = 管理者が選んだ
--           required = 選んだ操作に要るため足した閲覧（見積の作成 → お客様の閲覧。変更は足さない）
--           basic    = 役割から引き継ぐ基本の権限（ホーム・お知らせ・自分の申請など）
--   範囲は役割から決めて入れる（個人の設定で部署の閲覧範囲を広げない）。役割や役割の権限が変わると作り直す（rbac.RefreshIndividual）
CREATE TABLE user_permission (
    user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    permission TEXT    NOT NULL,
    scope      TEXT    NOT NULL CHECK (scope IN ('self', 'department', 'department_tree', 'all')),
    source     TEXT    NOT NULL CHECK (source IN ('basic', 'chosen', 'required')),
    PRIMARY KEY (user_id, permission)
);

-- ユーザーの実際の権限。役割の設定を引き継ぐ人は役割から、個別に設定した人は user_permission から。
-- 権限の判定（rbac.LoadPrincipal）と、承認する人・代理・勤怠の知らせの宛先の絞り込みは、すべてここを読む
CREATE VIEW v_user_permission AS
SELECT ur.user_id AS user_id, rp.permission AS permission, rp.scope AS scope
FROM user_role ur
JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
JOIN role_permission rp ON rp.role_id = r.id
JOIN app_user u ON u.id = ur.user_id
WHERE u.access_mode = 'role'
UNION ALL
SELECT up.user_id, up.permission, up.scope
FROM user_permission up
JOIN app_user u ON u.id = up.user_id
WHERE u.access_mode = 'individual';

-- クレームの削除を「対応の記録（変更）」から分ける（削除は強い操作として、作成・変更とは別に選ぶ）。
-- いま変更できる役割には、これまでどおり削除も付ける（いまの利用者の権限を変えない）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT role_id, 'claim.claim:delete', scope FROM role_permission WHERE permission = 'claim.claim:update';
