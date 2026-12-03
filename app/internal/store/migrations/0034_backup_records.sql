-- =============================================================================
-- 0034 バックアップの記録（docs/adr/0033）
--
--   * backup_archive: バックアップ 1 件（ファイルの名前と中身の SHA-256）ごとの記録。作ったとき・確かめたとき・試しの復元をしたときに書く。
--     一覧の「記録と一致（壊れていません）」「試しの復元: 済み（日時）／まだ」は、ここから出す（試していないものを「復元できます」と出さない）
--   * backup_medium_log: バックアップを書いた媒体（ボリュームのシリアル・名前・外付けか・業務データと同じ物理ディスクか）の記録。
--     2 台の媒体を交互に使って外して保管するときの目安（媒体ごとの最後の日時）に使う
--   これまでの業務の記録には触らない
-- =============================================================================

CREATE TABLE backup_archive (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    name                 TEXT    NOT NULL,
    -- ファイル全体の SHA-256（作ったときは、保存先に書いて読み戻して照合した値）
    sha256               TEXT    NOT NULL,
    size_bytes           INTEGER NOT NULL,
    encrypted            INTEGER NOT NULL DEFAULT 0 CHECK (encrypted IN (0, 1)),
    note                 TEXT    NOT NULL DEFAULT '',
    -- 書庫の中の作成日時（manifest.json）
    archive_created_at   TEXT    NOT NULL DEFAULT '',
    -- 署名した鍵の識別子（鍵そのものではない）
    key_id               TEXT    NOT NULL DEFAULT '',
    -- here: この PC で作った・found: 保存先で見つけて確かめた（ほかの PC・前の版で作ったもの）
    origin               TEXT    NOT NULL DEFAULT 'here' CHECK (origin IN ('here', 'found')),
    -- 作ったときの注意（古い世代を消せなかったなど。JSON の配列）
    warnings             TEXT    NOT NULL DEFAULT '',
    recorded_at          TEXT    NOT NULL,
    verified_at          TEXT,
    verify_ok            INTEGER CHECK (verify_ok IN (0, 1)),
    verify_message       TEXT    NOT NULL DEFAULT '',
    -- 真正性（verified: この PC の鍵の署名・passphrase: パスフレーズの暗号・unverifiable: 確かめられない・tampered: 書き換えられている）
    authenticity         TEXT    NOT NULL DEFAULT '',
    test_restored_at     TEXT,
    test_restore_ok      INTEGER CHECK (test_restore_ok IN (0, 1)),
    test_restore_message TEXT    NOT NULL DEFAULT '',
    test_restore_json    TEXT    NOT NULL DEFAULT '',
    UNIQUE (name, sha256)
);
CREATE INDEX ix_backup_archive_name ON backup_archive(name);

CREATE TABLE backup_medium_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    archive_name   TEXT    NOT NULL,
    sha256         TEXT    NOT NULL,
    -- created: 保存先に作った・copied: 別の媒体へ写した
    kind           TEXT    NOT NULL CHECK (kind IN ('created', 'copied')),
    dir            TEXT    NOT NULL,
    volume_label   TEXT    NOT NULL DEFAULT '',
    volume_serial  TEXT    NOT NULL DEFAULT '',
    drive_kind     TEXT    NOT NULL DEFAULT '',
    external       INTEGER NOT NULL DEFAULT 0 CHECK (external IN (0, 1)),
    same_disk      INTEGER NOT NULL DEFAULT 0 CHECK (same_disk IN (0, 1)),
    written_at     TEXT    NOT NULL
);
CREATE INDEX ix_backup_medium_log_serial ON backup_medium_log(volume_serial, written_at);
