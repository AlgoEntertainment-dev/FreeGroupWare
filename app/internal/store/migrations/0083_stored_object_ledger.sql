-- gyomu:change=compatible
-- =============================================================================
-- 0083: 置いたものは書き換えない（Object Storage のオブジェクトの台帳。docs/adr/0061）
--
-- 背景
--   R2 には S3 の版管理（GetBucketVersioning・PutBucketVersioning）が無いため、版管理に頼らない。
--   代わりに「オブジェクトは中身で名前を付け、いちど置いたら書き換えない」形にする。
--     ・鍵は中身（SHA-256）から決める（tenants/<会社>/<種類>/cas/<2>/<2>/<SHA-256>）。鍵の意味が変わらない
--     ・同じ鍵に別の中身を置かない（置き換えは、新しいオブジェクトを置いて DB の参照を切り替えるだけ）
--     ・消すときは、すぐには消さず「削除予定」にする
--     ・あとの掃除で、DB のどの行も・どのバックアップの世代も使っていないことを確かめてから消す
--
-- この表
--   stored_object: 置き場のオブジェクト 1 つ（会社・鍵・SHA-256・大きさ・形式・作った日時・状態）。
--     state は active（使っている）・pending_delete（削除予定）・deleted（掃除で消した）。
--     バックアップの DB の写しにこの表が入るため、世代ごとに「鍵・大きさ・SHA-256・作った日時・状態」が残る。
--   stored_file（0040）は、いままでどおり「その記録が、いま指している鍵」を持つ（置き換えでは storage_key だけが変わる）。
--     この表は stored_file を作り替えない（前の版のアプリは、この表を知らないまま今までどおり動く）。
-- =============================================================================

CREATE TABLE stored_object (
    tenant_id     TEXT    NOT NULL,
    -- 置き場の鍵（中身から決まる。いちど置いたら、この鍵の中身は変わらない）
    object_key    TEXT    NOT NULL,
    sha256        TEXT    NOT NULL,
    size_bytes    INTEGER NOT NULL CHECK (size_bytes >= 0),
    content_type  TEXT    NOT NULL DEFAULT 'application/octet-stream',
    -- 置き場に置いた日時（この鍵のオブジェクトが生まれた日時）
    created_at    TEXT    NOT NULL,
    -- active・pending_delete（削除予定）・deleted（掃除で消した）
    state         TEXT    NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'pending_delete', 'deleted')),
    -- 削除予定にした日時と、いちばん早く消してよい日時（バックアップの世代が残っている間は、これを過ぎても消さない）
    pending_since TEXT,
    delete_after  TEXT,
    -- 掃除で実際に消した日時
    deleted_at    TEXT,
    PRIMARY KEY (tenant_id, object_key)
);

-- 掃除（削除予定のうち、消してよい日時を過ぎたもの）を引く
CREATE INDEX ix_stored_object_sweep ON stored_object(tenant_id, state, delete_after);
-- 同じ中身のオブジェクトを引く（置き換え・重複の確かめ）
CREATE INDEX ix_stored_object_sha ON stored_object(tenant_id, sha256);
