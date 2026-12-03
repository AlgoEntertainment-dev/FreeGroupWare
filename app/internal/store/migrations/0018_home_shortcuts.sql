-- =============================================================================
-- 0018 ホームのショートカット（open-issues P1-8・implementation-plan 1.18）
--
--   * 利用者ごとに、ホーム画面に置く「よく使う画面」を、置いた順に持つ（1 人 12 個まで。数はアプリで確かめる）
--   * screen_key は、アプリの中の画面の一覧（internal/shortcut の Catalog）の鍵。一覧に無い鍵は画面に出さない
--   * 機能を止めた・権限が外れたなどで開けなくなった画面も、行は消さない（ホームに出さないだけ。戻れば、また出る）
--   * 本人の表示の好み（業務データではない）のため、置き直すときは行を入れ替える（論理削除にしない）。
--     変更したことは操作履歴に残す
-- =============================================================================

CREATE TABLE user_home_shortcut (
    user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    screen_key TEXT    NOT NULL CHECK (length(screen_key) BETWEEN 1 AND 64),
    -- 並び順（0 から）
    position   INTEGER NOT NULL CHECK (position >= 0),
    created_at TEXT    NOT NULL,
    PRIMARY KEY (user_id, screen_key),
    UNIQUE (user_id, position)
);
