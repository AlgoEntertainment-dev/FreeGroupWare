-- gyomu:change=transforming
-- 0052: GPS 打刻（打刻したときの位置。会社が有効にしたときだけ。docs/adr/0055 §GPS）
--
-- 方針
--   - 既定は無効。会社が有効にしたときだけ、打刻の画面で位置情報を求める
--   - 取るのは「打刻した時点の位置」だけ（常に追う仕組みは作らない）。緯度・経度・精度・端末が位置を取った時刻を残す
--   - 取れなかった理由を分けて残す（拒否・取得できない・時間切れ・端末が対応していない・会社が無効）
--   - 位置を見るには別の権限（attendance.location:read）が要る。CSV・API には既定で入れない
--   - 保存する日数を会社で決め、過ぎた行の位置は自動で消す（打刻そのものは残す）
--   - 変わり方: 権限の付与があるため transforming

-- 打刻した時点の位置（gps_status が ok のときだけ緯度・経度が入る）
ALTER TABLE attendance_punch ADD COLUMN gps_lat REAL;
ALTER TABLE attendance_punch ADD COLUMN gps_lng REAL;
-- 精度（メートル。端末が返した値）
ALTER TABLE attendance_punch ADD COLUMN gps_accuracy REAL;
-- 端末が位置を取った時刻（打刻の時刻はサーバーの時計。位置の時刻は端末の時計のため別に残す）
ALTER TABLE attendance_punch ADD COLUMN gps_at TEXT;
-- '' 会社が使っていない / ok 取れた / denied 許可されなかった / unavailable 取得できなかった /
-- timeout 時間切れ / unsupported 端末が対応していない / off 会社の設定で無効 / skipped 従業員が使わなかった
ALTER TABLE attendance_punch ADD COLUMN gps_status TEXT NOT NULL DEFAULT '';
-- 位置の取り方（browser: 画面の位置情報。将来ほかの打刻の入り口を足すときの区別）
ALTER TABLE attendance_punch ADD COLUMN gps_source TEXT NOT NULL DEFAULT '';
-- 保存する日数を過ぎて位置を消した日時（打刻の行は残す）
ALTER TABLE attendance_punch ADD COLUMN gps_purged_at TEXT;
CREATE INDEX ix_attendance_punch_gps ON attendance_punch(gps_status, punched_at);

-- -----------------------------------------------------------------------------
-- 会社の設定（既定は無効）
-- -----------------------------------------------------------------------------
ALTER TABLE attendance_setting ADD COLUMN gps_enabled INTEGER NOT NULL DEFAULT 0;
-- 位置情報を許可しない人の打刻: 0 = そのまま打刻できる（既定） / 1 = 打刻できない
ALTER TABLE attendance_setting ADD COLUMN gps_required INTEGER NOT NULL DEFAULT 0;
-- 位置を残す日数（過ぎたら自動で消す）
ALTER TABLE attendance_setting ADD COLUMN gps_retention_days INTEGER NOT NULL DEFAULT 90;
-- 従業員に見せる、取得の目的（会社が書く。空なら既定の文を出す）
ALTER TABLE attendance_setting ADD COLUMN gps_purpose TEXT NOT NULL DEFAULT '';

-- -----------------------------------------------------------------------------
-- 権限: 打刻の位置を見る（見る範囲は勤怠を見てよい範囲の中）。既定では管理者だけ
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'attendance.location:read', 'all' FROM role r WHERE r.code = 'admin';
