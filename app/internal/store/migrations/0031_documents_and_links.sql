-- =============================================================================
-- 0031: 資料・リンク（共有資料とリンク集。docs/adr/0027-shared-documents-and-links.md）
--   ・共有資料: 資料の種類（分類）・フォルダ（子フォルダ・部署のフォルダ）・資料・対象部署・タグ・版
--     版は追記だけ（変更・削除させない）。「上書き」は新しい版として残し、過去の版へ戻せる（戻すのも新しい版として残す）。
--     ファイルの実体は業務データの場所の shared-documents に置き、DB には保存名（ランダム）・中身を確かめた形式・SHA-256 を持つ
--   ・リンク: 分類・表示名・URL（https と必要な http だけ）・説明・対象部署・表示順・新しいタブで開くか・有効／無効。
--     リンク先のログイン情報は持たない（列を作らない）
--   ・資料もリンクも、見られるのは「全社向け」か、対象部署に入っている人（部署の上下は、配下の人にも届く）
--   ・権限: 共有資料は 8 つ（閲覧・ダウンロード／追加／情報の変更／新しい版への差し替え／フォルダ・分類の管理／削除／
--     過去の版の復元／全部署の資料の管理）、リンクは閲覧と管理の 2 つ。機能は「使う機能の選択」で有効にするまで使えない
--   ・既存のデータには触らない（表と権限を足すだけ）
-- =============================================================================

-- 資料の種類・ジャンル（例: 規程・マニュアル・様式・議事録）
CREATE TABLE document_category (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    created_by INTEGER,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER,
    deleted_at TEXT,
    version    INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_document_category_name ON document_category(name) WHERE deleted_at IS NULL;

-- フォルダ（子フォルダを持てる）。部署のフォルダは、その部署と配下の人だけに見せる
CREATE TABLE document_folder (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    parent_id     INTEGER REFERENCES document_folder(id),
    name          TEXT    NOT NULL,
    -- NULL は全社のフォルダ
    department_id INTEGER REFERENCES department(id),
    sort_order    INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_document_folder_name ON document_folder(IFNULL(parent_id, 0), name) WHERE deleted_at IS NULL;

-- 資料（1 つの資料に、版がいくつもある）
CREATE TABLE document (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    -- NULL はいちばん上（フォルダに入れていない）
    folder_id       INTEGER REFERENCES document_folder(id),
    category_id     INTEGER REFERENCES document_category(id),
    title           TEXT    NOT NULL,
    description     TEXT    NOT NULL DEFAULT '',
    -- 全社向け（1）か、対象部署（document_target）の人だけか（0）
    target_all      INTEGER NOT NULL DEFAULT 0 CHECK (target_all IN (0, 1)),
    -- いまの版の番号（document_version.version_no）
    current_version INTEGER NOT NULL DEFAULT 1,
    -- AI が作った下書き（ai_draft）は、人が確かめてから正式な資料（published）にする
    status          TEXT    NOT NULL DEFAULT 'published' CHECK (status IN ('published', 'ai_draft')),
    origin          TEXT    NOT NULL DEFAULT 'human' CHECK (origin IN ('human', 'ai')),
    created_at      TEXT    NOT NULL,
    created_by      INTEGER,
    updated_at      TEXT    NOT NULL,
    updated_by      INTEGER,
    deleted_at      TEXT,
    deleted_by      INTEGER,
    -- 情報の変更の食い違いを見つける版（楽観ロック）
    version         INTEGER NOT NULL DEFAULT 1
);
-- 同じフォルダに同じ名前の資料は置かない（黙って上書きしない。差し替えは新しい版として行う）
CREATE UNIQUE INDEX ux_document_title ON document(IFNULL(folder_id, 0), title) WHERE deleted_at IS NULL;
CREATE INDEX ix_document_folder ON document(folder_id, deleted_at);

CREATE TABLE document_target (
    document_id   INTEGER NOT NULL REFERENCES document(id),
    department_id INTEGER NOT NULL REFERENCES department(id),
    PRIMARY KEY (document_id, department_id)
);
CREATE INDEX ix_document_target_department ON document_target(department_id);

CREATE TABLE document_tag (
    document_id INTEGER NOT NULL REFERENCES document(id),
    tag         TEXT    NOT NULL,
    PRIMARY KEY (document_id, tag)
);
CREATE INDEX ix_document_tag ON document_tag(tag);

-- 版（追記だけ。変更・削除させない）
CREATE TABLE document_version (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    document_id   INTEGER NOT NULL REFERENCES document(id),
    version_no    INTEGER NOT NULL,
    original_name TEXT    NOT NULL,
    -- 保存名（業務データの場所の shared-documents からの相対。ランダム。利用者のファイル名は使わない）
    stored_name   TEXT    NOT NULL,
    ext           TEXT    NOT NULL,
    -- 中身を確かめた実際の形式（pdf・xlsx・docx・pptx・csv・png・jpeg・gif・webp）
    format        TEXT    NOT NULL,
    content_type  TEXT    NOT NULL,
    size_bytes    INTEGER NOT NULL,
    sha256        TEXT    NOT NULL,
    -- 版のメモ（何を変えたか）
    note          TEXT    NOT NULL DEFAULT '',
    -- 過去の版から戻したときの、元の版の番号
    restored_from INTEGER,
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    UNIQUE (document_id, version_no)
);
CREATE TRIGGER document_version_no_update BEFORE UPDATE ON document_version
BEGIN SELECT RAISE(ABORT, 'document_version_is_append_only'); END;
CREATE TRIGGER document_version_no_delete BEFORE DELETE ON document_version
BEGIN SELECT RAISE(ABORT, 'document_version_is_append_only'); END;

-- リンクの分類（例: 取引先・銀行・行政・社内システム）
CREATE TABLE link_category (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    created_by INTEGER,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER,
    deleted_at TEXT,
    version    INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_link_category_name ON link_category(name) WHERE deleted_at IS NULL;

-- リンク（リンク先のログイン情報は持たない）
CREATE TABLE link (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    category_id  INTEGER REFERENCES link_category(id),
    title        TEXT    NOT NULL,
    url          TEXT    NOT NULL,
    description  TEXT    NOT NULL DEFAULT '',
    target_all   INTEGER NOT NULL DEFAULT 0 CHECK (target_all IN (0, 1)),
    sort_order   INTEGER NOT NULL DEFAULT 0,
    open_new_tab INTEGER NOT NULL DEFAULT 1 CHECK (open_new_tab IN (0, 1)),
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at   TEXT    NOT NULL,
    created_by   INTEGER,
    updated_at   TEXT    NOT NULL,
    updated_by   INTEGER,
    deleted_at   TEXT,
    version      INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_link_category ON link(category_id, deleted_at);

CREATE TABLE link_target (
    link_id       INTEGER NOT NULL REFERENCES link(id),
    department_id INTEGER NOT NULL REFERENCES department(id),
    PRIMARY KEY (link_id, department_id)
);
CREATE INDEX ix_link_target_department ON link_target(department_id);

-- 権限の既定
--   管理者: すべて（全社）
--   承認者: 共有資料の閲覧・追加・情報の変更・新しい版への差し替えと、リンクの閲覧（自部署と配下）
--   一般社員・閲覧専用: 共有資料とリンクの閲覧（自部署）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'documents.file:read' AS permission UNION ALL
    SELECT 'documents.file:create'             UNION ALL
    SELECT 'documents.file:update'             UNION ALL
    SELECT 'documents.version:create'          UNION ALL
    SELECT 'documents.folder:manage'           UNION ALL
    SELECT 'documents.file:delete'             UNION ALL
    SELECT 'documents.version:restore'         UNION ALL
    SELECT 'documents.all:manage'              UNION ALL
    SELECT 'links.link:read'                   UNION ALL
    SELECT 'links.link:manage'
) p
WHERE r.code = 'admin';

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'department_tree'
FROM role r
CROSS JOIN (
    SELECT 'documents.file:read' AS permission UNION ALL
    SELECT 'documents.file:create'             UNION ALL
    SELECT 'documents.file:update'             UNION ALL
    SELECT 'documents.version:create'          UNION ALL
    SELECT 'links.link:read'
) p
WHERE r.code = 'approver';

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'department'
FROM role r
CROSS JOIN (
    SELECT 'documents.file:read' AS permission UNION ALL
    SELECT 'links.link:read'
) p
WHERE r.code IN ('employee', 'viewer');
