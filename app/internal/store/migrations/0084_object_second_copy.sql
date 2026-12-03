-- gyomu:change=compatible
-- =============================================================================
-- 0084: 二つめの控え（Object Storage のオブジェクトの写し。docs/adr/0061 D）
--
-- 背景
--   置き場（R2）そのものが使えなくなったとき（アカウントの問題・鍵の流出・運用の誤り・バケットごとの事故）に備え、
--   アプリの鍵では消せない別の場所へ、オブジェクトの写しを毎日とる。
--   写す先は 1 つとは限らないため（別のアカウント・別の提供者・別のサーバー）、行き先ごとに記録する。
--
-- この表
--   object_copy:     行き先ごとに、どの鍵をいつ写し、いつ読み直して確かめたか
--   object_copy_run: 写す作業 1 回分（いつ始めていつ終わったか・写した数・とばした数・失敗した数・問題）
--
-- どちらも新しい表で、いままでの表は変えない（前の版のアプリは、この表を知らないまま今までどおり動く）。
-- 写す先の接続先・鍵（秘密）は、この表に書かない（提供元のサーバーの設定だけに置く）。
-- =============================================================================

CREATE TABLE object_copy (
    tenant_id   TEXT    NOT NULL,
    -- 写す先の名札（設定で決めた名前。接続先・バケット・鍵そのものは書かない）
    destination TEXT    NOT NULL,
    object_key  TEXT    NOT NULL,
    sha256      TEXT    NOT NULL,
    size_bytes  INTEGER NOT NULL CHECK (size_bytes >= 0),
    -- 写し終えた日時と、読み直して中身（SHA-256）を確かめた日時
    copied_at   TEXT    NOT NULL,
    verified_at TEXT,
    PRIMARY KEY (tenant_id, destination, object_key)
);

CREATE INDEX ix_object_copy_verify ON object_copy(tenant_id, destination, verified_at);

CREATE TABLE object_copy_run (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id    TEXT    NOT NULL,
    destination  TEXT    NOT NULL,
    started_at   TEXT    NOT NULL,
    finished_at  TEXT,
    copied       INTEGER NOT NULL DEFAULT 0,
    skipped      INTEGER NOT NULL DEFAULT 0,
    failed       INTEGER NOT NULL DEFAULT 0,
    copied_bytes INTEGER NOT NULL DEFAULT 0,
    verified     INTEGER NOT NULL DEFAULT 0,
    -- 問題（人が読む言葉。接続先・鍵・秘密は入れない）
    problem      TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX ix_object_copy_run_dest ON object_copy_run(tenant_id, destination, started_at);
