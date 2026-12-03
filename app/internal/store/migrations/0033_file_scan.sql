-- =============================================================================
-- 0033 受け取るファイルの検査の記録（docs/adr/0031）
--
--   * file_scan: 受け取ったファイル 1 つごとの検査の結果（安全・ウイルスを検出・形式で拒否・検査器を使えない・時間切れ・検査の失敗）。
--     ファイルの中身は残さない（名前・大きさ・SHA-256・判定・検査器・エンジンと定義の版・理由・操作した人だけ）。
--     追記だけ: 消せない。変えられるのは、登録した先（target_type・target_id）を、まだ無い行に 1 回だけ書き足すことだけ
--   * attachment に、中身を確かめた実際の形式（format）を足す（これまでの行は空のまま）
-- =============================================================================

CREATE TABLE file_scan (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    -- ファイル ID（受け取りごとのランダムな値。正式な保存名にも使う）
    file_id           TEXT    NOT NULL,
    -- 経路（attachment・document・document_version・restore）
    channel           TEXT    NOT NULL,
    -- 利用者のファイル名を整えたもの（表示だけ。パスには使わない）
    file_name         TEXT    NOT NULL DEFAULT '',
    ext               TEXT    NOT NULL DEFAULT '',
    -- 中身を確かめた実際の形式（形式で断ったときは空）
    format            TEXT    NOT NULL DEFAULT '',
    size_bytes        INTEGER NOT NULL DEFAULT 0,
    sha256            TEXT    NOT NULL DEFAULT '',
    verdict           TEXT    NOT NULL CHECK (verdict IN ('clean', 'infected', 'rejected', 'unavailable', 'timeout', 'error')),
    -- 検査器の名前と、エンジン・定義の版（形式で断ったときは検査器を呼ばないため空）
    scanner           TEXT    NOT NULL DEFAULT '',
    engine_version    TEXT    NOT NULL DEFAULT '',
    signature_version TEXT    NOT NULL DEFAULT '',
    -- 見つかった脅威の名前（「、」区切り）と、受け付けなかった理由（管理者向け。内部の場所は入れない）
    threats           TEXT    NOT NULL DEFAULT '',
    reason            TEXT    NOT NULL DEFAULT '',
    scanned_at        TEXT    NOT NULL,
    duration_ms       INTEGER NOT NULL DEFAULT 0,
    -- 操作した人（消えたユーザーでも記録は残すため、参照の制約は付けない。audit_log と同じ）
    actor_user_id     INTEGER,
    actor_login_id    TEXT    NOT NULL DEFAULT '',
    ip                TEXT    NOT NULL DEFAULT '',
    request_id        TEXT    NOT NULL DEFAULT '',
    -- 登録した先（attachment・document_version と、その id。登録しなかったものは NULL）
    target_type       TEXT,
    target_id         INTEGER
);
CREATE INDEX ix_file_scan_scanned ON file_scan(scanned_at);
CREATE INDEX ix_file_scan_verdict ON file_scan(verdict, id);
CREATE INDEX ix_file_scan_target ON file_scan(target_type, target_id);

CREATE TRIGGER file_scan_no_delete BEFORE DELETE ON file_scan
BEGIN SELECT RAISE(ABORT, 'file_scan is append-only'); END;

-- 登録した先を、まだ無い行に 1 回だけ書き足せる。ほかの変更は断る
CREATE TRIGGER file_scan_no_update BEFORE UPDATE ON file_scan
WHEN OLD.target_id IS NOT NULL OR NEW.target_id IS NULL
  OR NEW.id IS NOT OLD.id OR NEW.file_id IS NOT OLD.file_id OR NEW.channel IS NOT OLD.channel
  OR NEW.file_name IS NOT OLD.file_name OR NEW.ext IS NOT OLD.ext OR NEW.format IS NOT OLD.format
  OR NEW.size_bytes IS NOT OLD.size_bytes OR NEW.sha256 IS NOT OLD.sha256 OR NEW.verdict IS NOT OLD.verdict
  OR NEW.scanner IS NOT OLD.scanner OR NEW.engine_version IS NOT OLD.engine_version
  OR NEW.signature_version IS NOT OLD.signature_version OR NEW.threats IS NOT OLD.threats OR NEW.reason IS NOT OLD.reason
  OR NEW.scanned_at IS NOT OLD.scanned_at OR NEW.duration_ms IS NOT OLD.duration_ms
  OR NEW.actor_user_id IS NOT OLD.actor_user_id OR NEW.actor_login_id IS NOT OLD.actor_login_id
  OR NEW.ip IS NOT OLD.ip OR NEW.request_id IS NOT OLD.request_id
BEGIN SELECT RAISE(ABORT, 'file_scan is append-only'); END;

ALTER TABLE attachment ADD COLUMN format TEXT NOT NULL DEFAULT '';
