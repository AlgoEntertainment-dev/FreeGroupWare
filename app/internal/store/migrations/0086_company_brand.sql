-- gyomu:change=compatible
-- =============================================================================
-- 0086: 画面の左上に出すものを、会社ごとに選べるようにする（会社名か、会社のロゴ画像）
--
-- 決め
--   * company_brand は、会社情報（company）と同じく 1 行だけの表（company_id = 1）
--   * header_display は左上に出すもの。'name' = 登録した会社名・'logo' = 会社のロゴ画像。
--     既定は 'name'（これまでと同じ見え方。行が無いときも 'name' として扱う）
--   * ロゴ画像は、実体を業務データの置き場（共有資料と同じ場所。置いたファイルの記録 stored_file に載せる）に置き、
--     この表には保存名・中身を確かめた形式・Content-Type・利用者が付けたファイル名・大きさ・SHA-256 だけを持つ
--     （共有資料の版と同じ書き方。0031・0040）。画像を登録していないときは、保存名が空
--   * 会社情報（company）の列は増やさない。会社情報の保存（version の食い違いで断る仕組み）と、
--     左上の表示の変更・画像の差し替えが、互いの保存を断らないようにするため
--   * 画像が無い・読めないときに何を出すかは、画面とサーバーの決め（会社名へ戻し、会社名も空なら製品名へ戻す）。
--     この表には「戻した結果」は持たない
--   * 変わり方: 新しい表を足すだけ（compatible）
-- =============================================================================

CREATE TABLE company_brand (
    -- 会社情報（company）と同じ 1 行だけ
    company_id         INTEGER NOT NULL PRIMARY KEY REFERENCES company(id) CHECK (company_id = 1),
    -- 左上に出すもの: name = 会社名 / logo = 会社のロゴ画像
    header_display     TEXT    NOT NULL DEFAULT 'name' CHECK (header_display IN ('name', 'logo')),
    -- ロゴ画像の保存名（置き場の中の {年月}/{ファイル ID}{拡張子}）。登録していなければ空
    logo_stored_name   TEXT    NOT NULL DEFAULT '',
    -- 中身を確かめた実際の形式（png・jpeg）と、その Content-Type（利用者が送ってきた値は使わない）
    logo_format        TEXT    NOT NULL DEFAULT '',
    logo_content_type  TEXT    NOT NULL DEFAULT '',
    -- 利用者が付けたファイル名（画面に出すだけ。パスには使わない）
    logo_original_name TEXT    NOT NULL DEFAULT '',
    logo_size_bytes    INTEGER NOT NULL DEFAULT 0 CHECK (logo_size_bytes >= 0),
    -- 中身の SHA-256（差し替えたことが分かるよう、画面の画像の URL にも先頭だけを付ける）
    logo_sha256        TEXT    NOT NULL DEFAULT '',
    logo_updated_at    TEXT,
    logo_updated_by    INTEGER,
    updated_at         TEXT    NOT NULL,
    updated_by         INTEGER
);
