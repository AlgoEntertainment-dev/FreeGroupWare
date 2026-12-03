-- 0007: Phase 3（人と予定）: 法令ルール・勤怠・休暇・スケジューラ・会議室・社内掲示板
--
-- 方針
--   - 法令に由来する数値はコードに書かず、出典と確認日つきのルールマスターに持つ（追記のみ）
--   - 会社の設定（attendance_setting）と法令上の基準（legal_rule_*）を分けて持つ
--   - 打刻の記録は追記のみ。月次の締めのあとは、その月の勤怠を DB でも変更させない

-- -----------------------------------------------------------------------------
-- 法令ルールマスター
--
-- 法改正のときは新しい行を追加する。既存の行は更新・削除できない（過去の判定が変わらないように）。
-- ある日付に使うルールは「effective_from がその日以前で最も新しいもの」。
-- -----------------------------------------------------------------------------
CREATE TABLE legal_rule_set (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    code           TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    effective_from TEXT    NOT NULL,
    source_title   TEXT    NOT NULL,
    source_url     TEXT    NOT NULL CHECK (source_url <> ''),
    confirmed_on   TEXT    NOT NULL CHECK (confirmed_on <> ''),
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL
);
CREATE UNIQUE INDEX ux_legal_rule_set ON legal_rule_set(code, effective_from);

CREATE TABLE legal_rule_value (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_set_id INTEGER NOT NULL REFERENCES legal_rule_set(id),
    key         TEXT    NOT NULL,
    value_json  TEXT    NOT NULL,
    unit        TEXT    NOT NULL DEFAULT '',
    label       TEXT    NOT NULL DEFAULT '',
    basis       TEXT    NOT NULL DEFAULT '',
    UNIQUE (rule_set_id, key)
);

CREATE TRIGGER legal_rule_set_no_update BEFORE UPDATE ON legal_rule_set
BEGIN
    SELECT RAISE(ABORT, 'legal_rule_set is append-only');
END;
CREATE TRIGGER legal_rule_set_no_delete BEFORE DELETE ON legal_rule_set
BEGIN
    SELECT RAISE(ABORT, 'legal_rule_set is append-only');
END;
CREATE TRIGGER legal_rule_value_no_update BEFORE UPDATE ON legal_rule_value
BEGIN
    SELECT RAISE(ABORT, 'legal_rule_value is append-only');
END;
CREATE TRIGGER legal_rule_value_no_delete BEFORE DELETE ON legal_rule_value
BEGIN
    SELECT RAISE(ABORT, 'legal_rule_value is append-only');
END;

-- 2026-09-10 に e-Gov 法令検索・厚生労働省で確認した値（docs/legal-rules.md）。
-- 適用開始日は、この組の値がすべてそろった日（中小企業の月60時間超の割増率 2023-04-01）。
INSERT INTO legal_rule_set (code, name, effective_from, source_title, source_url, confirmed_on, note, created_at) VALUES
 ('labor_standards', '労働基準法ほか（一般の事業）', '2023-04-01',
  '労働基準法・労働基準法施行規則・割増賃金に係る率の最低限度を定める政令（e-Gov 法令検索）、厚生労働省 働き方改革特設サイト',
  'https://laws.e-gov.go.jp/law/322AC0000000049', '2026-09-10',
  '建設の事業・自動車運転の業務・医師などには別の上限がある（本ルールの対象外）。変形労働時間制は対象外。',
  strftime('%Y-%m-%dT%H:%M:%SZ','now'));

INSERT INTO legal_rule_value (rule_set_id, key, value_json, unit, label, basis)
SELECT s.id, v.key, v.value_json, v.unit, v.label, v.basis
FROM legal_rule_set s
CROSS JOIN (
    SELECT 'daily_limit_minutes' AS key, '480' AS value_json, 'minutes' AS unit, '1日の法定労働時間' AS label, '労働基準法 第32条第2項' AS basis UNION ALL
    SELECT 'weekly_limit_minutes', '2400', 'minutes', '1週の法定労働時間', '労働基準法 第32条第1項' UNION ALL
    SELECT 'special_weekly_limit_minutes', '2640', 'minutes', '1週の法定労働時間（特例措置対象事業場）', '労働基準法施行規則 第25条の2第1項' UNION ALL
    SELECT 'break_threshold_short_minutes', '360', 'minutes', '休憩が必要になる労働時間（この時間を超える場合）', '労働基準法 第34条第1項' UNION ALL
    SELECT 'break_threshold_long_minutes', '480', 'minutes', '1時間の休憩が必要になる労働時間（この時間を超える場合）', '労働基準法 第34条第1項' UNION ALL
    SELECT 'break_over_6h_minutes', '45', 'minutes', '労働時間が6時間を超える場合の休憩', '労働基準法 第34条第1項' UNION ALL
    SELECT 'break_over_8h_minutes', '60', 'minutes', '労働時間が8時間を超える場合の休憩', '労働基準法 第34条第1項' UNION ALL
    SELECT 'overtime_limit_month_minutes', '2700', 'minutes', '限度時間（1か月）', '労働基準法 第36条第4項' UNION ALL
    SELECT 'overtime_limit_year_minutes', '21600', 'minutes', '限度時間（1年）', '労働基準法 第36条第4項' UNION ALL
    SELECT 'overtime_limit_month_irregular_minutes', '2520', 'minutes', '限度時間（1か月・対象期間が3か月を超える1年単位の変形労働時間制）', '労働基準法 第36条第4項' UNION ALL
    SELECT 'overtime_limit_year_irregular_minutes', '19200', 'minutes', '限度時間（1年・対象期間が3か月を超える1年単位の変形労働時間制）', '労働基準法 第36条第4項' UNION ALL
    SELECT 'special_limit_year_minutes', '43200', 'minutes', '特別条項がある場合の時間外労働（1年）', '労働基準法 第36条第5項' UNION ALL
    SELECT 'special_limit_month_minutes', '6000', 'minutes', '時間外労働と休日労働の合計（1か月）はこの時間未満', '労働基準法 第36条第5項・第6項第2号' UNION ALL
    SELECT 'special_average_minutes', '4800', 'minutes', '2〜6か月平均の時間外労働と休日労働（1か月あたり）', '労働基準法 第36条第6項第3号' UNION ALL
    SELECT 'special_months_per_year', '6', 'months', '限度時間を超えられる月数（1年）', '労働基準法 第36条第5項' UNION ALL
    SELECT 'over60_threshold_minutes', '3600', 'minutes', '割増率が5割以上になる時間外労働（1か月）', '労働基準法 第37条第1項ただし書' UNION ALL
    SELECT 'premium_overtime_percent', '25', 'percent', '時間外労働の割増率', '割増賃金に係る率の最低限度を定める政令' UNION ALL
    SELECT 'premium_over60_percent', '50', 'percent', '月60時間を超えた時間外労働の割増率', '労働基準法 第37条第1項ただし書' UNION ALL
    SELECT 'premium_holiday_percent', '35', 'percent', '休日労働の割増率', '割増賃金に係る率の最低限度を定める政令' UNION ALL
    SELECT 'premium_night_percent', '25', 'percent', '深夜労働の割増率', '労働基準法 第37条第4項' UNION ALL
    SELECT 'night_start', '"22:00"', 'time', '深夜の始まり', '労働基準法 第37条第4項' UNION ALL
    SELECT 'night_end', '"05:00"', 'time', '深夜の終わり', '労働基準法 第37条第4項' UNION ALL
    SELECT 'annual_leave_normal_days', '[10,11,12,14,16,18,20]', 'days', '年次有給休暇の付与日数（6か月・1年6か月…6年6か月以上）', '労働基準法 第39条第1項・第2項' UNION ALL
    SELECT 'annual_leave_proportional_days', '{"4":[7,8,9,10,12,13,15],"3":[5,6,6,8,9,10,11],"2":[3,4,4,5,6,6,7],"1":[1,2,2,2,3,3,3]}', 'days', '比例付与の日数（週所定労働日数ごと）', '労働基準法施行規則 第24条の3第3項' UNION ALL
    SELECT 'annual_leave_proportional_weekly_minutes', '1800', 'minutes', '比例付与の対象: 週所定労働時間がこの時間未満', '労働基準法施行規則 第24条の3第1項' UNION ALL
    SELECT 'annual_leave_proportional_weekly_days', '4', 'days', '比例付与の対象: 週所定労働日数がこの日数以下', '労働基準法施行規則 第24条の3第4項' UNION ALL
    SELECT 'annual_leave_mandatory_threshold_days', '10', 'days', '時季を定めて与える義務の対象（付与日数がこの日数以上の労働者）', '労働基準法 第39条第7項' UNION ALL
    SELECT 'annual_leave_mandatory_days', '5', 'days', '時季を定めて与える日数（付与日数10日以上の労働者）', '労働基準法 第39条第7項' UNION ALL
    SELECT 'annual_leave_expiry_years', '2', 'years', '年次有給休暇の請求権の時効', '労働基準法 第115条'
) v
WHERE s.code = 'labor_standards' AND s.effective_from = '2023-04-01';

-- -----------------------------------------------------------------------------
-- 会社の設定（勤怠）
--
-- 法令上の基準とは別に持つ。36 協定の限度時間は、会社が協定で定めた時間を入れる。
-- 未入力（NULL）の項目は「未設定のため確認できません」と表示する。
-- -----------------------------------------------------------------------------
CREATE TABLE attendance_setting (
    id                      INTEGER PRIMARY KEY CHECK (id = 1),
    work_start              TEXT    NOT NULL DEFAULT '09:00',
    work_end                TEXT    NOT NULL DEFAULT '18:00',
    break_minutes           INTEGER NOT NULL DEFAULT 60 CHECK (break_minutes BETWEEN 0 AND 240),
    scheduled_minutes       INTEGER NOT NULL DEFAULT 480 CHECK (scheduled_minutes BETWEEN 0 AND 1440),
    week_start              INTEGER NOT NULL DEFAULT 0 CHECK (week_start BETWEEN 0 AND 6),
    weekly_holidays         TEXT    NOT NULL DEFAULT '0,6',
    legal_holiday_weekday   INTEGER NOT NULL DEFAULT 0 CHECK (legal_holiday_weekday BETWEEN -1 AND 6),
    closing_day             INTEGER NOT NULL DEFAULT 31 CHECK (closing_day BETWEEN 1 AND 31),
    special_44h             INTEGER NOT NULL DEFAULT 0,
    irregular_system        TEXT    NOT NULL DEFAULT 'none'
                                    CHECK (irregular_system IN ('none','1month','1year','flex')),
    auto_break              INTEGER NOT NULL DEFAULT 1,
    agreement_enabled       INTEGER,
    agreement_start_month   INTEGER NOT NULL DEFAULT 4 CHECK (agreement_start_month BETWEEN 1 AND 12),
    agreement_month_minutes INTEGER,
    agreement_year_minutes  INTEGER,
    special_clause          INTEGER NOT NULL DEFAULT 0,
    special_month_minutes   INTEGER,
    special_year_minutes    INTEGER,
    special_months          INTEGER,
    warn_percent            INTEGER NOT NULL DEFAULT 80 CHECK (warn_percent BETWEEN 50 AND 100),
    updated_at              TEXT    NOT NULL,
    updated_by              INTEGER,
    version                 INTEGER NOT NULL DEFAULT 1
);
INSERT INTO attendance_setting (id, updated_at) VALUES (1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 会社のカレンダー（祝日・会社休日・振替の出勤日など）。曜日の設定より優先する。
CREATE TABLE company_calendar (
    day        TEXT    PRIMARY KEY,
    kind       TEXT    NOT NULL CHECK (kind IN ('holiday','legal_holiday','workday')),
    name       TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL,
    created_by INTEGER
);

-- 社員の所定労働（年次有給休暇の比例付与の判定に使う）
ALTER TABLE employee ADD COLUMN weekly_work_days INTEGER NOT NULL DEFAULT 5;
ALTER TABLE employee ADD COLUMN weekly_work_minutes INTEGER NOT NULL DEFAULT 2400;

-- -----------------------------------------------------------------------------
-- 勤怠
-- -----------------------------------------------------------------------------

-- 打刻の記録（追記のみ）。あとで修正しても、元の打刻は残る。
CREATE TABLE attendance_punch (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id INTEGER NOT NULL REFERENCES employee(id),
    work_date   TEXT    NOT NULL,
    kind        TEXT    NOT NULL CHECK (kind IN ('in','out','break_start','break_end')),
    punched_at  TEXT    NOT NULL,
    source      TEXT    NOT NULL DEFAULT 'web' CHECK (source IN ('web','correction','admin')),
    ip          TEXT    NOT NULL DEFAULT '',
    created_by  INTEGER,
    created_at  TEXT    NOT NULL
);
CREATE INDEX ix_attendance_punch ON attendance_punch(employee_id, work_date);
CREATE TRIGGER attendance_punch_no_update BEFORE UPDATE ON attendance_punch
BEGIN
    SELECT RAISE(ABORT, 'attendance_punch is append-only');
END;
CREATE TRIGGER attendance_punch_no_delete BEFORE DELETE ON attendance_punch
BEGIN
    SELECT RAISE(ABORT, 'attendance_punch is append-only');
END;

-- 1 日の勤怠（打刻・修正から計算した結果）
CREATE TABLE attendance_day (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id          INTEGER NOT NULL REFERENCES employee(id),
    work_date            TEXT    NOT NULL,
    period               TEXT    NOT NULL,
    clock_in             TEXT,
    clock_out            TEXT,
    break_minutes        INTEGER NOT NULL DEFAULT 0,
    break_source         TEXT    NOT NULL DEFAULT 'none' CHECK (break_source IN ('none','auto','punch','manual')),
    manual_break_minutes INTEGER,
    day_type             TEXT    NOT NULL DEFAULT 'workday' CHECK (day_type IN ('workday','holiday','legal_holiday')),
    work_minutes         INTEGER NOT NULL DEFAULT 0,
    overtime_minutes     INTEGER NOT NULL DEFAULT 0,
    daily_over_minutes   INTEGER NOT NULL DEFAULT 0,
    weekly_over_minutes  INTEGER NOT NULL DEFAULT 0,
    within_extra_minutes INTEGER NOT NULL DEFAULT 0,
    holiday_minutes      INTEGER NOT NULL DEFAULT 0,
    night_minutes        INTEGER NOT NULL DEFAULT 0,
    late_minutes         INTEGER NOT NULL DEFAULT 0,
    early_minutes        INTEGER NOT NULL DEFAULT 0,
    notes                TEXT    NOT NULL DEFAULT '',
    source               TEXT    NOT NULL DEFAULT 'punch' CHECK (source IN ('punch','correction','admin')),
    created_at           TEXT    NOT NULL,
    updated_at           TEXT    NOT NULL,
    updated_by           INTEGER,
    version              INTEGER NOT NULL DEFAULT 1,
    UNIQUE (employee_id, work_date)
);
CREATE INDEX ix_attendance_day_period ON attendance_day(employee_id, period);

-- 月次の締め（確定）。確定したときの集計を写しとして残す。
CREATE TABLE attendance_month (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id          INTEGER NOT NULL REFERENCES employee(id),
    period               TEXT    NOT NULL,
    period_from          TEXT    NOT NULL,
    period_to            TEXT    NOT NULL,
    status               TEXT    NOT NULL DEFAULT 'closed' CHECK (status IN ('closed','reopened')),
    work_days            INTEGER NOT NULL DEFAULT 0,
    work_minutes         INTEGER NOT NULL DEFAULT 0,
    overtime_minutes     INTEGER NOT NULL DEFAULT 0,
    over60_minutes       INTEGER NOT NULL DEFAULT 0,
    holiday_minutes      INTEGER NOT NULL DEFAULT 0,
    night_minutes        INTEGER NOT NULL DEFAULT 0,
    within_extra_minutes INTEGER NOT NULL DEFAULT 0,
    late_count           INTEGER NOT NULL DEFAULT 0,
    early_count          INTEGER NOT NULL DEFAULT 0,
    leave_days_milli     INTEGER NOT NULL DEFAULT 0,
    absent_days          INTEGER NOT NULL DEFAULT 0,
    closed_at            TEXT,
    closed_by            INTEGER,
    reopened_at          TEXT,
    reopened_by          INTEGER,
    reopen_reason        TEXT    NOT NULL DEFAULT '',
    version              INTEGER NOT NULL DEFAULT 1,
    UNIQUE (employee_id, period)
);

-- 締めた月の勤怠は変更させない（アプリの確認をすり抜けても DB が拒否する）
CREATE TRIGGER attendance_day_locked_insert BEFORE INSERT ON attendance_day
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = NEW.employee_id AND m.period = NEW.period AND m.status = 'closed');
END;
CREATE TRIGGER attendance_day_locked_update BEFORE UPDATE ON attendance_day
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period IN (OLD.period, NEW.period) AND m.status = 'closed');
END;
CREATE TRIGGER attendance_day_locked_delete BEFORE DELETE ON attendance_day
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period = OLD.period AND m.status = 'closed');
END;

-- 勤怠の修正申請（共通承認の attendance_correction）
CREATE TABLE attendance_correction (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id         INTEGER NOT NULL REFERENCES employee(id),
    work_date           TEXT    NOT NULL,
    clock_in            TEXT,
    clock_out           TEXT,
    break_minutes       INTEGER,
    reason              TEXT    NOT NULL,
    -- request: 本人の修正申請 / admin: 管理者の修正（その場で反映）
    kind                TEXT    NOT NULL DEFAULT 'request' CHECK (kind IN ('request','admin')),
    status              TEXT    NOT NULL DEFAULT 'draft'
                                CHECK (status IN ('draft','pending','applied','returned','rejected','withdrawn')),
    -- 反映したときの、修正前の内容（例: 出勤 09:05・退勤 18:00・休憩 60分）
    before_text         TEXT    NOT NULL DEFAULT '',
    requested_by        INTEGER NOT NULL,
    created_at          TEXT    NOT NULL,
    decided_at          TEXT,
    version             INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_attendance_correction ON attendance_correction(employee_id, work_date);

-- -----------------------------------------------------------------------------
-- 休暇
-- -----------------------------------------------------------------------------
CREATE TABLE leave_type (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    code         TEXT    NOT NULL UNIQUE,
    name         TEXT    NOT NULL,
    paid         INTEGER NOT NULL DEFAULT 1,
    uses_balance INTEGER NOT NULL DEFAULT 0,
    allow_half   INTEGER NOT NULL DEFAULT 1,
    sort_order   INTEGER NOT NULL DEFAULT 0,
    is_active    INTEGER NOT NULL DEFAULT 1,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
);
INSERT INTO leave_type (code, name, paid, uses_balance, allow_half, sort_order, created_at, updated_at) VALUES
 ('annual',       '年次有給休暇',       1, 1, 1, 10, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('special',      '特別休暇（慶弔など）', 1, 0, 1, 20, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('compensatory', '代休',               0, 0, 1, 30, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('unpaid',       '無給の休暇',         0, 0, 1, 40, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- 付与（年次有給休暇など）。1000 = 1 日（半日は 500）。
CREATE TABLE leave_grant (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id   INTEGER NOT NULL REFERENCES employee(id),
    leave_type_id INTEGER NOT NULL REFERENCES leave_type(id),
    granted_on    TEXT    NOT NULL,
    expires_on    TEXT    NOT NULL,
    days_milli    INTEGER NOT NULL CHECK (days_milli > 0),
    basis         TEXT    NOT NULL DEFAULT '',
    source        TEXT    NOT NULL DEFAULT 'manual' CHECK (source IN ('auto','manual')),
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER
);
CREATE INDEX ix_leave_grant ON leave_grant(employee_id, leave_type_id, granted_on);
-- 同じ基準日に同じ種類の付与を二重にしない（取り消した付与は除く）
CREATE UNIQUE INDEX ux_leave_grant_day ON leave_grant(employee_id, leave_type_id, granted_on)
    WHERE cancelled_at IS NULL;

-- 休暇の申請（共通承認の leave_request）
CREATE TABLE leave_request (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id   INTEGER NOT NULL REFERENCES employee(id),
    leave_type_id INTEGER NOT NULL REFERENCES leave_type(id),
    start_date    TEXT    NOT NULL,
    end_date      TEXT    NOT NULL,
    unit          TEXT    NOT NULL DEFAULT 'full' CHECK (unit IN ('full','am','pm')),
    days_milli    INTEGER NOT NULL CHECK (days_milli > 0),
    reason        TEXT    NOT NULL DEFAULT '',
    status        TEXT    NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft','pending','approved','returned','rejected','withdrawn','cancelled')),
    requested_by  INTEGER NOT NULL,
    created_at    TEXT    NOT NULL,
    decided_at    TEXT,
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    version       INTEGER NOT NULL DEFAULT 1,
    CHECK (end_date >= start_date)
);
CREATE INDEX ix_leave_request ON leave_request(employee_id, start_date);

-- 申請が対象とする日（所定の出勤日だけ。申請の時点のカレンダーで決め、後から変わらない）
CREATE TABLE leave_request_day (
    request_id INTEGER NOT NULL REFERENCES leave_request(id),
    day        TEXT    NOT NULL,
    days_milli INTEGER NOT NULL CHECK (days_milli IN (500, 1000)),
    PRIMARY KEY (request_id, day)
);
CREATE INDEX ix_leave_request_day ON leave_request_day(day);

-- 取得（どの付与から何日使ったか）。古い付与から先に使う。
CREATE TABLE leave_usage (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id   INTEGER NOT NULL REFERENCES leave_request(id),
    grant_id     INTEGER NOT NULL REFERENCES leave_grant(id),
    used_on      TEXT    NOT NULL,
    days_milli   INTEGER NOT NULL CHECK (days_milli > 0),
    cancelled_at TEXT,
    created_at   TEXT    NOT NULL
);
CREATE INDEX ix_leave_usage_grant ON leave_usage(grant_id);
CREATE INDEX ix_leave_usage_request ON leave_usage(request_id);

-- 付与された日数を超えて使わない（アプリの確認をすり抜けても DB が拒否する）
CREATE TRIGGER leave_usage_not_over_grant BEFORE INSERT ON leave_usage
BEGIN
    SELECT RAISE(ABORT, 'over_balance')
    WHERE (SELECT days_milli FROM leave_grant WHERE id = NEW.grant_id)
          < COALESCE((SELECT SUM(days_milli) FROM leave_usage
                      WHERE grant_id = NEW.grant_id AND cancelled_at IS NULL), 0) + NEW.days_milli;
END;

-- -----------------------------------------------------------------------------
-- スケジューラ・会議室
-- -----------------------------------------------------------------------------
CREATE TABLE room (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    capacity   INTEGER NOT NULL DEFAULT 0,
    note       TEXT    NOT NULL DEFAULT '',
    is_active  INTEGER NOT NULL DEFAULT 1,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL,
    deleted_at TEXT,
    version    INTEGER NOT NULL DEFAULT 1
);

-- 予定。時刻は UTC の RFC3339（秒まで・Z 付き）で保存し、文字列の大小で比較する。
CREATE TABLE schedule_event (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    title             TEXT    NOT NULL,
    start_at          TEXT    NOT NULL,
    end_at            TEXT    NOT NULL,
    all_day           INTEGER NOT NULL DEFAULT 0,
    scope             TEXT    NOT NULL DEFAULT 'personal' CHECK (scope IN ('personal','department','company')),
    owner_employee_id INTEGER REFERENCES employee(id),
    department_id     INTEGER REFERENCES department(id),
    room_id           INTEGER REFERENCES room(id),
    location          TEXT    NOT NULL DEFAULT '',
    note              TEXT    NOT NULL DEFAULT '',
    is_private        INTEGER NOT NULL DEFAULT 0,
    created_by        INTEGER NOT NULL,
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL,
    updated_by        INTEGER,
    deleted_at        TEXT,
    version           INTEGER NOT NULL DEFAULT 1,
    CHECK (end_at > start_at)
);
CREATE INDEX ix_schedule_event_start ON schedule_event(start_at);
CREATE INDEX ix_schedule_event_room ON schedule_event(room_id, start_at);

CREATE TABLE schedule_attendee (
    event_id    INTEGER NOT NULL REFERENCES schedule_event(id),
    employee_id INTEGER NOT NULL REFERENCES employee(id),
    PRIMARY KEY (event_id, employee_id)
);

-- 同じ部屋の予約の重なりを拒否する（同時に予約されても DB が守る）
CREATE TRIGGER schedule_room_no_overlap_insert BEFORE INSERT ON schedule_event
WHEN NEW.room_id IS NOT NULL AND NEW.deleted_at IS NULL
BEGIN
    SELECT RAISE(ABORT, 'room_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.room_id = NEW.room_id AND e.deleted_at IS NULL
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
CREATE TRIGGER schedule_room_no_overlap_update BEFORE UPDATE OF room_id, start_at, end_at, deleted_at ON schedule_event
WHEN NEW.room_id IS NOT NULL AND NEW.deleted_at IS NULL
BEGIN
    SELECT RAISE(ABORT, 'room_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.room_id = NEW.room_id AND e.deleted_at IS NULL AND e.id <> NEW.id
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;

-- -----------------------------------------------------------------------------
-- 社内掲示板
-- -----------------------------------------------------------------------------
CREATE TABLE board_post (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    title          TEXT    NOT NULL,
    body           TEXT    NOT NULL DEFAULT '',
    category       TEXT    NOT NULL DEFAULT 'info' CHECK (category IN ('info','hr','event','safety','other')),
    department_id  INTEGER REFERENCES department(id),
    pinned         INTEGER NOT NULL DEFAULT 0,
    status         TEXT    NOT NULL DEFAULT 'published' CHECK (status IN ('pending','published','returned','rejected','withdrawn')),
    published_at   TEXT,
    expires_on     TEXT,
    author_user_id INTEGER NOT NULL,
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER,
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_board_post ON board_post(status, published_at);

CREATE TABLE board_read (
    post_id INTEGER NOT NULL REFERENCES board_post(id),
    user_id INTEGER NOT NULL REFERENCES app_user(id),
    read_at TEXT    NOT NULL,
    PRIMARY KEY (post_id, user_id)
);

-- -----------------------------------------------------------------------------
-- 権限
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'attendance.punch:create' AS permission UNION ALL
    SELECT 'attendance.record:read'        UNION ALL
    SELECT 'attendance.record:update'      UNION ALL
    SELECT 'attendance.correction:create'  UNION ALL
    SELECT 'attendance.month:close'        UNION ALL
    SELECT 'attendance.setting:update'     UNION ALL
    SELECT 'leave.request:create'          UNION ALL
    SELECT 'leave.request:read'            UNION ALL
    SELECT 'leave.grant:manage'            UNION ALL
    SELECT 'schedule.event:read'           UNION ALL
    SELECT 'schedule.event:create'         UNION ALL
    SELECT 'schedule.event:manage'         UNION ALL
    SELECT 'room.reservation:create'       UNION ALL
    SELECT 'room.master:manage'            UNION ALL
    SELECT 'board.post:read'               UNION ALL
    SELECT 'board.post:create'             UNION ALL
    SELECT 'board.post:manage'
) p
WHERE r.code = 'admin';

-- 承認者（部門長）: 自部署と配下の勤怠・休暇を見られる
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'attendance.punch:create' AS permission, 'self' AS scope UNION ALL
    SELECT 'attendance.record:read',       'department_tree' UNION ALL
    SELECT 'attendance.correction:create', 'self'            UNION ALL
    SELECT 'leave.request:create',         'self'            UNION ALL
    SELECT 'leave.request:read',           'department_tree' UNION ALL
    SELECT 'schedule.event:read',          'all'             UNION ALL
    SELECT 'schedule.event:create',        'self'            UNION ALL
    SELECT 'room.reservation:create',      'all'             UNION ALL
    SELECT 'board.post:read',              'all'             UNION ALL
    SELECT 'board.post:create',            'all'
) p
WHERE r.code = 'approver';

-- 一般社員: 自分の打刻・勤怠・休暇
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'attendance.punch:create' AS permission, 'self' AS scope UNION ALL
    SELECT 'attendance.record:read',       'self' UNION ALL
    SELECT 'attendance.correction:create', 'self' UNION ALL
    SELECT 'leave.request:create',         'self' UNION ALL
    SELECT 'leave.request:read',           'self' UNION ALL
    SELECT 'schedule.event:read',          'all'  UNION ALL
    SELECT 'schedule.event:create',        'self' UNION ALL
    SELECT 'room.reservation:create',      'all'  UNION ALL
    SELECT 'board.post:read',              'all'  UNION ALL
    SELECT 'board.post:create',            'all'
) p
WHERE r.code = 'employee';

-- 閲覧専用: 参照のみ（自分の勤怠・休暇）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, p.scope
FROM role r
CROSS JOIN (
    SELECT 'attendance.record:read' AS permission, 'self' AS scope UNION ALL
    SELECT 'leave.request:read',  'self' UNION ALL
    SELECT 'schedule.event:read', 'all'  UNION ALL
    SELECT 'board.post:read',     'all'
) p
WHERE r.code = 'viewer';
