-- gyomu:change=compatible
-- =============================================================================
-- 0091: 一つめの置き場（R2）が使えないときの、予備への保存の記録
--
-- 背景（2026-09-23）
--   添付の実体は R2 にしかない。R2 が止まると添付の読み書きだけが止まる。
--   控え（B2）に写したものは読める。書きは B2 の**障害時の受付**へ入れる。
--   R2 が戻ったら、そこから R2 へ写して、ふだんの保存先へ戻す。
--
-- この表に足すもの（stored_file）
--   location         いまの実体がどこにあるか（primary=R2 / failover=B2 の受付）
--   failover_key     受付に置いたときの鍵
--   failover_version 受付に置いたときの版 ID（B2 が返すもの）
--   restore_state    R2 への戻しの状態（空 / pending / restoring / restored / failed）
--   failover_at      受付へ置いた日時
--   restored_at      R2 へ戻し終えた日時
--   restore_error    最後の誤り（人が読む言葉。**接続先・鍵・秘密は入れない**）
--   restore_attempts 戻しを試した回数
--
-- **公開してよいかは、いままでどおり deleted_at・purged_at で決める。**
-- 予備に実体が残っていても、消した添付は出さない。
-- =============================================================================

ALTER TABLE stored_file ADD COLUMN location TEXT NOT NULL DEFAULT 'primary';
ALTER TABLE stored_file ADD COLUMN failover_key TEXT;
ALTER TABLE stored_file ADD COLUMN failover_version TEXT;
ALTER TABLE stored_file ADD COLUMN restore_state TEXT NOT NULL DEFAULT '';
ALTER TABLE stored_file ADD COLUMN failover_at TEXT;
ALTER TABLE stored_file ADD COLUMN restored_at TEXT;
ALTER TABLE stored_file ADD COLUMN restore_error TEXT NOT NULL DEFAULT '';
ALTER TABLE stored_file ADD COLUMN restore_attempts INTEGER NOT NULL DEFAULT 0;

-- 戻し待ちを探すための索引（**古い順に片付ける**。最古の待ち時間を見張りに出す）
CREATE INDEX ix_stored_file_restore
    ON stored_file(restore_state, failover_at)
    WHERE restore_state <> '';

-- =============================================================================
-- storage_failover_event: 切替と戻しの出来事（見張りと監査のため）
-- =============================================================================
--   秘密・接続先は入れない。人が読む言葉と数だけ。
CREATE TABLE storage_failover_event (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    at         TEXT    NOT NULL,
    -- 'opened'（切り替えた）/ 'closed'（戻った）/ 'stored'（予備へ置いた）/
    -- 'both_failed'（両方に置けなかった）/ 'restored'（R2 へ戻した）/
    -- 'restore_failed'（戻しに失敗）
    kind       TEXT    NOT NULL,
    reason     TEXT    NOT NULL DEFAULT '',
    file_id    TEXT,
    detail     TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX ix_storage_failover_event_at ON storage_failover_event(at);
