-- gyomu:change=transforming
-- =============================================================================
-- 0087: 社内メールの種類に「転送」を足す（docs/adr/0039-internal-mail.md）
--   ・mail_message.kind の CHECK は 'new' / 'reply' / 'reply_all' の 3 つだけなので、'forward' を足すために表を作り直す
--   ・mail_message は mail_recipient・mail_box・mail_attachment から ON DELETE CASCADE で参照されている。
--     外部キーが有効なままで古い表を DROP すると、暗黙の DELETE で子の行まで消える。そこで、
--       1) 子の行を退避する  2) mail_message を作り直す  3) 退避した子の行を戻す
--     の順で行う（すべて 1 つの取引の中。途中で止まれば、何も変わらない）
--   ・送ったメールを守る trigger（0036）と、検索の積み込みの trigger（0041）は、作り直しのあいだだけ外し、
--     最後に同じものを作り直す（メールの中身は変わらないので、検索の索引は積み直さない）
--   ・変わり方: 表の作り直しがあるため transforming（戻すには、更新の前のデータベースの写しに戻す）
-- =============================================================================

-- 作り直しのあいだ、外部キーの確かめは取引の終わりまで待つ（入れ直す順で弾かれないようにする）
PRAGMA defer_foreign_keys = ON;

-- -----------------------------------------------------------------------------
-- 1) 作り直しのあいだ外す trigger（0036・0041 と同じものを、最後に作り直す）
-- -----------------------------------------------------------------------------
DROP TRIGGER IF EXISTS mail_message_sent_no_update;
DROP TRIGGER IF EXISTS mail_message_sent_no_delete;
DROP TRIGGER IF EXISTS mail_recipient_sent_no_insert;
DROP TRIGGER IF EXISTS mail_recipient_sent_no_update;
DROP TRIGGER IF EXISTS mail_recipient_sent_no_delete;
DROP TRIGGER IF EXISTS mail_attachment_draft_only;
DROP TRIGGER IF EXISTS mail_attachment_no_update;
DROP TRIGGER IF EXISTS mail_attachment_sent_no_delete;
DROP TRIGGER IF EXISTS search_q_mail_message_i;
DROP TRIGGER IF EXISTS search_q_mail_message_u;
DROP TRIGGER IF EXISTS search_q_mail_message_d;
DROP TRIGGER IF EXISTS search_q_mail_recipient_i;
DROP TRIGGER IF EXISTS search_q_mail_recipient_u;
DROP TRIGGER IF EXISTS search_q_mail_recipient_d;
DROP TRIGGER IF EXISTS search_q_mail_attachment_i;
DROP TRIGGER IF EXISTS search_q_mail_attachment_d;

-- -----------------------------------------------------------------------------
-- 2) 子の行を退避する（古い mail_message を消すと、ON DELETE CASCADE で消えるため）
-- -----------------------------------------------------------------------------
CREATE TABLE mail_recipient_keep_0087 AS
SELECT message_id, user_id, sort_order FROM mail_recipient;

CREATE TABLE mail_box_keep_0087 AS
SELECT id, message_id, user_id, role, sent_at, is_unread, first_read_at, trashed_at, purged_at FROM mail_box;

CREATE TABLE mail_attachment_keep_0087 AS
SELECT id, message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, scan_id, added_by, created_at
FROM mail_attachment;

-- -----------------------------------------------------------------------------
-- 3) 種類に 'forward' を足した mail_message を作り、中身を移す（0036 と同じ列・既定・CHECK。kind だけを広げる）
-- -----------------------------------------------------------------------------
CREATE TABLE mail_message_new (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 差出人（app_user.id）
    sender_id        INTEGER NOT NULL,
    status           TEXT    NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'sent')),
    -- 種類（新しいメール・返信・全員に返信・転送）
    kind             TEXT    NOT NULL DEFAULT 'new' CHECK (kind IN ('new', 'reply', 'reply_all', 'forward')),
    subject          TEXT    NOT NULL DEFAULT '',
    body             TEXT    NOT NULL DEFAULT '',
    -- スレッド（最初のメールの ID。外部キーにしない）
    thread_id        INTEGER,
    -- 返信先・転送の元（元のメールの実体を消したら NULL になる）
    parent_id        INTEGER REFERENCES mail_message_new(id) ON DELETE SET NULL,
    -- 全員宛て（送る時点の「送れる人全員（自分を除く）」を宛先にする）
    to_all           INTEGER NOT NULL DEFAULT 0 CHECK (to_all IN (0, 1)),
    recipient_count  INTEGER NOT NULL DEFAULT 0,
    attachment_count INTEGER NOT NULL DEFAULT 0,
    attachment_bytes INTEGER NOT NULL DEFAULT 0,
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL,
    sent_at          TEXT,
    -- 実体を消している途中（毎日の片付け・会社全体からの完全削除だけが、同じ取引の中で立てる）
    purging          INTEGER NOT NULL DEFAULT 0 CHECK (purging IN (0, 1)),
    -- 下書きの食い違いを見つける版（楽観ロック）。送信は「下書きで、この版のとき」だけ
    version          INTEGER NOT NULL DEFAULT 1
);

INSERT INTO mail_message_new
    (id, sender_id, status, kind, subject, body, thread_id, parent_id, to_all, recipient_count,
     attachment_count, attachment_bytes, created_at, updated_at, sent_at, purging, version)
SELECT id, sender_id, status, kind, subject, body, thread_id, parent_id, to_all, recipient_count,
       attachment_count, attachment_bytes, created_at, updated_at, sent_at, purging, version
FROM mail_message ORDER BY id;

DROP TABLE mail_message;
ALTER TABLE mail_message_new RENAME TO mail_message;

CREATE INDEX ix_mail_message_drafts ON mail_message(sender_id, status, updated_at);
CREATE INDEX ix_mail_message_thread ON mail_message(thread_id);
CREATE INDEX ix_mail_message_parent ON mail_message(parent_id);
CREATE INDEX ix_mail_message_sent ON mail_message(status, sent_at);

-- -----------------------------------------------------------------------------
-- 4) 退避した子の行を戻す（並び・ID はそのまま）
-- -----------------------------------------------------------------------------
INSERT INTO mail_recipient (message_id, user_id, sort_order)
SELECT message_id, user_id, sort_order FROM mail_recipient_keep_0087;

INSERT INTO mail_box (id, message_id, user_id, role, sent_at, is_unread, first_read_at, trashed_at, purged_at)
SELECT id, message_id, user_id, role, sent_at, is_unread, first_read_at, trashed_at, purged_at FROM mail_box_keep_0087;

INSERT INTO mail_attachment
    (id, message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, scan_id, added_by, created_at)
SELECT id, message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, scan_id, added_by, created_at
FROM mail_attachment_keep_0087;

DROP TABLE mail_recipient_keep_0087;
DROP TABLE mail_box_keep_0087;
DROP TABLE mail_attachment_keep_0087;

-- -----------------------------------------------------------------------------
-- 5) trigger を作り直す（0036・0041 と同じ。kind の説明だけが「転送」を含む）
-- -----------------------------------------------------------------------------
-- 送信のあとは、件名・本文・差出人・種類・宛先の数・添付・送った日時を変えない（下書きに戻すこともしない）。
-- 変えられるのは、返信先・転送の元を消したときの parent_id（NULL にする）と、実体を消す印・版・更新の日時だけ
CREATE TRIGGER mail_message_sent_no_update BEFORE UPDATE ON mail_message
WHEN OLD.status = 'sent' AND (
     NEW.id IS NOT OLD.id OR NEW.status IS NOT OLD.status
  OR NEW.subject IS NOT OLD.subject OR NEW.body IS NOT OLD.body
  OR NEW.sender_id IS NOT OLD.sender_id OR NEW.kind IS NOT OLD.kind OR NEW.thread_id IS NOT OLD.thread_id
  OR NEW.to_all IS NOT OLD.to_all OR NEW.recipient_count IS NOT OLD.recipient_count
  OR NEW.attachment_count IS NOT OLD.attachment_count OR NEW.attachment_bytes IS NOT OLD.attachment_bytes
  OR NEW.created_at IS NOT OLD.created_at OR NEW.sent_at IS NOT OLD.sent_at)
BEGIN SELECT RAISE(ABORT, 'mail_message_sent_is_immutable'); END;

-- 送ったメールは、実体を消す印（purging）を立てたときだけ消せる
CREATE TRIGGER mail_message_sent_no_delete BEFORE DELETE ON mail_message
WHEN OLD.status = 'sent' AND OLD.purging = 0
BEGIN SELECT RAISE(ABORT, 'mail_message_sent_needs_purge'); END;

-- 送ったメールの宛先は、足さない・変えない・消さない（実体を消すときを除く）
CREATE TRIGGER mail_recipient_sent_no_insert BEFORE INSERT ON mail_recipient
WHEN (SELECT status FROM mail_message WHERE id = NEW.message_id) = 'sent'
BEGIN SELECT RAISE(ABORT, 'mail_recipient_sent_is_immutable'); END;

CREATE TRIGGER mail_recipient_sent_no_update BEFORE UPDATE ON mail_recipient
WHEN (SELECT status FROM mail_message WHERE id = OLD.message_id) = 'sent'
  OR (SELECT status FROM mail_message WHERE id = NEW.message_id) = 'sent'
BEGIN SELECT RAISE(ABORT, 'mail_recipient_sent_is_immutable'); END;

CREATE TRIGGER mail_recipient_sent_no_delete BEFORE DELETE ON mail_recipient
WHEN (SELECT status FROM mail_message WHERE id = OLD.message_id) = 'sent'
 AND (SELECT purging FROM mail_message WHERE id = OLD.message_id) = 0
BEGIN SELECT RAISE(ABORT, 'mail_recipient_sent_is_immutable'); END;

-- 添付は下書きにだけ足せる（送ったあとには足さない）。行は変えない。送ったメールの添付は、実体を消すときだけ消せる
CREATE TRIGGER mail_attachment_draft_only BEFORE INSERT ON mail_attachment
WHEN (SELECT status FROM mail_message WHERE id = NEW.message_id) IS NOT 'draft'
BEGIN SELECT RAISE(ABORT, 'mail_attachment_only_on_draft'); END;

CREATE TRIGGER mail_attachment_no_update BEFORE UPDATE ON mail_attachment
BEGIN SELECT RAISE(ABORT, 'mail_attachment_is_immutable'); END;

CREATE TRIGGER mail_attachment_sent_no_delete BEFORE DELETE ON mail_attachment
WHEN (SELECT status FROM mail_message WHERE id = OLD.message_id) = 'sent'
 AND (SELECT purging FROM mail_message WHERE id = OLD.message_id) = 0
BEGIN SELECT RAISE(ABORT, 'mail_attachment_sent_is_immutable'); END;

-- 検索の積み込み（0041 と同じ）
CREATE TRIGGER search_q_mail_message_i AFTER INSERT ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.id); END;
CREATE TRIGGER search_q_mail_message_u AFTER UPDATE ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.id); END;
CREATE TRIGGER search_q_mail_message_d AFTER DELETE ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.id); END;

CREATE TRIGGER search_q_mail_recipient_i AFTER INSERT ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_recipient_u AFTER UPDATE ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_recipient_d AFTER DELETE ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.message_id); END;

CREATE TRIGGER search_q_mail_attachment_i AFTER INSERT ON mail_attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_attachment_d AFTER DELETE ON mail_attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.message_id); END;
