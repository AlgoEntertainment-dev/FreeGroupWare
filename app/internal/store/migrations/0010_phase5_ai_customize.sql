-- =============================================================================
-- 0010: Phase 5 AI カスタマイズ（自社の台帳の定義・記録・変更の履歴）と AI 従量課金の控え
--   ・AI の変更は「定義」だけを変える。記録（custom_record）は変えない・消さない
--   ・定義は版ごとに追記だけで残し、巻き戻しは古い版を新しい版として書き直す（docs/ai-dsl.md §6）
--   ・課金は、管理者が承認して正常に反映されたときだけ確定する（charge_key は反映 1 回ごとの冪等キー）
-- =============================================================================

-- 自社の台帳の定義（版ごと。変更・削除はさせない）
CREATE TABLE custom_schema_version (
    version       INTEGER PRIMARY KEY,
    schema_json   TEXT    NOT NULL,
    -- この版を作った変更（NULL は最初の空の定義）
    change_set_id INTEGER,
    created_at    TEXT    NOT NULL,
    created_by    INTEGER
);
CREATE TRIGGER custom_schema_version_no_update BEFORE UPDATE ON custom_schema_version
BEGIN SELECT RAISE(ABORT, 'custom_schema_is_append_only'); END;
CREATE TRIGGER custom_schema_version_no_delete BEFORE DELETE ON custom_schema_version
BEGIN SELECT RAISE(ABORT, 'custom_schema_is_append_only'); END;
INSERT INTO custom_schema_version (version, schema_json, change_set_id, created_at)
VALUES (1, '{"ledgers":[]}', NULL, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 自社の台帳の記録。値は項目の名前ごとの JSON（項目を隠しても、定義を戻しても、値は残る）
CREATE TABLE custom_record (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger            TEXT    NOT NULL,
    -- 台帳ごとの通し番号
    record_no         INTEGER NOT NULL,
    status            TEXT    NOT NULL DEFAULT '',
    values_json       TEXT    NOT NULL DEFAULT '{}',
    -- 登録した社員と部署（見てよい範囲の判定に使う）
    owner_employee_id INTEGER REFERENCES employee(id),
    department_id     INTEGER REFERENCES department(id),
    created_at        TEXT    NOT NULL,
    created_by        INTEGER,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1,
    UNIQUE (ledger, record_no)
);
CREATE INDEX ix_custom_record_ledger ON custom_record(ledger, deleted_at, id);

-- AI の変更（送った内容・返答・差分・承認・反映・巻き戻し・課金の控え）
CREATE TABLE ai_change_set (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    kind                 TEXT    NOT NULL DEFAULT 'ai' CHECK (kind IN ('ai','rollback')),
    status               TEXT    NOT NULL CHECK (status IN ('previewed','applied','discarded','failed')),
    -- 送った要望（管理者が送る前に確かめ、機密の部分を除いたもの）
    request_text         TEXT    NOT NULL DEFAULT '',
    -- 実際に送った内容（contract.MetaRequest）。何を外へ出したかを後から確かめられるように残す
    sent_json            TEXT    NOT NULL DEFAULT '{}',
    dsl_json             TEXT    NOT NULL DEFAULT '{}',
    -- 差分と影響、または反映できない理由
    preview_json         TEXT    NOT NULL DEFAULT '{}',
    summary              TEXT    NOT NULL DEFAULT '',
    -- 送信の冪等キー（再送で AI を二重に呼ばない・二重に数えない）
    idempotency_key      TEXT    NOT NULL UNIQUE,
    generation_id        TEXT    NOT NULL DEFAULT '',
    estimated_charge_yen INTEGER NOT NULL DEFAULT 0,
    -- 案を作ったときの定義の版・反映の直前の版・反映して作った版
    base_version         INTEGER NOT NULL,
    applied_from_version INTEGER,
    applied_version      INTEGER,
    -- 巻き戻しの変更なら、戻した変更
    rollback_of          INTEGER REFERENCES ai_change_set(id),
    -- 課金の冪等キー（反映 1 回ごと）と、確定の状況
    charge_key           TEXT    UNIQUE,
    charge_status        TEXT    NOT NULL DEFAULT 'none' CHECK (charge_status IN ('none','pending','confirmed','failed')),
    charged_yen          INTEGER NOT NULL DEFAULT 0,
    charge_error         TEXT    NOT NULL DEFAULT '',
    created_at           TEXT    NOT NULL,
    created_by           INTEGER,
    applied_at           TEXT,
    applied_by           INTEGER,
    rolled_back_at       TEXT,
    rolled_back_by       INTEGER
);
CREATE INDEX ix_ai_change_set_created ON ai_change_set(created_at);
CREATE INDEX ix_ai_change_set_charge ON ai_change_set(charge_status);

-- 期限通知の連携元「自社の台帳」（台帳ごとの通知の条件で知らせる。何日前からは条件ごとに決まる）
INSERT INTO deadline_rule (source, label, module_id, lead_days, repeat_days, sort_order, updated_at) VALUES
 ('custom_ledger', '自社の台帳の通知', 'aicustomize', 90, 0, 90, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 権限: AI の変更・利用料金は管理者。自社の台帳は全員が入口を持ち、台帳ごとの権限に従う
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'aicustomize.change:manage' AS permission UNION ALL
    SELECT 'aicustomize.record:use'  UNION ALL
    SELECT 'aibilling.usage:read'    UNION ALL
    SELECT 'aibilling.limit:manage'
) p
WHERE r.code = 'admin';

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'aicustomize.record:use', 'all'
FROM role r
WHERE r.code IN ('approver', 'employee', 'viewer');
