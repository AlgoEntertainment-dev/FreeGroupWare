/** お客様（顧客）の一覧・登録・詳細。 */
import { useEffect, useState } from 'react'
import { Link, useLocation, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { Customer, CustomerContact, CustomerDetail, DuplicatesResponse } from '../../api/sales'
import { ACTIVITY_KINDS, CUSTOMER_TYPES, paymentTermLabel, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { claimTone } from '../../api/ops'
import { useSession } from '../../app/SessionContext'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField,
  TextField, fieldError, formatDate, formatYen,
} from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import {
  MoreDetails, SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard,
} from '../../components/form'
import { AttachmentPanel } from '../../components/AttachmentPanel'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ExportButtons } from '../../components/ExportButtons'
import {
  DepartmentFilter, DepartmentSelect, DocStatusBadge, Pager, SearchBox, StaffSelect, deptText, useFlash,
  useListParams, useNavigateAfterSave, withDepartment,
} from '../../components/sales'
import type { DepartmentValue } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const CUSTOMER_SORTS = {
  code: { label: 'コード', kind: 'code' },
  name: { label: '会社名・氏名', kind: 'text' },
  staff: { label: '自社の担当者', kind: 'text' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
  open_orders: { label: '進行中の受注', kind: 'number' },
  unpaid: { label: '未入金', kind: 'number' },
} satisfies SortDefs

export function CustomersPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)

  const q = list.get('q')
  const all = list.get('all') === '1'
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, CUSTOMER_SORTS)
  const filters = { q, all: all ? '1' : undefined, department_id: dept, ...sorter.params }

  const { data, isLoading, error } = useQuery({
    queryKey: ['customers', q, all, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Customer>>(`/api/customers${query({ ...filters, page, per_page: perPage })}`),
  })

  const items = data?.items ?? []
  const canCreate = session.can('sales.customer:create')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>お客様</h1>
          <p className="page-description">
            取引先の連絡先・締日・支払条件と、これまでの取引をまとめて管理します。
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/customers/export${query(filters)}`} label="お客様の一覧" />
        {canCreate && <Link to="/customers/new" className="btn btn-save">＋ お客様を登録する</Link>}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="会社名・フリガナ・電話番号・コードで探す" />
          <DepartmentFilter perm="sales.customer:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
          <div className="checkbox-row mb-0">
            <input
              type="checkbox" id="customers-all" checked={all}
              onChange={(e) => list.set({ all: e.target.checked ? '1' : '' })}
            />
            <label htmlFor="customers-all" style={{ fontWeight: 400, marginBottom: 0 }}>
              取引をやめたお客様も表示する
            </label>
          </div>
        </div>
        <SortNote sorter={sorter} />

        {isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          q || dept ? (
            <EmptyState icon="🔍" title="条件に合うお客様が見つかりません" hint="別の言葉で探すか、条件を消してください。" />
          ) : (
            <EmptyState
              icon="🤝"
              title="お客様がまだ登録されていません"
              hint="見積や請求書を作るには、先にお客様を登録します。会社名と連絡先だけで登録できます。"
              action={canCreate ? <Link to="/customers/new" className="btn btn-save">最初のお客様を登録する</Link> : undefined}
            />
          )
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="code" />
                  <SortTh sorter={sorter} k="name" />
                  <th>電話</th>
                  <th>締日・支払</th>
                  <SortTh sorter={sorter} k="staff" />
                  <SortTh sorter={sorter} k="department" />
                  <SortTh sorter={sorter} k="open_orders" className="num" />
                  <SortTh sorter={sorter} k="unpaid" className="num" />
                </tr>
              </thead>
              <tbody>
                {items.map((c) => (
                  <tr key={c.id}>
                    <td className="mono nowrap">{c.code}</td>
                    <td>
                      <Link to={`/customers/${c.id}`}>{c.name}</Link>
                      {!c.is_active && <> <Badge tone="gray">取引停止</Badge></>}
                      {c.name_kana && <div className="text-sm text-weak">{c.name_kana}</div>}
                    </td>
                    <td className="nowrap">{c.phone}</td>
                    <td className="text-sm">{paymentTermLabel(c.closing_day, c.payment_month_offset, c.payment_day)}</td>
                    <td>{c.staff_name}</td>
                    <td className="text-sm nowrap">{deptText(c.department_name)}</td>
                    <td className="num">{c.open_order_count ? `${c.open_order_count} 件` : '—'}</td>
                    <td className="num">{c.unpaid_amount ? formatYen(c.unpaid_amount) : '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={page} perPage={perPage} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>

    </>
  )
}

/* ------------------------------------------------------------ 登録・変更 */

interface CustomerForm {
  code: string
  name: string
  name_kana: string
  customer_type: string
  postal_code: string
  address1: string
  address2: string
  phone: string
  fax: string
  email: string
  contact_department: string
  staff_employee_id: number | null
  /** 担当部署（自社）。undefined は、まだ選んでいない（新しく登録するとき） */
  department_id: DepartmentValue
  closing_day: number
  payment_month_offset: number
  payment_day: number
  note: string
  is_active: boolean
  version: number
}

const EMPTY_CUSTOMER: CustomerForm = {
  code: '', name: '', name_kana: '', customer_type: 'corporate', postal_code: '', address1: '', address2: '',
  phone: '', fax: '', email: '', contact_department: '', staff_employee_id: null, department_id: undefined,
  closing_day: 31, payment_month_offset: 1, payment_day: 31, note: '', is_active: true, version: 0,
}

function toCustomerForm(c: Customer): CustomerForm {
  return {
    code: c.code, name: c.name, name_kana: c.name_kana, customer_type: c.customer_type,
    postal_code: c.postal_code, address1: c.address1, address2: c.address2, phone: c.phone, fax: c.fax,
    email: c.email, contact_department: c.contact_department, staff_employee_id: c.staff_employee_id,
    department_id: c.department_id,
    closing_day: c.closing_day, payment_month_offset: c.payment_month_offset, payment_day: c.payment_day,
    note: c.note, is_active: c.is_active, version: c.version,
  }
}

const DAY_OPTIONS = [
  ...Array.from({ length: 30 }, (_, i) => ({ value: String(i + 1), label: `${i + 1}日` })),
  { value: '31', label: '月末' },
]

const MONTH_OFFSET_OPTIONS = [
  { value: '0', label: '当月' },
  { value: '1', label: '翌月' },
  { value: '2', label: '翌々月' },
  { value: '3', label: '3か月後' },
]

/** 戻り先として受け付けるのは、このアプリの中のパスだけ。 */
function safeReturnPath(v: string | null): string | null {
  if (!v || !v.startsWith('/') || v.startsWith('//')) return null
  return v
}

/** 画面の切り替えで入力内容が混ざらないよう、ID ごとに作り直す。 */
export function CustomerEditPage() {
  const { id } = useParams<{ id: string }>()
  return <CustomerEditForm key={id ?? 'new'} />
}

function CustomerEditForm() {
  const { id } = useParams<{ id: string }>()
  const isNew = !id
  const customerId = Number(id ?? 0)
  const session = useSession()
  const queryClient = useQueryClient()
  const location = useLocation()
  const after = useNavigateAfterSave()
  const returnTo = safeReturnPath(new URLSearchParams(location.search).get('return'))
  // 登録の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても 1 件だけ登録される）
  const createKey = useSubmitKey()
  const confirm = useConfirmPopup()

  const existing = useQuery({
    queryKey: ['customer', customerId],
    queryFn: () => api.get<CustomerDetail>(`/api/customers/${customerId}`),
    enabled: !isNew,
  })

  const [form, setForm] = useState<CustomerForm | null>(null)
  const [baseline, setBaseline] = useState('')
  useEffect(() => {
    if (form) return
    if (isNew) {
      const f = { ...EMPTY_CUSTOMER, staff_employee_id: session.user?.employee_id ?? null }
      setForm(f)
      setBaseline(JSON.stringify(f))
    } else if (existing.data) {
      const f = toCustomerForm(existing.data.customer)
      setForm(f)
      setBaseline(JSON.stringify(f))
    }
  }, [isNew, existing.data, form, session.user])

  const dirty = form !== null && JSON.stringify(form) !== baseline
  const blocker = useUnsavedGuard(dirty && !after.leaving)

  // 二重登録の確認（入力が止まってから調べる）
  const nameForCheck = form?.name.trim() ?? ''
  const phoneForCheck = form?.phone.trim() ?? ''
  const [check, setCheck] = useState({ name: '', phone: '' })
  useEffect(() => {
    const t = window.setTimeout(() => setCheck({ name: nameForCheck, phone: phoneForCheck }), 400)
    return () => window.clearTimeout(t)
  }, [nameForCheck, phoneForCheck])
  const duplicates = useQuery({
    queryKey: ['customer-duplicates', check.name, check.phone, customerId],
    queryFn: () => api.get<DuplicatesResponse>(
      `/api/customers/duplicates${query({ name: check.name, phone: check.phone, exclude_id: customerId || undefined })}`,
    ),
    enabled: check.name.length >= 2 || check.phone.length >= 6,
  })

  const save = useMutation({
    mutationFn: (f: CustomerForm) => {
      const { department_id: dept, ...rest } = f
      const body = withDepartment(rest, dept, existing.data?.customer.department_id)
      return isNew
        ? createKey.run((key) => api.post<{ id: number }>('/api/customers', { ...body, request_key: key }))
        : api.patch<Customer>(`/api/customers/${customerId}`, { ...body, request_key: '' }).then((c) => ({ id: c.id }))
    },
    onSuccess: async ({ id: savedId }) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['customers'] }),
        queryClient.invalidateQueries({ queryKey: ['customer-options'] }),
        queryClient.invalidateQueries({ queryKey: ['customer', savedId] }),
      ])
      if (returnTo) {
        after.go(`${returnTo}${returnTo.includes('?') ? '&' : '?'}customer_id=${savedId}`,
          { saved: 'お客様を登録しました。続けて入力してください。' })
      } else {
        after.go(`/customers/${savedId}`, { saved: isNew ? 'お客様を登録しました。' : 'お客様の情報を更新しました。' })
      }
    },
  })

  if (!isNew && existing.isLoading) return <Loading />
  if (!isNew && existing.error) return <ErrorBox error={existing.error} />
  if (!form) return <Loading />

  const set = (patch: Partial<CustomerForm>) => setForm({ ...form, ...patch })
  // 新しく登録するとき、はじめに自動で選ぶ担当部署は「入力した内容」に数えない（何も入力していないのに未保存の確認が出ないように）
  const setDepartment = (v: DepartmentValue) => {
    const next = { ...form, department_id: v }
    if (form.department_id === undefined && JSON.stringify(form) === baseline) setBaseline(JSON.stringify(next))
    setForm(next)
  }
  const dupItems = duplicates.data?.items ?? []
  const dupHidden = duplicates.data?.hidden_count ?? 0

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{isNew ? 'お客様を登録する' : `${form.name} の情報を直す`}</h1>
          <p className="page-description">
            {isNew
              ? '会社名と連絡先だけで登録できます。そのほかの項目はあとからでも入力できます。'
              : '変更した内容は、これから作る見積・請求書に使われます。すでに確定した見積・登録した納品・発行した請求書は、そのときの宛名のまま変わりません（発行した時点の内容で固定しています）。'}
          </p>
        </div>
      </div>

      <ErrorBox error={save.error} />

      <form
        onSubmit={(e) => {
          e.preventDefault()
          void (async () => {
            // 登録済みのお客様を直すときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
            if (!isNew && !(await confirm({
              title: 'この内容でお客様の情報を更新しますか？',
              message: (
                <>
                  <p>
                    「{form.name}」の情報を、入力した内容に更新します。これから作る見積・請求書に使われます。
                    すでに確定した見積・登録した納品・発行した請求書は、そのときの宛名のまま変わりません
                    （発行した時点の内容で固定しています）。
                  </p>
                  {existing.data?.customer.is_active && !form.is_active && (
                    <p>「取引中」のチェックを外したため、見積などの選択肢に出なくなります（記録は残ります）。</p>
                  )}
                </>
              ),
              confirmLabel: 'この内容に更新する', variant: 'save',
            }))) return
            save.mutate(form)
          })()
        }}
      >
        <div className="card">
          <h2>基本情報</h2>
          <div className="form-grid">
            <TextField
              label="会社名・氏名" required value={form.name} placeholder="例）株式会社サンプル商事"
              onChange={(v) => set({ name: v })} error={fieldError(save.error, 'name')}
            />
            <TextField
              label="フリガナ" value={form.name_kana} onChange={(v) => set({ name_kana: v })}
              hint="一覧の並び順と検索に使います。"
            />
            <SelectField
              label="区分" value={form.customer_type} onChange={(v) => set({ customer_type: v })}
              options={CUSTOMER_TYPES} hint="個人のお客様は、帳票の宛名が「様」になります。"
              error={fieldError(save.error, 'customer_type')}
            />
            <TextField label="電話番号" type="tel" value={form.phone} onChange={(v) => set({ phone: v })} />
            <TextField label="メールアドレス" type="email" value={form.email} onChange={(v) => set({ email: v })} />
            <TextField
              label="先方の部署" value={form.contact_department} onChange={(v) => set({ contact_department: v })}
              hint="担当者を指定しない帳票では「○○部 御中」と印字されます。"
            />
            <TextField
              label="郵便番号" value={form.postal_code} onChange={(v) => set({ postal_code: v })}
              placeholder="例）100-0001"
            />
            <TextField label="住所" value={form.address1} onChange={(v) => set({ address1: v })} />
            <TextField label="建物名など" value={form.address2} onChange={(v) => set({ address2: v })} />
            <DepartmentSelect
              perm={isNew ? 'sales.customer:create' : 'sales.customer:update'}
              value={form.department_id} onChange={setDepartment}
              currentName={existing.data?.customer.department_name}
              error={fieldError(save.error, 'department_id')}
            />
          </div>

          {(dupItems.length > 0 || dupHidden > 0) && (
            <Notice tone="warn" title="同じお客様がすでに登録されているかもしれません">
              {dupItems.length > 0 && (
                <ul>
                  {dupItems.map((d) => (
                    <li key={d.id}>
                      <Link to={`/customers/${d.id}`}>{d.name}</Link>（{d.code}{d.phone && `／${d.phone}`}）… {d.reason}
                    </li>
                  ))}
                </ul>
              )}
              {dupHidden > 0 && (
                <p>
                  ほかの部署に、名前か電話番号が近いお客様が {dupHidden} 件あります（見る権限が無いため、詳しくは表示できません）。
                </p>
              )}
              <p className="mb-0">別のお客様であれば、このまま登録できます。</p>
            </Notice>
          )}
        </div>

        <div className="card">
          <h2>請求の条件</h2>
          <p className="mb-0">
            いまの設定：<strong>{paymentTermLabel(form.closing_day, form.payment_month_offset, form.payment_day)}</strong>
          </p>
          <p className="text-sm text-weak">請求書の入金予定日を自動で計算するのに使います。</p>
          <MoreDetails label="締日と入金予定日を変える">
            <div className="form-grid">
              <SelectField
                label="締日" value={String(form.closing_day)} onChange={(v) => set({ closing_day: Number(v) })}
                options={DAY_OPTIONS} error={fieldError(save.error, 'closing_day')}
              />
              <SelectField
                label="入金予定の月" value={String(form.payment_month_offset)}
                onChange={(v) => set({ payment_month_offset: Number(v) })}
                options={MONTH_OFFSET_OPTIONS} error={fieldError(save.error, 'payment_month_offset')}
              />
              <SelectField
                label="入金予定日" value={String(form.payment_day)} onChange={(v) => set({ payment_day: Number(v) })}
                options={DAY_OPTIONS} error={fieldError(save.error, 'payment_day')}
              />
            </div>
          </MoreDetails>
        </div>

        <div className="card">
          <h2>そのほか</h2>
          <MoreDetails label="顧客コード・FAX・担当者・メモを入力する" defaultOpen={!isNew}>
            <div className="form-grid">
              <TextField
                label="顧客コード" value={form.code} onChange={(v) => set({ code: v })}
                hint={isNew ? '空欄のままにすると、自動で番号を付けます。' : undefined}
                error={fieldError(save.error, 'code')}
              />
              <TextField label="FAX" type="tel" value={form.fax} onChange={(v) => set({ fax: v })} />
              <StaffSelect
                value={form.staff_employee_id} onChange={(v) => set({ staff_employee_id: v })}
                hint="このお客様を主に担当する社員です。"
              />
            </div>
            <TextAreaField
              label="メモ（社内向け）" value={form.note} onChange={(v) => set({ note: v })}
              hint="帳票には印字されません。"
            />
            {!isNew && (
              <div className="checkbox-row">
                <input
                  type="checkbox" id="customer-active" checked={form.is_active}
                  onChange={(e) => set({ is_active: e.target.checked })}
                />
                <label htmlFor="customer-active" style={{ fontWeight: 400, marginBottom: 0 }}>
                  取引中（チェックを外すと、見積などの選択肢に出なくなります。記録は残ります）
                </label>
              </div>
            )}
          </MoreDetails>
        </div>

        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <Link to={isNew ? '/customers' : `/customers/${customerId}`} className="btn">やめる</Link>
          <SaveButton busy={save.isPending}>{isNew ? 'このお客様を登録する' : 'この内容に更新する'}</SaveButton>
        </div>
      </form>

      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------------ 詳細 */

interface ContactForm {
  id: number
  name: string
  name_kana: string
  title: string
  department: string
  phone: string
  mobile: string
  email: string
  is_primary: boolean
  note: string
  version: number
}

const EMPTY_CONTACT: ContactForm = {
  id: 0, name: '', name_kana: '', title: '', department: '', phone: '', mobile: '', email: '',
  is_primary: false, note: '', version: 0,
}

const EMPTY_ACTIVITY = { occurred_on: '', kind: 'visit', summary: '', detail: '', contact_id: 0 }

export function CustomerDetailPage() {
  const { id } = useParams<{ id: string }>()
  const customerId = Number(id)
  const session = useSession()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  const saved = useSaveFeedback()
  useFlash(saved)

  const { data, isLoading, error } = useQuery({
    queryKey: ['customer', customerId],
    queryFn: () => api.get<CustomerDetail>(`/api/customers/${customerId}`),
  })

  const [contact, setContact] = useState<ContactForm | null>(null)
  const [removingContact, setRemovingContact] = useState<CustomerContact | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [activity, setActivity] = useState({ ...EMPTY_ACTIVITY, occurred_on: todayISO() })
  const confirm = useConfirmPopup()

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['customer', customerId] })

  // 担当者・対応履歴の登録の送信の識別子（api/submit.ts の決まり）
  const contactKey = useSubmitKey()
  const activityKey = useSubmitKey()
  const saveContact = useMutation({
    mutationFn: (c: ContactForm) => {
      // 送るのは、サーバーが受け付ける項目だけ（「編集」では一覧の行をそのまま入れるため customer_id なども混ざり、
      // サーバーが「送信内容を読み取れませんでした」で断っていた。全画面の監査で発見）
      const body = {
        name: c.name, name_kana: c.name_kana, title: c.title, department: c.department, phone: c.phone,
        mobile: c.mobile, email: c.email, is_primary: c.is_primary, note: c.note, version: c.version,
      }
      return c.id
        ? api.patch(`/api/customers/${customerId}/contacts/${c.id}`, body)
        : contactKey.run((key) => api.post(`/api/customers/${customerId}/contacts`, { ...body, request_key: key }))
    },
    onSuccess: async (_d, c) => {
      setContact(null)
      saved.succeed(c.id ? '担当者の情報を更新しました。' : '担当者を登録しました。')
      await refresh()
    },
  })

  const addActivity = useMutation({
    mutationFn: () => activityKey.run((key) => api.post(`/api/customers/${customerId}/activities`, {
      occurred_on: activity.occurred_on, kind: activity.kind, summary: activity.summary, detail: activity.detail,
      contact_id: activity.contact_id || null, employee_id: session.user?.employee_id ?? null, request_key: key,
    })),
    onSuccess: async () => {
      setActivity({ ...EMPTY_ACTIVITY, occurred_on: todayISO() })
      saved.succeed('対応履歴を登録しました。')
      await refresh()
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null

  const c = data.customer
  const canUpdate = session.can('sales.customer:update')
  const canQuote = session.can('sales.quote:create') && session.hasModule('quote')
  const quotes = data.recent.quotes ?? []
  const orders = data.recent.orders ?? []
  const deliveries = data.recent.deliveries ?? []
  const invoices = data.recent.invoices ?? []
  const claims = data.recent.claims ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            {c.name}{c.customer_type === 'individual' ? ' 様' : ''}{' '}
            {!c.is_active && <Badge tone="gray">取引停止</Badge>}
          </h1>
          <p className="page-description">
            <span className="mono">{c.code}</span>{c.name_kana && `　${c.name_kana}`}
          </p>
        </div>
        <div className="spacer" />
        {canQuote && c.is_active && (
          <Link to={`/quotes/new?customer_id=${c.id}`} className="btn btn-save">＋ このお客様の見積を作る</Link>
        )}
        {canUpdate && <Link to={`/customers/${c.id}/edit`} className="btn">内容を直す</Link>}
        {session.can('sales.customer:delete') && (
          <button type="button" className="btn btn-outline-danger" onClick={() => setDeleting(true)}>削除</button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />

      <div className="two-col">
        <div className="card">
          <h2>連絡先</h2>
          <table className="kv">
            <tbody>
              <tr>
                <th>住所</th>
                <td>{[c.postal_code && `〒${c.postal_code}`, c.address1, c.address2].filter(Boolean).join(' ') || '—'}</td>
              </tr>
              <tr><th>電話</th><td>{c.phone || '—'}</td></tr>
              <tr><th>FAX</th><td>{c.fax || '—'}</td></tr>
              <tr><th>メール</th><td>{c.email || '—'}</td></tr>
              <tr><th>先方の部署</th><td>{c.contact_department || '—'}</td></tr>
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>取引の条件</h2>
          <table className="kv">
            <tbody>
              <tr><th>締日・支払</th><td>{paymentTermLabel(c.closing_day, c.payment_month_offset, c.payment_day)}</td></tr>
              <tr><th>自社の担当者</th><td>{c.staff_name || '—'}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(c.department_name)}</td></tr>
              <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{c.note || '—'}</td></tr>
            </tbody>
          </table>
        </div>
      </div>

      <div className="card">
        <div className="card-head">
          <h2>先方の担当者</h2>
          {canUpdate && (
            <button type="button" className="btn btn-sm" onClick={() => setContact({ ...EMPTY_CONTACT })}>
              ＋ 担当者を登録する
            </button>
          )}
        </div>
        {data.contacts.length === 0 ? (
          <p className="text-weak mb-0">
            まだ登録されていません。見積書の宛名に「○○様」と載せたいときに登録します。
          </p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>お名前</th><th>部署・役職</th><th>電話</th><th>メール</th><th></th></tr>
              </thead>
              <tbody>
                {data.contacts.map((p) => (
                  <tr key={p.id}>
                    <td>
                      {p.name}{p.is_primary && <> <Badge tone="blue">主担当</Badge></>}
                      {p.name_kana && <div className="text-sm text-weak">{p.name_kana}</div>}
                    </td>
                    <td>{[p.department, p.title].filter(Boolean).join('　')}</td>
                    <td>{[p.phone, p.mobile].filter(Boolean).join(' ／ ')}</td>
                    <td>{p.email}</td>
                    <td className="actions">
                      {canUpdate && (
                        <>
                          <button type="button" className="btn btn-sm" onClick={() => setContact({ ...p })}>編集</button>{' '}
                          <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setRemovingContact(p)}>
                            外す
                          </button>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <h2>対応履歴</h2>
        {canUpdate && (
          <form
            className="activity-form"
            onSubmit={(e) => { e.preventDefault(); addActivity.mutate() }}
          >
            <ErrorBox error={addActivity.error} />
            <div className="form-grid">
              <TextField
                label="日付" type="date" required value={activity.occurred_on}
                onChange={(v) => setActivity({ ...activity, occurred_on: v })}
                error={fieldError(addActivity.error, 'occurred_on')}
              />
              <SelectField
                label="種類" value={activity.kind} onChange={(v) => setActivity({ ...activity, kind: v })}
                options={ACTIVITY_KINDS}
              />
              <SelectField
                label="先方の担当者" value={activity.contact_id ? String(activity.contact_id) : ''}
                onChange={(v) => setActivity({ ...activity, contact_id: Number(v || 0) })}
                options={[{ value: '', label: '（指定しない）' }, ...data.contacts.map((p) => ({ value: String(p.id), label: p.name }))]}
              />
              <TextField
                label="内容" required value={activity.summary} placeholder="例）見積の説明に訪問"
                onChange={(v) => setActivity({ ...activity, summary: v })}
                error={fieldError(addActivity.error, 'summary')}
              />
            </div>
            <MoreDetails label="くわしいメモを書く">
              <TextAreaField label="くわしいメモ" value={activity.detail} onChange={(v) => setActivity({ ...activity, detail: v })} />
            </MoreDetails>
            <SaveButton busy={addActivity.isPending} busyLabel="登録しています…">対応履歴に追加する</SaveButton>
          </form>
        )}
        {data.activities.length === 0 ? (
          <p className="text-weak mb-0" style={{ marginTop: 12 }}>まだ対応履歴はありません。</p>
        ) : (
          <ul className="timeline" style={{ marginTop: 12 }}>
            {data.activities.map((a) => (
              <li key={a.id}>
                <div className="when">
                  {formatDate(a.occurred_on)}　{a.kind_label}
                  {a.contact_name && `　${a.contact_name} 様`}
                  {a.staff_name && `　（対応: ${a.staff_name}）`}
                </div>
                <div><strong>{a.summary}</strong></div>
                {a.detail && <div className="text-sm" style={{ whiteSpace: 'pre-wrap' }}>{a.detail}</div>}
              </li>
            ))}
          </ul>
        )}
      </div>

      {(quotes.length > 0 || orders.length > 0 || deliveries.length > 0 || invoices.length > 0 || claims.length > 0) && (
        <div className="card">
          <h2>最近の取引</h2>
          {quotes.length > 0 && (
            <>
              <h3>見積</h3>
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {quotes.map((x) => (
                      <tr key={x.id}>
                        <td className="mono nowrap"><Link to={`/quotes/${x.id}`}>{x.quote_no}</Link></td>
                        <td className="nowrap">{formatDate(x.quoted_on)}</td>
                        <td>{x.subject}</td>
                        <td className="num">{formatYen(x.total)}</td>
                        <td><DocStatusBadge status={x.order_id ? 'confirmed' : x.status} label={x.status_label} /></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <p className="text-sm"><Link to={`/quotes?customer_id=${c.id}`}>このお客様の見積をすべて見る</Link></p>
            </>
          )}
          {orders.length > 0 && (
            <>
              <h3>受注</h3>
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {orders.map((o) => (
                      <tr key={o.id}>
                        <td className="mono nowrap"><Link to={`/orders/${o.id}`}>{o.order_no}</Link></td>
                        <td className="nowrap">{formatDate(o.ordered_on)}</td>
                        <td>{o.subject}</td>
                        <td className="num">{formatYen(o.total)}</td>
                        <td><DocStatusBadge status={o.status} label={o.status_label} /></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
          {deliveries.length > 0 && (
            <>
              <h3>納品</h3>
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {deliveries.map((d) => (
                      <tr key={d.id}>
                        <td className="mono nowrap"><Link to={`/deliveries/${d.id}`}>{d.delivery_no}</Link></td>
                        <td className="nowrap">{formatDate(d.delivered_on)}</td>
                        <td>{d.subject}</td>
                        <td className="num">{formatYen(d.total)}</td>
                        <td><DocStatusBadge status={d.status} label={d.status_label} /></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
          {invoices.length > 0 && (
            <>
              <h3>請求書</h3>
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {invoices.map((i) => (
                      <tr key={i.id}>
                        <td className="mono nowrap"><Link to={`/invoices/${i.id}`}>{i.invoice_no}</Link></td>
                        <td className="nowrap">{formatDate(i.invoiced_on)}</td>
                        <td className="num">{formatYen(i.total)}</td>
                        <td><DocStatusBadge status={i.status} label={i.status_label} /></td>
                        <td>{i.payment_state}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
          {claims.length > 0 && (
            <>
              <h3>クレーム</h3>
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {claims.map((x) => (
                      <tr key={x.id}>
                        <td className="mono nowrap"><Link to={`/claims/${x.id}`}>{x.claim_no}</Link></td>
                        <td className="nowrap">{formatDate(x.received_on)}</td>
                        <td>{x.title}</td>
                        <td><Badge tone={claimTone(x.status)}>{x.status_label}</Badge></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
        </div>
      )}

      <div className="card">
        <AttachmentPanel ownerType="customer" ownerId={c.id} canEdit={canUpdate} />
      </div>


      {contact && (
        <div className="dialog-backdrop" onClick={() => setContact(null)}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>{contact.id ? '担当者を編集' : '担当者を登録'}</h2>
            <ErrorBox error={saveContact.error} />
            <form
              onSubmit={(e) => {
                e.preventDefault()
                void (async () => {
                  // 登録済みの担当者を直すときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
                  const otherPrimary = contact.is_primary ? data.contacts.find((p) => p.is_primary && p.id !== contact.id) : undefined
                  if (contact.id && !(await confirm({
                    title: 'この内容で担当者の情報を更新しますか？',
                    message: (
                      <p>
                        「{contact.name}」の情報を、入力した内容に更新します。
                        {otherPrimary && `主担当にするため、「${otherPrimary.name}」は主担当ではなくなります。`}
                      </p>
                    ),
                    confirmLabel: 'この内容に更新する', variant: 'save',
                  }))) return
                  saveContact.mutate(contact)
                })()
              }}
            >
              <TextField
                label="お名前" required value={contact.name} onChange={(v) => setContact({ ...contact, name: v })}
                error={fieldError(saveContact.error, 'name')}
              />
              <TextField label="フリガナ" value={contact.name_kana} onChange={(v) => setContact({ ...contact, name_kana: v })} />
              <div className="form-grid">
                <TextField label="部署" value={contact.department} onChange={(v) => setContact({ ...contact, department: v })} />
                <TextField label="役職" value={contact.title} onChange={(v) => setContact({ ...contact, title: v })} />
                <TextField label="電話" type="tel" value={contact.phone} onChange={(v) => setContact({ ...contact, phone: v })} />
                <TextField label="携帯" type="tel" value={contact.mobile} onChange={(v) => setContact({ ...contact, mobile: v })} />
              </div>
              <TextField label="メール" type="email" value={contact.email} onChange={(v) => setContact({ ...contact, email: v })} />
              <div className="checkbox-row">
                <input
                  type="checkbox" id="contact-primary" checked={contact.is_primary}
                  onChange={(e) => setContact({ ...contact, is_primary: e.target.checked })}
                />
                <label htmlFor="contact-primary" style={{ fontWeight: 400, marginBottom: 0 }}>主担当にする</label>
              </div>
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setContact(null)} disabled={saveContact.isPending}>
                  キャンセル
                </button>
                <SaveButton busy={saveContact.isPending}>{contact.id ? 'この内容に更新する' : 'この担当者を登録する'}</SaveButton>
              </div>
            </form>
          </div>
        </div>
      )}

      {removingContact && (
        <DeleteDialog
          kind="customer_contact" id={removingContact.id} label={removingContact.name}
          path={`/api/customers/${customerId}/contacts/${removingContact.id}`}
          title="この担当者を一覧から外しますか？" confirmLabel="一覧から外す（ごみ箱へ）"
          note={<p className="text-sm text-weak">作成済みの見積に載っている名前は変わりません。</p>}
          onCancel={() => setRemovingContact(null)}
          onDeleted={async (_res, message) => {
            setRemovingContact(null)
            saved.succeed(message)
            await refresh()
          }}
        />
      )}

      {deleting && (
        <DeleteDialog
          kind="customer" id={c.id} label={c.name} path={`/api/customers/${c.id}`}
          note={<p className="text-sm text-weak">見積・受注・請求などの記録があるお客様は削除できません。その場合は「内容を直す」で「取引中」のチェックを外してください。</p>}
          onCancel={() => setDeleting(false)}
          onDeleted={async (_res, message) => {
            setDeleting(false)
            await queryClient.invalidateQueries({ queryKey: ['customers'] })
            await queryClient.invalidateQueries({ queryKey: ['customer-options'] })
            after.go('/customers', { saved: message })
          }}
        />
      )}
    </>
  )
}
