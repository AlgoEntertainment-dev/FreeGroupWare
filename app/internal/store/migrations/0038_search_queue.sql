-- =============================================================================
-- 0038 横断検索の変更の控え（docs/adr/0041）
--
--   * search_queue: 検索の対象の表が変わったとき（登録・変更・削除）に、種類（kind）と元の ID を積む。
--     検索の索引（業務データの場所の search/index.db。バックアップに入れない）は、背景の係と、検索の直前の反映で、
--     ここを番号の順に読んで作り直す。どの道（画面・API・AI の反映・お試し用データ・復元）から変えても漏れない
--   * trigger は 1 行を足すだけ（軽くする）。明細などの子の表は、親の種類を積む
--   * 「@表の名前」は、名前（お客様・社員・案件など）が変わったときの印。その名前を載せている記録を、背景で作り直す
--   * 検索の索引の作り直しの権限 search.index:manage を、管理者の役割に入れる
--   既存の表・データには触らない（表と trigger と権限を足すだけ）
-- =============================================================================

CREATE TABLE search_queue (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    kind      TEXT    NOT NULL,
    record_id INTEGER NOT NULL
);

-- 検索の対象の表（種類の名前 = 表の名前）。追記だけの表（在庫の増減・操作履歴）は登録だけ
CREATE TRIGGER search_q_customer_i AFTER INSERT ON customer BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.id); END;
CREATE TRIGGER search_q_customer_u AFTER UPDATE ON customer BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.id); END;
CREATE TRIGGER search_q_customer_d AFTER DELETE ON customer BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', OLD.id); END;
CREATE TRIGGER search_q_quote_i AFTER INSERT ON quote BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', NEW.id); END;
CREATE TRIGGER search_q_quote_u AFTER UPDATE ON quote BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', NEW.id); END;
CREATE TRIGGER search_q_quote_d AFTER DELETE ON quote BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', OLD.id); END;
CREATE TRIGGER search_q_sales_order_i AFTER INSERT ON sales_order BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', NEW.id); END;
CREATE TRIGGER search_q_sales_order_u AFTER UPDATE ON sales_order BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', NEW.id); END;
CREATE TRIGGER search_q_sales_order_d AFTER DELETE ON sales_order BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', OLD.id); END;
CREATE TRIGGER search_q_delivery_i AFTER INSERT ON delivery BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', NEW.id); END;
CREATE TRIGGER search_q_delivery_u AFTER UPDATE ON delivery BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', NEW.id); END;
CREATE TRIGGER search_q_delivery_d AFTER DELETE ON delivery BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', OLD.id); END;
CREATE TRIGGER search_q_invoice_i AFTER INSERT ON invoice BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', NEW.id); END;
CREATE TRIGGER search_q_invoice_u AFTER UPDATE ON invoice BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', NEW.id); END;
CREATE TRIGGER search_q_invoice_d AFTER DELETE ON invoice BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', OLD.id); END;
CREATE TRIGGER search_q_payment_i AFTER INSERT ON payment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('payment', NEW.id); END;
CREATE TRIGGER search_q_payment_u AFTER UPDATE ON payment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('payment', NEW.id); END;
CREATE TRIGGER search_q_payment_d AFTER DELETE ON payment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('payment', OLD.id); END;
CREATE TRIGGER search_q_approval_request_i AFTER INSERT ON approval_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_request', NEW.id); END;
CREATE TRIGGER search_q_approval_request_u AFTER UPDATE ON approval_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_request', NEW.id); END;
CREATE TRIGGER search_q_approval_request_d AFTER DELETE ON approval_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_request', OLD.id); END;
CREATE TRIGGER search_q_notification_i AFTER INSERT ON notification BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('notification', NEW.id); END;
CREATE TRIGGER search_q_notification_u AFTER UPDATE ON notification BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('notification', NEW.id); END;
CREATE TRIGGER search_q_notification_d AFTER DELETE ON notification BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('notification', OLD.id); END;
CREATE TRIGGER search_q_schedule_event_i AFTER INSERT ON schedule_event BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', NEW.id); END;
CREATE TRIGGER search_q_schedule_event_u AFTER UPDATE ON schedule_event BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', NEW.id); END;
CREATE TRIGGER search_q_schedule_event_d AFTER DELETE ON schedule_event BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', OLD.id); END;
CREATE TRIGGER search_q_room_i AFTER INSERT ON room BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('room', NEW.id); END;
CREATE TRIGGER search_q_room_u AFTER UPDATE ON room BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('room', NEW.id); END;
CREATE TRIGGER search_q_room_d AFTER DELETE ON room BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('room', OLD.id); END;
CREATE TRIGGER search_q_board_post_i AFTER INSERT ON board_post BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('board_post', NEW.id); END;
CREATE TRIGGER search_q_board_post_u AFTER UPDATE ON board_post BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('board_post', NEW.id); END;
CREATE TRIGGER search_q_board_post_d AFTER DELETE ON board_post BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('board_post', OLD.id); END;
CREATE TRIGGER search_q_leave_request_i AFTER INSERT ON leave_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('leave_request', NEW.id); END;
CREATE TRIGGER search_q_leave_request_u AFTER UPDATE ON leave_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('leave_request', NEW.id); END;
CREATE TRIGGER search_q_leave_request_d AFTER DELETE ON leave_request BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('leave_request', OLD.id); END;
CREATE TRIGGER search_q_attendance_correction_i AFTER INSERT ON attendance_correction BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attendance_correction', NEW.id); END;
CREATE TRIGGER search_q_attendance_correction_u AFTER UPDATE ON attendance_correction BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attendance_correction', NEW.id); END;
CREATE TRIGGER search_q_attendance_correction_d AFTER DELETE ON attendance_correction BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attendance_correction', OLD.id); END;
CREATE TRIGGER search_q_project_i AFTER INSERT ON project BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('project', NEW.id); END;
CREATE TRIGGER search_q_project_u AFTER UPDATE ON project BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('project', NEW.id); END;
CREATE TRIGGER search_q_project_d AFTER DELETE ON project BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('project', OLD.id); END;
CREATE TRIGGER search_q_process_task_i AFTER INSERT ON process_task BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('process_task', NEW.id); END;
CREATE TRIGGER search_q_process_task_u AFTER UPDATE ON process_task BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('process_task', NEW.id); END;
CREATE TRIGGER search_q_process_task_d AFTER DELETE ON process_task BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('process_task', OLD.id); END;
CREATE TRIGGER search_q_work_log_i AFTER INSERT ON work_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('work_log', NEW.id); END;
CREATE TRIGGER search_q_work_log_u AFTER UPDATE ON work_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('work_log', NEW.id); END;
CREATE TRIGGER search_q_work_log_d AFTER DELETE ON work_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('work_log', OLD.id); END;
CREATE TRIGGER search_q_cost_entry_i AFTER INSERT ON cost_entry BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('cost_entry', NEW.id); END;
CREATE TRIGGER search_q_cost_entry_u AFTER UPDATE ON cost_entry BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('cost_entry', NEW.id); END;
CREATE TRIGGER search_q_cost_entry_d AFTER DELETE ON cost_entry BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('cost_entry', OLD.id); END;
CREATE TRIGGER search_q_item_i AFTER INSERT ON item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('item', NEW.id); END;
CREATE TRIGGER search_q_item_u AFTER UPDATE ON item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('item', NEW.id); END;
CREATE TRIGGER search_q_item_d AFTER DELETE ON item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('item', OLD.id); END;
CREATE TRIGGER search_q_stock_move_i AFTER INSERT ON stock_move BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_move', NEW.id); END;
CREATE TRIGGER search_q_stock_allocation_i AFTER INSERT ON stock_allocation BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_allocation', NEW.id); END;
CREATE TRIGGER search_q_stock_allocation_u AFTER UPDATE ON stock_allocation BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_allocation', NEW.id); END;
CREATE TRIGGER search_q_stock_allocation_d AFTER DELETE ON stock_allocation BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_allocation', OLD.id); END;
CREATE TRIGGER search_q_stock_adjustment_i AFTER INSERT ON stock_adjustment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_adjustment', NEW.id); END;
CREATE TRIGGER search_q_stock_adjustment_u AFTER UPDATE ON stock_adjustment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_adjustment', NEW.id); END;
CREATE TRIGGER search_q_stock_adjustment_d AFTER DELETE ON stock_adjustment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('stock_adjustment', OLD.id); END;
CREATE TRIGGER search_q_expense_claim_i AFTER INSERT ON expense_claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', NEW.id); END;
CREATE TRIGGER search_q_expense_claim_u AFTER UPDATE ON expense_claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', NEW.id); END;
CREATE TRIGGER search_q_expense_claim_d AFTER DELETE ON expense_claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', OLD.id); END;
CREATE TRIGGER search_q_equipment_i AFTER INSERT ON equipment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment', NEW.id); END;
CREATE TRIGGER search_q_equipment_u AFTER UPDATE ON equipment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment', NEW.id); END;
CREATE TRIGGER search_q_equipment_d AFTER DELETE ON equipment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment', OLD.id); END;
CREATE TRIGGER search_q_equipment_inspection_i AFTER INSERT ON equipment_inspection BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment_inspection', NEW.id); END;
CREATE TRIGGER search_q_equipment_inspection_u AFTER UPDATE ON equipment_inspection BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment_inspection', NEW.id); END;
CREATE TRIGGER search_q_equipment_inspection_d AFTER DELETE ON equipment_inspection BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('equipment_inspection', OLD.id); END;
CREATE TRIGGER search_q_vehicle_i AFTER INSERT ON vehicle BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle', NEW.id); END;
CREATE TRIGGER search_q_vehicle_u AFTER UPDATE ON vehicle BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle', NEW.id); END;
CREATE TRIGGER search_q_vehicle_d AFTER DELETE ON vehicle BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle', OLD.id); END;
CREATE TRIGGER search_q_vehicle_log_i AFTER INSERT ON vehicle_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle_log', NEW.id); END;
CREATE TRIGGER search_q_vehicle_log_u AFTER UPDATE ON vehicle_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle_log', NEW.id); END;
CREATE TRIGGER search_q_vehicle_log_d AFTER DELETE ON vehicle_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('vehicle_log', OLD.id); END;
CREATE TRIGGER search_q_claim_i AFTER INSERT ON claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', NEW.id); END;
CREATE TRIGGER search_q_claim_u AFTER UPDATE ON claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', NEW.id); END;
CREATE TRIGGER search_q_claim_d AFTER DELETE ON claim BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', OLD.id); END;
CREATE TRIGGER search_q_deadline_item_i AFTER INSERT ON deadline_item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('deadline_item', NEW.id); END;
CREATE TRIGGER search_q_deadline_item_u AFTER UPDATE ON deadline_item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('deadline_item', NEW.id); END;
CREATE TRIGGER search_q_deadline_item_d AFTER DELETE ON deadline_item BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('deadline_item', OLD.id); END;
CREATE TRIGGER search_q_employee_i AFTER INSERT ON employee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('employee', NEW.id); END;
CREATE TRIGGER search_q_employee_u AFTER UPDATE ON employee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('employee', NEW.id); END;
CREATE TRIGGER search_q_employee_d AFTER DELETE ON employee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('employee', OLD.id); END;
CREATE TRIGGER search_q_department_i AFTER INSERT ON department BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('department', NEW.id); END;
CREATE TRIGGER search_q_department_u AFTER UPDATE ON department BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('department', NEW.id); END;
CREATE TRIGGER search_q_department_d AFTER DELETE ON department BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('department', OLD.id); END;
CREATE TRIGGER search_q_company_i AFTER INSERT ON company BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('company', NEW.id); END;
CREATE TRIGGER search_q_company_u AFTER UPDATE ON company BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('company', NEW.id); END;
CREATE TRIGGER search_q_company_d AFTER DELETE ON company BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('company', OLD.id); END;
CREATE TRIGGER search_q_approval_route_i AFTER INSERT ON approval_route BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', NEW.id); END;
CREATE TRIGGER search_q_approval_route_u AFTER UPDATE ON approval_route BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', NEW.id); END;
CREATE TRIGGER search_q_approval_route_d AFTER DELETE ON approval_route BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', OLD.id); END;
CREATE TRIGGER search_q_document_i AFTER INSERT ON document BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.id); END;
CREATE TRIGGER search_q_document_u AFTER UPDATE ON document BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.id); END;
CREATE TRIGGER search_q_document_d AFTER DELETE ON document BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', OLD.id); END;
CREATE TRIGGER search_q_link_i AFTER INSERT ON link BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', NEW.id); END;
CREATE TRIGGER search_q_link_u AFTER UPDATE ON link BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', NEW.id); END;
CREATE TRIGGER search_q_link_d AFTER DELETE ON link BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', OLD.id); END;
CREATE TRIGGER search_q_attachment_i AFTER INSERT ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attachment', NEW.id); END;
CREATE TRIGGER search_q_attachment_u AFTER UPDATE ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attachment', NEW.id); END;
CREATE TRIGGER search_q_attachment_d AFTER DELETE ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('attachment', OLD.id); END;
CREATE TRIGGER search_q_ai_change_set_i AFTER INSERT ON ai_change_set BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('ai_change_set', NEW.id); END;
CREATE TRIGGER search_q_ai_change_set_u AFTER UPDATE ON ai_change_set BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('ai_change_set', NEW.id); END;
CREATE TRIGGER search_q_ai_change_set_d AFTER DELETE ON ai_change_set BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('ai_change_set', OLD.id); END;
CREATE TRIGGER search_q_custom_record_i AFTER INSERT ON custom_record BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('custom_record', NEW.id); END;
CREATE TRIGGER search_q_custom_record_u AFTER UPDATE ON custom_record BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('custom_record', NEW.id); END;
CREATE TRIGGER search_q_custom_record_d AFTER DELETE ON custom_record BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('custom_record', OLD.id); END;
CREATE TRIGGER search_q_audit_log_i AFTER INSERT ON audit_log BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('audit_log', NEW.id); END;
CREATE TRIGGER search_q_backup_archive_i AFTER INSERT ON backup_archive BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('backup_archive', NEW.id); END;
CREATE TRIGGER search_q_backup_archive_u AFTER UPDATE ON backup_archive BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('backup_archive', NEW.id); END;
CREATE TRIGGER search_q_backup_archive_d AFTER DELETE ON backup_archive BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('backup_archive', OLD.id); END;

-- 添付ファイルは、添付先の記録（添付ありの印）も作り直す（owner_type は検索の種類の名前と同じ値）
CREATE TRIGGER search_q_attachment_owner_i AFTER INSERT ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES (NEW.owner_type, NEW.owner_id); END;
CREATE TRIGGER search_q_attachment_owner_u AFTER UPDATE ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES (NEW.owner_type, NEW.owner_id); END;
CREATE TRIGGER search_q_attachment_owner_d AFTER DELETE ON attachment BEGIN INSERT INTO search_queue (kind, record_id) VALUES (OLD.owner_type, OLD.owner_id); END;

-- 子の表（明細・担当者・対応履歴・参加者・宛先・タグ・版など）は、親の種類を積む。追記だけの表（承認の履歴・資料の版）は登録だけ
CREATE TRIGGER search_q_customer_contact_i AFTER INSERT ON customer_contact BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.customer_id); END;
CREATE TRIGGER search_q_customer_contact_u AFTER UPDATE ON customer_contact BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.customer_id); END;
CREATE TRIGGER search_q_customer_contact_d AFTER DELETE ON customer_contact BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', OLD.customer_id); END;
CREATE TRIGGER search_q_customer_activity_i AFTER INSERT ON customer_activity BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.customer_id); END;
CREATE TRIGGER search_q_customer_activity_u AFTER UPDATE ON customer_activity BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', NEW.customer_id); END;
CREATE TRIGGER search_q_customer_activity_d AFTER DELETE ON customer_activity BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('customer', OLD.customer_id); END;
CREATE TRIGGER search_q_quote_line_i AFTER INSERT ON quote_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', NEW.quote_id); END;
CREATE TRIGGER search_q_quote_line_u AFTER UPDATE ON quote_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', NEW.quote_id); END;
CREATE TRIGGER search_q_quote_line_d AFTER DELETE ON quote_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('quote', OLD.quote_id); END;
CREATE TRIGGER search_q_order_line_i AFTER INSERT ON order_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', NEW.order_id); END;
CREATE TRIGGER search_q_order_line_u AFTER UPDATE ON order_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', NEW.order_id); END;
CREATE TRIGGER search_q_order_line_d AFTER DELETE ON order_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('sales_order', OLD.order_id); END;
CREATE TRIGGER search_q_delivery_line_i AFTER INSERT ON delivery_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', NEW.delivery_id); END;
CREATE TRIGGER search_q_delivery_line_u AFTER UPDATE ON delivery_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', NEW.delivery_id); END;
CREATE TRIGGER search_q_delivery_line_d AFTER DELETE ON delivery_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('delivery', OLD.delivery_id); END;
CREATE TRIGGER search_q_invoice_line_i AFTER INSERT ON invoice_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', NEW.invoice_id); END;
CREATE TRIGGER search_q_invoice_line_u AFTER UPDATE ON invoice_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', NEW.invoice_id); END;
CREATE TRIGGER search_q_invoice_line_d AFTER DELETE ON invoice_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('invoice', OLD.invoice_id); END;
CREATE TRIGGER search_q_expense_line_i AFTER INSERT ON expense_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', NEW.claim_id); END;
CREATE TRIGGER search_q_expense_line_u AFTER UPDATE ON expense_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', NEW.claim_id); END;
CREATE TRIGGER search_q_expense_line_d AFTER DELETE ON expense_line BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('expense_claim', OLD.claim_id); END;
CREATE TRIGGER search_q_claim_action_i AFTER INSERT ON claim_action BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', NEW.claim_id); END;
CREATE TRIGGER search_q_claim_action_u AFTER UPDATE ON claim_action BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', NEW.claim_id); END;
CREATE TRIGGER search_q_claim_action_d AFTER DELETE ON claim_action BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('claim', OLD.claim_id); END;
CREATE TRIGGER search_q_approval_route_step_i AFTER INSERT ON approval_route_step BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', NEW.route_id); END;
CREATE TRIGGER search_q_approval_route_step_u AFTER UPDATE ON approval_route_step BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', NEW.route_id); END;
CREATE TRIGGER search_q_approval_route_step_d AFTER DELETE ON approval_route_step BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_route', OLD.route_id); END;
CREATE TRIGGER search_q_approval_action_i AFTER INSERT ON approval_action BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('approval_request', NEW.request_id); END;
CREATE TRIGGER search_q_schedule_attendee_i AFTER INSERT ON schedule_attendee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', NEW.event_id); END;
CREATE TRIGGER search_q_schedule_attendee_u AFTER UPDATE ON schedule_attendee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', NEW.event_id); END;
CREATE TRIGGER search_q_schedule_attendee_d AFTER DELETE ON schedule_attendee BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('schedule_event', OLD.event_id); END;
CREATE TRIGGER search_q_notification_recipient_i AFTER INSERT ON notification_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('notification', NEW.notification_id); END;
CREATE TRIGGER search_q_notification_recipient_d AFTER DELETE ON notification_recipient BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('notification', OLD.notification_id); END;
CREATE TRIGGER search_q_document_version_i AFTER INSERT ON document_version BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.document_id); END;
CREATE TRIGGER search_q_document_tag_i AFTER INSERT ON document_tag BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.document_id); END;
CREATE TRIGGER search_q_document_tag_u AFTER UPDATE ON document_tag BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.document_id); END;
CREATE TRIGGER search_q_document_tag_d AFTER DELETE ON document_tag BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', OLD.document_id); END;
CREATE TRIGGER search_q_document_target_i AFTER INSERT ON document_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.document_id); END;
CREATE TRIGGER search_q_document_target_u AFTER UPDATE ON document_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', NEW.document_id); END;
CREATE TRIGGER search_q_document_target_d AFTER DELETE ON document_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('document', OLD.document_id); END;
CREATE TRIGGER search_q_link_target_i AFTER INSERT ON link_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', NEW.link_id); END;
CREATE TRIGGER search_q_link_target_u AFTER UPDATE ON link_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', NEW.link_id); END;
CREATE TRIGGER search_q_link_target_d AFTER DELETE ON link_target BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('link', OLD.link_id); END;

-- 名前が変わったとき（ほかの記録に名前を載せている表）。変わったときだけ積む
CREATE TRIGGER search_q_customer_ref AFTER UPDATE OF name, name_kana ON customer
WHEN OLD.name IS NOT NEW.name OR OLD.name_kana IS NOT NEW.name_kana
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@customer', NEW.id); END;
CREATE TRIGGER search_q_customer_contact_ref AFTER UPDATE OF name ON customer_contact
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@customer_contact', NEW.id); END;
CREATE TRIGGER search_q_employee_ref AFTER UPDATE OF last_name, first_name ON employee
WHEN OLD.last_name IS NOT NEW.last_name OR OLD.first_name IS NOT NEW.first_name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@employee', NEW.id); END;
CREATE TRIGGER search_q_project_ref AFTER UPDATE OF project_no, name ON project
WHEN OLD.project_no IS NOT NEW.project_no OR OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@project', NEW.id); END;
CREATE TRIGGER search_q_item_ref AFTER UPDATE OF code, name ON item
WHEN OLD.code IS NOT NEW.code OR OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@item', NEW.id); END;
CREATE TRIGGER search_q_vehicle_ref AFTER UPDATE OF name ON vehicle
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@vehicle', NEW.id); END;
CREATE TRIGGER search_q_room_ref AFTER UPDATE OF name ON room
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@room', NEW.id); END;
CREATE TRIGGER search_q_equipment_ref AFTER UPDATE OF code, name ON equipment
WHEN OLD.code IS NOT NEW.code OR OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@equipment', NEW.id); END;
CREATE TRIGGER search_q_sales_order_ref AFTER UPDATE OF order_no, subject ON sales_order
WHEN OLD.order_no IS NOT NEW.order_no OR OLD.subject IS NOT NEW.subject
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@sales_order', NEW.id); END;
CREATE TRIGGER search_q_leave_type_ref AFTER UPDATE OF name ON leave_type
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@leave_type', NEW.id); END;
CREATE TRIGGER search_q_document_folder_ref AFTER UPDATE OF name ON document_folder
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@document_folder', NEW.id); END;
CREATE TRIGGER search_q_document_category_ref AFTER UPDATE OF name ON document_category
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@document_category', NEW.id); END;
CREATE TRIGGER search_q_link_category_ref AFTER UPDATE OF name ON link_category
WHEN OLD.name IS NOT NEW.name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@link_category', NEW.id); END;
CREATE TRIGGER search_q_app_user_ref AFTER UPDATE OF display_name ON app_user
WHEN OLD.display_name IS NOT NEW.display_name
BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@app_user', NEW.id); END;
-- 自社の台帳の定義が変わったとき（項目を隠した・名前を変えたなど）は、台帳の記録を作り直す
CREATE TRIGGER search_q_custom_schema_ref AFTER INSERT ON custom_schema_version BEGIN INSERT INTO search_queue (kind, record_id) VALUES ('@custom_schema', NEW.version); END;

-- 検索の索引の作り直し・状況を見る権限（強い操作ではないが、管理者だけ）
INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
SELECT r.id, 'search.index:manage', 'all' FROM role r WHERE r.code = 'admin';
