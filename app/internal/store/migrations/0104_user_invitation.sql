-- gyomu:change=compatible
-- =============================================================================
-- 0104: 社員の招待のリンク（2026-09-28）
--
-- 管理者（利用者を作れる人）が招待のリンクを作り、リンクを開いた本人が、ログインなしの画面で
-- ログイン ID とパスワードを決めて、**この会社の利用者として**参加する。
-- 会社の新しい契約（提供元のサイトでの登録）とは別の道で、**会社・契約は作らない**。
--
-- 決め
--   * リンクに入れる合言葉そのものは持たない。**SHA-256 のハッシュだけ**を持つ（token_hash）
--   * 1 回だけ使える（used_at）・期限つき（expires_at）・取り消せる（revoked_at）
--   * 部署は、ひも付ける社員（employee_id）の部署で決まる（利用者〈app_user〉は部署を持たないため。
--     既存の利用者の追加の「社員と紐づける」と同じ）
--   * 役割はコードの並び（JSON）。参加のときに、招待した人がいまも付けてよい役割かをもう一度確かめる
--   * 招待した人・社員・参加した人の列に外部キーは付けない（ごみ箱の完全削除を、この表が止めないように。
--     参加のときに、社員と招待した人が生きているかを確かめる）
--   * 変わり方: 新しい表と一意でない索引を足すだけ（compatible）
-- =============================================================================

CREATE TABLE user_invitation (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    -- リンクの合言葉の SHA-256（16 進）。合言葉そのものは、どこにも残さない
    token_hash      TEXT    NOT NULL UNIQUE,
    -- 宛先のメールアドレス（控え。アプリからは送らない。リンクは画面で写して本人へ渡す）
    email           TEXT    NOT NULL DEFAULT '',
    -- 付ける役割のコード（JSON の並び）
    roles_json      TEXT    NOT NULL DEFAULT '[]',
    -- ひも付ける社員（部署はこの社員の部署。NULL なら社員とひも付けない）
    employee_id     INTEGER,
    expires_at      TEXT    NOT NULL,
    created_at      TEXT    NOT NULL,
    created_by      INTEGER NOT NULL,
    -- 取り消し（取り消した時刻と人）
    revoked_at      TEXT,
    revoked_by      INTEGER,
    -- 使った時刻と、参加して作られた利用者
    used_at         TEXT,
    used_by_user_id INTEGER
);

-- 未使用の一覧（使っていない・取り消していない）と、社員ごとの未使用の招待の確かめに使う
CREATE INDEX ix_user_invitation_open ON user_invitation(used_at, revoked_at, expires_at);
CREATE INDEX ix_user_invitation_employee ON user_invitation(employee_id);
