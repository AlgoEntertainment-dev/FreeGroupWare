-- gyomu:change=transforming
-- =============================================================================
-- 0088: 社内メールの宛先に「部署」を足す（docs/adr/0039-internal-mail.md）
--
-- 決め
--   * 部署そのものを宛先として残さない。送る時点の所属で「その部署の人」へ展開し、宛先は利用者の行として残す
--     （あとで部署の人が入れ替わっても、送ったメールの宛先は変わらない）
--   * mail_message_department: そのメールで選んだ部署。下書きのあいだは「選んだ部署」、送る時点で名前と人数を写す
--       - name は送った時点の部署の名前（あとで名前が変わっても、送ったメールの表示は変えない）
--       - include_children は、配下の部署も含めるか（既定は「その部署だけ」）
--       - recipient_count は、送る時点でこの部署から入った人数（送ったあとの「営業部（3 人）」に使う）
--   * mail_recipient.department_id: その宛先がどの部署から入ったか（NULL は 1 人ずつ選んだ宛先）。
--     同じ人が 1 人ずつの選びと部署の両方に入るときは、1 人ずつ選んだ方として数える（宛先の行は 1 つ）
--   * 部署（department）には参照の制約を付けない（部署を消してもメールの記録は残すため。利用者の ID と同じ考え）
--   * 送ったメールの部署は、足さない・変えない・消さない（0036 の mail_recipient と同じ trigger を置く）
--   * 変わり方: 足すのは表と列だけだが、新しい表に trigger を置くため transforming（docs/adr/0048 の決めに従う。
--     前の版はこの表も列も使わないので、実際には前の版のままでも動く。戻すときは、更新の前のデータベースの写しに戻す）
-- =============================================================================

-- 宛先が、どの部署から入ったか（NULL は 1 人ずつ選んだ宛先。古いメールはすべて NULL）
ALTER TABLE mail_recipient ADD COLUMN department_id INTEGER;

CREATE TABLE mail_message_department (
    message_id       INTEGER NOT NULL REFERENCES mail_message(id) ON DELETE CASCADE,
    -- 選んだ部署（department.id。部署を消しても、この行は残す）
    department_id    INTEGER NOT NULL,
    -- 送った時点の部署の名前（下書きのあいだは、選んだ時点の名前）
    name             TEXT    NOT NULL DEFAULT '',
    -- 配下の部署も含めるか（0 = その部署だけ）
    include_children INTEGER NOT NULL DEFAULT 0 CHECK (include_children IN (0, 1)),
    sort_order       INTEGER NOT NULL DEFAULT 0,
    -- 送る時点で、この部署から入った人数（下書きのあいだは 0）
    recipient_count  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (message_id, department_id)
);

-- 送ったメールの部署は、足さない・変えない・消さない（実体を消すときを除く）
CREATE TRIGGER mail_message_department_sent_no_insert BEFORE INSERT ON mail_message_department
WHEN (SELECT status FROM mail_message WHERE id = NEW.message_id) = 'sent'
BEGIN SELECT RAISE(ABORT, 'mail_message_department_sent_is_immutable'); END;

CREATE TRIGGER mail_message_department_sent_no_update BEFORE UPDATE ON mail_message_department
WHEN (SELECT status FROM mail_message WHERE id = OLD.message_id) = 'sent'
  OR (SELECT status FROM mail_message WHERE id = NEW.message_id) = 'sent'
BEGIN SELECT RAISE(ABORT, 'mail_message_department_sent_is_immutable'); END;

CREATE TRIGGER mail_message_department_sent_no_delete BEFORE DELETE ON mail_message_department
WHEN (SELECT status FROM mail_message WHERE id = OLD.message_id) = 'sent'
 AND (SELECT purging FROM mail_message WHERE id = OLD.message_id) = 0
BEGIN SELECT RAISE(ABORT, 'mail_message_department_sent_is_immutable'); END;
