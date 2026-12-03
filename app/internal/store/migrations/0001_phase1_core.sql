-- =============================================================================
-- 0001 Phase 1: 共通基盤
--   会社 / 部署 / 社員 / ユーザー / ロール・権限 / セッション
--   監査ログ / 通知 / 承認エンジン / モジュール / 添付 / 設定 / 採番
--
-- 規約（docs/architecture.md §4）
--   * 日時は RFC3339 の UTC 文字列で保持する（表示時に Asia/Tokyo へ変換）
--   * 「日付だけ」の項目は YYYY-MM-DD 文字列（タイムゾーン変換をしない）
--   * 金額は円の整数。REAL を使わない
--   * 業務データは deleted_at による論理削除
--   * 更新競合検知のため version を持つ
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 会社（1社1環境のため id は 1 に固定）
-- -----------------------------------------------------------------------------
CREATE TABLE company (
    id                          INTEGER PRIMARY KEY CHECK (id = 1),
    name                        TEXT    NOT NULL,
    name_kana                   TEXT    NOT NULL DEFAULT '',
    postal_code                 TEXT    NOT NULL DEFAULT '',
    address1                    TEXT    NOT NULL DEFAULT '',
    address2                    TEXT    NOT NULL DEFAULT '',
    phone                       TEXT    NOT NULL DEFAULT '',
    fax                         TEXT    NOT NULL DEFAULT '',
    email                       TEXT    NOT NULL DEFAULT '',
    representative              TEXT    NOT NULL DEFAULT '',
    -- 適格請求書発行事業者登録番号（T + 13桁）。Phase 2 の請求書で使用する
    invoice_registration_number TEXT    NOT NULL DEFAULT '',
    fiscal_year_start_month     INTEGER NOT NULL DEFAULT 4  CHECK (fiscal_year_start_month BETWEEN 1 AND 12),
    -- 締日。31 は「月末」を意味する
    closing_day                 INTEGER NOT NULL DEFAULT 31 CHECK (closing_day BETWEEN 1 AND 31),
    timezone                    TEXT    NOT NULL DEFAULT 'Asia/Tokyo',
    -- 消費税の端数処理: floor(切捨) / ceil(切上) / round(四捨五入)
    tax_rounding                TEXT    NOT NULL DEFAULT 'floor'
                                        CHECK (tax_rounding IN ('floor','ceil','round')),
    created_at                  TEXT    NOT NULL,
    created_by                  INTEGER,
    updated_at                  TEXT    NOT NULL,
    updated_by                  INTEGER,
    version                     INTEGER NOT NULL DEFAULT 1
);

-- -----------------------------------------------------------------------------
-- 部署（親子階層。ツリー検索は WITH RECURSIVE で行う）
-- -----------------------------------------------------------------------------
CREATE TABLE department (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    code       TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    parent_id  INTEGER REFERENCES department(id),
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    created_by INTEGER,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER,
    deleted_at TEXT,
    version    INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_department_code   ON department(code) WHERE deleted_at IS NULL;
CREATE        INDEX ix_department_parent ON department(parent_id);

-- -----------------------------------------------------------------------------
-- 社員
--   公開項目と管理者限定項目を同一テーブルに置き、API 層で出し分ける。
--   管理者限定: birth_date, emergency_contact_*, note
-- -----------------------------------------------------------------------------
CREATE TABLE employee (
    id                         INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_no                TEXT    NOT NULL,
    last_name                  TEXT    NOT NULL,
    first_name                 TEXT    NOT NULL,
    last_name_kana             TEXT    NOT NULL DEFAULT '',
    first_name_kana            TEXT    NOT NULL DEFAULT '',
    department_id              INTEGER REFERENCES department(id),
    position                   TEXT    NOT NULL DEFAULT '',
    phone                      TEXT    NOT NULL DEFAULT '',
    mobile                     TEXT    NOT NULL DEFAULT '',
    email                      TEXT    NOT NULL DEFAULT '',
    hired_on                   TEXT,
    retired_on                 TEXT,
    -- 雇用区分: fulltime(正社員) / contract(契約) / parttime(パート) / temporary(派遣) / officer(役員)
    employment_type            TEXT    NOT NULL DEFAULT 'fulltime'
                                       CHECK (employment_type IN ('fulltime','contract','parttime','temporary','officer')),
    -- 在籍状態: active(在籍) / leave(休職) / retired(退職)
    status                     TEXT    NOT NULL DEFAULT 'active'
                                       CHECK (status IN ('active','leave','retired')),
    -- ここから管理者限定項目 -------------------------------------------------
    birth_date                 TEXT,
    emergency_contact_name     TEXT    NOT NULL DEFAULT '',
    emergency_contact_relation TEXT    NOT NULL DEFAULT '',
    emergency_contact_phone    TEXT    NOT NULL DEFAULT '',
    note                       TEXT    NOT NULL DEFAULT '',
    -- ----------------------------------------------------------------------
    created_at                 TEXT    NOT NULL,
    created_by                 INTEGER,
    updated_at                 TEXT    NOT NULL,
    updated_by                 INTEGER,
    deleted_at                 TEXT,
    version                    INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_employee_no    ON employee(employee_no) WHERE deleted_at IS NULL;
CREATE        INDEX ix_employee_dept  ON employee(department_id);
CREATE        INDEX ix_employee_name  ON employee(last_name, first_name);
CREATE        INDEX ix_employee_kana  ON employee(last_name_kana, first_name_kana);

-- -----------------------------------------------------------------------------
-- ユーザー（ログインする人。社員と 1:1 で紐づけられるが必須ではない）
-- -----------------------------------------------------------------------------
CREATE TABLE app_user (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    login_id              TEXT    NOT NULL,
    display_name          TEXT    NOT NULL,
    employee_id           INTEGER REFERENCES employee(id),
    -- Argon2id の PHC 文字列。平文・可逆暗号で保存しない
    password_hash         TEXT    NOT NULL,
    password_changed_at   TEXT    NOT NULL,
    must_change_password  INTEGER NOT NULL DEFAULT 0,
    is_active             INTEGER NOT NULL DEFAULT 1,
    last_login_at         TEXT,
    created_at            TEXT    NOT NULL,
    created_by            INTEGER,
    updated_at            TEXT    NOT NULL,
    updated_by            INTEGER,
    deleted_at            TEXT,
    version               INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_app_user_login_id ON app_user(login_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX ux_app_user_employee ON app_user(employee_id) WHERE deleted_at IS NULL AND employee_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- ロールと権限
--   permission は '<module>.<resource>:<action>' 形式の文字列
--   scope は self / department / department_tree / all
-- -----------------------------------------------------------------------------
CREATE TABLE role (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    code        TEXT    NOT NULL UNIQUE,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    -- 初期ロールは削除・コード変更を禁止する
    is_system   INTEGER NOT NULL DEFAULT 0,
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE role_permission (
    role_id    INTEGER NOT NULL REFERENCES role(id) ON DELETE CASCADE,
    permission TEXT    NOT NULL,
    scope      TEXT    NOT NULL DEFAULT 'all'
                       CHECK (scope IN ('self','department','department_tree','all')),
    PRIMARY KEY (role_id, permission)
);

CREATE TABLE user_role (
    user_id INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    role_id INTEGER NOT NULL REFERENCES role(id)     ON DELETE CASCADE,
    PRIMARY KEY (user_id, role_id)
);
CREATE INDEX ix_user_role_role ON user_role(role_id);

-- -----------------------------------------------------------------------------
-- セッション
--   トークン本体は保存せず SHA-256 ハッシュのみを保存する。
--   DB が漏れてもセッションを再利用できないようにするため。
-- -----------------------------------------------------------------------------
CREATE TABLE user_session (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   TEXT    NOT NULL UNIQUE,
    user_id      INTEGER NOT NULL REFERENCES app_user(id),
    created_at   TEXT    NOT NULL,
    last_seen_at TEXT    NOT NULL,
    expires_at   TEXT    NOT NULL,
    revoked_at   TEXT,
    ip           TEXT    NOT NULL DEFAULT '',
    user_agent   TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX ix_user_session_user    ON user_session(user_id);
CREATE INDEX ix_user_session_expires ON user_session(expires_at);

-- -----------------------------------------------------------------------------
-- ログイン試行（ログインID単位と IP 単位の両方でロックを判定する）
-- -----------------------------------------------------------------------------
CREATE TABLE login_attempt (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    login_id     TEXT    NOT NULL,
    ip           TEXT    NOT NULL DEFAULT '',
    succeeded    INTEGER NOT NULL,
    attempted_at TEXT    NOT NULL
);
CREATE INDEX ix_login_attempt_login ON login_attempt(login_id, attempted_at);
CREATE INDEX ix_login_attempt_ip    ON login_attempt(ip, attempted_at);

-- -----------------------------------------------------------------------------
-- 監査ログ（追記専用。トリガで UPDATE / DELETE を DB レベルで拒否する）
-- -----------------------------------------------------------------------------
CREATE TABLE audit_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    occurred_at    TEXT    NOT NULL,
    actor_user_id  INTEGER,
    actor_login_id TEXT    NOT NULL DEFAULT '',
    action         TEXT    NOT NULL,
    target_type    TEXT    NOT NULL DEFAULT '',
    target_id      INTEGER,
    summary        TEXT    NOT NULL DEFAULT '',
    -- 変更前後の差分。パスワード等の秘密情報は書き込み側で除外する
    detail_json    TEXT    NOT NULL DEFAULT '',
    ip             TEXT    NOT NULL DEFAULT '',
    user_agent     TEXT    NOT NULL DEFAULT '',
    request_id     TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX ix_audit_occurred ON audit_log(occurred_at);
CREATE INDEX ix_audit_actor    ON audit_log(actor_user_id, occurred_at);
CREATE INDEX ix_audit_target   ON audit_log(target_type, target_id);
CREATE INDEX ix_audit_action   ON audit_log(action, occurred_at);

CREATE TRIGGER audit_log_no_update BEFORE UPDATE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'audit_log is append-only');
END;

CREATE TRIGGER audit_log_no_delete BEFORE DELETE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'audit_log is append-only');
END;

-- -----------------------------------------------------------------------------
-- 通知
--   1件の出来事を複数人へ配るため notification と recipient を分離する
-- -----------------------------------------------------------------------------
CREATE TABLE notification (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    kind          TEXT    NOT NULL,
    severity      TEXT    NOT NULL DEFAULT 'info'
                          CHECK (severity IN ('info','warn','critical')),
    title         TEXT    NOT NULL,
    body          TEXT    NOT NULL DEFAULT '',
    link_path     TEXT    NOT NULL DEFAULT '',
    source_module TEXT    NOT NULL DEFAULT '',
    source_type   TEXT    NOT NULL DEFAULT '',
    source_id     INTEGER,
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    expires_at    TEXT
);
CREATE INDEX ix_notification_created ON notification(created_at);
CREATE INDEX ix_notification_source  ON notification(source_type, source_id);

CREATE TABLE notification_recipient (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    notification_id INTEGER NOT NULL REFERENCES notification(id) ON DELETE CASCADE,
    user_id         INTEGER NOT NULL REFERENCES app_user(id)     ON DELETE CASCADE,
    read_at         TEXT,
    dismissed_at    TEXT
);
CREATE UNIQUE INDEX ux_notification_recipient ON notification_recipient(notification_id, user_id);
CREATE        INDEX ix_notif_recip_unread     ON notification_recipient(user_id, read_at);

-- =============================================================================
-- 共通承認エンジン（docs/architecture.md §7）
-- =============================================================================

-- 承認を設定できる対象の登録
CREATE TABLE approval_target_type (
    code        TEXT    PRIMARY KEY,
    module_id   TEXT    NOT NULL,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    -- この対象で承認を必須にするか（管理者が切り替える）
    enabled     INTEGER NOT NULL DEFAULT 0,
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 1
);

-- 承認ルート。同一対象に複数定義でき、条件と優先度で 1 つが選ばれる
CREATE TABLE approval_route (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    target_type    TEXT    NOT NULL REFERENCES approval_target_type(code),
    name           TEXT    NOT NULL,
    -- 小さいほど優先。最初に条件を満たしたルートを使う
    priority       INTEGER NOT NULL DEFAULT 100,
    -- 条件式（NULL または空文字は無条件）
    -- 例: {"all":[{"field":"amount","op":">=","value":500000}]}
    condition_json TEXT    NOT NULL DEFAULT '',
    is_active      INTEGER NOT NULL DEFAULT 1,
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER,
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_approval_route_target ON approval_route(target_type, priority);

-- ルートの各段階
CREATE TABLE approval_route_step (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    route_id               INTEGER NOT NULL REFERENCES approval_route(id) ON DELETE CASCADE,
    step_no                INTEGER NOT NULL,
    name                   TEXT    NOT NULL DEFAULT '',
    -- 承認者の指定方法: user(指名) / role(役割) / department(部署) / manager(申請者の上位部署)
    approver_kind          TEXT    NOT NULL
                                   CHECK (approver_kind IN ('user','role','department','manager')),
    approver_user_id       INTEGER REFERENCES app_user(id),
    approver_role_id       INTEGER REFERENCES role(id),
    approver_department_id INTEGER REFERENCES department(id),
    -- この段で必要な承認人数（並列承認に対応）
    required_approvals     INTEGER NOT NULL DEFAULT 1 CHECK (required_approvals >= 1),
    -- 申請者自身が承認者に含まれる場合に自己承認を許すか
    allow_self_approve     INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX ux_approval_route_step ON approval_route_step(route_id, step_no);

-- 実際の申請
CREATE TABLE approval_request (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    target_type         TEXT    NOT NULL REFERENCES approval_target_type(code),
    target_id           INTEGER NOT NULL,
    route_id            INTEGER REFERENCES approval_route(id),
    -- 一覧表示用の要約（ローカルのみ。クラウドへ送らない）
    title               TEXT    NOT NULL DEFAULT '',
    -- ルート分岐の判定に使う金額（円）。使わない対象は 0
    amount              INTEGER NOT NULL DEFAULT 0,
    status              TEXT    NOT NULL DEFAULT 'draft'
                                CHECK (status IN ('draft','pending','approved','returned','rejected','withdrawn')),
    current_step_no     INTEGER NOT NULL DEFAULT 0,
    requester_user_id   INTEGER NOT NULL REFERENCES app_user(id),
    -- 申請者の部署（申請時点。後で異動しても承認経路がぶれないよう固定する）
    requester_dept_id   INTEGER REFERENCES department(id),
    requested_at        TEXT,
    decided_at          TEXT,
    -- 承認済みデータを変更して再承認になった場合、前回の承認日時を残す
    previous_approved_at TEXT,
    -- 再承認の回数（0 = 初回）
    revision            INTEGER NOT NULL DEFAULT 0,
    created_at          TEXT    NOT NULL,
    created_by          INTEGER,
    updated_at          TEXT    NOT NULL,
    updated_by          INTEGER,
    version             INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_approval_request_target    ON approval_request(target_type, target_id);
CREATE INDEX ix_approval_request_status    ON approval_request(status);
CREATE INDEX ix_approval_request_requester ON approval_request(requester_user_id);
-- 同一対象に対して未決の申請は 1 件だけ
CREATE UNIQUE INDEX ux_approval_request_open
    ON approval_request(target_type, target_id)
    WHERE status IN ('draft','pending','returned');

-- 各段の状態
CREATE TABLE approval_step_state (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id         INTEGER NOT NULL REFERENCES approval_request(id) ON DELETE CASCADE,
    step_no            INTEGER NOT NULL,
    name               TEXT    NOT NULL DEFAULT '',
    status             TEXT    NOT NULL DEFAULT 'waiting'
                               CHECK (status IN ('waiting','active','approved','returned','rejected','skipped')),
    required_approvals INTEGER NOT NULL DEFAULT 1,
    approvals_done     INTEGER NOT NULL DEFAULT 0,
    activated_at       TEXT,
    completed_at       TEXT,
    -- 二重承認を防ぐための楽観ロック
    version            INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_approval_step_state ON approval_step_state(request_id, step_no);

-- 各段の承認候補者（段が有効になった時点で実ユーザーへ展開する）
CREATE TABLE approval_assignee (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id INTEGER NOT NULL REFERENCES approval_request(id) ON DELETE CASCADE,
    step_no    INTEGER NOT NULL,
    user_id    INTEGER NOT NULL REFERENCES app_user(id),
    acted_at   TEXT
);
CREATE UNIQUE INDEX ux_approval_assignee ON approval_assignee(request_id, step_no, user_id);
CREATE        INDEX ix_approval_assignee_user ON approval_assignee(user_id, acted_at);

-- 承認操作の履歴（追記専用）
CREATE TABLE approval_action (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id           INTEGER NOT NULL REFERENCES approval_request(id) ON DELETE CASCADE,
    step_no              INTEGER NOT NULL DEFAULT 0,
    action               TEXT    NOT NULL
                                 CHECK (action IN ('submit','approve','return','reject','withdraw','reapprove_required')),
    actor_user_id        INTEGER NOT NULL REFERENCES app_user(id),
    -- 代理承認したとき、本来の承認者
    on_behalf_of_user_id INTEGER REFERENCES app_user(id),
    comment              TEXT    NOT NULL DEFAULT '',
    acted_at             TEXT    NOT NULL
);
CREATE INDEX ix_approval_action_request ON approval_action(request_id, acted_at);

CREATE TRIGGER approval_action_no_update BEFORE UPDATE ON approval_action
BEGIN
    SELECT RAISE(ABORT, 'approval_action is append-only');
END;

CREATE TRIGGER approval_action_no_delete BEFORE DELETE ON approval_action
BEGIN
    SELECT RAISE(ABORT, 'approval_action is append-only');
END;

-- 代理承認の設定
CREATE TABLE approval_delegation (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    from_user_id INTEGER NOT NULL REFERENCES app_user(id),
    to_user_id   INTEGER NOT NULL REFERENCES app_user(id),
    starts_on    TEXT    NOT NULL,
    ends_on      TEXT    NOT NULL,
    reason       TEXT    NOT NULL DEFAULT '',
    is_active    INTEGER NOT NULL DEFAULT 1,
    created_at   TEXT    NOT NULL,
    created_by   INTEGER,
    updated_at   TEXT    NOT NULL,
    updated_by   INTEGER,
    version      INTEGER NOT NULL DEFAULT 1,
    CHECK (from_user_id <> to_user_id)
);
CREATE INDEX ix_approval_delegation_from ON approval_delegation(from_user_id, is_active);

-- =============================================================================
-- モジュール管理
-- =============================================================================
CREATE TABLE module (
    id          TEXT    PRIMARY KEY,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    phase       INTEGER NOT NULL DEFAULT 1,
    -- core は無効化できない
    is_core     INTEGER NOT NULL DEFAULT 0,
    enabled     INTEGER NOT NULL DEFAULT 0,
    sort_order  INTEGER NOT NULL DEFAULT 0,
    -- コード側に定義が無くなった（廃止された）モジュールの目印。データは残す
    is_obsolete INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER
);

CREATE TABLE module_dependency (
    module_id  TEXT NOT NULL REFERENCES module(id) ON DELETE CASCADE,
    depends_on TEXT NOT NULL,
    PRIMARY KEY (module_id, depends_on)
);

-- =============================================================================
-- 添付ファイル
--   保存名はランダム。元のファイル名は DB にのみ持ち、パスとして使わない
--   （パストラバーサル対策。docs/threat-model.md T-07）
-- =============================================================================
CREATE TABLE attachment (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    owner_type    TEXT    NOT NULL,
    owner_id      INTEGER NOT NULL,
    original_name TEXT    NOT NULL,
    stored_name   TEXT    NOT NULL UNIQUE,
    ext           TEXT    NOT NULL DEFAULT '',
    size_bytes    INTEGER NOT NULL DEFAULT 0,
    content_type  TEXT    NOT NULL DEFAULT '',
    sha256        TEXT    NOT NULL DEFAULT '',
    uploaded_by   INTEGER REFERENCES app_user(id),
    uploaded_at   TEXT    NOT NULL,
    deleted_at    TEXT
);
CREATE INDEX ix_attachment_owner ON attachment(owner_type, owner_id);

-- =============================================================================
-- アプリ設定（キー・バリュー）
--   OS へ登録した名前（ファイアウォール規則名・自動起動タスク名）もここに控える。
--   製品名が変わったとき、旧登録を確実に削除するため（ADR-0008）。
-- =============================================================================
CREATE TABLE app_setting (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    updated_by INTEGER
);

-- =============================================================================
-- 採番規則
-- =============================================================================
CREATE TABLE numbering_rule (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    code           TEXT    NOT NULL UNIQUE,
    name           TEXT    NOT NULL,
    prefix         TEXT    NOT NULL DEFAULT '',
    -- 連番の桁数（ゼロ埋め）
    digits         INTEGER NOT NULL DEFAULT 4 CHECK (digits BETWEEN 1 AND 12),
    -- リセット単位: none / year(暦年) / fiscal_year(年度) / month
    reset_period   TEXT    NOT NULL DEFAULT 'fiscal_year'
                           CHECK (reset_period IN ('none','year','fiscal_year','month')),
    -- 期の識別子（例 '2026' や '2026-04'）。期が変わったら next_seq を 1 に戻す
    current_period TEXT    NOT NULL DEFAULT '',
    next_seq       INTEGER NOT NULL DEFAULT 1,
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL,
    version        INTEGER NOT NULL DEFAULT 1
);
