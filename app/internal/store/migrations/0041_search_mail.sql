-- =============================================================================
-- 0041 横断検索に社内メールを加える（docs/adr/0041・docs/adr/0039 §11・docs/search-kinds.md）
--
--   * 社内メールの変更を search_queue に積む trigger（種類 mail_message・元の ID はメールの ID）。どれも 1 行を足すだけ（軽くする）
--       mail_message    … 登録・変更・削除（下書きの保存・送信・本文と添付の実体を消すとき）
--       mail_recipient  … 宛先の登録・変更・削除（下書きの宛先。送信のあとは変わらない）
--       mail_attachment … 添付の登録・削除（下書きだけ。行は変えない）
--       mail_box        … 自分の箱から完全に消したとき（purged_at が変わったときだけ。全員が消した送信済みのメールは索引から外す）。
--                         未読・既読・ごみ箱は、検索のたびに業務の DB の箱の行で確かめるため索引は変わらない（積まない）。
--                         箱の行の登録は送信と同じ取引で、メールの変更（送信済みにする）が積むので積まない
--   * 見る権限（本人の箱の行・本人の下書き）は索引に入れず、検索のたびに業務の DB で確かめる
--   既存の表・データには触らない（trigger を足すだけ）
-- =============================================================================

CREATE TRIGGER search_q_mail_message_i AFTER INSERT ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.id); END;
CREATE TRIGGER search_q_mail_message_u AFTER UPDATE ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.id); END;
CREATE TRIGGER search_q_mail_message_d AFTER DELETE ON mail_message BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.id); END;

CREATE TRIGGER search_q_mail_recipient_i AFTER INSERT ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_recipient_u AFTER UPDATE ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_recipient_d AFTER DELETE ON mail_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.message_id); END;

CREATE TRIGGER search_q_mail_attachment_i AFTER INSERT ON mail_attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;
CREATE TRIGGER search_q_mail_attachment_d AFTER DELETE ON mail_attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', OLD.message_id); END;

CREATE TRIGGER search_q_mail_box_purge AFTER UPDATE OF purged_at ON mail_box
WHEN OLD.purged_at IS NOT NEW.purged_at
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('mail_message', NEW.message_id); END;

-- 横断検索で、見る人の箱の行を確かめるための索引（見る人ごとに行が 1 か所にまとまり、表の行を読まずに確かめられる）。
-- 検索の候補（メールの ID）ごとに「見る人の行があるか・消していないか・ごみ箱か・未読か」を、この索引だけで確かめる
-- （app/internal/search/kinds_mail.go が INDEXED BY で名指しする。名前を変えるときは、そちらも直す）
CREATE INDEX ix_mail_box_search ON mail_box(user_id, message_id, purged_at, trashed_at, role, is_unread);
