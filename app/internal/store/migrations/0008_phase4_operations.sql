-- 0008: Phase 4（ものづくりと管理）: 案件・工程・在庫・原価・経費・備品・車両・クレーム・期限通知
--
-- 方針
--   - 受注 → 案件 → 在庫の引当・材料の使用 → 勤怠からの労務費 → 経費 → 原価 → 粗利、とたどれるようにする
--   - 在庫の増減はすべて記録として残す（追記のみ）。取消は逆の記録を足して表し、同じ増減を二度取り消させない
--   - 手元の数量をマイナスにしない・引当を手元の数量より多くしない（アプリで確かめ、DB のトリガでも拒否する）
--   - 申請中・承認済みの経費は変更させない（DB のトリガでも拒否する）

-- -----------------------------------------------------------------------------
-- 案件・工程
-- -----------------------------------------------------------------------------
CREATE TABLE project (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    project_no          TEXT    NOT NULL,
    name                TEXT    NOT NULL,
    customer_id         INTEGER REFERENCES customer(id),
    source_order_id     INTEGER REFERENCES sales_order(id),
    manager_employee_id INTEGER REFERENCES employee(id),
    department_id       INTEGER REFERENCES department(id),
    status              TEXT    NOT NULL DEFAULT 'planning'
                                CHECK (status IN ('planning','active','on_hold','done','cancelled')),
    start_on            TEXT,
    due_on              TEXT,
    completed_on        TEXT,
    -- 売上（税抜）。受注から作ったときは受注の税抜の金額を写す
    revenue_amount      INTEGER NOT NULL DEFAULT 0,
    -- 予定の原価（円）
    budget_material     INTEGER NOT NULL DEFAULT 0 CHECK (budget_material >= 0),
    budget_labor        INTEGER NOT NULL DEFAULT 0 CHECK (budget_labor >= 0),
    budget_expense      INTEGER NOT NULL DEFAULT 0 CHECK (budget_expense >= 0),
    budget_outsource    INTEGER NOT NULL DEFAULT 0 CHECK (budget_outsource >= 0),
    note                TEXT    NOT NULL DEFAULT '',
    created_at          TEXT    NOT NULL,
    created_by          INTEGER,
    updated_at          TEXT    NOT NULL,
    updated_by          INTEGER,
    deleted_at          TEXT,
    version             INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_project_no ON project(project_no);
-- 1 つの受注から作れる案件は 1 つ（二重に作らない）
CREATE UNIQUE INDEX ux_project_order ON project(source_order_id) WHERE source_order_id IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX ix_project_status ON project(status);

CREATE TABLE process_task (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id           INTEGER NOT NULL REFERENCES project(id),
    name                 TEXT    NOT NULL,
    assignee_employee_id INTEGER REFERENCES employee(id),
    planned_start_on     TEXT    NOT NULL,
    planned_end_on       TEXT    NOT NULL,
    actual_start_on      TEXT,
    actual_end_on        TEXT,
    progress             INTEGER NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    status               TEXT    NOT NULL DEFAULT 'todo' CHECK (status IN ('todo','doing','done')),
    sort_order           INTEGER NOT NULL DEFAULT 0,
    note                 TEXT    NOT NULL DEFAULT '',
    created_at           TEXT    NOT NULL,
    created_by           INTEGER,
    updated_at           TEXT    NOT NULL,
    updated_by           INTEGER,
    deleted_at           TEXT,
    version              INTEGER NOT NULL DEFAULT 1,
    CHECK (planned_end_on >= planned_start_on)
);
CREATE INDEX ix_process_task_project ON process_task(project_id, sort_order);

-- -----------------------------------------------------------------------------
-- 在庫
-- -----------------------------------------------------------------------------
CREATE TABLE item (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    code                TEXT    NOT NULL,
    name                TEXT    NOT NULL,
    unit                TEXT    NOT NULL DEFAULT '個',
    -- 標準の単価（円・税抜）。入庫で単価を入れなかったとき・原価の計算に使う
    unit_cost           INTEGER NOT NULL DEFAULT 0 CHECK (unit_cost >= 0),
    -- 発注点（これを下回ったら知らせる）。1000 = 1
    reorder_point_milli INTEGER NOT NULL DEFAULT 0 CHECK (reorder_point_milli >= 0),
    location            TEXT    NOT NULL DEFAULT '',
    is_active           INTEGER NOT NULL DEFAULT 1,
    note                TEXT    NOT NULL DEFAULT '',
    created_at          TEXT    NOT NULL,
    created_by          INTEGER,
    updated_at          TEXT    NOT NULL,
    updated_by          INTEGER,
    deleted_at          TEXT,
    version             INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_item_code ON item(code) WHERE deleted_at IS NULL;

-- 受注・案件への引当（手元の在庫のうち、使う予定の分を取っておく）
CREATE TABLE stock_allocation (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    item_id        INTEGER NOT NULL REFERENCES item(id),
    order_line_id  INTEGER REFERENCES order_line(id),
    project_id     INTEGER REFERENCES project(id),
    quantity_milli INTEGER NOT NULL CHECK (quantity_milli > 0),
    used_milli     INTEGER NOT NULL DEFAULT 0 CHECK (used_milli >= 0),
    status         TEXT    NOT NULL DEFAULT 'active' CHECK (status IN ('active','released','done')),
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    updated_at     TEXT    NOT NULL,
    released_at    TEXT,
    released_by    INTEGER,
    version        INTEGER NOT NULL DEFAULT 1,
    CHECK (used_milli <= quantity_milli)
);
CREATE INDEX ix_stock_allocation_item ON stock_allocation(item_id, status);
CREATE INDEX ix_stock_allocation_project ON stock_allocation(project_id);

-- 棚卸の差の調整（共通承認の stock_adjustment）
CREATE TABLE stock_adjustment (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    item_id       INTEGER NOT NULL REFERENCES item(id),
    counted_milli INTEGER NOT NULL CHECK (counted_milli >= 0),
    system_milli  INTEGER NOT NULL,
    counted_on    TEXT    NOT NULL,
    reason        TEXT    NOT NULL,
    status        TEXT    NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft','pending','applied','returned','rejected','withdrawn')),
    move_id       INTEGER,
    requested_by  INTEGER NOT NULL,
    created_at    TEXT    NOT NULL,
    decided_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);

-- 在庫の増減（追記のみ）。数量は 1000 = 1。増えるときは正、減るときは負
CREATE TABLE stock_move (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    item_id        INTEGER NOT NULL REFERENCES item(id),
    moved_on       TEXT    NOT NULL,
    -- receive: 入庫 / issue: 出庫 / use: 案件で使用 / adjust: 棚卸の調整 / cancel: 取消（逆の記録）
    kind           TEXT    NOT NULL CHECK (kind IN ('receive','issue','use','adjust','cancel')),
    quantity_milli INTEGER NOT NULL CHECK (quantity_milli <> 0),
    unit_cost      INTEGER NOT NULL DEFAULT 0 CHECK (unit_cost >= 0),
    -- 金額（円）。使用・出庫は原価に使う（正の値で持つ）
    amount         INTEGER NOT NULL DEFAULT 0,
    project_id     INTEGER REFERENCES project(id),
    allocation_id  INTEGER REFERENCES stock_allocation(id),
    adjustment_id  INTEGER REFERENCES stock_adjustment(id),
    reverses_id    INTEGER REFERENCES stock_move(id),
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER
);
CREATE INDEX ix_stock_move_item ON stock_move(item_id, moved_on);
CREATE INDEX ix_stock_move_project ON stock_move(project_id);
-- 同じ増減を二度取り消さない
CREATE UNIQUE INDEX ux_stock_move_reverse ON stock_move(reverses_id) WHERE reverses_id IS NOT NULL;

CREATE TRIGGER stock_move_no_update BEFORE UPDATE ON stock_move
BEGIN
    SELECT RAISE(ABORT, 'stock_move is append-only');
END;
CREATE TRIGGER stock_move_no_delete BEFORE DELETE ON stock_move
BEGIN
    SELECT RAISE(ABORT, 'stock_move is append-only');
END;
-- 手元の数量をマイナスにしない
CREATE TRIGGER stock_move_not_negative BEFORE INSERT ON stock_move
WHEN NEW.quantity_milli < 0
BEGIN
    SELECT RAISE(ABORT, 'insufficient_stock')
    WHERE COALESCE((SELECT SUM(quantity_milli) FROM stock_move WHERE item_id = NEW.item_id), 0) + NEW.quantity_milli < 0;
END;
-- 引当は、手元の数量から、ほかの引当の残りを除いた数量まで
CREATE TRIGGER stock_allocation_within_stock BEFORE INSERT ON stock_allocation
BEGIN
    SELECT RAISE(ABORT, 'over_allocation_stock')
    WHERE COALESCE((SELECT SUM(quantity_milli) FROM stock_move WHERE item_id = NEW.item_id), 0)
        - COALESCE((SELECT SUM(quantity_milli - used_milli) FROM stock_allocation
                    WHERE item_id = NEW.item_id AND status = 'active'), 0)
        < NEW.quantity_milli;
END;

-- -----------------------------------------------------------------------------
-- 原価（労務費・直接費）
-- -----------------------------------------------------------------------------
CREATE TABLE cost_setting (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    -- 社員ごとの単価が無いときに使う、1 時間あたりの労務費（円）
    standard_labor_rate INTEGER NOT NULL DEFAULT 0 CHECK (standard_labor_rate >= 0),
    -- 経費を原価に入れるときの消費税: exclude = 除く（課税事業者）/ include = 含める（免税事業者など）
    expense_tax_mode    TEXT    NOT NULL DEFAULT 'exclude' CHECK (expense_tax_mode IN ('exclude','include')),
    updated_at          TEXT    NOT NULL,
    updated_by          INTEGER,
    version             INTEGER NOT NULL DEFAULT 1
);
INSERT INTO cost_setting (id, updated_at) VALUES (1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 社員ごとの 1 時間あたりの労務費（給与に関わるため、見られる人を限る）
CREATE TABLE labor_rate (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id    INTEGER NOT NULL REFERENCES employee(id),
    effective_from TEXT    NOT NULL,
    rate_per_hour  INTEGER NOT NULL CHECK (rate_per_hour >= 0),
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    UNIQUE (employee_id, effective_from)
);

-- 作業の記録（勤怠の労働時間を案件に割り当てる。労務費はここから計算する）
CREATE TABLE work_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id INTEGER NOT NULL REFERENCES employee(id),
    work_date   TEXT    NOT NULL,
    project_id  INTEGER NOT NULL REFERENCES project(id),
    task_id     INTEGER REFERENCES process_task(id),
    minutes     INTEGER NOT NULL CHECK (minutes > 0 AND minutes <= 1440),
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_work_log_employee ON work_log(employee_id, work_date);
CREATE INDEX ix_work_log_project ON work_log(project_id);

-- 外注費などの直接費（手入力）
CREATE TABLE cost_entry (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id  INTEGER NOT NULL REFERENCES project(id),
    spent_on    TEXT    NOT NULL,
    category    TEXT    NOT NULL CHECK (category IN ('outsource','material','expense','other')),
    description TEXT    NOT NULL,
    amount      INTEGER NOT NULL CHECK (amount > 0),
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    deleted_at  TEXT,
    version     INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_cost_entry_project ON cost_entry(project_id);

-- -----------------------------------------------------------------------------
-- 経費（共通承認の expense_request）
-- -----------------------------------------------------------------------------
CREATE TABLE expense_claim (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_no     TEXT    NOT NULL,
    employee_id  INTEGER NOT NULL REFERENCES employee(id),
    title        TEXT    NOT NULL,
    status       TEXT    NOT NULL DEFAULT 'draft'
                         CHECK (status IN ('draft','pending','approved','returned','rejected','withdrawn','paid')),
    total        INTEGER NOT NULL DEFAULT 0,
    submitted_at TEXT,
    decided_at   TEXT,
    paid_on      TEXT,
    paid_by      INTEGER,
    note         TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL,
    created_by   INTEGER,
    updated_at   TEXT    NOT NULL,
    updated_by   INTEGER,
    deleted_at   TEXT,
    version      INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_expense_claim_no ON expense_claim(claim_no);
CREATE INDEX ix_expense_claim_employee ON expense_claim(employee_id, status);

CREATE TABLE expense_line (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_id    INTEGER NOT NULL REFERENCES expense_claim(id),
    line_no     INTEGER NOT NULL,
    spent_on    TEXT    NOT NULL,
    category    TEXT    NOT NULL
                        CHECK (category IN ('travel','transport','meal','supplies','communication','entertainment','other')),
    description TEXT    NOT NULL,
    -- 金額（円・税込）
    amount      INTEGER NOT NULL CHECK (amount > 0),
    tax_rate    INTEGER NOT NULL DEFAULT 10 CHECK (tax_rate IN (0, 8, 10)),
    project_id  INTEGER REFERENCES project(id),
    note        TEXT    NOT NULL DEFAULT '',
    UNIQUE (claim_id, line_no)
);
CREATE INDEX ix_expense_line_project ON expense_line(project_id);

-- 申請中・承認済み・精算済みの経費の明細は変更させない
CREATE TRIGGER expense_line_locked_insert BEFORE INSERT ON expense_line
BEGIN
    SELECT RAISE(ABORT, 'expense_locked')
    WHERE (SELECT status FROM expense_claim WHERE id = NEW.claim_id) IN ('pending','approved','paid');
END;
CREATE TRIGGER expense_line_locked_update BEFORE UPDATE ON expense_line
BEGIN
    SELECT RAISE(ABORT, 'expense_locked')
    WHERE (SELECT status FROM expense_claim WHERE id = OLD.claim_id) IN ('pending','approved','paid');
END;
CREATE TRIGGER expense_line_locked_delete BEFORE DELETE ON expense_line
BEGIN
    SELECT RAISE(ABORT, 'expense_locked')
    WHERE (SELECT status FROM expense_claim WHERE id = OLD.claim_id) IN ('pending','approved','paid');
END;

-- -----------------------------------------------------------------------------
-- 備品
-- -----------------------------------------------------------------------------
CREATE TABLE equipment (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    code                TEXT    NOT NULL,
    name                TEXT    NOT NULL,
    category            TEXT    NOT NULL DEFAULT '',
    location            TEXT    NOT NULL DEFAULT '',
    status              TEXT    NOT NULL DEFAULT 'available'
                                CHECK (status IN ('available','lent','repair','retired')),
    manager_employee_id INTEGER REFERENCES employee(id),
    purchased_on        TEXT,
    inspection_due_on   TEXT,
    note                TEXT    NOT NULL DEFAULT '',
    created_at          TEXT    NOT NULL,
    created_by          INTEGER,
    updated_at          TEXT    NOT NULL,
    updated_by          INTEGER,
    deleted_at          TEXT,
    version             INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_equipment_code ON equipment(code) WHERE deleted_at IS NULL;

CREATE TABLE equipment_loan (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    equipment_id INTEGER NOT NULL REFERENCES equipment(id),
    employee_id  INTEGER NOT NULL REFERENCES employee(id),
    lent_on      TEXT    NOT NULL,
    due_on       TEXT,
    returned_on  TEXT,
    purpose      TEXT    NOT NULL DEFAULT '',
    note         TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL,
    created_by   INTEGER,
    returned_by  INTEGER
);
-- 同じ備品を同時に 2 人へ貸さない
CREATE UNIQUE INDEX ux_equipment_loan_open ON equipment_loan(equipment_id) WHERE returned_on IS NULL;

CREATE TABLE equipment_inspection (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    equipment_id INTEGER NOT NULL REFERENCES equipment(id),
    inspected_on TEXT    NOT NULL,
    result       TEXT    NOT NULL CHECK (result IN ('ok','ng','repair')),
    next_due_on  TEXT,
    note         TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL,
    created_by   INTEGER
);

-- -----------------------------------------------------------------------------
-- 車両（予約は予定と同じ仕組みを使い、重なりを拒否する）
-- -----------------------------------------------------------------------------
CREATE TABLE vehicle (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    name              TEXT    NOT NULL,
    plate_no          TEXT    NOT NULL DEFAULT '',
    capacity          INTEGER NOT NULL DEFAULT 0,
    inspection_due_on TEXT,
    insurance_due_on  TEXT,
    odometer_km       INTEGER NOT NULL DEFAULT 0 CHECK (odometer_km >= 0),
    is_active         INTEGER NOT NULL DEFAULT 1,
    note              TEXT    NOT NULL DEFAULT '',
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1
);

ALTER TABLE schedule_event ADD COLUMN vehicle_id INTEGER REFERENCES vehicle(id);
CREATE INDEX ix_schedule_event_vehicle ON schedule_event(vehicle_id, start_at);

CREATE TRIGGER schedule_vehicle_no_overlap_insert BEFORE INSERT ON schedule_event
WHEN NEW.vehicle_id IS NOT NULL AND NEW.deleted_at IS NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.vehicle_id = NEW.vehicle_id AND e.deleted_at IS NULL
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
CREATE TRIGGER schedule_vehicle_no_overlap_update BEFORE UPDATE OF vehicle_id, start_at, end_at, deleted_at ON schedule_event
WHEN NEW.vehicle_id IS NOT NULL AND NEW.deleted_at IS NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.vehicle_id = NEW.vehicle_id AND e.deleted_at IS NULL AND e.id <> NEW.id
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;

-- 運転の記録（走行距離）
CREATE TABLE vehicle_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    vehicle_id  INTEGER NOT NULL REFERENCES vehicle(id),
    employee_id INTEGER REFERENCES employee(id),
    driven_on   TEXT    NOT NULL,
    start_km    INTEGER NOT NULL CHECK (start_km >= 0),
    end_km      INTEGER NOT NULL,
    purpose     TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    CHECK (end_km >= start_km)
);
CREATE INDEX ix_vehicle_log ON vehicle_log(vehicle_id, driven_on);

-- -----------------------------------------------------------------------------
-- クレーム記録
-- -----------------------------------------------------------------------------
CREATE TABLE claim (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_no                TEXT    NOT NULL,
    customer_id             INTEGER REFERENCES customer(id),
    customer_name           TEXT    NOT NULL DEFAULT '',
    received_on             TEXT    NOT NULL,
    received_by_employee_id INTEGER REFERENCES employee(id),
    channel                 TEXT    NOT NULL DEFAULT 'phone' CHECK (channel IN ('phone','mail','visit','web','other')),
    severity                TEXT    NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high')),
    title                   TEXT    NOT NULL,
    detail                  TEXT    NOT NULL DEFAULT '',
    status                  TEXT    NOT NULL DEFAULT 'open' CHECK (status IN ('open','in_progress','resolved','closed')),
    assignee_employee_id    INTEGER REFERENCES employee(id),
    response_due_on         TEXT,
    resolved_on             TEXT,
    cause                   TEXT    NOT NULL DEFAULT '',
    countermeasure          TEXT    NOT NULL DEFAULT '',
    project_id              INTEGER REFERENCES project(id),
    order_id                INTEGER REFERENCES sales_order(id),
    created_at              TEXT    NOT NULL,
    created_by              INTEGER,
    updated_at              TEXT    NOT NULL,
    updated_by              INTEGER,
    deleted_at              TEXT,
    version                 INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_claim_no ON claim(claim_no);
CREATE INDEX ix_claim_status ON claim(status, response_due_on);

CREATE TABLE claim_action (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_id    INTEGER NOT NULL REFERENCES claim(id),
    acted_on    TEXT    NOT NULL,
    kind        TEXT    NOT NULL CHECK (kind IN ('contact','investigate','fix','report','other')),
    note        TEXT    NOT NULL,
    employee_id INTEGER REFERENCES employee(id),
    created_at  TEXT    NOT NULL,
    created_by  INTEGER
);
CREATE INDEX ix_claim_action ON claim_action(claim_id, acted_on);

-- -----------------------------------------------------------------------------
-- 期限通知（docs/module-map.md §6）
-- -----------------------------------------------------------------------------
CREATE TABLE deadline_rule (
    source          TEXT    PRIMARY KEY,
    label           TEXT    NOT NULL,
    module_id       TEXT    NOT NULL,
    lead_days       INTEGER NOT NULL CHECK (lead_days BETWEEN 0 AND 365),
    -- 期限までのあいだ、何日ごとに知らせ直すか（0 は 1 回だけ）
    repeat_days     INTEGER NOT NULL DEFAULT 0 CHECK (repeat_days BETWEEN 0 AND 30),
    notify_admins   INTEGER NOT NULL DEFAULT 1,
    notify_assignee INTEGER NOT NULL DEFAULT 1,
    enabled         INTEGER NOT NULL DEFAULT 1,
    sort_order      INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT    NOT NULL,
    updated_by      INTEGER,
    version         INTEGER NOT NULL DEFAULT 1
);
INSERT INTO deadline_rule (source, label, module_id, lead_days, repeat_days, sort_order, updated_at) VALUES
 ('vehicle_inspection',   '車両の車検',         'vehicle',   60, 7, 10, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('vehicle_insurance',    '車両の保険',         'vehicle',   60, 7, 20, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('equipment_inspection', '備品の点検',         'equipment', 30, 7, 30, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('order_due',            '受注の納期',         'order',      7, 0, 40, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('invoice_payment',      '請求の入金予定日',   'invoice',    3, 0, 50, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('claim_response',       'クレームの対応期限', 'claim',      3, 1, 60, strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('process_end',          '工程の終了予定',     'process',    3, 0, 70, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

CREATE TABLE deadline_item (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    source           TEXT    NOT NULL REFERENCES deadline_rule(source),
    source_id        INTEGER NOT NULL,
    due_on           TEXT    NOT NULL,
    title            TEXT    NOT NULL,
    link_path        TEXT    NOT NULL DEFAULT '',
    -- 担当の社員（通知の宛先。元の記録の担当者を写す）
    assignee_employee_id INTEGER REFERENCES employee(id),
    status           TEXT    NOT NULL DEFAULT 'open' CHECK (status IN ('open','done','snoozed')),
    snoozed_until    TEXT,
    last_notified_on TEXT,
    completed_at     TEXT,
    completed_by     INTEGER,
    created_at       TEXT    NOT NULL,
    UNIQUE (source, source_id, due_on)
);
CREATE INDEX ix_deadline_item_due ON deadline_item(status, due_on);

-- -----------------------------------------------------------------------------
-- 採番（経費番号・品目コード・備品コード）
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at) VALUES
 ('expense',   '経費番号',   'E-', 4, 'fiscal_year', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('item',      '品目コード', 'M',  4, 'none',        '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('equipment', '備品コード', 'B',  4, 'none',        '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 権限
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'project.project:read' AS permission UNION ALL
    SELECT 'project.project:create'   UNION ALL
    SELECT 'project.project:update'   UNION ALL
    SELECT 'project.project:delete'   UNION ALL
    SELECT 'process.task:read'        UNION ALL
    SELECT 'process.task:update'      UNION ALL
    SELECT 'inventory.item:read'      UNION ALL
    SELECT 'inventory.item:manage'    UNION ALL
    SELECT 'inventory.stock:move'     UNION ALL
    SELECT 'inventory.stock:adjust'   UNION ALL
    SELECT 'cost.report:read'         UNION ALL
    SELECT 'cost.entry:create'        UNION ALL
    SELECT 'cost.worklog:create'      UNION ALL
    SELECT 'cost.rate:manage'         UNION ALL
    SELECT 'expense.claim:create'     UNION ALL
    SELECT 'expense.claim:read'       UNION ALL
    SELECT 'expense.claim:settle'     UNION ALL
    SELECT 'equipment.item:read'      UNION ALL
    SELECT 'equipment.item:manage'    UNION ALL
    SELECT 'equipment.loan:create'    UNION ALL
    SELECT 'vehicle.vehicle:read'     UNION ALL
    SELECT 'vehicle.vehicle:manage'   UNION ALL
    SELECT 'vehicle.use:create'       UNION ALL
    SELECT 'claim.claim:read'         UNION ALL
    SELECT 'claim.claim:create'       UNION ALL
    SELECT 'claim.claim:update'       UNION ALL
    SELECT 'deadline.item:read'       UNION ALL
    SELECT 'deadline.rule:manage'
) p
WHERE r.code = 'admin';

-- 承認者（部門長）: 案件・工程・在庫・原価の参照と登録、経費は自部署と配下を見る
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'project.project:read' AS permission, 'all' AS scope UNION ALL
    SELECT 'project.project:create', 'all'             UNION ALL
    SELECT 'project.project:update', 'all'             UNION ALL
    SELECT 'process.task:read',      'all'             UNION ALL
    SELECT 'process.task:update',    'all'             UNION ALL
    SELECT 'inventory.item:read',    'all'             UNION ALL
    SELECT 'inventory.stock:move',   'all'             UNION ALL
    SELECT 'inventory.stock:adjust', 'all'             UNION ALL
    SELECT 'cost.report:read',       'all'             UNION ALL
    SELECT 'cost.entry:create',      'all'             UNION ALL
    SELECT 'cost.worklog:create',    'self'            UNION ALL
    SELECT 'expense.claim:create',   'self'            UNION ALL
    SELECT 'expense.claim:read',     'department_tree' UNION ALL
    SELECT 'equipment.item:read',    'all'             UNION ALL
    SELECT 'equipment.loan:create',  'all'             UNION ALL
    SELECT 'vehicle.vehicle:read',   'all'             UNION ALL
    SELECT 'vehicle.use:create',     'all'             UNION ALL
    SELECT 'claim.claim:read',       'all'             UNION ALL
    SELECT 'claim.claim:create',     'all'             UNION ALL
    SELECT 'claim.claim:update',     'all'             UNION ALL
    SELECT 'deadline.item:read',     'all'
) p
WHERE r.code = 'approver';

-- 一般社員: 案件の参照、工程の更新、在庫の出し入れ、作業の記録、経費の申請、備品・車両の利用、クレームの記録
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'project.project:read' AS permission, 'all' AS scope UNION ALL
    SELECT 'process.task:read',      'all'  UNION ALL
    SELECT 'process.task:update',    'all'  UNION ALL
    SELECT 'inventory.item:read',    'all'  UNION ALL
    SELECT 'inventory.stock:move',   'all'  UNION ALL
    SELECT 'inventory.stock:adjust', 'all'  UNION ALL
    SELECT 'cost.worklog:create',    'self' UNION ALL
    SELECT 'expense.claim:create',   'self' UNION ALL
    SELECT 'expense.claim:read',     'self' UNION ALL
    SELECT 'equipment.item:read',    'all'  UNION ALL
    SELECT 'equipment.loan:create',  'all'  UNION ALL
    SELECT 'vehicle.vehicle:read',   'all'  UNION ALL
    SELECT 'vehicle.use:create',     'all'  UNION ALL
    SELECT 'claim.claim:read',       'all'  UNION ALL
    SELECT 'claim.claim:create',     'all'  UNION ALL
    SELECT 'claim.claim:update',     'all'  UNION ALL
    SELECT 'deadline.item:read',     'all'
) p
WHERE r.code = 'employee';

-- 閲覧専用: 参照のみ
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'project.project:read' AS permission, 'all' AS scope UNION ALL
    SELECT 'process.task:read',    'all'  UNION ALL
    SELECT 'inventory.item:read',  'all'  UNION ALL
    SELECT 'expense.claim:read',   'self' UNION ALL
    SELECT 'equipment.item:read',  'all'  UNION ALL
    SELECT 'vehicle.vehicle:read', 'all'  UNION ALL
    SELECT 'claim.claim:read',     'all'  UNION ALL
    SELECT 'deadline.item:read',   'all'
) p
WHERE r.code = 'viewer';
