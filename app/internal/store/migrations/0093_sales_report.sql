-- gyomu:change=transforming
-- =============================================================================
-- 0093: 営業日報
--
-- 背景（2026-09-25 に持ち主が決めた）
--   顧客ごとの活動記録（customer_activity）はすでにある。だが「今日 1 日、だれが
--   何をして、次に何をするか」をまとめて出す形と、上長が見てコメントする形が無い。
--
-- **二重入力にしない**
--   日報の明細のうち、顧客に紐づくものは customer_activity を**実体として作る**。
--   日報から入れた活動は顧客の画面にも出るし、顧客の画面から入れた活動は日報に
--   取り込める。同じことを 2 か所へ書かせない。
--   - sales_report_entry.customer_activity_id … 明細 → 活動記録
--   - customer_activity.report_entry_id        … 活動記録 → 明細（→ 日報）
--   どちらも 1 対 1（UNIQUE）。
--
--   顧客に紐づかない活動（社内の打ち合わせ・移動・展示会など）も日報には書けるので、
--   明細の customer_id は NULL を許す。そのときは活動記録を作らない。
--
-- **提出後の修正は履歴を残す**
--   提出したあとに書き換えたときは、書き換える前の姿を sales_report_history に
--   丸ごと残す（だれが・いつ・なぜ）。**他人の日報は、本人でなければ書き換えない**
--   （権限の判定はアプリ側。ここでは記録の形だけを用意する）。
--
-- 今回やらないこと（持ち主の指示）
--   営業パイプライン・売上予測・見込客の育成。日々の報告と次の対応まで。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 日報（1 人・1 日に 1 つ）
-- -----------------------------------------------------------------------------
CREATE TABLE sales_report (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 報告の日（YYYY-MM-DD）
    report_date   TEXT    NOT NULL,
    -- 担当者（社員）。だれの日報か
    employee_id   INTEGER NOT NULL REFERENCES employee(id),
    -- 出したときの部署（あとで異動しても、当時の部署で見えるように控える）
    department_id INTEGER REFERENCES department(id),
    -- draft: 下書き / submitted: 提出した / reviewed: 上長が確認した / returned: 差し戻された
    status        TEXT    NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft','submitted','reviewed','returned')),
    -- その日の所感・まとめ（明細とは別。空でもよい）
    summary       TEXT    NOT NULL DEFAULT '',
    submitted_at  TEXT,
    -- 上長の確認
    reviewed_by     INTEGER REFERENCES app_user(id),
    reviewed_at     TEXT,
    review_comment  TEXT   NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);

-- **1 人 1 日に 1 つ**（消したものは数えない）
CREATE UNIQUE INDEX ux_sales_report_day
    ON sales_report(employee_id, report_date) WHERE deleted_at IS NULL;
CREATE INDEX ix_sales_report_date   ON sales_report(report_date DESC, employee_id);
CREATE INDEX ix_sales_report_status ON sales_report(status, report_date DESC);
CREATE INDEX ix_sales_report_dept   ON sales_report(department_id, report_date DESC);

-- -----------------------------------------------------------------------------
-- 2) 日報の明細（1 件の訪問・連絡）
-- -----------------------------------------------------------------------------
CREATE TABLE sales_report_entry (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    report_id    INTEGER NOT NULL REFERENCES sales_report(id) ON DELETE CASCADE,
    -- 相手の顧客。NULL は「顧客に紐づかない活動」（社内・移動・展示会など）
    customer_id  INTEGER REFERENCES customer(id),
    -- 相手の担当者（顧客の連絡先。選ばなくてもよい）
    contact_id   INTEGER REFERENCES customer_contact(id),
    -- 顧客を選ばないときの相手の名前（社名を手で書く場合など）
    contact_name TEXT    NOT NULL DEFAULT '',
    -- customer_activity.kind と同じ語をそのまま使う（画面の言い方をそろえるため）
    kind         TEXT    NOT NULL DEFAULT 'visit'
                         CHECK (kind IN ('visit','call','email','meeting','other')),
    -- 活動の内容（何をしたか）
    content      TEXT    NOT NULL,
    -- 結果（どうなったか）
    result       TEXT    NOT NULL DEFAULT '',
    -- 次の対応（何をするか）と、その予定日
    next_action     TEXT NOT NULL DEFAULT '',
    next_action_on  TEXT,
    -- 顧客に紐づく明細は、顧客の活動記録を実体として持つ（二重入力にしない）
    customer_activity_id INTEGER REFERENCES customer_activity(id),
    sort_order   INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
);
CREATE INDEX ix_sales_report_entry_report   ON sales_report_entry(report_id, sort_order);
CREATE INDEX ix_sales_report_entry_customer ON sales_report_entry(customer_id, id DESC);
-- 次の対応の予定日で追えるように（「今日やること」の一覧に使う）
CREATE INDEX ix_sales_report_entry_next     ON sales_report_entry(next_action_on)
    WHERE next_action_on IS NOT NULL;
-- 1 つの活動記録に紐づく明細は 1 つだけ
CREATE UNIQUE INDEX ux_sales_report_entry_activity
    ON sales_report_entry(customer_activity_id) WHERE customer_activity_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- 3) 活動記録 → 明細（逆向きにも辿れるように）
-- -----------------------------------------------------------------------------
ALTER TABLE customer_activity ADD COLUMN report_entry_id INTEGER REFERENCES sales_report_entry(id);
CREATE UNIQUE INDEX ux_customer_activity_entry
    ON customer_activity(report_entry_id) WHERE report_entry_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- 4) 提出したあとの書き換えの記録（**消さない・書き換えない**）
-- -----------------------------------------------------------------------------
CREATE TABLE sales_report_history (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    report_id  INTEGER NOT NULL REFERENCES sales_report(id),
    -- 何をしたか: submit（提出）・revise（提出後の書き換え）・review（確認）・
    --             return（差し戻し）・reopen（差し戻しから下書きへ）
    action     TEXT    NOT NULL
                       CHECK (action IN ('submit','revise','review','return','reopen')),
    -- なぜ（書き換えのときは必須にする。アプリ側で確かめる）
    reason     TEXT    NOT NULL DEFAULT '',
    -- 書き換える**前**の姿（JSON。日報と明細をまとめたもの）
    before_json TEXT   NOT NULL DEFAULT '',
    acted_at   TEXT    NOT NULL,
    acted_by   INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_sales_report_history ON sales_report_history(report_id, id DESC);

CREATE TRIGGER sales_report_history_no_update BEFORE UPDATE ON sales_report_history
BEGIN
    SELECT RAISE(ABORT, 'sales_report_history is append-only');
END;
CREATE TRIGGER sales_report_history_no_delete BEFORE DELETE ON sales_report_history
BEGIN
    SELECT RAISE(ABORT, 'sales_report_history is append-only');
END;
