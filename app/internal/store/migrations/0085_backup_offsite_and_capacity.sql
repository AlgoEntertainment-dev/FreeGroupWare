-- gyomu:change=compatible
-- =============================================================================
-- 0085: 台の外のバックアップの控えと、会社ごとの置き場の使いみち（docs/adr/0062）
--
-- 背景
--   クラウド版のバックアップの世代は、その会社の置き場（…/app/backups/gyomu-store）にある。
--   これは業務のデータと同じ台・同じディスクなので、**台を丸ごと失うと、バックアップも一緒に失う**。
--   「別の台へ戻せます」と言うには、世代そのものが台の外にも無ければならない。
--   そこで、世代を台の外の控え（別のアカウント・別の提供者）へ毎日入れ、入れた世代と読み直した日を残す。
--
-- この表
--   backup_offsite_copy: 行き先ごとに、どの世代をいつ控えへ入れ、いつ読み直して確かめたか
--   backup_offsite_run:  控えへ入れる作業 1 回分（いつ始めていつ終わったか・入れた数・大きさ・問題）
--   backup_capacity_sample: 会社ごとの置き場の使いみちを、**3 つに分けて**測った記録
--       ・生きているファイル（live_*）        … 顧客の契約の容量は、これだけを数える
--       ・古い世代（generation_*）            … 提供元の原価（顧客の容量には数えない）
--       ・二つめの控え（second_copy_*）        … 提供元の原価（顧客の容量には数えない）
--     削除予定（pending_delete_*）は、顧客の容量からは外れるが、置き場にはまだ残る＝提供元が料金を払う分。
--
-- どれも新しい表で、いままでの表は変えない（前の版のアプリは、この表を知らないまま今までどおり動く）。
-- 控えの接続先・バケット・鍵（秘密）は、この表に書かない（提供元のサーバーの設定だけに置く）。
-- =============================================================================

CREATE TABLE backup_offsite_copy (
    tenant_id      TEXT    NOT NULL,
    -- 控えの名札（設定で決めた名前。接続先・バケット・鍵そのものは書かない）
    destination    TEXT    NOT NULL,
    -- 世代の名前（backup-YYYYMMDD-HHMMSS.gen）
    generation     TEXT    NOT NULL,
    -- 世代の内容の記録の SHA-256（控えのものと、この台のものが同じかを照らす）
    manifest_sha256 TEXT   NOT NULL DEFAULT '',
    -- 控えでこの世代が使う塊の大きさと数
    stored_bytes   INTEGER NOT NULL DEFAULT 0 CHECK (stored_bytes >= 0),
    ref_count      INTEGER NOT NULL DEFAULT 0 CHECK (ref_count >= 0),
    copied_at      TEXT    NOT NULL,
    -- 読み直して中身（SHA-256）を確かめた日時。**ここが空の世代を「戻せます」と言わない**
    verified_at    TEXT,
    PRIMARY KEY (tenant_id, destination, generation)
);

CREATE INDEX ix_backup_offsite_verify ON backup_offsite_copy(tenant_id, destination, verified_at);

CREATE TABLE backup_offsite_run (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id     TEXT    NOT NULL,
    destination   TEXT    NOT NULL,
    started_at    TEXT    NOT NULL,
    finished_at   TEXT,
    -- 入れ終えた世代の数・前から控えにあった世代の数・入れられなかった世代の数
    pushed        INTEGER NOT NULL DEFAULT 0,
    already_there INTEGER NOT NULL DEFAULT 0,
    failed        INTEGER NOT NULL DEFAULT 0,
    -- 新しく置いたものの数と大きさ
    put_objects   INTEGER NOT NULL DEFAULT 0,
    put_bytes     INTEGER NOT NULL DEFAULT 0,
    elapsed_ms    INTEGER NOT NULL DEFAULT 0,
    -- 問題（人が読む言葉。接続先・鍵・秘密は入れない）
    problem       TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX ix_backup_offsite_run_dest ON backup_offsite_run(tenant_id, destination, started_at);

CREATE TABLE backup_capacity_sample (
    tenant_id             TEXT    NOT NULL,
    measured_at           TEXT    NOT NULL,
    -- 1) 生きているファイル（顧客の契約の容量。これだけが顧客に見える数）
    live_bytes            INTEGER NOT NULL DEFAULT 0 CHECK (live_bytes >= 0),
    live_objects          INTEGER NOT NULL DEFAULT 0 CHECK (live_objects >= 0),
    -- 削除予定（顧客の容量からは外れたが、置き場にはまだ残る＝提供元が料金を払う）
    pending_delete_bytes   INTEGER NOT NULL DEFAULT 0 CHECK (pending_delete_bytes >= 0),
    pending_delete_objects INTEGER NOT NULL DEFAULT 0 CHECK (pending_delete_objects >= 0),
    -- 2) 古い世代（バックアップ。提供元の原価）
    generation_bytes      INTEGER NOT NULL DEFAULT 0 CHECK (generation_bytes >= 0),
    generation_count      INTEGER NOT NULL DEFAULT 0 CHECK (generation_count >= 0),
    -- 3) 二つめの控え（提供元の原価）。ファイルの実体の控えと、バックアップの世代の控えを分けて持つ
    second_copy_object_bytes INTEGER NOT NULL DEFAULT 0 CHECK (second_copy_object_bytes >= 0),
    second_copy_backup_bytes INTEGER NOT NULL DEFAULT 0 CHECK (second_copy_backup_bytes >= 0),
    -- 契約の容量（0 なら上限なし）。古い世代が容量の何割になったかの判断に使う
    quota_bytes           INTEGER NOT NULL DEFAULT 0 CHECK (quota_bytes >= 0),
    -- 1 日に入れ替わる割合（いちばん新しい世代から測った値。0.01 = 1%）と、その出どころ（observed・assumed）
    change_per_day        REAL    NOT NULL DEFAULT 0,
    change_source         TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (tenant_id, measured_at)
);

CREATE INDEX ix_backup_capacity_sample_at ON backup_capacity_sample(tenant_id, measured_at);
