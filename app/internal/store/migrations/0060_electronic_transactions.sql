-- gyomu:change=transforming
-- =============================================================================
-- 0060: 電子取引データの保存（電子帳簿保存法 7 条の電子取引。docs/adr/0053）
--
-- 方針
--   * electronic_transaction: 1 件の電子取引データ。取引年月日・取引金額・取引先・書類種別・受領／発行の区分を、
--     検索できる列として持つ（全文検索ではなく、専用の構造化検索。電帳規 2 条 6 項五）
--   * electronic_transaction_file: 元ファイルの版。追記だけ（UPDATE・DELETE は trigger で断る）。
--     差し替えても前の版は残り、理由が要る（黙って差し替えられない）
--   * electronic_transaction_link: 顧客・見積・受注・納品・請求・返還請求・入金との関連（追記と取り外しだけ）
--   * electronic_transaction_history: 訂正・削除の履歴。追記だけ（UPDATE・DELETE は trigger で断る）
--   * electronic_transaction_setting: 会社ごとの保存期間（既定 7 年。10 年も選べる）
--   * ファイルの実体は、共有資料と同じ置き場（shared-documents）に置き、stored_file の owner_kind = 'etrans_file'
--     で記録する（バックアップ・Local⇄Cloud 移行・使用量・完全削除は、既存の仕組みにそのまま乗る。docs/adr/0043）
--   * 変わり方: いまある表・列は変えないが、trigger と一意の索引を足すため transforming
--     （戻すには、更新の前のデータベースの写しに戻す）
-- =============================================================================

CREATE TABLE electronic_transaction (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 書類種別: 見積書・注文書・契約書・納品書・請求書・領収書・支払通知・取引データ（EDI・Web）・その他
    doc_type       TEXT    NOT NULL CHECK (doc_type IN
                       ('quote','order','contract','delivery','invoice','receipt','statement','data','other')),
    -- 受領・発行の区分: received（受け取った）/ issued（出した）
    direction      TEXT    NOT NULL CHECK (direction IN ('received','issued')),
    -- 取引年月日（YYYY-MM-DD）。検索と保存期間の起算に使う
    transacted_on  TEXT    NOT NULL,
    -- 取引金額（円。税込の総額。マイナスもあり得る＝返還・値引き）
    amount         INTEGER NOT NULL DEFAULT 0,
    -- 取引先（名前は必ず持つ。お客様の記録があれば customer_id でも結び付ける）
    counterparty   TEXT    NOT NULL,
    customer_id    INTEGER REFERENCES customer(id),
    -- 件名・備考（画面の見分け用。検索の要件の項目ではない）
    title          TEXT    NOT NULL DEFAULT '',
    note           TEXT    NOT NULL DEFAULT '',
    -- 取引先が付けた書類番号（相手の請求書番号など）。関連帳票番号の検索に使う
    doc_no         TEXT    NOT NULL DEFAULT '',
    -- 担当部署（見られる範囲。空なら全社共通）
    department_id  INTEGER REFERENCES department(id),
    -- いまの版（electronic_transaction_file.version_no のいちばん大きいもの）
    current_version INTEGER NOT NULL DEFAULT 0,
    -- 保存期間の満了日（YYYY-MM-DD。登録のときに、会社の設定の年数と取引年月日から決める）
    retention_until TEXT   NOT NULL,
    registered_at  TEXT    NOT NULL,
    registered_by  INTEGER,
    created_at     TEXT    NOT NULL,
    created_by     INTEGER,
    updated_at     TEXT    NOT NULL,
    updated_by     INTEGER,
    -- 論理削除（ごみ箱。docs/adr/0042）。理由は履歴に残す
    deleted_at     TEXT,
    deleted_by     INTEGER,
    version        INTEGER NOT NULL DEFAULT 1
);

-- 検索の要件（電帳規 2 条 6 項五）のための索引。取引年月日・取引金額・取引先を、範囲と組合せで引けるようにする
CREATE INDEX ix_etrans_date        ON electronic_transaction(transacted_on, id);
CREATE INDEX ix_etrans_amount      ON electronic_transaction(amount, id);
CREATE INDEX ix_etrans_party       ON electronic_transaction(counterparty, transacted_on);
CREATE INDEX ix_etrans_customer    ON electronic_transaction(customer_id, transacted_on);
CREATE INDEX ix_etrans_type        ON electronic_transaction(doc_type, direction, transacted_on);
CREATE INDEX ix_etrans_docno       ON electronic_transaction(doc_no);
CREATE INDEX ix_etrans_dept        ON electronic_transaction(department_id, transacted_on);
CREATE INDEX ix_etrans_retention   ON electronic_transaction(retention_until);
CREATE INDEX ix_etrans_deleted     ON electronic_transaction(deleted_at);

-- -----------------------------------------------------------------------------
-- 元ファイルの版（追記だけ。差し替えても前の版は残る）
-- -----------------------------------------------------------------------------
CREATE TABLE electronic_transaction_file (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    etrans_id     INTEGER NOT NULL REFERENCES electronic_transaction(id),
    version_no    INTEGER NOT NULL,
    -- 置き場の保存名（shared-documents の中の {年月}/{ファイル ID}{拡張子}）。置き場の鍵は画面・API に出さない
    stored_name   TEXT    NOT NULL,
    original_name TEXT    NOT NULL,
    content_type  TEXT    NOT NULL DEFAULT 'application/octet-stream',
    size_bytes    INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    -- ファイルのハッシュ（SHA-256。税務調査用の一括出力にも書き出す）
    sha256        TEXT    NOT NULL,
    -- マルウェア検査の記録（file_scan.id）。検査を通っていないファイルは登録しない（docs/adr/0031）
    scan_id       INTEGER,
    -- 差し替えの理由（第 1 版は空。第 2 版からは必ず入る。アプリと下の trigger の両方で確かめる）
    reason        TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_by    INTEGER
);
CREATE UNIQUE INDEX ux_etrans_file_version ON electronic_transaction_file(etrans_id, version_no);
CREATE        INDEX ix_etrans_file_stored  ON electronic_transaction_file(stored_name);
CREATE        INDEX ix_etrans_file_sha     ON electronic_transaction_file(sha256);

-- 版は書き換えられない（保存したあとに黙って差し替えられないようにする。電帳規 4 条 1 項三）
CREATE TRIGGER etrans_file_no_update BEFORE UPDATE ON electronic_transaction_file
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_file_is_append_only');
END;

-- 消せるのは、ごみ箱の完全削除の取引の中だけ（その記録が purging のとき）。ふだんの経路では消せない
CREATE TRIGGER etrans_file_no_delete BEFORE DELETE ON electronic_transaction_file
WHEN NOT EXISTS (SELECT 1 FROM trash_item WHERE kind = 'electronic_transaction'
                 AND record_id = OLD.etrans_id AND state = 'purging')
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_file_is_append_only');
END;

-- 第 2 版から先は、理由が要る（黙って差し替えさせない）
CREATE TRIGGER etrans_file_reason_required BEFORE INSERT ON electronic_transaction_file
WHEN NEW.version_no > 1 AND TRIM(NEW.reason) = ''
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_replace_needs_reason');
END;

-- 検査を通っていないファイル（検査の記録が無い）は登録させない（docs/adr/0031）
CREATE TRIGGER etrans_file_scan_required BEFORE INSERT ON electronic_transaction_file
WHEN NEW.scan_id IS NULL
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_file_needs_scan');
END;

-- -----------------------------------------------------------------------------
-- 関連する顧客・見積・受注・納品・請求・返還請求・入金
-- -----------------------------------------------------------------------------
CREATE TABLE electronic_transaction_link (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    etrans_id  INTEGER NOT NULL REFERENCES electronic_transaction(id),
    -- 相手の種類。customer / quote / sales_order / delivery / invoice / credit_note / payment
    doc_type   TEXT    NOT NULL CHECK (doc_type IN
                   ('customer','quote','sales_order','delivery','invoice','credit_note','payment')),
    doc_id     INTEGER NOT NULL,
    -- そのときの番号（画面に出す。相手の番号が変わっても、ここは当時のまま）
    doc_no     TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL,
    created_by INTEGER
);
CREATE UNIQUE INDEX ux_etrans_link ON electronic_transaction_link(etrans_id, doc_type, doc_id);
CREATE        INDEX ix_etrans_link_doc ON electronic_transaction_link(doc_type, doc_id);
CREATE        INDEX ix_etrans_link_no  ON electronic_transaction_link(doc_no);

-- -----------------------------------------------------------------------------
-- 訂正・削除の履歴（追記だけ）
-- -----------------------------------------------------------------------------
CREATE TABLE electronic_transaction_history (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    etrans_id  INTEGER NOT NULL REFERENCES electronic_transaction(id),
    -- register（登録）/ correct（項目の訂正）/ replace（ファイルの差し替え）/ link（関連の追加）/
    -- unlink（関連の取り外し）/ delete（削除）/ restore（ごみ箱から戻した）/ export（税務調査用の出力）
    action     TEXT    NOT NULL CHECK (action IN
                   ('register','correct','replace','link','unlink','delete','restore','export')),
    reason     TEXT    NOT NULL DEFAULT '',
    -- 変えた項目の前後（JSON）。秘密情報は入れない
    changes    TEXT    NOT NULL DEFAULT '{}',
    created_at TEXT    NOT NULL,
    created_by INTEGER,
    -- 記録した人のログイン ID（ユーザーを消しても、だれが行ったか分かるように）
    created_by_login TEXT NOT NULL DEFAULT ''
);
CREATE INDEX ix_etrans_history ON electronic_transaction_history(etrans_id, id);

CREATE TRIGGER etrans_history_no_update BEFORE UPDATE ON electronic_transaction_history
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_history_is_append_only');
END;

CREATE TRIGGER etrans_history_no_delete BEFORE DELETE ON electronic_transaction_history
WHEN NOT EXISTS (SELECT 1 FROM trash_item WHERE kind = 'electronic_transaction'
                 AND record_id = OLD.etrans_id AND state = 'purging')
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_history_is_append_only');
END;

-- -----------------------------------------------------------------------------
-- 会社ごとの設定（保存期間）
-- -----------------------------------------------------------------------------
CREATE TABLE electronic_transaction_setting (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    -- 保存期間の年数（7 年が既定。欠損金の繰越しがある年度などのために 10 年も選べる。
    -- 何年にするかは会社の税の状況で変わるため、画面とヘルプで「税理士に確かめてください」と案内する）
    retention_years INTEGER NOT NULL DEFAULT 7 CHECK (retention_years IN (7, 10)),
    updated_at      TEXT    NOT NULL,
    updated_by      INTEGER
);
INSERT INTO electronic_transaction_setting (id, retention_years, updated_at, updated_by)
VALUES (1, 7, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), NULL);

-- -----------------------------------------------------------------------------
-- 電子取引データそのものは、ふだんの経路では行を消せない（ごみ箱の完全削除の取引の中だけ）
-- -----------------------------------------------------------------------------
CREATE TRIGGER etrans_no_delete BEFORE DELETE ON electronic_transaction
WHEN NOT EXISTS (SELECT 1 FROM trash_item WHERE kind = 'electronic_transaction'
                 AND record_id = OLD.id AND state = 'purging')
BEGIN
    SELECT RAISE(ABORT, 'electronic_transaction_retained');
END;

-- -----------------------------------------------------------------------------
-- 権限の既定: 管理者の役割に、電子取引データの「見る・登録する・訂正する・削除する・税務調査用に出力する・設定を変える」を入れる
--   （範囲は全社。ほかの役割には入れない。必要なら管理者が役割・人ごとの設定で付ける）
-- -----------------------------------------------------------------------------
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'etrans.record:read' AS permission UNION ALL
    SELECT 'etrans.record:create'             UNION ALL
    SELECT 'etrans.record:correct'            UNION ALL
    SELECT 'etrans.record:delete'             UNION ALL
    SELECT 'etrans.audit:export'              UNION ALL
    SELECT 'etrans.setting:manage'
) p
WHERE r.code = 'admin';
