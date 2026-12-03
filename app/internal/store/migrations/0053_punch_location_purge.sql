-- gyomu:change=transforming
-- 0053: 保存する日数を過ぎた打刻の位置を消せるようにする（打刻そのものは追記だけのまま。docs/adr/0055 §GPS）
--
-- 打刻の記録は追記だけ（0007 の trigger）。GPS 打刻の位置には保存する期間があるため、
-- 「位置だけを消す」変更だけを通し、それ以外の変更はこれまでどおり拒否する。
--   - 通すのは: 緯度・経度・精度・端末が位置を取った時刻を NULL にし、消した日時（gps_purged_at）を入れるとき
--   - 打刻の中身（社員・日・種類・時刻・source・IP・記録した人・記録した日時）と、位置の取得の結果（gps_status）は変えられない
--   - 一度消した行をもう一度変えることもできない
-- 変わり方: trigger を作り替えるため transforming

DROP TRIGGER attendance_punch_no_update;
CREATE TRIGGER attendance_punch_no_update BEFORE UPDATE ON attendance_punch
BEGIN
    SELECT RAISE(ABORT, 'attendance_punch is append-only')
    WHERE NEW.id <> OLD.id
       OR NEW.employee_id <> OLD.employee_id
       OR NEW.work_date <> OLD.work_date
       OR NEW.kind <> OLD.kind
       OR NEW.punched_at <> OLD.punched_at
       OR NEW.source <> OLD.source
       OR NEW.ip <> OLD.ip
       OR COALESCE(NEW.created_by, -1) <> COALESCE(OLD.created_by, -1)
       OR NEW.created_at <> OLD.created_at
       OR NEW.gps_status <> OLD.gps_status
       OR NEW.gps_source <> OLD.gps_source
       OR NEW.gps_lat IS NOT NULL
       OR NEW.gps_lng IS NOT NULL
       OR NEW.gps_accuracy IS NOT NULL
       OR NEW.gps_at IS NOT NULL
       OR NEW.gps_purged_at IS NULL
       OR OLD.gps_purged_at IS NOT NULL;
END;
