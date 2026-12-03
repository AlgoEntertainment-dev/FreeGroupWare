/** 見積の一覧・作成・詳細。 */
import { useEffect, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { CustomerDetail, DocAction, Quote } from '../../api/sales'
import { addDaysISO, normalizeNumberInput, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { useSession } from '../../app/SessionContext'
import {
  ConfirmDialog, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import {
  MoreDetails, SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard,
} from '../../components/form'
import { docLinkApi } from '../../api/bizlink'
import { AttachmentPanel } from '../../components/AttachmentPanel'
import { DocActivities } from '../../components/ActivityDocs'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ExportButtons } from '../../components/ExportButtons'
import {
  ActionBar, ApprovalNotice, CustomerSelect, DepartmentFilter, DepartmentSelect, DocStatusBadge, FlowStepper,
  FreezeLegacyDialog, IssuedDocument, LineEditor, LinesTable, Pager, ReasonDialog, SearchBox, StaffSelect, TotalsBox,
  deptText, downloadFile, emptyLine, lineErrors, lineFromDoc, linesToRequest, openDocument, useCalc, useFlash,
  useListParams, useNavigateAfterSave, withDepartment,
} from '../../components/sales'
import type { DepartmentValue, LineInput } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

const QUOTE_STATUSES = [
  { value: '', label: 'すべての状態' },
  { value: 'draft', label: '作成中' },
  { value: 'pending', label: '承認待ち' },
  { value: 'confirmed', label: '確定' },
  { value: 'lost', label: '失注' },
  { value: 'expired', label: '期限切れ' },
]

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const QUOTE_SORTS = {
  quote_no: { label: '見積番号', kind: 'code' },
  quoted_on: { label: '見積日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  subject: { label: '件名', kind: 'text' },
  total: { label: '合計（税込）', kind: 'number' },
  staff: { label: '担当', kind: 'text' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
} satisfies SortDefs

export function QuotesPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)

  const q = list.get('q')
  const status = list.get('status')
  const customerId = Number(list.get('customer_id') || 0)
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, QUOTE_SORTS)
  const filters = { q, status, customer_id: customerId || undefined, department_id: dept, ...sorter.params }

  const { data, isLoading, error } = useQuery({
    queryKey: ['quotes', q, status, customerId, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Quote>>(`/api/quotes${query({ ...filters, page, per_page: perPage })}`),
  })

  const items = data?.items ?? []
  const canCreate = session.can('sales.quote:create')
  const filtered = Boolean(q || status || customerId || dept)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>見積</h1>
          <p className="page-description">見積の作成・承認・受注への切り替えを行います。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/quotes/export${query(filters)}`} label="見積の一覧" />
        {canCreate && (
          <Link to={`/quotes/new${customerId ? `?customer_id=${customerId}` : ''}`} className="btn btn-save">
            ＋ 見積を作成する
          </Link>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="見積番号・件名・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
            {QUOTE_STATUSES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
          <DepartmentFilter perm="sales.quote:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
          {customerId > 0 && (
            <span className="filter-chip">
              お客様で絞り込み中
              <button type="button" className="btn btn-sm" onClick={() => list.set({ customer_id: '' })}>解除</button>
            </span>
          )}
        </div>

        <SortNote sorter={sorter} />

        {isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          filtered ? (
            <EmptyState icon="🔍" title="条件に合う見積はありません" hint="条件を変えるか、消してください。" />
          ) : (
            <EmptyState
              icon="📄"
              title="見積はまだありません"
              hint="お客様を選んで、品名・数量・単価を入れるだけで見積書ができます。"
              action={canCreate ? <Link to="/quotes/new" className="btn btn-save">最初の見積を作成する</Link> : undefined}
            />
          )
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="quote_no" />
                  <SortTh sorter={sorter} k="quoted_on" />
                  <SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="subject" />
                  <SortTh sorter={sorter} k="total" className="num" />
                  <th>状態</th>
                  <SortTh sorter={sorter} k="staff" />
                  <SortTh sorter={sorter} k="department" />
                </tr>
              </thead>
              <tbody>
                {items.map((x) => (
                  <tr key={x.id}>
                    <td className="mono nowrap"><Link to={`/quotes/${x.id}`}>{x.quote_no}</Link></td>
                    <td className="nowrap">{formatDate(x.quoted_on)}</td>
                    <td>{x.customer_name}</td>
                    <td>{x.subject}</td>
                    <td className="num">{formatYen(x.total)}</td>
                    <td><DocStatusBadge status={x.order_id ? 'confirmed' : x.status} label={x.status_label} /></td>
                    <td>{x.staff_name}</td>
                    <td className="text-sm nowrap">{deptText(x.department_name)}</td>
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

/* ------------------------------------------------------------ 作成・変更 */

interface QuoteForm {
  customer_id: number
  contact_id: number | null
  subject: string
  quoted_on: string
  valid_until: string
  staff_employee_id: number | null
  /** 担当部署（自社）。undefined は、まだ選んでいない（新しく作るとき） */
  department_id: DepartmentValue
  discount: string
  note: string
  internal_note: string
  lines: LineInput[]
  version: number
}

/** 変更の有無を比べるための写し（行の内部キーは比べない）。 */
function snapshot(f: QuoteForm): string {
  return JSON.stringify([
    f.customer_id, f.contact_id, f.subject, f.quoted_on, f.valid_until, f.staff_employee_id, f.discount,
    f.note, f.internal_note, f.department_id === undefined ? 'auto' : f.department_id,
    f.lines.map((l) => [l.id, l.item_name, l.spec, l.quantity, l.unit, l.unit_price, l.tax_rate, l.note]),
  ])
}

/** 画面の切り替えで入力内容が混ざらないよう、ID ごとに作り直す。 */
export function QuoteEditPage() {
  const { id } = useParams<{ id: string }>()
  return <QuoteEditForm key={id ?? 'new'} />
}

function QuoteEditForm() {
  const { id } = useParams<{ id: string }>()
  const isNew = !id
  const quoteId = Number(id ?? 0)
  const session = useSession()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()
  const after = useNavigateAfterSave()
  const saved = useSaveFeedback()
  useFlash(saved)
  // 登録の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても 1 件だけ登録される）
  const createKey = useSubmitKey()
  const [sentKeys, setSentKeys] = useState<string[]>([])
  const confirm = useConfirmPopup()

  const existing = useQuery({
    queryKey: ['quote', quoteId],
    queryFn: () => api.get<Quote>(`/api/quotes/${quoteId}`),
    enabled: !isNew,
  })

  // 営業日報の活動から来たとき（連携 §4-④）。
  // お客様を先に入れておき、保存できたらその活動へ結びます。
  const fromActivity = Number(searchParams.get('activity') ?? 0) || 0
  const activity = useQuery({
    queryKey: ['activity-doc-candidates', fromActivity],
    queryFn: () => docLinkApi.candidates(fromActivity),
    enabled: isNew && fromActivity > 0,
  })

  const [form, setForm] = useState<QuoteForm | null>(null)
  const [baseline, setBaseline] = useState('')
  useEffect(() => {
    if (form) return
    if (isNew) {
      // 活動から来たときは、お客様が分かるまで待つ（待たずに作ると、お客様が空のままになる）
      if (fromActivity > 0 && !activity.data) return
      const today = todayISO()
      const f: QuoteForm = {
        customer_id: Number(searchParams.get('customer_id') || 0) || activity.data?.customer_id || 0,
        contact_id: null, subject: '',
        quoted_on: today, valid_until: addDaysISO(today, 30),
        staff_employee_id: session.user?.employee_id ?? null, department_id: undefined, discount: '', note: '',
        internal_note: '', lines: [emptyLine()], version: 0,
      }
      setForm(f)
      setBaseline(snapshot(f))
    } else if (existing.data) {
      const q = existing.data
      const lines = (q.lines ?? []).map(lineFromDoc)
      const f: QuoteForm = {
        customer_id: q.customer_id, contact_id: q.contact_id, subject: q.subject, quoted_on: q.quoted_on,
        valid_until: q.valid_until, staff_employee_id: q.staff_employee_id, department_id: q.department_id,
        discount: q.discount ? String(q.discount) : '', note: q.note, internal_note: q.internal_note,
        lines: lines.length > 0 ? lines : [emptyLine()], version: q.version,
      }
      setForm(f)
      setBaseline(snapshot(f))
    }
  }, [isNew, existing.data, form, searchParams, session.user, fromActivity, activity.data])

  const customerId = form?.customer_id ?? 0
  const customer = useQuery({
    queryKey: ['customer', customerId],
    queryFn: () => api.get<CustomerDetail>(`/api/customers/${customerId}`),
    enabled: customerId > 0,
  })
  const calc = useCalc(form?.lines ?? [], form?.discount ?? '')

  const dirty = form !== null && snapshot(form) !== baseline
  const blocker = useUnsavedGuard(dirty && !after.leaving)

  const save = useMutation({
    mutationFn: (f: QuoteForm) => {
      const { body, keys } = linesToRequest(f.lines)
      setSentKeys(keys)
      const payload = withDepartment({
        request_key: '', customer_id: f.customer_id, contact_id: f.contact_id,
        subject: f.subject, quoted_on: f.quoted_on, valid_until: f.valid_until,
        staff_employee_id: f.staff_employee_id, discount: normalizeNumberInput(f.discount),
        note: f.note, internal_note: f.internal_note, lines: body, version: f.version,
      }, f.department_id, existing.data?.department_id)
      return isNew
        ? createKey.run((key) => api.post<{ id: number }>('/api/quotes', { ...payload, request_key: key }))
        : api.put<Quote>(`/api/quotes/${quoteId}`, payload).then((q) => ({ id: q.id }))
    },
    onSuccess: async ({ id: savedId }) => {
      // 営業日報の活動から来たときは、その活動へ結ぶ（**金額は写しません。結ぶだけです**）。
      // 結べなくても見積は残るので、ここで失敗しても保存はやり直しません。
      let linked = false
      if (isNew && fromActivity > 0) {
        try {
          await docLinkApi.link(fromActivity, { doc_type: 'quote', doc_id: savedId })
          linked = true
        } catch {
          linked = false
        }
      }
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['quotes'] }),
        queryClient.invalidateQueries({ queryKey: ['quote', savedId] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
        queryClient.invalidateQueries({ queryKey: ['activity-docs', fromActivity] }),
      ])
      after.go(`/quotes/${savedId}`, {
        saved: !isNew ? '見積を更新しました。'
          : linked ? '見積を作成し、営業日報の記録に結びました。'
            : fromActivity > 0
              ? '見積を作成しました。営業日報の記録には結べませんでした（見積の画面から結び直せます）。'
              : '見積を作成しました。内容を確かめて、次の操作に進んでください。',
      })
    },
  })
  const rowErrors = lineErrors(save.error instanceof ApiError ? save.error.fields : undefined, sentKeys)

  if (!isNew && existing.isLoading) return <Loading />
  if (!isNew && existing.error) return <ErrorBox error={existing.error} />
  if (!form) return <Loading />

  if (!isNew && existing.data && existing.data.status !== 'draft') {
    return (
      <>
        <div className="page-header">
          <div><h1>見積 {existing.data.quote_no}</h1></div>
        </div>
        <Notice tone="warn" title="この見積は、いまは直せません">
          <p>作成中の見積だけ直せます（現在: {existing.data.status_label}）。</p>
          <p>内容を変える場合は、見積の画面で「改訂版を作る」を押してください。元の見積は記録として残ります。</p>
          <p className="mb-0"><Link to={`/quotes/${quoteId}`}>見積の画面に戻る</Link></p>
        </Notice>
      </>
    )
  }

  const set = (patch: Partial<QuoteForm>) => setForm({ ...form, ...patch })
  // 新しく作るとき、はじめに自動で選ぶ担当部署は「入力した内容」に数えない（何も入力していないのに未保存の確認が出ないように）
  const setDepartment = (v: DepartmentValue) => {
    const next = { ...form, department_id: v }
    if (form.department_id === undefined && snapshot(form) === baseline) setBaseline(snapshot(next))
    setForm(next)
  }
  const contacts = customer.data?.contacts ?? []
  const totals = calc?.totals
  const linesError = fieldError(save.error, 'lines')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{isNew ? '見積を作成する' : `見積 ${existing.data?.quote_no ?? ''} を直す`}</h1>
          <p className="page-description">
            お客様・件名・明細を入れて保存します。保存しただけでは確定しません（あとから直せます）。
          </p>
        </div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {isNew && fromActivity > 0 && (
        <Notice tone="info" title="営業の記録から作っています">
          <p className="mb-0">
            {activity.data?.summary
              ? <>「{activity.data.summary}」の記録から作っています。</>
              : <>営業の記録から作っています。</>}
            お客様を先に入れました。保存すると、その記録に<strong>この見積を結びます</strong>
            （金額や日付は、どちらへも写りません）。
          </p>
        </Notice>
      )}
      <ErrorBox error={save.error} />

      <form
        onSubmit={(e) => {
          e.preventDefault()
          void (async () => {
            // 作成済みの見積を直すときは、保存の前に確かめる（新しく作るときは、そのまま保存する）
            if (!isNew && !(await confirm({
              title: 'この内容で見積を更新しますか？',
              message: <p>見積 {existing.data?.quote_no} を、入力した内容に更新します。保存しただけでは確定しません（あとからでも直せます）。</p>,
              confirmLabel: 'この内容に更新する', variant: 'save',
            }))) return
            save.mutate(form)
          })()
        }}
      >
        <div className="card">
          <h2>宛先と件名</h2>
          <div className="form-grid">
            <div>
              <CustomerSelect
                value={form.customer_id} required
                onChange={(v) => set({ customer_id: v, contact_id: null })}
                error={fieldError(save.error, 'customer_id')}
              />
              {session.can('sales.customer:create') && (
                <p className="text-sm field-link">
                  <Link to={`/customers/new?return=${encodeURIComponent('/quotes/new')}`}>一覧にないお客様を登録する</Link>
                </p>
              )}
            </div>
            <SelectField
              label="先方の担当者"
              value={form.contact_id ? String(form.contact_id) : ''}
              onChange={(v) => set({ contact_id: v ? Number(v) : null })}
              options={[
                { value: '', label: contacts.length > 0 ? '（指定しない）' : '（担当者は登録されていません）' },
                ...contacts.map((c) => ({ value: String(c.id), label: [c.department, c.name].filter(Boolean).join('　') })),
              ]}
              hint="選ぶと、見積書の宛名に「○○様」と印字されます。"
              error={fieldError(save.error, 'contact_id')}
            />
            <TextField
              label="件名" required value={form.subject} placeholder="例）事務所改装工事"
              onChange={(v) => set({ subject: v })} error={fieldError(save.error, 'subject')}
            />
            <TextField
              label="見積日" type="date" required value={form.quoted_on}
              onChange={(v) => set({ quoted_on: v })} error={fieldError(save.error, 'quoted_on')}
            />
            <TextField
              label="有効期限" type="date" value={form.valid_until} onChange={(v) => set({ valid_until: v })}
              hint="はじめは見積日の30日後を入れています。" error={fieldError(save.error, 'valid_until')}
            />
            <DepartmentSelect
              perm={isNew ? 'sales.quote:create' : 'sales.quote:update'}
              value={form.department_id} onChange={setDepartment}
              currentName={existing.data?.department_name}
              error={fieldError(save.error, 'department_id')}
            />
          </div>
        </div>

        <div className="card">
          <h2>明細</h2>
          {linesError && <div className="field-error" role="alert">{linesError}</div>}
          <LineEditor lines={form.lines} onChange={(lines) => set({ lines })} calc={calc} errors={rowErrors} />
          <div className="doc-summary">
            <div className="discount-field">
              <TextField
                label="値引き（税抜・円）" value={form.discount} placeholder="0"
                onChange={(v) => set({ discount: v })}
                hint="全体からの値引きです。税率ごとに割り振ってから消費税を計算します。受注にするときは、税率ごとの「値引き」の行に置き換えて引き継ぎます。"
                error={fieldError(save.error, 'discount')}
              />
            </div>
            {totals && (
              <TotalsBox
                subtotal={totals.subtotal} discount={totals.discount} taxRows={totals.tax_rows}
                taxTotal={totals.tax_total} total={totals.total}
                caption="保存するときにサーバーでもう一度計算します。"
              />
            )}
          </div>
        </div>

        <div className="card">
          <h2>備考（見積書に印字されます）</h2>
          <TextAreaField
            label="備考" value={form.note} onChange={(v) => set({ note: v })}
            hint="支払条件・納期・工期などを書きます。"
          />
          <MoreDetails label="社内メモ・自社の担当者">
            <StaffSelect
              value={form.staff_employee_id} onChange={(v) => set({ staff_employee_id: v })}
              hint="見積書の「担当」に印字されます。"
            />
            <TextAreaField
              label="社内メモ" value={form.internal_note} onChange={(v) => set({ internal_note: v })}
              hint="帳票には印字されません。社内の申し送りに使います。"
            />
          </MoreDetails>
        </div>

        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <Link to={isNew ? '/quotes' : `/quotes/${quoteId}`} className="btn">やめる</Link>
          <SaveButton busy={save.isPending}>{isNew ? 'この内容で見積を作成する' : 'この内容に更新する'}</SaveButton>
        </div>
      </form>

      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------------ 詳細 */

type QuoteDialog = '' | 'confirm' | 'submit' | 'lost' | 'convert' | 'revise' | 'duplicate'

export function QuoteDetailPage() {
  const { id } = useParams<{ id: string }>()
  const quoteId = Number(id)
  const session = useSession()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  const saved = useSaveFeedback()
  useFlash(saved)

  const [dialog, setDialog] = useState<QuoteDialog>('')
  // この仕組みの前に確定した見積書を、いまの情報で固定する確認（管理者だけ）
  const [freezeOpen, setFreezeOpen] = useState(false)
  // 操作ごとの送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const confirmKey = useSubmitKey()
  const submitApprovalKey = useSubmitKey()
  const lostKey = useSubmitKey()
  const reviseKey = useSubmitKey()
  const duplicateKey = useSubmitKey()
  const convertKey = useSubmitKey()
  const [orderedOn, setOrderedOn] = useState(todayISO)
  const [dueOn, setDueOn] = useState('')

  const { data: q, isLoading, error } = useQuery({
    queryKey: ['quote', quoteId],
    queryFn: () => api.get<Quote>(`/api/quotes/${quoteId}`),
  })

  const refresh = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['quote', quoteId] }),
      queryClient.invalidateQueries({ queryKey: ['quotes'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
    ])
    await session.refresh()
  }

  const act = useMutation({
    mutationFn: (v: { kind: 'confirm' | 'submit' | 'lost'; text?: string }) => {
      switch (v.kind) {
        case 'confirm':
          return confirmKey.run((key) => api.post(`/api/quotes/${quoteId}/confirm`, { version: q?.version ?? 0, request_key: key }))
        case 'submit':
          return submitApprovalKey.run((key) => api.post(`/api/quotes/${quoteId}/submit`, { comment: v.text ?? '', request_key: key }))
        default:
          return lostKey.run((key) => api.post(`/api/quotes/${quoteId}/lost`, { reason: v.text ?? '', version: q?.version ?? 0, request_key: key }))
      }
    },
    onSuccess: async (_d, v) => {
      setDialog('')
      saved.succeed(
        v.kind === 'confirm' ? '見積を確定しました。受注にできるようになりました。'
          : v.kind === 'submit' ? '承認を申請しました。承認が終わると自動で確定します。'
            : '失注として記録しました。',
      )
      await refresh()
    },
    onError: (_e, v) => {
      if (v.kind === 'confirm') setDialog('')
    },
  })

  const copy = useMutation({
    mutationFn: (kind: 'revise' | 'duplicate') =>
      (kind === 'revise' ? reviseKey : duplicateKey).run((key) =>
        api.post<{ id: number }>(`/api/quotes/${quoteId}/${kind}`, { request_key: key })),
    onSuccess: async (res, kind) => {
      setDialog('')
      await queryClient.invalidateQueries({ queryKey: ['quotes'] })
      after.go(`/quotes/${res.id}/edit`, {
        saved: kind === 'revise' ? '改訂版を作りました。内容を直して保存してください。' : '複製しました。内容を直して保存してください。',
      })
    },
    onError: () => setDialog(''),
  })

  const convert = useMutation({
    mutationFn: () => convertKey.run((key) => api.post<{ order_id: number }>(`/api/quotes/${quoteId}/convert`, {
      request_key: key, ordered_on: orderedOn, due_on: dueOn,
    })),
    onSuccess: async (res) => {
      setDialog('')
      await refresh()
      after.go(`/orders/${res.order_id}`, { saved: '受注を作成しました。納品を登録できます。' })
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'edit':
        after.go(`/quotes/${quoteId}/edit`)
        break
      case 'pdf':
        openDocument(`/api/quotes/${quoteId}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/quotes/${quoteId}/xlsx`)
        break
      case 'confirm':
      case 'submit':
      case 'lost':
      case 'convert':
      case 'revise':
      case 'duplicate':
        setDialog(a.key)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!q) return null

  const busy = act.isPending || copy.isPending || convert.isPending

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            見積 <span className="mono">{q.quote_no}</span>{' '}
            <DocStatusBadge status={q.order_id ? 'confirmed' : q.status} label={q.status_label} />
          </h1>
          <p className="page-description">{q.customer_name}　{q.subject}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">
          {formatYen(q.total)}<span className="text-sm text-weak">（税込）</span>
        </div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <FlowStepper stages={q.flow} />
      <ApprovalNotice approval={q.approval} what="見積の確定" />
      {q.status === 'lost' && q.lost_reason && (
        <Notice tone="warn" title="失注として記録されています"><p className="mb-0">理由：{q.lost_reason}</p></Notice>
      )}

      {/* 確定に承認が要る設定で、承認する人が未設定なら、申請の前に知らせる */}
      {q.actions?.some((a) => a.key === 'submit') && <ApprovalRouteNotice target="quote_confirm" />}
      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={q.actions} onAction={onAction} busy={busy} />
        {(q.status === 'draft' || q.status === 'pending') && !q.superseded && (
          <p className="text-sm text-weak mb-0">
            確定する前の PDF・Excel には「{q.status === 'draft' ? '下書き' : '承認待ち'}」の印が入ります。
          </p>
        )}
        <ErrorBox error={act.error ?? copy.error} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>見積の内容</h2>
          <table className="kv">
            <tbody>
              <tr>
                <th>お客様</th>
                <td>
                  <GuardedLink to={`/customers/${q.customer_id}`}>{q.customer_name}</GuardedLink>
                  {q.contact_name && `　${q.contact_name} 様`}
                </td>
              </tr>
              <tr><th>件名</th><td>{q.subject}</td></tr>
              <tr><th>見積日</th><td>{formatDate(q.quoted_on)}</td></tr>
              <tr><th>有効期限</th><td>{q.valid_until ? formatDate(q.valid_until) : '—'}</td></tr>
              <tr><th>自社の担当者</th><td>{q.staff_name || '—'}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(q.department_name)}</td></tr>
              {q.revision > 0 && (
                <tr>
                  <th>版</th>
                  <td>
                    第 {q.revision + 1} 版
                    {q.parent_quote_id && (
                      <>（元の見積: <Link to={`/quotes/${q.parent_quote_id}`}>{q.parent_quote_no}</Link>）</>
                    )}
                  </td>
                </tr>
              )}
              {q.confirmed_at && <tr><th>確定した日時</th><td>{formatDateTime(q.confirmed_at)}</td></tr>}
              {q.order_id && (
                <tr><th>受注</th><td><GuardedLink to={`/orders/${q.order_id}`}>{q.order_no}</GuardedLink></td></tr>
              )}
              {!q.order_id && q.order_hidden && (
                <tr><th>受注</th><td className="text-weak">受注済み（受注を見る権限がないため、番号は表示しません）</td></tr>
              )}
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額</h2>
          <TotalsBox
            subtotal={q.subtotal} discount={q.discount} taxRows={q.tax_rows}
            taxTotal={q.tax_total} total={q.total}
          />
        </div>
      </div>

      {/* 確定した見積書は、確定の時点で固定した内容（PDF・Excel と同じ）を出す */}
      <IssuedDocument frozen={q.frozen} onFreeze={() => setFreezeOpen(true)} />

      <div className="card">
        <h2>明細</h2>
        <LinesTable lines={q.lines} />
      </div>

      {(q.note || q.internal_note) && (
        <div className="card">
          {q.note && (
            <>
              <h2>備考（見積書に印字）</h2>
              <p style={{ whiteSpace: 'pre-wrap' }}>{q.note}</p>
            </>
          )}
          {q.internal_note && (
            <>
              <h3>社内メモ（帳票には印字されません）</h3>
              <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{q.internal_note}</p>
            </>
          )}
        </div>
      )}

      <div className="card">
        <AttachmentPanel ownerType="quote" ownerId={q.id} canEdit={session.can('sales.quote:update')} />
      </div>

      {/* 元になった営業の記録（連携。使わない会社では出ません） */}
      <DocActivities docType="quote" docID={q.id} />

      <FreezeLegacyDialog
        kind="quotes" id={q.id} docLabel="この見積書" open={freezeOpen}
        onCancel={() => setFreezeOpen(false)}
        onDone={async (message) => { setFreezeOpen(false); saved.succeed(message); await refresh() }}
      />


      {dialog === 'confirm' && (
        <ConfirmDialog
          title="この見積を確定しますか？"
          message={
            <>
              <p>見積 {q.quote_no}（{formatYen(q.total)}）を確定します。</p>
              <p>確定すると内容は変更できなくなり、受注にできるようになります。内容を変えたいときは「改訂版を作る」で新しい版を作ります。</p>
            </>
          }
          confirmLabel="見積を確定する"
          variant="save"
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={() => act.mutate({ kind: 'confirm' })}
        />
      )}

      {dialog === 'submit' && (
        <ReasonDialog
          title="承認を申請しますか？"
          message={
            <p>
              見積 {q.quote_no}（{formatYen(q.total)}）の確定について、承認を申請します。
              承認を待つあいだは内容を変更できません。
            </p>
          }
          label="承認する人へのひとこと（任意）"
          required={false}
          confirmLabel="承認を申請する"
          variant="submit"
          busy={act.isPending}
          error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'submit', text })}
        />
      )}

      {dialog === 'lost' && (
        <ReasonDialog
          title="失注にしますか？"
          message={<p>見積 {q.quote_no} を失注として記録します。記録は残り、あとから改訂版を作ることもできます。</p>}
          label="失注の理由"
          placeholder="例）他社に決まった、予算が合わなかった"
          confirmLabel="失注にする"
          busy={act.isPending}
          error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'lost', text })}
        />
      )}

      {(dialog === 'revise' || dialog === 'duplicate') && (
        <ConfirmDialog
          title={dialog === 'revise' ? '改訂版を作りますか？' : 'この見積を複製しますか？'}
          message={dialog === 'revise'
            ? <p>この見積の内容を写した新しい版を作ります。元の見積は記録として残ります。</p>
            : <p>この見積の内容を写して、新しい見積を作ります（新しい番号が付きます）。</p>}
          confirmLabel={dialog === 'revise' ? '改訂版を作る' : '複製する'}
          variant="save"
          busy={copy.isPending} error={copy.error}
          onCancel={() => setDialog('')}
          onConfirm={() => copy.mutate(dialog)}
        />
      )}

      {dialog === 'convert' && (
        <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!convert.isPending) setDialog('') }}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>この見積を受注にしますか？</h2>
            <p>見積 {q.quote_no}（{formatYen(q.total)}）の明細をそのまま引き継いで、受注を作ります。入力し直す必要はありません。</p>
            <TextField
              label="受注日" type="date" required value={orderedOn} onChange={setOrderedOn}
              error={fieldError(convert.error, 'ordered_on')}
            />
            <TextField
              label="納期（任意）" type="date" value={dueOn} onChange={setDueOn}
              error={fieldError(convert.error, 'due_on')}
            />
            <ErrorBox error={convert.error} />
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setDialog('')} disabled={convert.isPending}>
                キャンセル
              </button>
              <SaveButton type="button" busy={convert.isPending} busyLabel="受注を作っています…" onClick={() => convert.mutate()}>
                受注を作成する
              </SaveButton>
            </div>
          </div>
        </div>
      )}
    </>
  )
}
