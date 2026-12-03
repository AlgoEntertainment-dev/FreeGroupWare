-- gyomu:change=transforming
-- 0050: 社員ごとの勤務の型（型・版・割り当て・シフト・労働時間制の期間の器）と、勤怠の締めの記録（写し・締め直し・給与へ渡した印）
--
-- 方針（docs/adr/0052）
--   - 勤務の型の中身は版（work_pattern_version）で持ち、追記だけ（直すときは新しい版を足す。過去の版は変えない）
--   - だれにどの型を当てるかは割り当て（会社・部署・雇用区分・社員の 4 段。あとの段ほど優先）で、適用の期間つき
--   - 日ごとのシフトは型より優先する。締めた月のシフトは、勤怠の記録と同じく DB でも変えさせない
--   - 1 日の計算に使った元（型の版・シフト・所定の時刻）を attendance_day に残す。締めた月は当時の元を再現し、
--     設定を変えても締めた月は計算し直さない（attendance_day の締めの trigger はそのまま）
--   - 締め・締めの解除・締め直し・給与へ渡した印は、追記だけの記録（attendance_close_event）に、写しと差を残す
--   - 変わり方: trigger・権限の付与・会社の設定からの写しがあるため transforming（戻すには更新の前の DB の写しに戻す）

-- -----------------------------------------------------------------------------
-- 勤務の型（名前つき）と版（中身。追記だけ）
-- -----------------------------------------------------------------------------
CREATE TABLE work_pattern (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    -- company: この移行で会社の設定から作った「会社の標準」（名前は変えられる。止められない）
    code       TEXT    NOT NULL DEFAULT '',
    name       TEXT    NOT NULL,
    note       TEXT    NOT NULL DEFAULT '',
    is_active  INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    created_by INTEGER,
    updated_at TEXT    NOT NULL,
    updated_by INTEGER,
    version    INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE work_pattern_version (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    pattern_id            INTEGER NOT NULL REFERENCES work_pattern(id),
    -- この日から、次の版の前の日まで使う（同じ日の版が 2 つあれば、あとから足した版）
    effective_from        TEXT    NOT NULL,
    -- 労働時間制: normal（通常の労働時間制）。flex / variable_month / variable_year は次の版で足す
    work_system           TEXT    NOT NULL DEFAULT 'normal',
    -- 労働時間制ごとの値（フレックスタイム制のコアタイムなど。通常の労働時間制では使わない）
    system_params         TEXT    NOT NULL DEFAULT '{}',
    work_start            TEXT    NOT NULL,
    -- 始業と同じか前の時刻なら翌日（日をまたぐ勤務）
    work_end              TEXT    NOT NULL,
    -- 所定の休憩の時間帯（複数可）。例: [{"start":"12:00","end":"13:00"},{"start":"15:00","end":"15:15"}]
    breaks                TEXT    NOT NULL DEFAULT '[]',
    -- 時間帯を決めない休憩（分）。休憩の時間帯が無いときだけ、勤務が 6 時間を超える日に差し引く
    break_minutes         INTEGER NOT NULL DEFAULT 0,
    -- 休憩の打刻が無い日に、所定の休憩を差し引くか
    auto_break            INTEGER NOT NULL DEFAULT 1,
    scheduled_minutes     INTEGER NOT NULL,
    -- 出勤の曜日（0 = 日曜）
    work_weekdays         TEXT    NOT NULL DEFAULT '1,2,3,4,5',
    -- 法定休日の曜日（-1 = 曜日では決めない）。出勤の曜日でも法定休日でもない曜日は所定の休日
    legal_holiday_weekday INTEGER NOT NULL DEFAULT -1,
    -- 会社カレンダー（祝日・会社の休日・振替の出勤日）に従うか
    use_company_calendar  INTEGER NOT NULL DEFAULT 1,
    -- 遅刻・早退の判定: scheduled（所定の始業・終業で判定）/ none（判定しない）
    late_early_rule       TEXT    NOT NULL DEFAULT 'scheduled',
    -- 打刻の丸め。既定は丸めない。例: {"in":{"unit":15,"dir":"down"},"out":{"unit":15,"dir":"up"}}
    rounding              TEXT    NOT NULL DEFAULT '{}',
    location              TEXT    NOT NULL DEFAULT '',
    note                  TEXT    NOT NULL DEFAULT '',
    created_at            TEXT    NOT NULL,
    created_by            INTEGER
);
CREATE INDEX ix_work_pattern_version ON work_pattern_version(pattern_id, effective_from);
CREATE TRIGGER work_pattern_version_no_update BEFORE UPDATE ON work_pattern_version
BEGIN
    SELECT RAISE(ABORT, 'work_pattern_version is append-only');
END;
CREATE TRIGGER work_pattern_version_no_delete BEFORE DELETE ON work_pattern_version
BEGIN
    SELECT RAISE(ABORT, 'work_pattern_version is append-only');
END;

-- だれにどの型を当てるか（会社 → 部署 → 雇用区分 → 社員。あとの段ほど優先。同じ相手の期間は重ねない）
CREATE TABLE work_pattern_assignment (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    level           TEXT    NOT NULL CHECK (level IN ('company','department','employment_type','employee')),
    department_id   INTEGER REFERENCES department(id),
    employment_type TEXT    NOT NULL DEFAULT '',
    employee_id     INTEGER REFERENCES employee(id),
    pattern_id      INTEGER NOT NULL REFERENCES work_pattern(id),
    effective_from  TEXT    NOT NULL,
    -- この日まで（空なら終わりなし）
    effective_to    TEXT,
    note            TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL,
    created_by      INTEGER,
    updated_at      TEXT    NOT NULL,
    updated_by      INTEGER,
    version         INTEGER NOT NULL DEFAULT 1,
    CHECK (effective_to IS NULL OR effective_to >= effective_from)
);
CREATE INDEX ix_work_pattern_assignment ON work_pattern_assignment(level, effective_from);

-- 日ごとのシフト（型より優先する）。変形労働時間制の、前もって決める各日の所定（planned_minutes）にも使う
CREATE TABLE work_shift (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id     INTEGER NOT NULL REFERENCES employee(id),
    work_date       TEXT    NOT NULL,
    -- その日を含む勤怠の月（締日による）。締めた月のシフトは変えさせない（下の trigger）
    period          TEXT    NOT NULL,
    -- work: 出勤 / off: 所定の休日 / legal_off: 法定休日
    kind            TEXT    NOT NULL CHECK (kind IN ('work','off','legal_off')),
    -- 型から作ったシフト（表示用）
    pattern_id      INTEGER REFERENCES work_pattern(id),
    work_start      TEXT    NOT NULL DEFAULT '',
    work_end        TEXT    NOT NULL DEFAULT '',
    breaks          TEXT    NOT NULL DEFAULT '[]',
    break_minutes   INTEGER NOT NULL DEFAULT 0,
    -- その日の所定労働時間（分）。空なら時刻と休憩から計算する
    planned_minutes INTEGER,
    location        TEXT    NOT NULL DEFAULT '',
    note            TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL,
    created_by      INTEGER,
    updated_at      TEXT    NOT NULL,
    updated_by      INTEGER,
    version         INTEGER NOT NULL DEFAULT 1,
    UNIQUE (employee_id, work_date)
);
CREATE TRIGGER work_shift_locked_insert BEFORE INSERT ON work_shift
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = NEW.employee_id AND m.period = NEW.period AND m.status = 'closed');
END;
CREATE TRIGGER work_shift_locked_update BEFORE UPDATE ON work_shift
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period IN (OLD.period, NEW.period) AND m.status = 'closed');
END;
CREATE TRIGGER work_shift_locked_delete BEFORE DELETE ON work_shift
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period = OLD.period AND m.status = 'closed');
END;

-- 労働時間制の期間の器（フレックスタイム制の清算期間・変形労働時間制の対象期間。通常の労働時間制では使わない）
CREATE TABLE work_system_period (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    pattern_id      INTEGER NOT NULL REFERENCES work_pattern(id),
    -- flex_settlement / variable_month / variable_year
    kind            TEXT    NOT NULL,
    start_date      TEXT    NOT NULL,
    end_date        TEXT    NOT NULL,
    -- 期間の所定の総労働時間（分）
    planned_minutes INTEGER,
    params          TEXT    NOT NULL DEFAULT '{}',
    created_at      TEXT    NOT NULL,
    created_by      INTEGER,
    CHECK (end_date >= start_date)
);
CREATE INDEX ix_work_system_period ON work_system_period(pattern_id, start_date);

-- -----------------------------------------------------------------------------
-- 1 日の計算に使った元（締めた月は当時の元を再現する。締めた月の行は既存の trigger で変えられない）
-- -----------------------------------------------------------------------------
ALTER TABLE attendance_day ADD COLUMN pattern_version_id INTEGER;
ALTER TABLE attendance_day ADD COLUMN shift_id INTEGER;
-- 計算に使ったその日の所定（型の版・出どころ・シフト・始業・終業・休憩・所定労働時間・判定・丸め）。空はこの移行の前に計算した日
ALTER TABLE attendance_day ADD COLUMN basis_json TEXT NOT NULL DEFAULT '';

-- -----------------------------------------------------------------------------
-- 締め: 回数・理由・給与へ渡した印
-- -----------------------------------------------------------------------------
ALTER TABLE attendance_month ADD COLUMN close_count INTEGER NOT NULL DEFAULT 0;
-- 設定の変更を反映しないまま締めたときの理由
ALTER TABLE attendance_month ADD COLUMN override_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_month ADD COLUMN payroll_exported_at TEXT;
ALTER TABLE attendance_month ADD COLUMN payroll_exported_by INTEGER;
-- 給与計算へ渡したあとに締め直して内容が変わった（渡し直しが要る）
ALTER TABLE attendance_month ADD COLUMN payroll_resend_needed INTEGER NOT NULL DEFAULT 0;

-- 締めの記録（追記だけ）。締めたときの写し（集計・日ごと）・締め直しの差・給与へ渡した印の時点を残す
CREATE TABLE attendance_close_event (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    month_id                INTEGER NOT NULL REFERENCES attendance_month(id),
    employee_id             INTEGER NOT NULL REFERENCES employee(id),
    period                  TEXT    NOT NULL,
    -- close: 締め / reclose: 締め直し / reopen: 締めの解除 / payroll_export: 給与計算へ渡した
    kind                    TEXT    NOT NULL CHECK (kind IN ('close','reclose','reopen','payroll_export')),
    -- 何回目の締めか（締めの解除・給与の印は、そのときの回）
    seq                     INTEGER NOT NULL DEFAULT 0,
    reason                  TEXT    NOT NULL DEFAULT '',
    override_reason         TEXT    NOT NULL DEFAULT '',
    summary_json            TEXT    NOT NULL DEFAULT '',
    days_json               TEXT    NOT NULL DEFAULT '',
    diff_json               TEXT    NOT NULL DEFAULT '',
    warnings_json           TEXT    NOT NULL DEFAULT '',
    payroll_exported_before INTEGER NOT NULL DEFAULT 0,
    resend_needed           INTEGER NOT NULL DEFAULT 0,
    actor_user_id           INTEGER,
    created_at              TEXT    NOT NULL
);
CREATE INDEX ix_attendance_close_event ON attendance_close_event(employee_id, period, id);
CREATE TRIGGER attendance_close_event_no_update BEFORE UPDATE ON attendance_close_event
BEGIN
    SELECT RAISE(ABORT, 'attendance_close_event is append-only');
END;
CREATE TRIGGER attendance_close_event_no_delete BEFORE DELETE ON attendance_close_event
BEGIN
    SELECT RAISE(ABORT, 'attendance_close_event is append-only');
END;

-- -----------------------------------------------------------------------------
-- 会社の設定から「会社の標準」の型を作り、会社に割り当てる（最初の版は、はじめから使う）
-- -----------------------------------------------------------------------------
INSERT INTO work_pattern (code, name, note, created_at, updated_at)
VALUES ('company', '会社の標準', '勤怠の設定（始業・終業・休憩・休日）から作りました。',
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

INSERT INTO work_pattern_version
    (pattern_id, effective_from, work_system, work_start, work_end, breaks, break_minutes, auto_break,
     scheduled_minutes, work_weekdays, legal_holiday_weekday, use_company_calendar, late_early_rule, created_at)
SELECT p.id, '0001-01-01', 'normal', s.work_start, s.work_end, '[]', s.break_minutes, s.auto_break,
       s.scheduled_minutes,
       trim((CASE WHEN instr(',' || s.weekly_holidays || ',', ',0,') = 0 THEN '0,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',1,') = 0 THEN '1,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',2,') = 0 THEN '2,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',3,') = 0 THEN '3,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',4,') = 0 THEN '4,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',5,') = 0 THEN '5,' ELSE '' END) ||
            (CASE WHEN instr(',' || s.weekly_holidays || ',', ',6,') = 0 THEN '6,' ELSE '' END), ','),
       s.legal_holiday_weekday, 1, 'scheduled', strftime('%Y-%m-%dT%H:%M:%SZ','now')
FROM work_pattern p, attendance_setting s
WHERE p.code = 'company' AND s.id = 1;

INSERT INTO work_pattern_assignment (level, pattern_id, effective_from, created_at, updated_at)
SELECT 'company', p.id, '0001-01-01', strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')
FROM work_pattern p WHERE p.code = 'company';

-- -----------------------------------------------------------------------------
-- 権限: 締めの解除と締め直し（締めとは別に選ぶ強い操作）。既定では管理者だけ
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'attendance.month:reclose', 'all' FROM role r WHERE r.code = 'admin';
