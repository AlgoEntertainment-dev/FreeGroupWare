-- gyomu:change=compatible
-- =============================================================================
-- 0089: アカウントごとのロック判定に要る「状態」を、業務データベースへ持つ（docs/adr/0060 §5a）
--
-- 背景（2026-09-19 の持ち主の判断）
--   * ロック判定に要る最小の状態は業務データベースへ持つ。ただし、失敗の出来事を
--     無期限に積み上げる作りにはしない
--   * 個々のログインの失敗は、これまでどおり認証の記録（auth_failure）へ分けて残し、
--     決まった期間（90 日）で片付ける
--
-- これまでは、ロック中かどうかを auth_failure（出来事の並び）から毎回数え直していた。
--   * 数え直しは、片付け・上限で行が消えると答えが変わる
--   * 区切り（1 分）と秒の丸めで、数え違いの言い訳が要った
--   * ロック中の試みも数に入るため、いやがらせを続けられると本人が解放されない
--
-- この表は、ログイン ID ごとに 1 行だけ持つ。
--   fail_count      … 連続失敗回数（ログインに成功したら 0 に戻す）
--   last_failure_at … 最終失敗時刻
--   locked_until    … ロックの終わり（空＝ロックしていない）
--   lock_reason     … ロックの理由の分類
--
-- 持たないもの: 入力されたパスワード・認証トークン・Cookie・要求の本文・出来事の並び
--
-- 変わり方: 新しい表を足すだけ（compatible）
-- =============================================================================

CREATE TABLE auth_lock_state (
    -- ログイン ID（居ない ID でも数える。居るかどうかを答えから分からせないため）
    login_id        TEXT    NOT NULL PRIMARY KEY,
    -- 分かるときだけ（居ないログイン ID は NULL）
    user_id         INTEGER,
    -- 連続失敗回数。ログインに成功したら 0 に戻す
    fail_count      INTEGER NOT NULL DEFAULT 0,
    -- 最終失敗時刻（RFC3339）
    last_failure_at TEXT    NOT NULL DEFAULT '',
    -- ロックの終わり（RFC3339。空＝ロックしていない）
    locked_until    TEXT    NOT NULL DEFAULT '',
    -- ロックの理由の分類（bad_password / unknown_login / inactive / reauth）
    lock_reason     TEXT    NOT NULL DEFAULT '',
    updated_at      TEXT    NOT NULL
);

-- 片付け（ロックが切れて、しばらく失敗のない行を捨てる）と、ロック中の一覧のため
CREATE INDEX ix_auth_lock_state_until ON auth_lock_state(locked_until);
CREATE INDEX ix_auth_lock_state_last  ON auth_lock_state(last_failure_at);
