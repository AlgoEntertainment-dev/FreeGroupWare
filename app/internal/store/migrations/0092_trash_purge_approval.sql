-- gyomu:change=compatible
-- =============================================================================
-- 0092: ごみ箱の完全削除に、承認を通せるようにする
--
-- 背景（2026-09-24 に持ち主が決めた）
--   ごみ箱は「誰が・いつ・なぜ消したか」を残し、決めた期間（既定 30 日）は戻せる。
--   だが**完全削除（戻せない削除）**は、権限を持つ人が押せば、その場で消えていた。
--   会社によっては「消すこと自体に、もう 1 人の目を通したい」。
--
-- 決めたこと
--   - 完全削除を、共通承認の対象（trash_purge）にする。**既定は無効**で、
--     会社が「承認の設定」で有効にできる（ほかの対象と同じ切り替え方）
--   - 有効な会社では、完全削除の指示が**その場で消さず、申請になる**。
--     承認が下りてから消す
--   - **毎日の自動の片付けは、承認の対象にしない。**戻せる期限を過ぎたものを
--     決まりどおり消す処理で、人がその場で決めた操作ではないため
--   - 差し戻し・却下・取り下げでは**消さない**
--
-- なぜ申請の記録を別の表に持つか
--   共通承認は「対象の種類 + 対象の番号」で 1 件を指す。完全削除は「何件かを
--   まとめて消す」操作なので、そのまとまりを指す番号が要る。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 承認の対象（会社ごとに切り替える。**既定は「承認は要らない」**）
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
VALUES ('trash_purge', 'core', 'ごみ箱からの完全削除',
        'ごみ箱のものを完全に削除する前に承認をもらう。承認されるまで消しません。戻せる期限を過ぎたものの毎日の片付けは、この承認の対象になりません',
        0, 90, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));

-- -----------------------------------------------------------------------------
-- 2) 完全削除の申請（1 件の申請＝1 回の「これを消したい」）
-- -----------------------------------------------------------------------------
CREATE TABLE trash_purge_request (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    -- draft（申請の前）/ pending（承認待ち）/ approved（承認された。まだ消していない）/
    -- purging（消している）/ purged（消し終わった）/ returned（差し戻された）/
    -- rejected（却下された）/ withdrawn（取り下げた）/ failed（消せなかった）
    status       TEXT    NOT NULL DEFAULT 'draft'
                 CHECK (status IN ('draft','pending','approved','purging','purged',
                                   'returned','rejected','withdrawn','failed')),
    -- 消す処理の番号（承認が下りてから使う。purge_job.id と同じ）
    job_id       TEXT    NOT NULL DEFAULT '',
    -- 申請した人と、その理由（**画面に出る。秘密は書かない**）
    requested_by INTEGER NOT NULL REFERENCES app_user(id),
    reason       TEXT    NOT NULL DEFAULT '',
    item_count   INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL,
    approved_at  TEXT,
    purged_at    TEXT,
    -- 消せなかったときの理由（人が読む言葉）
    error        TEXT    NOT NULL DEFAULT '',
    version      INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_trash_purge_request_status ON trash_purge_request(status, id);

-- -----------------------------------------------------------------------------
-- 3) 申請に入っているもの
-- -----------------------------------------------------------------------------
--   **ごみ箱の 1 件は、同時に 1 つの申請にしか入れない**（二重に申請して、
--   片方が承認されたあとにもう片方が承認される、を防ぐ）。
CREATE TABLE trash_purge_request_item (
    request_id    INTEGER NOT NULL REFERENCES trash_purge_request(id) ON DELETE CASCADE,
    trash_item_id INTEGER NOT NULL REFERENCES trash_item(id),
    -- 申請したときの見出し（消えたあとも、何を消したかが分かるように残す）
    kind          TEXT    NOT NULL DEFAULT '',
    label         TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (request_id, trash_item_id)
);
CREATE INDEX ix_trash_purge_request_item_trash ON trash_purge_request_item(trash_item_id);
