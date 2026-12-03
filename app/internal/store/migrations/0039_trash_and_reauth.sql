-- =============================================================================
-- 0039 ごみ箱・完全削除・再認証（docs/adr/0042）
--
--   * user_session.reauth_at: このセッションで、直前にパスワードを確かめた時刻（5 分以内でなければ、完全削除・会社のデータの全消去をさせない）
--   * labor_rate・vehicle_log: これまでの物理削除を、ごみ箱に入れる削除（論理削除）に変える
--   * trash_item: ごみ箱に入れた記録（種類・元の ID・名前・元の場所・元の状態・理由・削除した人と日時・戻せる期限・状態）。
--     この機能の前に論理削除したもの（行が無いもの）は、ごみ箱に出さず、自動の完全削除の対象にもしない
--   * purge_job・purge_job_item・purge_file: 完全削除の処理（処理 ID ごと。1 件ずつ 1 つの取引で消し、ファイルは取引のあとに消す。
--     途中で止まったら同じ処理 ID で続きから）
--   * trash.retention_days: ごみ箱から戻せる日数（既定 30・1〜365）
--   * document_version: 完全削除の取引の中（ごみ箱の記録が purging の資料）だけ消せるようにする（ほかは追記だけのまま）
--   * 権限: 管理者の役割に、ごみ箱を見る・戻す・期間の設定。完全削除（trash.item:purge）と会社のデータの全消去（company.data:erase）は、
--     だれにも入れない（強い操作。必要なら管理者が明示して付ける。権限の変更は操作履歴に残る）
--   これまでの業務の記録には触らない（表と列と権限を足し、共有資料の版のトリガを 1 つ置き換えるだけ）
-- =============================================================================

ALTER TABLE user_session ADD COLUMN reauth_at TEXT;

ALTER TABLE labor_rate ADD COLUMN deleted_at TEXT;
ALTER TABLE vehicle_log ADD COLUMN deleted_at TEXT;

CREATE TABLE trash_item (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 種類（trash.Kind の鍵。例: customer・project）と、元の表の ID
    kind            TEXT    NOT NULL,
    record_id       INTEGER NOT NULL,
    -- 一覧に出す名前（例: お客様の名前・案件の番号と名前）と、元の場所（例: お客様の一覧・案件 P-0001 の工程）
    label           TEXT    NOT NULL DEFAULT '',
    origin          TEXT    NOT NULL DEFAULT '',
    -- 元の状態（戻すときに使う。例: 一緒にごみ箱へ入れた工程・利用の有効。JSON）
    prior_state     TEXT    NOT NULL DEFAULT '{}',
    reason          TEXT    NOT NULL DEFAULT '',
    -- 削除した人（消えたユーザーでも記録は残すため、参照の制約は付けない。名前も控える）
    deleted_by      INTEGER,
    deleted_by_name TEXT    NOT NULL DEFAULT '',
    deleted_at      TEXT    NOT NULL,
    restore_until   TEXT    NOT NULL,
    -- trashed: ごみ箱にある / restored: 戻した / purging: 完全削除の取引の中（外からは見えない）/ purged: 完全に削除した
    state           TEXT    NOT NULL DEFAULT 'trashed' CHECK (state IN ('trashed', 'restored', 'purging', 'purged')),
    restored_by     INTEGER,
    restored_at     TEXT,
    purged_by       INTEGER,
    purged_at       TEXT,
    purge_job_id    TEXT,
    -- 関連データが残っていて、完全には消せなかった理由（消せたら空に戻す）
    blocked_reason  TEXT    NOT NULL DEFAULT '',
    blocked_at      TEXT
);
CREATE INDEX ix_trash_item_state ON trash_item(state, restore_until);
CREATE INDEX ix_trash_item_record ON trash_item(kind, record_id);
CREATE INDEX ix_trash_item_deleted ON trash_item(deleted_at);
-- 1 つの記録について、ごみ箱にある（trashed・purging）行は 1 つだけ（二重に入れない）
CREATE UNIQUE INDEX ux_trash_item_open ON trash_item(kind, record_id) WHERE state IN ('trashed', 'purging');

CREATE TABLE purge_job (
    -- 処理 ID（画面が作る。同じ ID で二重に走らせない・止まったら同じ ID で続きから）
    id                TEXT    PRIMARY KEY,
    -- manual: 完全削除の権限の人が選んだもの / auto: 戻せる期限を過ぎたものの毎日の片付け
    kind              TEXT    NOT NULL CHECK (kind IN ('manual', 'auto')),
    state             TEXT    NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'done', 'failed')),
    requested_by      INTEGER,
    requested_by_name TEXT    NOT NULL DEFAULT '',
    total             INTEGER NOT NULL DEFAULT 0,
    purged            INTEGER NOT NULL DEFAULT 0,
    blocked           INTEGER NOT NULL DEFAULT 0,
    -- 取引のあとに消せなかったファイル（次に続けて消す）
    files_pending     INTEGER NOT NULL DEFAULT 0,
    message           TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL,
    finished_at       TEXT
);
CREATE INDEX ix_purge_job_created ON purge_job(created_at);

CREATE TABLE purge_job_item (
    job_id        TEXT    NOT NULL REFERENCES purge_job(id),
    trash_item_id INTEGER NOT NULL REFERENCES trash_item(id),
    result        TEXT    NOT NULL DEFAULT 'pending' CHECK (result IN ('pending', 'purged', 'blocked')),
    message       TEXT    NOT NULL DEFAULT '',
    updated_at    TEXT    NOT NULL,
    PRIMARY KEY (job_id, trash_item_id)
);
CREATE INDEX ix_purge_job_item_item ON purge_job_item(trash_item_id);

-- 取引のあとに消すファイル（業務データの場所の attachments・shared-documents からの相対の保存名だけ。利用者のファイル名は使わない）
CREATE TABLE purge_file (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id        TEXT    NOT NULL,
    trash_item_id INTEGER NOT NULL,
    area          TEXT    NOT NULL CHECK (area IN ('attachments', 'shared-documents')),
    rel_path      TEXT    NOT NULL,
    state         TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'done', 'failed')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    error         TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    updated_at    TEXT    NOT NULL
);
CREATE INDEX ix_purge_file_state ON purge_file(state, id);
CREATE INDEX ix_purge_file_job ON purge_file(job_id, trash_item_id);

INSERT OR IGNORE INTO app_setting (key, value, updated_at)
VALUES ('trash.retention_days', '30', strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

-- 共有資料の版は追記だけ。消せるのは、完全削除の取引の中（その資料のごみ箱の記録が purging のとき）だけ
DROP TRIGGER document_version_no_delete;
CREATE TRIGGER document_version_no_delete BEFORE DELETE ON document_version
WHEN NOT EXISTS (SELECT 1 FROM trash_item t
                 WHERE t.kind = 'document' AND t.record_id = OLD.document_id AND t.state = 'purging')
BEGIN SELECT RAISE(ABORT, 'document_version_is_append_only'); END;

-- 権限の既定: 管理者に、ごみ箱を見る・戻す・戻せる期間の設定（完全削除と会社のデータの全消去は入れない）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'trash.item:read' AS permission UNION ALL
    SELECT 'trash.item:restore'            UNION ALL
    SELECT 'trash.setting:manage'
) p
WHERE r.code = 'admin';
