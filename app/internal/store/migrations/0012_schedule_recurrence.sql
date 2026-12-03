-- =============================================================================
-- 予定のくり返し（毎日・毎週・毎月）
--
-- 方針
--   - くり返しの予定は 1 行（schedule_event）で持ち、見るときに期間の分だけ日ごとに展開する
--     （回ごとの行は作らない。くり返しは最長 2 年・500 回までにアプリで止める）
--   - start_at・end_at は「最初の回」の始まりと終わり。repeat_end_at は「最後の回」の終わり
--     （期間で探すときに使う。くり返しでない予定は NULL）
--   - 1 回分だけを取り消した日は schedule_event_skip に記録する
--   - 1 回分だけを変えた日は、別の予定（series_id と occurrence_date 付き）として持ち、
--     もとのくり返しからはその日を schedule_event_skip で外す
--   - 部屋・車の予約の重なりは、くり返しの予定の回まで含めてアプリで確かめる
--     （書き込みは 1 接続で直列化しているため、確かめてから保存するまでに割り込まれない）。
--     DB のトリガは、これまでどおり「くり返しでない予約どうし」の重なりを拒否する
-- =============================================================================

ALTER TABLE schedule_event ADD COLUMN repeat_freq TEXT CHECK (repeat_freq IS NULL OR repeat_freq IN ('daily','weekly','monthly'));
ALTER TABLE schedule_event ADD COLUMN repeat_interval INTEGER NOT NULL DEFAULT 1 CHECK (repeat_interval BETWEEN 1 AND 99);
-- 毎週の曜日（日曜 = 1、月曜 = 2、火曜 = 4 … 土曜 = 64 の和）
ALTER TABLE schedule_event ADD COLUMN repeat_weekdays INTEGER NOT NULL DEFAULT 0 CHECK (repeat_weekdays BETWEEN 0 AND 127);
-- 終わり: この日まで（日本時間の日付・その日を含む）か、回数のどちらか
ALTER TABLE schedule_event ADD COLUMN repeat_until TEXT;
ALTER TABLE schedule_event ADD COLUMN repeat_count INTEGER CHECK (repeat_count IS NULL OR repeat_count BETWEEN 1 AND 500);
ALTER TABLE schedule_event ADD COLUMN repeat_end_at TEXT;
-- 1 回分だけを変えた予定: もとのくり返しと、もとの日付（日本時間）
ALTER TABLE schedule_event ADD COLUMN series_id INTEGER REFERENCES schedule_event(id);
ALTER TABLE schedule_event ADD COLUMN occurrence_date TEXT;

CREATE INDEX ix_schedule_event_series ON schedule_event(series_id, occurrence_date);
CREATE INDEX ix_schedule_event_repeat ON schedule_event(repeat_end_at) WHERE repeat_freq IS NOT NULL;

-- くり返しのうち、表示しない日（取り消した日・1 回分だけを変えた日）
CREATE TABLE schedule_event_skip (
    event_id        INTEGER NOT NULL REFERENCES schedule_event(id),
    occurrence_date TEXT    NOT NULL,
    created_at      TEXT    NOT NULL,
    created_by      INTEGER NOT NULL,
    PRIMARY KEY (event_id, occurrence_date)
);

-- 部屋・車の重なりのトリガを、くり返しでない予約どうしに限って作り直す
-- （くり返しの予定の行の start_at・end_at は最初の回だけを表すため、DB では比べられない）
DROP TRIGGER schedule_room_no_overlap_insert;
DROP TRIGGER schedule_room_no_overlap_update;
DROP TRIGGER schedule_vehicle_no_overlap_insert;
DROP TRIGGER schedule_vehicle_no_overlap_update;

CREATE TRIGGER schedule_room_no_overlap_insert BEFORE INSERT ON schedule_event
WHEN NEW.room_id IS NOT NULL AND NEW.deleted_at IS NULL AND NEW.repeat_freq IS NULL
BEGIN
    SELECT RAISE(ABORT, 'room_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.room_id = NEW.room_id AND e.deleted_at IS NULL AND e.repeat_freq IS NULL
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
CREATE TRIGGER schedule_room_no_overlap_update BEFORE UPDATE OF room_id, start_at, end_at, deleted_at, repeat_freq ON schedule_event
WHEN NEW.room_id IS NOT NULL AND NEW.deleted_at IS NULL AND NEW.repeat_freq IS NULL
BEGIN
    SELECT RAISE(ABORT, 'room_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.room_id = NEW.room_id AND e.deleted_at IS NULL AND e.repeat_freq IS NULL AND e.id <> NEW.id
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
CREATE TRIGGER schedule_vehicle_no_overlap_insert BEFORE INSERT ON schedule_event
WHEN NEW.vehicle_id IS NOT NULL AND NEW.deleted_at IS NULL AND NEW.repeat_freq IS NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.vehicle_id = NEW.vehicle_id AND e.deleted_at IS NULL AND e.repeat_freq IS NULL
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
CREATE TRIGGER schedule_vehicle_no_overlap_update BEFORE UPDATE OF vehicle_id, start_at, end_at, deleted_at, repeat_freq ON schedule_event
WHEN NEW.vehicle_id IS NOT NULL AND NEW.deleted_at IS NULL AND NEW.repeat_freq IS NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_conflict')
    WHERE EXISTS (SELECT 1 FROM schedule_event e
                  WHERE e.vehicle_id = NEW.vehicle_id AND e.deleted_at IS NULL AND e.repeat_freq IS NULL AND e.id <> NEW.id
                    AND e.start_at < NEW.end_at AND e.end_at > NEW.start_at);
END;
