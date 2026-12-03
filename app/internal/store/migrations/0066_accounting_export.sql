-- gyomu:change=transforming
-- =============================================================================
-- 0066: 会計ソフト向けの仕訳候補と CSV（利用者の依頼 §14。docs/adr/0056）
--
-- 方針
--   * accounting_mapping: 会社ごとの対応表（このアプリの取引区分 → 借方・貸方の勘定科目・補助科目・
--     税区分・部門・取引先・摘要の規則）。**対応表が無い区分は、システムが勝手に決めない**。
--     対応の無い行は journal_line.unmapped = 1 として残し、承認も書き出しもさせない
--   * accounting_name_map: 部門・取引先・税区分の名前の対応（このアプリの部署・顧客 → 会計ソフト側の名前）
--   * journal_entry / journal_line: 仕訳の候補。売上（請求書）・入金・返還請求書・経費から作る。
--     link_key（連携 ID）で 1 つの元に 1 つの候補だけを作り、二重計上を防ぐ
--   * 状態: draft（候補）→ approved（確認して承認）→ exported（CSV で出した）/ sent（API で送った）。
--     取消・訂正は reversal（逆仕訳）の候補を作る（前の候補は消さない）
--   * accounting_csv_template / _column: 会計 CSV のひな型。preset は公開仕様を確かめたものだけ
--     （いまは freee 会計の仕訳インポート「汎用形式」だけ）
--   * 変わり方: いまある表・列は変えないが、二重計上を防ぐ link_key の一意の索引と、
--     書き出しの履歴を追記だけにする trigger を足すため transforming（ADR-0048 §6）
-- =============================================================================

CREATE TABLE accounting_mapping (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    -- このアプリの取引区分。app/internal/integrations の JournalSources と合わせる
    --   sales（売上・売掛金）/ payment（入金）/ credit_return（返品）/ credit_discount（値引き）/
    --   credit_rebate（割戻し）/ credit_other（その他の対価の返還）/ expense（経費）/ fee（手数料）
    source         TEXT    NOT NULL,
    -- 細目（税率「10」「8r」、入金の方法「transfer」、経費の科目「travel」など。空なら区分の既定）
    detail         TEXT    NOT NULL DEFAULT '',
    label          TEXT    NOT NULL DEFAULT '',
    debit_account  TEXT    NOT NULL DEFAULT '',
    debit_sub      TEXT    NOT NULL DEFAULT '',
    debit_tax      TEXT    NOT NULL DEFAULT '',
    credit_account TEXT    NOT NULL DEFAULT '',
    credit_sub     TEXT    NOT NULL DEFAULT '',
    credit_tax     TEXT    NOT NULL DEFAULT '',
    department     TEXT    NOT NULL DEFAULT '',
    partner        TEXT    NOT NULL DEFAULT '',
    -- 摘要の規則（差し込み: {取引先} {伝票番号} {日付} {件名} {品目} {区分}）
    memo_rule      TEXT    NOT NULL DEFAULT '',
    enabled        INTEGER NOT NULL DEFAULT 1,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER REFERENCES app_user(id),
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER REFERENCES app_user(id),
    version        INTEGER NOT NULL DEFAULT 1,
    UNIQUE (source, detail)
);

CREATE TABLE accounting_name_map (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    -- department（部署）/ partner（取引先）/ tax（税区分）
    kind        TEXT    NOT NULL CHECK (kind IN ('department','partner','tax')),
    -- このアプリ側のキー（部署・顧客は id の文字、税区分は「10」「8r」「0」など）
    local_key   TEXT    NOT NULL,
    local_name  TEXT    NOT NULL DEFAULT '',
    -- 会計ソフト側の名前・コード（無ければ空＝まだ決めていない）
    remote_name TEXT    NOT NULL DEFAULT '',
    remote_code TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    created_by  INTEGER REFERENCES app_user(id),
    updated_at  TEXT    NOT NULL,
    updated_by  INTEGER REFERENCES app_user(id),
    UNIQUE (kind, local_key)
);

CREATE TABLE journal_entry (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 元になった記録: invoice（請求書）/ payment（入金）/ credit_note（返還請求書）/ expense（経費）
    source_type   TEXT    NOT NULL CHECK (source_type IN ('invoice','payment','credit_note','expense')),
    source_id     INTEGER NOT NULL,
    source_no     TEXT    NOT NULL DEFAULT '',
    -- 連携 ID。1 つの元・1 つの役目につき 1 行だけ作る（二重計上を防ぐ鍵）
    link_key      TEXT    NOT NULL,
    -- main（本体）/ reversal（取消・訂正の逆仕訳）
    kind          TEXT    NOT NULL DEFAULT 'main' CHECK (kind IN ('main','reversal')),
    entry_date    TEXT    NOT NULL,
    department_id INTEGER REFERENCES department(id),
    customer_id   INTEGER REFERENCES customer(id),
    -- draft（候補）/ approved（承認済み）/ exported（CSV で出した）/ sent（API で送った）/
    -- failed（送信に失敗）/ cancelled（取り消した）
    status        TEXT    NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft','approved','exported','sent','failed','cancelled')),
    total         INTEGER NOT NULL DEFAULT 0,
    memo          TEXT    NOT NULL DEFAULT '',
    -- 対応表に無い科目・税区分があるか（1 なら、人が決めるまで承認・書き出しをさせない）
    unmapped      INTEGER NOT NULL DEFAULT 0,
    -- 相手側の ID（API で送ったあと）と、相手側で変わったことを見つけた印
    remote_system    TEXT NOT NULL DEFAULT '',
    remote_id        TEXT NOT NULL DEFAULT '',
    remote_synced_at TEXT,
    remote_changed   INTEGER NOT NULL DEFAULT 0,
    remote_note      TEXT NOT NULL DEFAULT '',
    -- 候補を作ったときの元の指紋（元が変われば作り直しを促す）
    source_sha256 TEXT    NOT NULL DEFAULT '',
    approved_at   TEXT,
    approved_by   INTEGER REFERENCES app_user(id),
    exported_at   TEXT,
    exported_by   INTEGER REFERENCES app_user(id),
    cancelled_at  TEXT,
    cancel_reason TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER REFERENCES app_user(id),
    updated_at    TEXT    NOT NULL,
    updated_by    INTEGER REFERENCES app_user(id),
    version       INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_journal_link   ON journal_entry(link_key);
CREATE        INDEX ix_journal_source ON journal_entry(source_type, source_id);
CREATE        INDEX ix_journal_status ON journal_entry(status, entry_date);
CREATE        INDEX ix_journal_dept   ON journal_entry(department_id);

CREATE TABLE journal_line (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    entry_id     INTEGER NOT NULL REFERENCES journal_entry(id) ON DELETE CASCADE,
    line_no      INTEGER NOT NULL,
    side         TEXT    NOT NULL CHECK (side IN ('debit','credit')),
    account      TEXT    NOT NULL DEFAULT '',
    sub_account  TEXT    NOT NULL DEFAULT '',
    tax_category TEXT    NOT NULL DEFAULT '',
    -- 税率（%。0・8・10）と、軽減税率かどうか
    tax_rate     INTEGER NOT NULL DEFAULT 0,
    reduced      INTEGER NOT NULL DEFAULT 0,
    -- 金額（税抜・税込の別は税区分で決まる。円）と、その行の消費税額
    amount       INTEGER NOT NULL DEFAULT 0,
    tax_amount   INTEGER NOT NULL DEFAULT 0,
    department   TEXT    NOT NULL DEFAULT '',
    partner      TEXT    NOT NULL DEFAULT '',
    memo         TEXT    NOT NULL DEFAULT '',
    -- 対応表に無い（勘定科目・税区分が決まっていない）行
    unmapped     INTEGER NOT NULL DEFAULT 0,
    -- 対応表のどの行から決めたか（画面の説明に使う）
    mapping_source TEXT  NOT NULL DEFAULT '',
    UNIQUE (entry_id, line_no)
);

-- 会計 CSV のひな型
CREATE TABLE accounting_csv_template (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL,
    preset         TEXT    NOT NULL DEFAULT '',
    origin         TEXT    NOT NULL DEFAULT 'manual'
                           CHECK (origin IN ('manual','header_import','preset')),
    encoding       TEXT    NOT NULL DEFAULT 'utf8bom'
                           CHECK (encoding IN ('utf8','utf8bom','sjis')),
    delimiter      TEXT    NOT NULL DEFAULT 'comma'
                           CHECK (delimiter IN ('comma','tab','semicolon')),
    newline        TEXT    NOT NULL DEFAULT 'crlf' CHECK (newline IN ('crlf','lf')),
    header_row     INTEGER NOT NULL DEFAULT 1,
    date_format    TEXT    NOT NULL DEFAULT 'slash'
                           CHECK (date_format IN ('iso','slash','compact')),
    -- 1 つの仕訳をどう書くか: pair（借方と貸方を 1 行に並べる）/ side（借方・貸方を別の行に書く）
    layout         TEXT    NOT NULL DEFAULT 'pair' CHECK (layout IN ('pair','side')),
    -- 行の先頭に付ける印（freee 会計の「[表題行]」「[明細行]」）。空なら付けない
    header_marker  TEXT    NOT NULL DEFAULT '',
    row_marker     TEXT    NOT NULL DEFAULT '',
    -- マイナスの書き方: minus（-1000）/ paren（(1000)）。既定は minus
    negative_style TEXT    NOT NULL DEFAULT 'minus' CHECK (negative_style IN ('minus','paren')),
    note           TEXT    NOT NULL DEFAULT '',
    is_default     INTEGER NOT NULL DEFAULT 0,
    created_at     TEXT    NOT NULL,
    created_by     INTEGER REFERENCES app_user(id),
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER REFERENCES app_user(id),
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_accounting_template_name ON accounting_csv_template(name) WHERE deleted_at IS NULL;

CREATE TABLE accounting_csv_column (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    template_id INTEGER NOT NULL REFERENCES accounting_csv_template(id) ON DELETE CASCADE,
    position    INTEGER NOT NULL,
    header      TEXT    NOT NULL,
    -- このアプリの項目のコード（空 = いつも空で出す列）
    item        TEXT    NOT NULL DEFAULT '',
    fixed_value TEXT    NOT NULL DEFAULT '',
    required    INTEGER NOT NULL DEFAULT 0,
    note        TEXT    NOT NULL DEFAULT '',
    UNIQUE (template_id, position)
);

-- 会計の書き出しの履歴（追記だけ）
CREATE TABLE accounting_export (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    template_id    INTEGER REFERENCES accounting_csv_template(id),
    template_name  TEXT    NOT NULL DEFAULT '',
    preset         TEXT    NOT NULL DEFAULT '',
    kind           TEXT    NOT NULL DEFAULT 'csv' CHECK (kind IN ('csv','api')),
    date_from      TEXT    NOT NULL DEFAULT '',
    date_to        TEXT    NOT NULL DEFAULT '',
    encoding       TEXT    NOT NULL DEFAULT '',
    delimiter      TEXT    NOT NULL DEFAULT '',
    entry_count    INTEGER NOT NULL DEFAULT 0,
    debit_total    INTEGER NOT NULL DEFAULT 0,
    credit_total   INTEGER NOT NULL DEFAULT 0,
    content_sha256 TEXT    NOT NULL DEFAULT '',
    file_name      TEXT    NOT NULL DEFAULT '',
    byte_size      INTEGER NOT NULL DEFAULT 0,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_accounting_export_date ON accounting_export(created_at);

CREATE TRIGGER accounting_export_no_update BEFORE UPDATE ON accounting_export
BEGIN
    SELECT RAISE(ABORT, 'accounting_export is append-only');
END;
CREATE TRIGGER accounting_export_no_delete BEFORE DELETE ON accounting_export
BEGIN
    SELECT RAISE(ABORT, 'accounting_export is append-only');
END;

CREATE TABLE accounting_export_entry (
    export_id INTEGER NOT NULL REFERENCES accounting_export(id),
    entry_id  INTEGER NOT NULL REFERENCES journal_entry(id),
    PRIMARY KEY (export_id, entry_id)
);
CREATE INDEX ix_accounting_export_entry ON accounting_export_entry(entry_id);
