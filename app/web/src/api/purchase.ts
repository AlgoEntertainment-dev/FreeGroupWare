/**
 * 購買の口（仕入先・発注・入荷検収・仕入・買掛・支払）。
 *
 * **払う操作はしない。**銀行への振込も口座引落しもしない。支払は「払った」記録だけ。
 */
import { api, query } from './client'

/* ------------------------------------------------------------ 仕入先 */

export type SupplierContact = {
  id: number
  name: string
  name_kana: string
  title: string
  department: string
  phone: string
  email: string
  is_primary: boolean
  note: string
}

export type Supplier = {
  id: number
  code: string
  name: string
  name_kana: string
  supplier_type: string
  postal_code: string
  address1: string
  address2: string
  phone: string
  fax: string
  email: string
  contact_department: string
  staff_employee_id: number | null
  staff_name: string
  closing_day: number
  payment_month_offset: number
  payment_day: number
  payment_method: string
  reg_no: string
  /** 同じ会社が販売先も兼ねるときの顧客。**情報は同期しない** */
  customer_id: number | null
  customer_name: string
  note: string
  is_active: boolean
  version: number
  contacts?: SupplierContact[] | null
}

export type SupplierInput = {
  name: string
  name_kana: string
  supplier_type: string
  postal_code: string
  address1: string
  address2: string
  phone: string
  fax: string
  email: string
  contact_department: string
  staff_employee_id?: number | null
  closing_day: number
  payment_month_offset: number
  payment_day: number
  payment_method: string
  reg_no: string
  customer_id?: number | null
  note: string
  is_active: boolean
  contacts: Partial<SupplierContact>[]
}

export const PAYMENT_METHODS = [
  { value: 'bank', label: '振込' },
  { value: 'cash', label: '現金' },
  { value: 'note', label: '手形' },
  { value: 'debit', label: '口座振替' },
  { value: 'other', label: 'その他' },
]

export const SUPPLIER_TYPES = [
  { value: 'corporate', label: '法人' },
  { value: 'individual', label: '個人' },
  { value: 'other', label: 'その他' },
]

export const TAX_RATES = [
  { value: '10', label: '10%' },
  { value: '8', label: '8%（軽減）' },
  { value: '0', label: '0%（非課税・不課税）' },
]

/* ------------------------------------------------------------ 発注 */

export type OrderLine = {
  id: number
  line_no: number
  item_id: number | null
  item_code: string
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  accepted_milli: number
  /** 未入荷残（頼んだ量 − 検収した量） */
  remaining_milli: number
  expense_category: string
  /** 案件の原価につなぐとき（連携。使わない会社では空） */
  project_id?: number | null
  project_name?: string
  cost_category?: string
  /** 受注から作った行のとき、元の受注明細（連携） */
  source_order_line_id?: number | null
  note: string
}

export type OrderLog = {
  action: string
  action_name: string
  reason: string
  acted_at: string
  acted_by: string
}

export type ApprovalInfo = {
  request_id: number
  status: string
  status_label: string
  step_name: string
  last_comment: string
}

export type ReceiptBrief = {
  id: number
  receipt_no: string
  received_on: string
  status: string
  status_label: string
  line_count: number
}

export type PurchaseBrief = {
  id: number
  purchase_no: string
  purchased_on: string
  kind: string
  status: string
  status_label: string
  total: number
}

export type Issuer = {
  name: string
  postal_code: string
  address: string
  phone: string
  fax: string
  reg_no: string
  rounding: string
}

export type PurchaseOrder = {
  id: number
  order_no: string
  supplier_id: number
  supplier_name: string
  ordered_on: string
  due_on: string
  status: string
  status_label: string
  subtotal: number
  tax_total: number
  total: number
  staff_employee_id: number | null
  staff_name: string
  department_id: number | null
  department_name: string
  project_id: number | null
  project_name: string
  ship_to: string
  /** 受注から作った発注のとき、元の受注（連携） */
  source_order_id: number | null
  source_order_no: string
  source_order_subject: string
  note: string
  issued_at: string | null
  issue_count: number
  cancelled_at: string | null
  cancel_reason: string
  version: number
  lines?: OrderLine[] | null
  received_count: number
  open_lines: number
  approval_required: boolean
  approval: ApprovalInfo | null
  log?: OrderLog[] | null
  receipts?: ReceiptBrief[] | null
  purchases?: PurchaseBrief[] | null
  issuer?: Issuer | null
  supplier_info?: Supplier | null
}

/** 原価の区分の表示名（付いていないときは空） */
export function costCategoryLabel(code?: string): string {
  return COST_CATEGORIES.find((c) => c.value && c.value === code)?.label ?? ''
}

export const COST_CATEGORIES = [
  { value: '', label: '（案件に付けない）' },
  { value: 'outsource', label: '外注費' },
  { value: 'material', label: '材料費' },
  { value: 'expense', label: '経費' },
]

export type OrderLineInput = {
  item_id?: number | null
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  expense_category: string
  /** 案件の原価につなぐとき（連携。使わない会社では空） */
  project_id?: number | null
  project_name?: string
  cost_category?: string
  note: string
}

export type OrderInput = {
  supplier_id: number
  ordered_on: string
  due_on: string
  staff_employee_id?: number | null
  department_id?: number | null
  project_id?: number | null
  ship_to: string
  note: string
  lines: OrderLineInput[]
  version?: number
}

export const ORDER_STATUSES = [
  { value: 'draft', label: '作成中' },
  { value: 'pending', label: '承認待ち' },
  { value: 'approved', label: '承認済み' },
  { value: 'issued', label: '発注済み' },
  { value: 'closed', label: '完了' },
  { value: 'cancelled', label: '取消' },
]

/* ------------------------------------------------------------ 入荷・検収 */

export type ReceiptLine = {
  id: number
  purchase_order_line_id: number
  line_no: number
  item_id: number | null
  item_name: string
  spec: string
  unit: string
  unit_price: number
  tax_rate: number
  /** 発注した量 */
  ordered_milli: number
  /** この入荷より前に検収した量 */
  already_milli: number
  received_milli: number
  accepted_milli: number
  reject_reason: string
  note: string
}

export type GoodsReceipt = {
  id: number
  receipt_no: string
  purchase_order_id: number
  order_no: string
  supplier_id: number
  supplier_name: string
  received_on: string
  status: string
  status_label: string
  inspected_by: number | null
  inspector_name: string
  inspected_at: string | null
  note: string
  cancelled_at: string | null
  cancel_reason: string
  version: number
  lines?: ReceiptLine[] | null
  purchase_id: number
  purchase_no: string
}

export type ReceiptLineInput = {
  purchase_order_line_id: number
  received_milli: number
  accepted_milli: number
  reject_reason: string
  note: string
}

export type ReceiptInput = {
  purchase_order_id: number
  received_on: string
  note: string
  lines: ReceiptLineInput[]
  version?: number
}

/* ------------------------------------------------------------ 仕入 */

export type PurchaseLine = {
  id: number
  line_no: number
  purchase_order_line_id: number | null
  item_id: number | null
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  expense_category: string
  /** 案件の原価につなぐとき（連携。使わない会社では空） */
  project_id?: number | null
  project_name?: string
  cost_category?: string
  note: string
}

export type Payable = {
  id: number
  supplier_id: number
  supplier_name: string
  purchase_id: number
  purchase_no: string
  kind: string
  purchased_on: string
  supplier_invoice_no: string
  closed_on: string
  due_on: string
  amount: number
  paid_amount: number
  remaining: number
  status: string
  status_label: string
  overdue: boolean
  version: number
  payments?: PaymentAllocation[] | null
}

export type Purchase = {
  id: number
  purchase_no: string
  supplier_id: number
  supplier_name: string
  goods_receipt_id: number | null
  receipt_no: string
  purchase_order_id: number | null
  order_no: string
  purchased_on: string
  kind: string
  kind_label: string
  status: string
  status_label: string
  subtotal: number
  tax_total: number
  total: number
  /** 発注のときの金額 */
  order_amount: number
  /** 相手の請求額 − 発注額（プラスなら高くなっている） */
  amount_diff: number
  supplier_invoice_no: string
  expense_claim_id: number | null
  expense_claim_no: string
  note: string
  confirmed_at: string | null
  cancelled_at: string | null
  cancel_reason: string
  version: number
  lines?: PurchaseLine[] | null
  payable: Payable | null
  etrans_count: number
}

export type PurchaseLineInput = {
  purchase_order_line_id?: number | null
  item_id?: number | null
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  expense_category: string
  /** 案件の原価につなぐとき（連携。使わない会社では空） */
  project_id?: number | null
  project_name?: string
  cost_category?: string
  note: string
}

export type PurchaseInput = {
  supplier_id: number
  goods_receipt_id?: number | null
  purchase_order_id?: number | null
  purchased_on: string
  kind: string
  supplier_invoice_no: string
  expense_claim_id?: number | null
  note: string
  lines: PurchaseLineInput[]
  version?: number
}

/* ------------------------------------------------------------ 買掛・支払 */

export type PaymentAllocation = {
  payment_id: number
  payment_no: string
  paid_on: string
  method: string
  status: string
  payable_id: number
  purchase_no: string
  due_on: string
  amount: number
}

export type PayableSummary = {
  count: number
  amount: number
  paid: number
  remaining: number
  overdue_count: number
  overdue_amount: number
}

export type SupplierPayment = {
  id: number
  payment_no: string
  supplier_id: number
  supplier_name: string
  paid_on: string
  amount: number
  method: string
  method_label: string
  fee: number
  note: string
  status: string
  status_label: string
  cancelled_at: string | null
  cancel_reason: string
  version: number
  allocations?: PaymentAllocation[] | null
}

export type PaymentAllocationInput = { payable_id: number; amount: number }

export type PaymentInput = {
  supplier_id: number
  paid_on: string
  amount: number
  method: string
  fee: number
  note: string
  allocations: PaymentAllocationInput[]
  version?: number
}

/* ------------------------------------------------------------ 呼び出し */

type ListParams = {
  status?: string
  supplier_id?: number
  from?: string
  to?: string
  q?: string
  open?: string
  kind?: string
  unpaid?: string
  limit?: number
}


/* ------------------------------------------------------------ 在庫・受注から発注の下書き */

/** 発注点を下回っていて、まだ手配が足りない品目 */
export type StockShortage = {
  item_id: number
  code: string
  name: string
  unit: string
  unit_cost: number
  available_milli: number
  reorder_point_milli: number
  /** 発注の下書き・承認待ちで押さえている量（まだ相手には出していません） */
  draft_milli: number
  /** 承認済み・発注書を出した発注のうち、まだ届いていない量 */
  ordered_milli: number
  /** 下書きと発注済みを合わせた「手配中」の量 */
  on_order_milli: number
  /** 手配の状態（none / draft / ordered / received） */
  state: string
  state_label: string
  /** 手配を差し引いても足りない量（0 なら手配は足りています） */
  short_milli: number
  /** 足すとよい量（発注の単位で切り上げ） */
  suggest_milli: number
  order_lot_milli: number
  supplier_id: number | null
  supplier_name: string
  /** この品目を押さえている発注（下書きも含む） */
  orders: ItemOrder[] | null
  /** そのままでは選べない理由（空なら選べる） */
  reason: string
}

/** 品目を押さえている発注 1 件 */
export type ItemOrder = {
  order_id: number
  order_no: string
  supplier_name: string
  status: string
  status_label: string
  remain_milli: number
  /** まだ相手に出していない発注か */
  draft: boolean
  /** 受注から作った発注のときの元の受注 */
  source_order_no: string
}

/** 作った発注の下書き */
export type PurchaseDraft = {
  order_id: number
  order_no: string
  supplier_name: string
  lines: number
  total: number
}

/** 受注の明細と、そこからすでに発注した量 */
export type SalesOrderPurchaseLine = {
  order_line_id: number
  line_no: number
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  /** 売る側の単価（参考。発注の単価には写しません） */
  sell_price: number
  /** 下書き・承認待ちで押さえている量（まだ相手には出していません） */
  draft_milli: number
  /** 承認済み・発注書を出した発注で頼んである量 */
  ordered_milli: number
  /** 下書きと発注済みを合わせた「手配中」の量 */
  arranged_milli: number
  /** まだどこにも手配していない量 */
  remain_milli: number
  state: string
  state_label: string
}

/** この受注から起こした発注 */
export type LinkedPurchaseOrder = {
  order_id: number
  order_no: string
  supplier_name: string
  ordered_on: string
  status: string
  status_label: string
  total: number
}

export type SalesOrderPurchase = {
  sales_order_id: number
  sales_order_no: string
  subject: string
  customer_name: string
  due_on: string
  cancelled: boolean
  lines: SalesOrderPurchaseLine[] | null
  orders: LinkedPurchaseOrder[] | null
}

export const purchaseApi = {
  // 仕入先
  listSuppliers: (params: { q?: string; active?: string }) =>
    api.get<{ items: Supplier[] | null }>(`/api/suppliers${query(params)}`),
  getSupplier: (id: number) => api.get<{ supplier: Supplier }>(`/api/suppliers/${id}`),
  createSupplier: (input: SupplierInput) => api.post<{ supplier: Supplier }>('/api/suppliers', input),
  updateSupplier: (id: number, input: SupplierInput) =>
    api.put<{ supplier: Supplier }>(`/api/suppliers/${id}`, input),
  deleteSupplier: (id: number) => api.del<{ ok: boolean }>(`/api/suppliers/${id}`),

  // 発注
  listOrders: (params: ListParams) =>
    api.get<{ items: PurchaseOrder[] | null }>(`/api/purchase-orders${query(params)}`),
  getOrder: (id: number) => api.get<{ order: PurchaseOrder }>(`/api/purchase-orders/${id}`),
  createOrder: (input: OrderInput) => api.post<{ order: PurchaseOrder }>('/api/purchase-orders', input),
  updateOrder: (id: number, input: OrderInput) =>
    api.put<{ order: PurchaseOrder }>(`/api/purchase-orders/${id}`, input),
  deleteOrder: (id: number) => api.del<{ ok: boolean }>(`/api/purchase-orders/${id}`),
  orderAction: (id: number, body: { action: string; reason?: string; comment?: string }) =>
    api.post<{ order: PurchaseOrder }>(`/api/purchase-orders/${id}/action`, body),

  // 在庫から発注の下書きを作る（連携。使わない会社では口の側で断られます）
  stockShortages: (all?: boolean) =>
    api.get<{ items: StockShortage[] | null }>(
      `/api/purchase-orders/stock-shortages${all ? '?all=1' : ''}`),
  createFromStock: (body: {
    ordered_on: string; due_on?: string
    items: { item_id: number; supplier_id: number; quantity_milli: number }[]
  }) => api.post<{ orders: PurchaseDraft[] | null }>('/api/purchase-orders/from-stock', body),

  // 受注から発注の下書きを作る
  salesOrderForPurchase: (salesOrderID: number) =>
    api.get<SalesOrderPurchase>(`/api/orders/${salesOrderID}/purchase`),
  createFromSalesOrder: (salesOrderID: number, body: {
    supplier_id: number; ordered_on: string; due_on?: string; ship_to?: string
    lines: {
      order_line_id: number; quantity_milli: number; unit_price: number; tax_rate: number
      item_id?: number | null; project_id?: number | null
    }[]
  }) => api.post<PurchaseDraft>(`/api/orders/${salesOrderID}/purchase`, body),
  /** 受注の画面に出す「この受注から作った発注」（購買を使っていなければ空） */
  linkedPurchaseOrders: (salesOrderID: number) =>
    api.get<{ items: LinkedPurchaseOrder[] | null; available: boolean; can_create?: boolean }>(
      `/api/orders/${salesOrderID}/purchase-orders`),

  // 入荷・検収
  listReceipts: (params: ListParams) =>
    api.get<{ items: GoodsReceipt[] | null }>(`/api/goods-receipts${query(params)}`),
  getReceipt: (id: number) => api.get<{ receipt: GoodsReceipt }>(`/api/goods-receipts/${id}`),
  createReceipt: (input: ReceiptInput) => api.post<{ receipt: GoodsReceipt }>('/api/goods-receipts', input),
  updateReceipt: (id: number, input: ReceiptInput) =>
    api.put<{ receipt: GoodsReceipt }>(`/api/goods-receipts/${id}`, input),
  receiptAction: (id: number, body: { action: string; reason?: string }) =>
    api.post<{ receipt: GoodsReceipt }>(`/api/goods-receipts/${id}/action`, body),

  // 仕入
  listPurchases: (params: ListParams) =>
    api.get<{ items: Purchase[] | null }>(`/api/purchases${query(params)}`),
  getPurchase: (id: number) => api.get<{ purchase: Purchase }>(`/api/purchases/${id}`),
  preparePurchase: (goodsReceiptID: number) =>
    api.get<{ draft: PurchaseInput }>(`/api/purchases/prepare${query({ goods_receipt_id: goodsReceiptID })}`),
  createPurchase: (input: PurchaseInput) => api.post<{ purchase: Purchase }>('/api/purchases', input),
  updatePurchase: (id: number, input: PurchaseInput) =>
    api.put<{ purchase: Purchase }>(`/api/purchases/${id}`, input),
  deletePurchase: (id: number) => api.del<{ ok: boolean }>(`/api/purchases/${id}`),
  purchaseAction: (id: number, body: { action: string; reason?: string }) =>
    api.post<{ purchase: Purchase }>(`/api/purchases/${id}/action`, body),

  // 買掛・支払
  listPayables: (params: ListParams) =>
    api.get<{ items: Payable[] | null; summary: PayableSummary }>(`/api/payables${query(params)}`),
  getPayable: (id: number) => api.get<{ payable: Payable }>(`/api/payables/${id}`),
  openPayables: (supplierID: number, to?: string) =>
    api.get<{ items: Payable[] | null }>(`/api/payables/open${query({ supplier_id: supplierID, to })}`),
  listPayments: (params: ListParams) =>
    api.get<{ items: SupplierPayment[] | null }>(`/api/supplier-payments${query(params)}`),
  getPayment: (id: number) => api.get<{ payment: SupplierPayment }>(`/api/supplier-payments/${id}`),
  createPayment: (input: PaymentInput) =>
    api.post<{ payment: SupplierPayment }>('/api/supplier-payments', input),
  updatePayment: (id: number, input: PaymentInput) =>
    api.put<{ payment: SupplierPayment }>(`/api/supplier-payments/${id}`, input),
  cancelPayment: (id: number, reason: string) =>
    api.post<{ payment: SupplierPayment }>(`/api/supplier-payments/${id}/cancel`, { reason }),
}

/** 1/1000 単位の数量を読みやすくする。 */
export function milli(v: number): string {
  if (v % 1000 === 0) return String(v / 1000)
  return String(v / 1000)
}

/** 画面の入力（「1.5」など）を 1/1000 単位にする。 */
export function toMilli(v: string): number {
  const n = Number(v)
  if (!Number.isFinite(n)) return 0
  return Math.round(n * 1000)
}

export function emptyOrderLine(): OrderLineInput {
  return {
    item_id: null, item_name: '', spec: '', quantity_milli: 1000, unit: '個',
    unit_price: 0, tax_rate: 10, expense_category: '', note: '',
  }
}

export function emptySupplier(): SupplierInput {
  return {
    name: '', name_kana: '', supplier_type: 'corporate', postal_code: '', address1: '', address2: '',
    phone: '', fax: '', email: '', contact_department: '', staff_employee_id: null,
    closing_day: 31, payment_month_offset: 1, payment_day: 31, payment_method: 'bank',
    reg_no: '', customer_id: null, note: '', is_active: true, contacts: [],
  }
}
