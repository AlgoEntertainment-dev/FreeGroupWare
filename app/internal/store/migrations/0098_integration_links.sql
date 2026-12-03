-- gyomu:change=transforming
-- =============================================================================
-- 0098: 業務どうしの連携（土台）
--
-- 背景（2026-09-25 に持ち主が決めた）
--   二重入力と手配漏れを減らし、関連する予定・書類・実績を各画面からたどれるようにする。
--   ただし**会社によって仕事の進め方が違う**ので、連携は選べるようにし、
--   連携しなくても各機能を単独で使える状態を保つ。
--
-- この移行で入れるもの
--   1. 連携の設定（integration_setting）… 会社ごとに、どの連携を使うか・既定はどうするか
--   2. 予定と期限通知の結び（schedule_deadline_link）
--   3. 予定の側の「期限通知にも載せる」印（schedule_event の列を 2 つ）
--   4. 期限通知の新しい連携元（買掛の支払期日・発注の納期）。
--      **既定は「使わない」**。既存の会社に、黙って通知を増やさないため
--
-- **何でも双方向に写さない。**連携ごとに「どちらを正とするか」を決め、
--   - 業務の記録から作った期限 … 期日は業務の側が正（予定の側では日付を変えられない）
--   - 予定から作った期限       … 期日は予定の側が正
--   としてある（app/internal/integration のコメントに、連携ごとの決まりを書く）。
--
-- 変わり方: 表と列を足し、行を足す（transforming: 列の追加と一意の索引があるため）
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 連携の設定
--
--    code は連携の種類（例: schedule_deadline）。
--    enabled … その会社でこの連携を使うか（**新しい連携の既定は 0**）
--    default_on … 使うとき、作成・編集の画面で最初からチェックを入れておくか
--
--    画面には「結果が分かる短い選択肢」（例:「期限通知にも登録」）として出す。
--    使わない会社には、その選択肢自体を出さない（追加の入力を求めない）。
-- -----------------------------------------------------------------------------
CREATE TABLE integration_setting (
    code        TEXT    PRIMARY KEY,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    -- 連携の両側のモジュール。どちらかが無効なら、画面に出さない
    from_module TEXT    NOT NULL,
    to_module   TEXT    NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0,1)),
    default_on  INTEGER NOT NULL DEFAULT 0 CHECK (default_on IN (0,1)),
    sort_order  INTEGER NOT NULL DEFAULT 0,
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER,
    version     INTEGER NOT NULL DEFAULT 1
);

INSERT OR IGNORE INTO integration_setting
    (code, name, description, from_module, to_module, enabled, default_on, sort_order, updated_at) VALUES
 ('schedule_deadline', '予定と期限通知をつなぐ',
  '予定を作るときに「期限通知にも登録」を選べます。期限通知の側からも「予定にも表示」を選べます。',
  'schedule', 'deadline', 0, 0, 10, strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 2) 予定の側の印
--
--    deadline_enabled … この予定を期限通知にも載せるか（利用者が選ぶ）
--    deadline_lead_days … 何日前から知らせるか（NULL なら連携元の既定）
--
--    **列を足すだけで、連携を使わない会社の予定は何も変わらない。**
-- -----------------------------------------------------------------------------
ALTER TABLE schedule_event ADD COLUMN deadline_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE schedule_event ADD COLUMN deadline_lead_days INTEGER;
CREATE INDEX ix_schedule_event_deadline ON schedule_event(deadline_enabled, start_at)
    WHERE deadline_enabled = 1;

-- -----------------------------------------------------------------------------
-- 3) 予定と期限通知の結び
--
--    origin は「どちらから作ったか」＝**どちらが正か**。
--      'schedule' … 予定から期限通知を作った。期日は予定が正
--      'deadline' … 期限通知から予定を作った。期日は元の業務が正（予定では変えられない）
--
--    1 対 1（どちらの側も 1 つまで）。**往復して増えないようにするための要。**
-- -----------------------------------------------------------------------------
CREATE TABLE schedule_deadline_link (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id         INTEGER NOT NULL REFERENCES schedule_event(id) ON DELETE CASCADE,
    deadline_item_id INTEGER NOT NULL REFERENCES deadline_item(id) ON DELETE CASCADE,
    origin           TEXT    NOT NULL CHECK (origin IN ('schedule','deadline')),
    created_at       TEXT    NOT NULL,
    created_by       INTEGER
);
CREATE UNIQUE INDEX ux_sdlink_event    ON schedule_deadline_link(event_id);
CREATE UNIQUE INDEX ux_sdlink_deadline ON schedule_deadline_link(deadline_item_id);

-- -----------------------------------------------------------------------------
-- 4) 期限通知の新しい連携元
--
--    **既定は「使わない」（enabled = 0）。**既存の会社に、黙って通知を増やさない。
--    管理者が「期限通知の設定」で使うようにすると、そこから知らせ始める。
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO deadline_rule
    (source, label, module_id, lead_days, repeat_days, notify_admins, notify_assignee, enabled, sort_order, updated_at) VALUES
 ('payable_due',        '買掛の支払期日', 'purchase', 5, 0, 1, 1, 0, 80,
  strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('purchase_order_due', '発注の納期',     'purchase', 3, 0, 1, 1, 0, 85,
  strftime('%Y-%m-%dT%H:%M:%SZ','now')),
 ('schedule_event',     '予定の期限',     'schedule', 3, 0, 0, 1, 0, 90,
  strftime('%Y-%m-%dT%H:%M:%SZ','now'));
