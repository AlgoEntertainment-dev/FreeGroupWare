-- =============================================================================
-- 0036: 社内メール（登録した利用者どうしの連絡。外部のメールではない。docs/adr/0039-internal-mail.md）
--   ・mail_message: メール 1 通（下書き draft・送信済み sent）。送信のあとは件名・本文・宛先・添付を変えない
--     （API に変える道を作らず、ここでも trigger で拒む）
--   ・mail_recipient: メールごとの宛先（利用者・並び）。送信のあとは変えない
--   ・mail_box: 利用者ごとの箱の行（差出人の行 sender と、宛先ごとの行 recipient）。未読の印・初回既読日時（一度だけ）・
--     ごみ箱・完全に消した（自分から見えなくなるだけ）
--   ・mail_attachment: 添付（実体はメール 1 通に 1 つ。業務データの場所の mail-attachments に置く。名前は保存の名前に使わない）
--   ・本文と添付の実体を消すのは、全員の箱の行が「完全に消した」で最低の保持の日数を過ぎたとき（毎日の片付け）か、
--     会社全体からの完全削除のときだけ。そのときだけ purging を立て、宛先・添付の行を消せるようにする
--   ・利用者の ID には参照の制約を付けない（消えたユーザーでもメールの記録は残すため。audit_log・file_scan と同じ）
--   ・権限: 閲覧・作成と、強い操作（管理・全員宛て送信・保持・統計）。会社全体からの完全削除（purge）と監査（audit）は、
--     管理者の役割にも入れない（必要なら管理者が明示的に付ける。権限の変更は操作履歴に残る）
--   ・既存の表には触らない（表と権限を足すだけ）。会社の設定（上限・保持）は app_setting の mail.* に置き、無ければコードの既定値
-- =============================================================================

CREATE TABLE mail_message (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    -- 差出人（app_user.id）
    sender_id        INTEGER NOT NULL,
    status           TEXT    NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'sent')),
    -- 種類（新しいメール・返信・全員に返信）
    kind             TEXT    NOT NULL DEFAULT 'new' CHECK (kind IN ('new', 'reply', 'reply_all')),
    subject          TEXT    NOT NULL DEFAULT '',
    body             TEXT    NOT NULL DEFAULT '',
    -- スレッド（最初のメールの ID。外部キーにしない）
    thread_id        INTEGER,
    -- 返信先（元のメールの実体を消したら NULL になる）
    parent_id        INTEGER REFERENCES mail_message(id) ON DELETE SET NULL,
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
CREATE INDEX ix_mail_message_drafts ON mail_message(sender_id, status, updated_at);
CREATE INDEX ix_mail_message_thread ON mail_message(thread_id);
CREATE INDEX ix_mail_message_parent ON mail_message(parent_id);
CREATE INDEX ix_mail_message_sent ON mail_message(status, sent_at);

-- 送信のあとは、件名・本文・差出人・種類・宛先の数・添付・送った日時を変えない（下書きに戻すこともしない）。
-- 変えられるのは、返信先を消したときの parent_id（NULL にする）と、実体を消す印・版・更新の日時だけ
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

CREATE TABLE mail_recipient (
    message_id INTEGER NOT NULL REFERENCES mail_message(id) ON DELETE CASCADE,
    -- 宛先（app_user.id）
    user_id    INTEGER NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (message_id, user_id)
);
CREATE INDEX ix_mail_recipient_user ON mail_recipient(user_id);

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

CREATE TABLE mail_box (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id    INTEGER NOT NULL REFERENCES mail_message(id) ON DELETE CASCADE,
    -- 箱の持ち主（app_user.id）
    user_id       INTEGER NOT NULL,
    role          TEXT    NOT NULL CHECK (role IN ('sender', 'recipient')),
    -- 送った日時（一覧の並びに使う。メールの sent_at と同じ）
    sent_at       TEXT    NOT NULL,
    -- 自分の一覧の未読の印（「未読に戻す」「既読にする」で変わる。差出人から見た既読は first_read_at）
    is_unread     INTEGER NOT NULL DEFAULT 0 CHECK (is_unread IN (0, 1)),
    -- 初回既読日時（詳細を開いたときに一度だけ入れる。開き直しても上書きしない）
    first_read_at TEXT,
    trashed_at    TEXT,
    -- 自分の箱から完全に消した（自分から見えなくなるだけ。ほかの人の箱は変えない）
    purged_at     TEXT,
    UNIQUE (message_id, user_id)
);
CREATE INDEX ix_mail_box_list ON mail_box(user_id, role, trashed_at, purged_at, sent_at);
CREATE INDEX ix_mail_box_unread ON mail_box(user_id)
    WHERE role = 'recipient' AND is_unread = 1 AND trashed_at IS NULL AND purged_at IS NULL;
CREATE INDEX ix_mail_box_trash ON mail_box(trashed_at) WHERE trashed_at IS NOT NULL AND purged_at IS NULL;
CREATE INDEX ix_mail_box_message ON mail_box(message_id, role);

-- 初回既読日時は一度入れたら変えない。完全に消した行は戻さない。持ち主・メール・役割は変えない
CREATE TRIGGER mail_box_no_invalid_change BEFORE UPDATE ON mail_box
WHEN (OLD.first_read_at IS NOT NULL AND NEW.first_read_at IS NOT OLD.first_read_at)
  OR (OLD.purged_at IS NOT NULL AND NEW.purged_at IS NOT OLD.purged_at)
  OR NEW.id IS NOT OLD.id OR NEW.message_id IS NOT OLD.message_id OR NEW.user_id IS NOT OLD.user_id
  OR NEW.role IS NOT OLD.role OR NEW.sent_at IS NOT OLD.sent_at
BEGIN SELECT RAISE(ABORT, 'mail_box_invalid_change'); END;

CREATE TABLE mail_attachment (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id   INTEGER NOT NULL REFERENCES mail_message(id) ON DELETE CASCADE,
    -- 表示の名前（整えたファイル名。表示とダウンロードの名前にだけ使い、保存の名前には使わない）
    file_name    TEXT    NOT NULL,
    ext          TEXT    NOT NULL,
    -- 中身を確かめた実際の形式
    format       TEXT    NOT NULL DEFAULT '',
    content_type TEXT    NOT NULL,
    size_bytes   INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    -- 保存の名前（mail-attachments からの相対。<YYYYMM>/<受け取りのファイル ID〈32 桁〉><拡張子>）
    stored_name  TEXT    NOT NULL UNIQUE,
    -- 検査の記録（file_scan.id）
    scan_id      INTEGER,
    -- 追加した人（app_user.id）
    added_by     INTEGER NOT NULL,
    created_at   TEXT    NOT NULL
);
CREATE INDEX ix_mail_attachment_message ON mail_attachment(message_id);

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

-- 権限の既定（docs/adr/0039 §1）
--   一般社員・承認者: 閲覧・作成（見られるのは自分の箱だけなので、範囲は「自分のみ」）
--   閲覧専用: 閲覧
--   管理者: 閲覧・作成・管理・全員宛て送信・保持・統計（会社全体からの完全削除と監査は入れない）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'self'
FROM role r
CROSS JOIN (
    SELECT 'mail.message:read' AS permission UNION ALL
    SELECT 'mail.message:create'
) p
WHERE r.code IN ('employee', 'approver');

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'mail.message:read', 'self'
FROM role r
WHERE r.code = 'viewer';

INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, p.permission, 'all'
FROM role r
CROSS JOIN (
    SELECT 'mail.message:read' AS permission UNION ALL
    SELECT 'mail.message:create'             UNION ALL
    SELECT 'mail.admin:manage'               UNION ALL
    SELECT 'mail.message:send_all'           UNION ALL
    SELECT 'mail.admin:retention'            UNION ALL
    SELECT 'mail.admin:stats'
) p
WHERE r.code = 'admin';
