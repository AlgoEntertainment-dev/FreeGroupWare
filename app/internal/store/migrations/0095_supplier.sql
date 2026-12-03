-- gyomu:change=transforming
-- =============================================================================
-- 0095: 仕入先（買う側の取引先）
--
-- 背景（2026-09-25 に持ち主が決めた）
--   いまの取引先（customer）は**売る側の相手**しか持っていない。買う側の相手と、
--   その締日・支払条件を入れる場所が無い。
--
-- **なぜ customer に区分を足さず、別の表にするか**
--   - 売る側と買う側では、持つ項目が違う（入金予定日 ⇔ 支払条件・支払方法・
--     適格請求書発行事業者の登録番号）。同じ表に足すと、どちらでも使わない列が並ぶ
--   - 売上の範囲（salesscope・部署スコープ）は customer に掛かっている。仕入先を
--     同じ表に入れると、売上の範囲の判定に買う側の相手が混ざる
--   - 既存の customer を参照している表が多く（見積・受注・請求・クレーム…）、
--     区分を足すと「仕入先なのに見積が作れる」形が残る
--
-- **同じ会社が販売先と仕入先を兼ねる場合**
--   supplier.customer_id で結び付ける（NULL 可）。画面では「この仕入先は、販売先
--   〇〇と同じ会社です」と出し、行き来できるようにする。**情報は同期しない**
--   （締日も支払条件も売る側と買う側で別々に決まるため。片方を直してもう片方が
--   勝手に変わると、事故になる）。
-- =============================================================================

CREATE TABLE supplier (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    code                 TEXT    NOT NULL,
    name                 TEXT    NOT NULL,
    name_kana            TEXT    NOT NULL DEFAULT '',
    -- 法人 / 個人 / その他（customer と同じ語をそろえる）
    supplier_type        TEXT    NOT NULL DEFAULT 'corporate'
                                 CHECK (supplier_type IN ('corporate','individual','other')),
    postal_code          TEXT    NOT NULL DEFAULT '',
    address1             TEXT    NOT NULL DEFAULT '',
    address2             TEXT    NOT NULL DEFAULT '',
    phone                TEXT    NOT NULL DEFAULT '',
    fax                  TEXT    NOT NULL DEFAULT '',
    email                TEXT    NOT NULL DEFAULT '',
    -- 先方の担当部署
    contact_department   TEXT    NOT NULL DEFAULT '',
    -- 自社の担当者
    staff_employee_id    INTEGER REFERENCES employee(id),

    -- --- 支払条件 -------------------------------------------------------------
    -- 締日（31 = 月末）
    closing_day          INTEGER NOT NULL DEFAULT 31 CHECK (closing_day BETWEEN 1 AND 31),
    -- 支払日: 締め日から何か月後の何日か（31 = 月末）
    payment_month_offset INTEGER NOT NULL DEFAULT 1 CHECK (payment_month_offset BETWEEN 0 AND 6),
    payment_day          INTEGER NOT NULL DEFAULT 31 CHECK (payment_day BETWEEN 1 AND 31),
    -- 支払方法（振込・現金・手形・口座振替・その他）。**実行はしない。記録だけ**
    payment_method       TEXT    NOT NULL DEFAULT 'bank'
                                 CHECK (payment_method IN ('bank','cash','note','debit','other')),
    -- 適格請求書発行事業者の登録番号（T + 数字 13 桁。空でもよい）
    reg_no               TEXT    NOT NULL DEFAULT '',

    -- 同じ会社が販売先も兼ねるとき、その顧客（**情報は同期しない**）
    customer_id          INTEGER REFERENCES customer(id),

    note                 TEXT    NOT NULL DEFAULT '',
    is_active            INTEGER NOT NULL DEFAULT 1,
    created_at           TEXT    NOT NULL,
    created_by           INTEGER,
    updated_at           TEXT    NOT NULL,
    updated_by           INTEGER,
    deleted_at           TEXT,
    version              INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ux_supplier_code ON supplier(code) WHERE deleted_at IS NULL;
CREATE INDEX ix_supplier_name     ON supplier(name);
CREATE INDEX ix_supplier_kana     ON supplier(name_kana);
CREATE INDEX ix_supplier_active   ON supplier(is_active, name);
CREATE INDEX ix_supplier_customer ON supplier(customer_id) WHERE customer_id IS NOT NULL;

-- 先方の担当者
CREATE TABLE supplier_contact (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    supplier_id INTEGER NOT NULL REFERENCES supplier(id) ON DELETE CASCADE,
    name        TEXT    NOT NULL,
    name_kana   TEXT    NOT NULL DEFAULT '',
    title       TEXT    NOT NULL DEFAULT '',
    department  TEXT    NOT NULL DEFAULT '',
    phone       TEXT    NOT NULL DEFAULT '',
    email       TEXT    NOT NULL DEFAULT '',
    is_primary  INTEGER NOT NULL DEFAULT 0,
    note        TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    deleted_at  TEXT
);
CREATE INDEX ix_supplier_contact ON supplier_contact(supplier_id) WHERE deleted_at IS NULL;

-- 仕入先の番号（採番の決まり）
INSERT OR IGNORE INTO numbering_rule (code, name, prefix, digits, reset_period, current_period, next_seq, created_at, updated_at)
VALUES ('supplier', '仕入先番号', 'S-', 5, 'none', '', 1,
        strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now'));
