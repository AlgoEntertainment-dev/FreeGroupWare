-- =============================================================================
-- 0015 勤怠: 36 協定の上限に近づいた・超えたときのお知らせ（open-issues P3-8）と、
--            未対応の労働時間制のまま締めた月の記録（open-issues P3-1）
--
--   * お知らせは、同じ社員・同じ月（勤怠の締めの単位）・同じ上限・同じ段階（近づいた／超えた）で 1 回だけ送る。
--     送った印をここに残す（打刻・修正のたびと 1 時間ごとの見回りで確かめても、二重に送らない）
--   * 未対応の労働時間制（変形労働時間制・フレックスタイム制など）の会社は、時間外などを計算しない。
--     確認の印を付けて締めた月は、時間の区分を 0 として写し、そのときの労働時間制を unsupported_system に残す
--     （空なら通常の労働時間制で計算した値）
-- =============================================================================

CREATE TABLE attendance_overtime_alert (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id   INTEGER NOT NULL REFERENCES employee(id),
    -- お知らせの対象の月（勤怠の締めの単位。YYYY-MM）
    period        TEXT    NOT NULL,
    -- month: 1 か月の時間外労働（協定の時間）
    -- special_month: 1 か月の時間外労働と休日労働の合計（特別条項の時間）
    -- year: 1 年の時間外労働（協定の時間。特別条項があればその時間）
    target        TEXT    NOT NULL CHECK (target IN ('month','special_month','year')),
    -- caution: 上限の一定の割合（勤怠の設定の warn_percent）に近づいた / exceeded: 上限を超えた
    level         TEXT    NOT NULL CHECK (level IN ('caution','exceeded')),
    limit_minutes INTEGER NOT NULL,
    value_minutes INTEGER NOT NULL,
    notified_at   TEXT    NOT NULL,
    UNIQUE (employee_id, period, target, level)
);

ALTER TABLE attendance_month ADD COLUMN unsupported_system TEXT NOT NULL DEFAULT '';
