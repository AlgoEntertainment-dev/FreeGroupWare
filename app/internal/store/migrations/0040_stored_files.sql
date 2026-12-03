-- =============================================================================
-- 0040: 置いたファイルの記録と、会社ごとの使用量（docs/adr/0043-cloud-object-storage-plans.md §3・§4）
--   ・stored_file: 置いたファイル 1 つ（会社・ファイル ID・種類・保存名・置き場の鍵・利用者のファイル名・形式・大きさ・SHA-256・
--     作った日時と人・消した日時〈論理〉・完全に消した日時・持ち主の種類と ID）。置き場の鍵は画面・API に出さない・受け取らない
--   ・storage_usage: 会社ごとの使用量（登録を確定したとき +、完全に消したとき −。どちらも同じトランザクション）と、
--     管理者に知らせた段階（80・90・100%。それぞれ 1 回。下がったら戻す）
--   ・これまでの添付（attachment）と共有資料の版（document_version）を写す（ローカル版の会社 'local'。置き場の鍵は、
--     これまでの置き方〈種類/年月/ID.拡張子〉のまま）。過去の版から戻した版は、同じファイルを使うため 1 つにまとめる
--   ・既存の表は変えない（作り直さない・名前を変えない・列を足さない）
-- =============================================================================

CREATE TABLE stored_file (
    tenant_id         TEXT    NOT NULL,
    file_id           TEXT    NOT NULL,
    -- 種類（attachments・shared-documents など。置き場の鍵の種類の部分）
    category          TEXT    NOT NULL,
    -- 保存名（種類の中の {年月}/{ファイル ID}{拡張子}。添付・共有資料の版の stored_name と同じ値）
    stored_name       TEXT    NOT NULL,
    -- 置き場の鍵（ローカル: {種類}/{保存名}・Object Storage: tenants/{tenant_id}/{種類}/{年月}/{ファイル ID}）
    storage_key       TEXT    NOT NULL,
    original_filename TEXT    NOT NULL DEFAULT '',
    mime_type         TEXT    NOT NULL DEFAULT 'application/octet-stream',
    size_bytes        INTEGER NOT NULL CHECK (size_bytes >= 0),
    sha256            TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    deleted_at        TEXT,
    purged_at         TEXT,
    -- 持ち主（attachment・document_version など）
    owner_kind        TEXT    NOT NULL,
    owner_id          INTEGER NOT NULL,
    PRIMARY KEY (tenant_id, file_id)
);
CREATE UNIQUE INDEX ux_stored_file_key ON stored_file(storage_key);
CREATE INDEX ix_stored_file_owner ON stored_file(owner_kind, owner_id);
CREATE INDEX ix_stored_file_file ON stored_file(file_id);
CREATE INDEX ix_stored_file_tenant ON stored_file(tenant_id, category, purged_at);

CREATE TABLE storage_usage (
    tenant_id        TEXT    PRIMARY KEY,
    used_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
    notified_percent INTEGER NOT NULL DEFAULT 0 CHECK (notified_percent IN (0, 80, 90, 100)),
    updated_at       TEXT    NOT NULL
);

-- これまでの添付（消した〈論理〉ものも、ファイルは残っているため使用量に数える）。
-- ファイル ID は保存名のいちばん後ろの / より後ろから、最後の . から後ろ（拡張子）を除いたもの（storagequota.FileIDFromStoredName と同じ）
INSERT OR IGNORE INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, original_filename, mime_type,
                                   size_bytes, sha256, created_at, created_by, deleted_at, purged_at, owner_kind, owner_id)
SELECT 'local',
       CASE WHEN instr(b.base, '.') > 1 THEN substr(b.base, 1, length(rtrim(b.base, replace(b.base, '.', ''))) - 1) ELSE b.base END,
       'attachments', b.stored_name, 'attachments/' || b.stored_name, b.original_name,
       CASE WHEN b.content_type = '' THEN 'application/octet-stream' ELSE b.content_type END,
       MAX(b.size_bytes, 0), b.sha256, b.uploaded_at, b.uploaded_by, b.deleted_at, NULL, 'attachment', b.id
FROM (SELECT a.id, a.stored_name, a.original_name, a.content_type, a.size_bytes, a.sha256, a.uploaded_at, a.uploaded_by, a.deleted_at,
             substr(a.stored_name, length(rtrim(a.stored_name, replace(a.stored_name, '/', ''))) + 1) AS base
      FROM attachment a) b;

-- これまでの共有資料の版（同じ保存名の版は、いちばん古い版を持ち主にして 1 つにまとめる）
INSERT OR IGNORE INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, original_filename, mime_type,
                                   size_bytes, sha256, created_at, created_by, deleted_at, purged_at, owner_kind, owner_id)
SELECT 'local',
       CASE WHEN instr(b.base, '.') > 1 THEN substr(b.base, 1, length(rtrim(b.base, replace(b.base, '.', ''))) - 1) ELSE b.base END,
       'shared-documents', b.stored_name, 'shared-documents/' || b.stored_name, b.original_name,
       CASE WHEN b.content_type = '' THEN 'application/octet-stream' ELSE b.content_type END,
       MAX(b.size_bytes, 0), b.sha256, b.created_at, b.created_by, NULL, NULL, 'document_version', b.id
FROM (SELECT v.id, v.stored_name, v.original_name, v.content_type, v.size_bytes, v.sha256, v.created_at, v.created_by,
             substr(v.stored_name, length(rtrim(v.stored_name, replace(v.stored_name, '/', ''))) + 1) AS base
      FROM document_version v
      WHERE v.id = (SELECT MIN(x.id) FROM document_version x WHERE x.stored_name = v.stored_name)) b;

INSERT INTO storage_usage (tenant_id, used_bytes, notified_percent, updated_at)
SELECT 'local', COALESCE(SUM(size_bytes), 0), 0, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM stored_file WHERE tenant_id = 'local' AND purged_at IS NULL;
