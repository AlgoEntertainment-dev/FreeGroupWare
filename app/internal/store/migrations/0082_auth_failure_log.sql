-- gyomu:change=compatible
-- =============================================================================
-- 0082: ログインの失敗を、業務の操作履歴とは別の「認証の記録」に残す（docs/adr/0060）
--
-- 背景
--   * ログインの失敗は、1 回ごとに操作履歴（audit_log）へ 1 行入っていた。操作履歴は消せない追記専用のため、
--     外から総当たりされると、業務の記録が失敗の行で埋まる（上限も、片付けも、まとめも無かった）
--   * 失敗そのものは要る（アカウントごとのロック・不正の調べ）。そこで、業務の記録とは別の表に、
--     まとめて・上限つきで・期限を決めて残す
--
-- 表
--   auth_failure      … 失敗（1 分ごと・ログイン ID ごと・接続元ごと・理由ごとにまとめて数える）
--   auth_unlock       … ロックを解いた記録（だれが・だれの・なぜ・何件消したか）
--   auth_source_salt  … 接続元をまとめるための塩（入れ替える。古い塩は片付ける）
--
-- 接続元の残し方（privacy）
--   * source_net … 丸めた接続元（IPv4 は /24・IPv6 は /48）。画面に出すのはこちらだけ
--   * source_hash … 塩つきのハッシュの頭（同じ接続元をまとめるためだけに使う。画面には出さない）。
--     塩は 30 日ごとに入れ替え、入れ替えたあとは前の塩の分と結び付かない
--   * 生の IP は残さない（ログインの成功の記録 login_attempt は、これまでどおり）
--
-- 変わり方: 新しい表と一意でない索引を足すだけ（compatible）。
-- まとめの一意性は表の主キーで決めるので、あとから CREATE UNIQUE INDEX を足さない
-- =============================================================================

CREATE TABLE auth_failure (
    login_id    TEXT    NOT NULL,
    -- 分かるときだけ（居ないログイン ID は NULL）
    user_id     INTEGER,
    -- bad_password / unknown_login / locked / inactive / rate_limited / reauth
    reason      TEXT    NOT NULL,
    -- 丸めた接続元（IPv4 /24・IPv6 /48）。画面に出すのはこちら
    source_net  TEXT    NOT NULL DEFAULT '',
    -- 塩つきのハッシュの頭（同じ接続元をまとめるためだけ。画面に出さない）
    source_hash TEXT    NOT NULL DEFAULT '',
    -- まとめた区切り（分。同じ区切りの失敗は 1 行に数える）
    bucket_at   TEXT    NOT NULL,
    first_at    TEXT    NOT NULL,
    last_at     TEXT    NOT NULL,
    count       INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (login_id, source_hash, reason, bucket_at)
);

CREATE INDEX ix_auth_failure_login ON auth_failure(login_id, last_at);
CREATE INDEX ix_auth_failure_last  ON auth_failure(last_at);
CREATE INDEX ix_auth_failure_net   ON auth_failure(source_net, last_at);

CREATE TABLE auth_unlock (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    login_id       TEXT    NOT NULL,
    user_id        INTEGER,
    actor_user_id  INTEGER,
    actor_login_id TEXT    NOT NULL DEFAULT '',
    -- admin = 管理者が解いた / password_reset = パスワードの再設定で解けた /
    -- login_reuse = 同じログイン ID で新しく作った / clock_change = 時計の使い方が変わった
    reason         TEXT    NOT NULL,
    -- 消した失敗の数
    cleared        INTEGER NOT NULL DEFAULT 0,
    unlocked_at    TEXT    NOT NULL
);

CREATE INDEX ix_auth_unlock_at    ON auth_unlock(unlocked_at);
CREATE INDEX ix_auth_unlock_login ON auth_unlock(login_id, unlocked_at);

CREATE TABLE auth_source_salt (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    salt       TEXT NOT NULL,
    created_at TEXT NOT NULL
);
