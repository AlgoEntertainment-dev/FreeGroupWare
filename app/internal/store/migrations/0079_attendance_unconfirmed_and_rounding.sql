-- gyomu:change=transforming
-- =============================================================================
-- 0079 未確認の日・締め直しの記録・丸めの決まり（docs/adr/0052 の追記）
--
--   * attendance_day_mark: 所定の出勤日で打刻も休暇も無い日（未確認）を片づける印。
--     欠勤（absent）・管理者が確認した（confirmed）・承認済みの代替記録（alternative）の 3 種類。
--     欠勤は「登録するもの」で、打刻が無いことから推測しない（推測した欠勤は賃金に直結するため）
--   * work_pattern_version.punch_required: 打刻の要らない勤務の型（直行直帰が常の職種など）。
--     0 の型の日は未確認にしない
--   * work_pattern_version.rounding_reason: 丸めを使うときの理由（版は追記だけなので、そのまま履歴になる）
--   * attendance_month に、会計へ渡した印と渡し直しの要否（給与と同じ形で持つ）
--   * attendance_close_event の kind に accounting_export を足す（CHECK を広げるため作り直す。中身は移すだけ）
--   * 変わり方: trigger・表の作り直しがあるため transforming（戻すには更新の前の DB の写しに戻す）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 未確認の日を片づける印（欠勤・確認済み・代替記録）
-- -----------------------------------------------------------------------------
CREATE TABLE attendance_day_mark (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id INTEGER NOT NULL REFERENCES employee(id),
    work_date   TEXT    NOT NULL,
    -- その日を含む勤怠の月（締日による）。締めた月の印は変えさせない（下の trigger）
    period      TEXT    NOT NULL,
    -- absent: 欠勤 / confirmed: 管理者が確認した（理由つき）/ alternative: 承認済みの代替記録（直行直帰など）
    kind        TEXT    NOT NULL CHECK (kind IN ('absent','confirmed','alternative')),
    -- なぜこの扱いにしたか（必須）。alternative は「何で確かめたか」も書く
    reason      TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER,
    version     INTEGER NOT NULL DEFAULT 1,
    UNIQUE (employee_id, work_date)
);
CREATE INDEX ix_attendance_day_mark_period ON attendance_day_mark(employee_id, period);

CREATE TRIGGER attendance_day_mark_locked_insert BEFORE INSERT ON attendance_day_mark
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = NEW.employee_id AND m.period = NEW.period AND m.status = 'closed');
END;
CREATE TRIGGER attendance_day_mark_locked_update BEFORE UPDATE ON attendance_day_mark
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period IN (OLD.period, NEW.period) AND m.status = 'closed');
END;
CREATE TRIGGER attendance_day_mark_locked_delete BEFORE DELETE ON attendance_day_mark
BEGIN
    SELECT RAISE(ABORT, 'month_closed')
    WHERE EXISTS (SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = OLD.employee_id AND m.period = OLD.period AND m.status = 'closed');
END;

-- -----------------------------------------------------------------------------
-- 2) 勤務の型: 打刻の要否と、丸めの理由
-- -----------------------------------------------------------------------------
-- 1 = 打刻が要る（既定）。0 の型の日は「未確認」にしない（勤務表には「打刻の要らない型」と出す）
ALTER TABLE work_pattern_version ADD COLUMN punch_required INTEGER NOT NULL DEFAULT 1;
-- 丸めを使うときの理由（丸めない版では空）。版は追記だけのため、そのまま丸めの履歴になる
ALTER TABLE work_pattern_version ADD COLUMN rounding_reason TEXT NOT NULL DEFAULT '';

-- -----------------------------------------------------------------------------
-- 3) 締めた月: 会計へ渡した印と、渡し直しの要否（給与と同じ形）
-- -----------------------------------------------------------------------------
ALTER TABLE attendance_month ADD COLUMN accounting_exported_at TEXT;
ALTER TABLE attendance_month ADD COLUMN accounting_exported_by INTEGER;
ALTER TABLE attendance_month ADD COLUMN accounting_resend_needed INTEGER NOT NULL DEFAULT 0;

-- -----------------------------------------------------------------------------
-- 4) 締めの記録に「会計へ渡した」を足す（kind の CHECK を広げるため作り直す）
-- -----------------------------------------------------------------------------
DROP TRIGGER IF EXISTS attendance_close_event_no_update;
DROP TRIGGER IF EXISTS attendance_close_event_no_delete;
DROP INDEX   IF EXISTS ix_attendance_close_event;

CREATE TABLE attendance_close_event_new (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    month_id                INTEGER NOT NULL REFERENCES attendance_month(id),
    employee_id             INTEGER NOT NULL REFERENCES employee(id),
    period                  TEXT    NOT NULL,
    -- close: 締め / reclose: 締め直し / reopen: 締めの解除 / payroll_export: 給与計算へ渡した / accounting_export: 会計へ渡した
    kind                    TEXT    NOT NULL CHECK (kind IN ('close','reclose','reopen','payroll_export','accounting_export')),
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
INSERT INTO attendance_close_event_new
    (id, month_id, employee_id, period, kind, seq, reason, override_reason, summary_json, days_json, diff_json,
     warnings_json, payroll_exported_before, resend_needed, actor_user_id, created_at)
SELECT id, month_id, employee_id, period, kind, seq, reason, override_reason, summary_json, days_json, diff_json,
       warnings_json, payroll_exported_before, resend_needed, actor_user_id, created_at
FROM attendance_close_event;
DROP TABLE attendance_close_event;
ALTER TABLE attendance_close_event_new RENAME TO attendance_close_event;

CREATE INDEX ix_attendance_close_event ON attendance_close_event(employee_id, period, id);
CREATE TRIGGER attendance_close_event_no_update BEFORE UPDATE ON attendance_close_event
BEGIN
    SELECT RAISE(ABORT, 'attendance_close_event is append-only');
END;
CREATE TRIGGER attendance_close_event_no_delete BEFORE DELETE ON attendance_close_event
BEGIN
    SELECT RAISE(ABORT, 'attendance_close_event is append-only');
END;
