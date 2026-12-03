-- =============================================================================
-- 0011 販売のデータの担当部署（部署ごとの閲覧・操作の範囲）
--
-- お客様・見積・受注・納品・請求・入金に「担当部署（自社）」を持たせる。
-- 役割の権限の範囲が「自部署」「自部署と配下」「自分のみ」の人は、
-- この担当部署・担当者・作成者で絞り込んだ範囲だけを扱える（internal/salesscope）。
--
--   * NULL は「全社共通」（担当部署を決めていない）。自部署の範囲の人からも見える
--   * 既存のデータは、担当者の部署 → 作成した人の部署 → 元の伝票・お客様の部署の順で埋める
--   * 役割の権限の範囲（全社など）は変えない。範囲を狭めるかは管理者が役割の画面で決める
-- =============================================================================

ALTER TABLE customer    ADD COLUMN department_id INTEGER REFERENCES department(id);
ALTER TABLE quote       ADD COLUMN department_id INTEGER REFERENCES department(id);
ALTER TABLE sales_order ADD COLUMN department_id INTEGER REFERENCES department(id);
ALTER TABLE delivery    ADD COLUMN department_id INTEGER REFERENCES department(id);
ALTER TABLE invoice     ADD COLUMN department_id INTEGER REFERENCES department(id);
ALTER TABLE payment     ADD COLUMN department_id INTEGER REFERENCES department(id);

CREATE INDEX ix_customer_department    ON customer(department_id);
CREATE INDEX ix_quote_department       ON quote(department_id);
CREATE INDEX ix_order_department       ON sales_order(department_id);
CREATE INDEX ix_delivery_department    ON delivery(department_id);
CREATE INDEX ix_invoice_department     ON invoice(department_id);
CREATE INDEX ix_payment_department     ON payment(department_id);

-- 「自分のみ」の範囲の判定（担当者・作成者）に使う
CREATE INDEX ix_quote_staff            ON quote(staff_employee_id);
CREATE INDEX ix_order_staff            ON sales_order(staff_employee_id);
CREATE INDEX ix_invoice_line_order     ON invoice_line(order_id);

-- -----------------------------------------------------------------------------
-- 既存のデータの担当部署
-- -----------------------------------------------------------------------------
UPDATE customer SET department_id = COALESCE(
    (SELECT e.department_id FROM employee e WHERE e.id = customer.staff_employee_id),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = customer.created_by));

UPDATE quote SET department_id = COALESCE(
    (SELECT e.department_id FROM employee e WHERE e.id = quote.staff_employee_id),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = quote.created_by),
    (SELECT c.department_id FROM customer c WHERE c.id = quote.customer_id));

UPDATE sales_order SET department_id = COALESCE(
    (SELECT q.department_id FROM quote q WHERE q.id = sales_order.source_quote_id),
    (SELECT e.department_id FROM employee e WHERE e.id = sales_order.staff_employee_id),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = sales_order.created_by),
    (SELECT c.department_id FROM customer c WHERE c.id = sales_order.customer_id));

UPDATE delivery SET department_id = COALESCE(
    (SELECT so.department_id FROM sales_order so WHERE so.id = delivery.order_id),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = delivery.created_by),
    (SELECT c.department_id FROM customer c WHERE c.id = delivery.customer_id));

-- 請求書: 含まれる受注の担当部署が 1 つにそろっていればその部署
UPDATE invoice SET department_id = COALESCE(
    (SELECT MIN(so.department_id) FROM invoice_line il JOIN sales_order so ON so.id = il.order_id
      WHERE il.invoice_id = invoice.id
      HAVING COUNT(DISTINCT so.department_id) = 1 AND COUNT(*) = COUNT(so.department_id)),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = invoice.created_by),
    (SELECT c.department_id FROM customer c WHERE c.id = invoice.customer_id));

-- 入金: 充当した請求書の担当部署が 1 つにそろっていればその部署
UPDATE payment SET department_id = COALESCE(
    (SELECT MIN(i.department_id) FROM payment_allocation pa JOIN invoice i ON i.id = pa.invoice_id
      WHERE pa.payment_id = payment.id
      HAVING COUNT(DISTINCT i.department_id) = 1 AND COUNT(*) = COUNT(i.department_id)),
    (SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id WHERE u.id = payment.created_by),
    (SELECT c.department_id FROM customer c WHERE c.id = payment.customer_id));
