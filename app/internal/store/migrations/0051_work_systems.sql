-- gyomu:change=transforming
-- 0051: フレックスタイム制と、1 か月単位・1 年単位の変形労働時間制（docs/adr/0055）
--
-- 方針
--   - 清算期間（フレックス）・対象期間（変形）は work_system_period（0050 で作った器）に、勤務の型ごとに持つ。
--     期間は勤怠の月（締日）に合わせる（締めと精算の区切りをそろえるため）
--   - 変形労働時間制は「確定」してから計算する。確定は期間の開始前に行い、確定したときの勤務日・勤務時間を写しに残す
--     （work_system_period_plan）。確定後に変えるには、権限（attendance.worksystem:change）・理由・履歴が要る
--     （work_system_period_event。どちらも追記だけ）
--   - 清算期間・対象期間の精算（総枠を超えた時間・不足時間）は work_system_settlement に、社員と勤怠の月ごとに残す。
--     月の集計と 36 協定の確かめは、この行を足して数える（日ごとの記録には入れない。日→週→期間 を分けて数えるため）
--   - 変わり方: 一意の索引・trigger・権限の付与があるため transforming（戻すには更新の前の DB の写しに戻す）

-- -----------------------------------------------------------------------------
-- 清算期間・対象期間（確定と履歴のための列）
-- -----------------------------------------------------------------------------
ALTER TABLE work_system_period ADD COLUMN label TEXT NOT NULL DEFAULT '';
-- draft: 下書き（まだ計算に使わない） / fixed: 確定（この期間の勤務日・勤務時間を決めた）
ALTER TABLE work_system_period ADD COLUMN status TEXT NOT NULL DEFAULT 'draft';
ALTER TABLE work_system_period ADD COLUMN fixed_at TEXT;
ALTER TABLE work_system_period ADD COLUMN fixed_by INTEGER;
-- 期間が始まったあとに確定したこと（労働基準法では期間の開始前に特定する。画面と記録に残す）
ALTER TABLE work_system_period ADD COLUMN fixed_late INTEGER NOT NULL DEFAULT 0;
ALTER TABLE work_system_period ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE work_system_period ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';
ALTER TABLE work_system_period ADD COLUMN updated_by INTEGER;
ALTER TABLE work_system_period ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
CREATE UNIQUE INDEX ux_work_system_period_start ON work_system_period(pattern_id, start_date);

-- 期間の作成・確定・確定後の変更の履歴（追記だけ）
CREATE TABLE work_system_period_event (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    period_id     INTEGER NOT NULL REFERENCES work_system_period(id),
    -- create: 作った / fix: 確定した / change: 確定後に変えた / cancel: 確定を取り消した
    kind          TEXT    NOT NULL CHECK (kind IN ('create','fix','change','cancel')),
    seq           INTEGER NOT NULL DEFAULT 1,
    reason        TEXT    NOT NULL DEFAULT '',
    -- 期間が始まったあとの確定・変更
    late          INTEGER NOT NULL DEFAULT 0,
    before_json   TEXT    NOT NULL DEFAULT '',
    after_json    TEXT    NOT NULL DEFAULT '',
    actor_user_id INTEGER,
    created_at    TEXT    NOT NULL
);
CREATE INDEX ix_work_system_period_event ON work_system_period_event(period_id, id);
CREATE TRIGGER work_system_period_event_no_update BEFORE UPDATE ON work_system_period_event
BEGIN
    SELECT RAISE(ABORT, 'work_system_period_event is append-only');
END;
CREATE TRIGGER work_system_period_event_no_delete BEFORE DELETE ON work_system_period_event
BEGIN
    SELECT RAISE(ABORT, 'work_system_period_event is append-only');
END;

-- 確定したときの勤務日・勤務時間の写し（社員ごと。追記だけ。変えるたびに新しい行を足す）
CREATE TABLE work_system_period_plan (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    period_id       INTEGER NOT NULL REFERENCES work_system_period(id),
    employee_id     INTEGER NOT NULL REFERENCES employee(id),
    seq             INTEGER NOT NULL DEFAULT 1,
    work_days       INTEGER NOT NULL DEFAULT 0,
    planned_minutes INTEGER NOT NULL DEFAULT 0,
    frame_minutes   INTEGER NOT NULL DEFAULT 0,
    -- その期間の各日の所定（[{"d":"2026-10-01","t":"workday","m":480}, ...]）
    days_json       TEXT    NOT NULL DEFAULT '',
    reason          TEXT    NOT NULL DEFAULT '',
    actor_user_id   INTEGER,
    created_at      TEXT    NOT NULL
);
CREATE INDEX ix_work_system_period_plan ON work_system_period_plan(period_id, employee_id, seq);
CREATE TRIGGER work_system_period_plan_no_update BEFORE UPDATE ON work_system_period_plan
BEGIN
    SELECT RAISE(ABORT, 'work_system_period_plan is append-only');
END;
CREATE TRIGGER work_system_period_plan_no_delete BEFORE DELETE ON work_system_period_plan
BEGIN
    SELECT RAISE(ABORT, 'work_system_period_plan is append-only');
END;

-- -----------------------------------------------------------------------------
-- 清算期間・対象期間の精算（社員・勤怠の月ごと）
-- -----------------------------------------------------------------------------
CREATE TABLE work_system_settlement (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id     INTEGER NOT NULL REFERENCES employee(id),
    -- 勤怠の月（この時間外を数える月）
    period          TEXT    NOT NULL,
    -- month: 清算期間を 1 か月ごとに区分した期間（フレックスの週平均50時間。労基法32条の3第2項）
    -- settle: 清算期間・対象期間そのものの精算（総枠を超えた時間・不足時間）
    kind            TEXT    NOT NULL CHECK (kind IN ('month','settle')),
    system          TEXT    NOT NULL,
    period_id       INTEGER REFERENCES work_system_period(id),
    from_date       TEXT    NOT NULL,
    to_date         TEXT    NOT NULL,
    days            INTEGER NOT NULL DEFAULT 0,
    work_minutes    INTEGER NOT NULL DEFAULT 0,
    frame_minutes   INTEGER NOT NULL DEFAULT 0,
    planned_minutes INTEGER NOT NULL DEFAULT 0,
    -- すでに時間外として数えた分（日・週・前の区分。二重に数えないため）
    counted_minutes INTEGER NOT NULL DEFAULT 0,
    over_minutes    INTEGER NOT NULL DEFAULT 0,
    short_minutes   INTEGER NOT NULL DEFAULT 0,
    -- 休暇の日を「標準となる1日の労働時間」で数えた分（フレックスの総労働時間の過不足に使う。法定時間外には数えない）
    leave_minutes   INTEGER NOT NULL DEFAULT 0,
    -- 途中入社・退職などで、期間の一部だけ在籍したこと
    partial         INTEGER NOT NULL DEFAULT 0,
    notes           TEXT    NOT NULL DEFAULT '',
    computed_at     TEXT    NOT NULL,
    UNIQUE (employee_id, period, kind)
);
CREATE INDEX ix_work_system_settlement_period ON work_system_settlement(period_id);

-- -----------------------------------------------------------------------------
-- 権限: 確定した対象期間の勤務日・勤務時間を変える（理由と履歴が要る強い操作）。既定では管理者だけ
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'attendance.worksystem:change', 'all' FROM role r WHERE r.code = 'admin';
