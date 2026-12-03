-- gyomu:change=transforming
-- =============================================================================
-- 0065: 給与ソフト向け CSV（利用者の依頼 §12。docs/adr/0056）
--
-- 方針
--   * payroll_csv_template: 会社ごとの書き出しのひな型（列の並び・見出し・文字コード・区切り・時間の書き方）。
--     preset に値があるものは「公開仕様を確かめた」名前つきのひな型（いまは freee 人事労務の勤怠サマリー
--     「freee形式」だけ）。公開仕様を確かめられないソフトは、推測のひな型を入れず、
--     サンプル CSV の見出しの読み込み（origin = 'header_import'）で会社ごとに作る
--   * payroll_csv_column: ひな型の列。見出しの文字（相手のサンプルの 1 行目に合わせる）と、
--     このアプリのどの項目を出すか（item）を 1 対 1 で持つ。item が空の列はいつも空で出す
--   * payroll_export / payroll_export_row: 書き出しの履歴（追記だけ）。同じ締め期間の再出力で
--     中身が変わったか（締め直しがあったか）を、指紋と締めの回数で確かめる
--   * 締め済みの月だけを出す決まりは、アプリ（勤怠の PayrollMonths）で確かめる
--   * 変わり方: いまある表・列は変えないが、書き出しの履歴を追記だけにする trigger と、
--     ひな型の名前の一意の索引を足すため transforming（戻すには、更新の前のデータベースの写しに戻す。ADR-0048 §6）
-- =============================================================================

CREATE TABLE payroll_csv_template (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL,
    -- 名前つきのひな型のコード（公開仕様を確かめたものだけ。空なら会社独自）
    preset         TEXT    NOT NULL DEFAULT '',
    -- 出どころ: manual（画面で作った）/ header_import（サンプル CSV の見出しから作った）/ preset
    origin         TEXT    NOT NULL DEFAULT 'manual'
                           CHECK (origin IN ('manual','header_import','preset')),
    -- 文字コード: utf8 / utf8bom（Excel 向け）/ sjis（Shift_JIS）
    encoding       TEXT    NOT NULL DEFAULT 'utf8bom'
                           CHECK (encoding IN ('utf8','utf8bom','sjis')),
    -- 区切り: comma / tab / semicolon
    delimiter      TEXT    NOT NULL DEFAULT 'comma'
                           CHECK (delimiter IN ('comma','tab','semicolon')),
    -- 改行: crlf（Windows の給与ソフト向け）/ lf
    newline        TEXT    NOT NULL DEFAULT 'crlf' CHECK (newline IN ('crlf','lf')),
    -- 見出しの行を出すか
    header_row     INTEGER NOT NULL DEFAULT 1,
    -- 時間の書き方: hhmm（8:30）/ decimal（8.5）/ minutes（510）
    time_format    TEXT    NOT NULL DEFAULT 'hhmm'
                           CHECK (time_format IN ('hhmm','decimal','minutes')),
    -- 小数の桁（decimal のとき）
    decimal_places INTEGER NOT NULL DEFAULT 2 CHECK (decimal_places BETWEEN 0 AND 4),
    -- 日付の書き方: iso（2026-09-30）/ slash（2026/09/30）/ compact（20260930）
    date_format    TEXT    NOT NULL DEFAULT 'slash'
                           CHECK (date_format IN ('iso','slash','compact')),
    -- 対象年月の書き方: month_iso（2026-09）/ month_slash（2026/09）/ month_compact（202609）
    month_format   TEXT    NOT NULL DEFAULT 'month_slash'
                           CHECK (month_format IN ('month_iso','month_slash','month_compact')),
    -- 実績が無いときに空欄ではなく 0 を出すか（freee 形式は 0）
    zero_for_blank INTEGER NOT NULL DEFAULT 0,
    -- 日数の書き方: number（1 / 0.5）/ minutes は使わない
    day_decimals   INTEGER NOT NULL DEFAULT 1 CHECK (day_decimals BETWEEN 0 AND 3),
    note           TEXT    NOT NULL DEFAULT '',
    is_default     INTEGER NOT NULL DEFAULT 0,
    created_at     TEXT    NOT NULL,
    created_by     INTEGER REFERENCES app_user(id),
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER REFERENCES app_user(id),
    deleted_at     TEXT,
    version        INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_payroll_template_name ON payroll_csv_template(name) WHERE deleted_at IS NULL;
CREATE        INDEX ix_payroll_template_preset ON payroll_csv_template(preset);

CREATE TABLE payroll_csv_column (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    template_id INTEGER NOT NULL REFERENCES payroll_csv_template(id) ON DELETE CASCADE,
    position    INTEGER NOT NULL,
    -- 出す見出しの文字（給与ソフトのサンプル CSV の 1 行目に合わせる）
    header      TEXT    NOT NULL,
    -- このアプリの項目のコード（空 = いつも空で出す列）。値は app/internal/integrations の PayrollItems
    item        TEXT    NOT NULL DEFAULT '',
    -- この列だけの単位（空ならひな型の既定）: hhmm / decimal / minutes / hours / days
    unit        TEXT    NOT NULL DEFAULT ''
                        CHECK (unit IN ('','hhmm','decimal','minutes','hours','days')),
    -- item = 'fixed' のときに出す決まった値（相手のソフトが求める版の番号など）
    fixed_value TEXT    NOT NULL DEFAULT '',
    -- 相手のソフトで必須の列か（案内に使う）
    required    INTEGER NOT NULL DEFAULT 0,
    note        TEXT    NOT NULL DEFAULT '',
    UNIQUE (template_id, position)
);

-- 書き出しの履歴（追記だけ）
CREATE TABLE payroll_export (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    template_id    INTEGER REFERENCES payroll_csv_template(id),
    template_name  TEXT    NOT NULL DEFAULT '',
    preset         TEXT    NOT NULL DEFAULT '',
    -- 対象年月（勤怠の締めの期間のラベル。YYYY-MM）
    period         TEXT    NOT NULL,
    -- csv（ファイルで出した）/ api（給与ソフトへ送った）
    kind           TEXT    NOT NULL DEFAULT 'csv' CHECK (kind IN ('csv','api')),
    encoding       TEXT    NOT NULL DEFAULT '',
    delimiter      TEXT    NOT NULL DEFAULT '',
    row_count      INTEGER NOT NULL DEFAULT 0,
    -- 出す前の確認に出した合計（分）
    total_work_minutes INTEGER NOT NULL DEFAULT 0,
    total_over_minutes INTEGER NOT NULL DEFAULT 0,
    -- 出した中身の指紋（同じ締め期間の再出力で、中身が同じかを確かめる）
    content_sha256 TEXT    NOT NULL DEFAULT '',
    file_name      TEXT    NOT NULL DEFAULT '',
    byte_size      INTEGER NOT NULL DEFAULT 0,
    -- 再出力のとき、前の書き出し
    reexport_of    INTEGER REFERENCES payroll_export(id),
    -- 前の書き出しと中身が変わっていたか（締め直しがあった）
    changed        INTEGER NOT NULL DEFAULT 0,
    note           TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    created_by     INTEGER REFERENCES app_user(id)
);
CREATE INDEX ix_payroll_export_period ON payroll_export(period, created_at);

CREATE TRIGGER payroll_export_no_update BEFORE UPDATE ON payroll_export
BEGIN
    SELECT RAISE(ABORT, 'payroll_export is append-only');
END;
CREATE TRIGGER payroll_export_no_delete BEFORE DELETE ON payroll_export
BEGIN
    SELECT RAISE(ABORT, 'payroll_export is append-only');
END;

CREATE TABLE payroll_export_row (
    export_id   INTEGER NOT NULL REFERENCES payroll_export(id),
    employee_id INTEGER NOT NULL REFERENCES employee(id),
    employee_no TEXT    NOT NULL DEFAULT '',
    -- 書き出した時点の締めの回数と締めた日時（締め直しの検出に使う）
    close_count INTEGER NOT NULL DEFAULT 0,
    closed_at   TEXT    NOT NULL DEFAULT '',
    row_sha256  TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (export_id, employee_id)
);
CREATE INDEX ix_payroll_export_row_emp ON payroll_export_row(employee_id);

CREATE TRIGGER payroll_export_row_no_update BEFORE UPDATE ON payroll_export_row
BEGIN
    SELECT RAISE(ABORT, 'payroll_export_row is append-only');
END;
CREATE TRIGGER payroll_export_row_no_delete BEFORE DELETE ON payroll_export_row
BEGIN
    SELECT RAISE(ABORT, 'payroll_export_row is append-only');
END;
