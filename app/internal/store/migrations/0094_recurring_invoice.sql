-- gyomu:change=transforming
-- =============================================================================
-- 0094: 定期請求（保守契約・顧問料など、毎月同じ請求）
--
-- 背景（2026-09-25 に持ち主が決めた）
--   毎月同じ請求書を手で作り直している業種がある（保守・顧問・リース・家賃）。
--
-- **別の請求書を作らない**
--   生成するのは、いまの invoice / invoice_line そのもの。採番・税の計算・承認・
--   取消は既存の仕組みをそのまま通す。ここが持つのは「何を・いつ・いくらで出すか」
--   という**ひな型**と、「どの期間ぶんを出したか」という**控え**だけ。
--
-- **同じ期間ぶんを二重に作らない**
--   recurring_invoice_run に (recurring_id, period_key) の UNIQUE を置く。
--   再起動・やり直し・同時実行・会社の引っ越しのどれでも、先に行を取った側だけが
--   請求書を作る。行の作成と請求書の作成は**同じ取引**で行う。
--
-- **発行済みの請求書は、ひな型を直しても書き換えない**
--   請求書は作った時点で独立した記録になる。ひな型の変更は、次に作るぶんから効く。
--   将来ぶんの契約変更は「版（revision）」で持ち、effective_from の月から使う。
--
-- **月末と、その日が無い月**
--   issue_day = 31 は「月末」の意味。ほかの日で、その月に日が無いとき
--   （例: 2 月 30 日）は day_policy で決める:
--     last_day … その月の末日にする（既定）
--     skip     … その月は作らない
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 1) 定期請求のひな型
-- -----------------------------------------------------------------------------
CREATE TABLE recurring_invoice (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 画面に出す名前（「〇〇保守契約」など）
    title         TEXT    NOT NULL,
    customer_id   INTEGER NOT NULL REFERENCES customer(id),
    -- active: 動いている / paused: 一時停止 / ended: 終了
    status        TEXT    NOT NULL DEFAULT 'active'
                          CHECK (status IN ('active','paused','ended')),
    -- 周期。いまは月次だけ（interval_months か月ごと）
    cycle         TEXT    NOT NULL DEFAULT 'monthly' CHECK (cycle IN ('monthly')),
    interval_months INTEGER NOT NULL DEFAULT 1 CHECK (interval_months BETWEEN 1 AND 12),
    -- いつから・いつまで（YYYY-MM-DD。end_on が NULL なら終わりなし）
    start_on      TEXT    NOT NULL,
    end_on        TEXT,
    -- 発行日（1〜31。31 は月末）
    issue_day     INTEGER NOT NULL DEFAULT 31 CHECK (issue_day BETWEEN 1 AND 31),
    -- 指定した日が無い月の扱い
    day_policy    TEXT    NOT NULL DEFAULT 'last_day' CHECK (day_policy IN ('last_day','skip')),
    -- 支払期日: 発行日から何か月後の何日か（顧客の既定と別に決められる）
    due_month_offset INTEGER NOT NULL DEFAULT 1 CHECK (due_month_offset BETWEEN 0 AND 6),
    due_day       INTEGER NOT NULL DEFAULT 31 CHECK (due_day BETWEEN 1 AND 31),
    -- 請求書に載せる備考
    note          TEXT    NOT NULL DEFAULT '',
    -- 次に作る予定の発行日（画面に出す。作るたびに進める）
    next_issue_on TEXT,
    -- 一時停止・終了の記録
    paused_at     TEXT,
    ended_at      TEXT,
    created_at    TEXT    NOT NULL,
    created_by    INTEGER,
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER,
    deleted_at    TEXT,
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX ix_recurring_customer ON recurring_invoice(customer_id, id DESC);
CREATE INDEX ix_recurring_next     ON recurring_invoice(status, next_issue_on)
    WHERE deleted_at IS NULL;

-- -----------------------------------------------------------------------------
-- 2) 版（将来ぶんの契約変更）
--    effective_from の月から、この版の明細を使う。過去に作った請求書は触らない。
-- -----------------------------------------------------------------------------
CREATE TABLE recurring_invoice_revision (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    recurring_id   INTEGER NOT NULL REFERENCES recurring_invoice(id) ON DELETE CASCADE,
    -- この版を使い始める月（YYYY-MM-01 の形で持つ）
    effective_from TEXT    NOT NULL,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER
);
CREATE UNIQUE INDEX ux_recurring_revision
    ON recurring_invoice_revision(recurring_id, effective_from);

-- -----------------------------------------------------------------------------
-- 3) 明細（版ごと）。invoice_line と同じ持ち方にそろえる
-- -----------------------------------------------------------------------------
CREATE TABLE recurring_invoice_line (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    revision_id  INTEGER NOT NULL REFERENCES recurring_invoice_revision(id) ON DELETE CASCADE,
    line_no      INTEGER NOT NULL,
    -- invoice_line と同じ名前にそろえる（生成のときにすなおに写せる）
    item_name    TEXT    NOT NULL,
    spec         TEXT    NOT NULL DEFAULT '',
    -- 数量は 1/1000 単位（invoice_line と同じ）
    quantity_milli INTEGER NOT NULL DEFAULT 1000,
    unit         TEXT    NOT NULL DEFAULT '式',
    unit_price   INTEGER NOT NULL DEFAULT 0,
    -- 税率（百分率。0 / 8 / 10）。invoice_line に入るのはこれ
    tax_rate     INTEGER NOT NULL DEFAULT 10 CHECK (tax_rate IN (0,8,10)),
    -- 税区分。**税率と必ずつじつまを合わせる**（画面の言い方を揃えるためだけに持つ。
    -- 請求書の側はこれまでどおり税率だけを持ち、新しい概念を作らない）
    tax_category TEXT    NOT NULL DEFAULT 'standard'
                         CHECK (tax_category IN ('standard','reduced','exempt','free')),
    note         TEXT    NOT NULL DEFAULT '',
    sort_order   INTEGER NOT NULL DEFAULT 0,
    CHECK ((tax_category = 'standard' AND tax_rate = 10)
        OR (tax_category = 'reduced'  AND tax_rate = 8)
        OR (tax_category IN ('exempt','free') AND tax_rate = 0))
);
CREATE UNIQUE INDEX ux_recurring_line_no ON recurring_invoice_line(revision_id, line_no);
CREATE INDEX ix_recurring_line ON recurring_invoice_line(revision_id, sort_order);

-- -----------------------------------------------------------------------------
-- 4) 作った控え（**二重に作らないための要**）
--
--    period_key は「どの期間ぶんか」（YYYY-MM）。
--    UNIQUE(recurring_id, period_key) があるので、同じ期間ぶんの行は 1 つしか作れない。
--    行を取ってから請求書を作るまでを 1 つの取引にするため、途中で落ちても
--    「行だけあって請求書が無い」状態にはならない。
-- -----------------------------------------------------------------------------
CREATE TABLE recurring_invoice_run (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    recurring_id INTEGER NOT NULL REFERENCES recurring_invoice(id),
    -- どの期間ぶんか（YYYY-MM）
    period_key   TEXT    NOT NULL,
    -- 使った版
    revision_id  INTEGER REFERENCES recurring_invoice_revision(id),
    -- 予定していた発行日
    issue_on     TEXT    NOT NULL,
    -- generated: 請求書を作った / skipped: 作らなかった（日が無い月・停止中・期間外）
    status       TEXT    NOT NULL CHECK (status IN ('generated','skipped')),
    -- 作った請求書（skipped なら NULL）
    invoice_id   INTEGER REFERENCES invoice(id),
    -- 作らなかった理由
    reason       TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL,
    created_by   INTEGER
);
CREATE UNIQUE INDEX ux_recurring_run ON recurring_invoice_run(recurring_id, period_key);
CREATE INDEX ix_recurring_run_invoice ON recurring_invoice_run(invoice_id)
    WHERE invoice_id IS NOT NULL;

-- 控えは書き換えない（作ったか・作らなかったかの事実）
CREATE TRIGGER recurring_invoice_run_no_update BEFORE UPDATE ON recurring_invoice_run
BEGIN
    SELECT RAISE(ABORT, 'recurring_invoice_run is append-only');
END;

-- -----------------------------------------------------------------------------
-- 5) 請求書から、どのひな型で作ったかを辿れるように
-- -----------------------------------------------------------------------------
ALTER TABLE invoice ADD COLUMN recurring_id INTEGER REFERENCES recurring_invoice(id);
CREATE INDEX ix_invoice_recurring ON invoice(recurring_id) WHERE recurring_id IS NOT NULL;
