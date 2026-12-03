/** 経費: 一覧（自分・見られる範囲・精算待ち）・申請の作成と修正・詳細（領収書・申請・取下げ・精算）。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { ExpenseClaim, ExpenseDetail } from '../../api/ops'
import { EXPENSE_CATEGORIES, expenseTone, parseYen } from '../../api/ops'
import { TAX_RATES, todayISO } from '../../api/sales'
import { submitOutcome, useSubmitKey } from '../../api/submit'
import { jpDate } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import { AttachmentPanel } from '../../components/AttachmentPanel'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { EmployeeLinkNotice } from '../../components/EmployeeLink'
import {
  Badge, ConfirmDialog, EmptyState, ErrorBox, Field, Loading, Notice, SelectField, TextAreaField, TextField, fieldError,
  formatDateTime, formatYen,
} from '../../components/ui'
import { SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { Pager, ReasonDialog, SearchBox, useFlash, useListParams, useNavigateAfterSave } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import { Dialog, ProjectPick, Tabs } from './common'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import type { SortDefs } from '../../components/listSort'

/* ------------------------------------------------------------------ 一覧 */

type ExpenseView = 'mine' | 'team' | 'settle'

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const EXPENSE_SORTS = {
  claim_no: { label: '経費番号', kind: 'code' },
  title: { label: '件名', kind: 'text' },
  employee: { label: '申請した人', kind: 'text' },
  total: { label: '金額', kind: 'number' },
  submitted_at: { label: '申請した日', kind: 'date' },
} satisfies SortDefs

export function ExpensesPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const queryClient = useQueryClient()
  const scope = session.permissions['expense.claim:read']
  const wide = scope !== undefined && scope !== 'self'
  const canCreate = session.can('expense.claim:create')
  const canSettle = session.can('expense.claim:settle')
  // 社員とひも付いていない利用者（社員名簿に居ない管理者など）には「自分の経費」が無い
  const hasEmployee = Boolean(session.user?.employee_id)
  const views: { value: ExpenseView; label: string; hidden?: boolean }[] = [
    { value: 'mine', label: '自分の経費', hidden: !canCreate || !hasEmployee },
    { value: 'team', label: '見られる範囲の経費', hidden: !wide },
    { value: 'settle', label: '精算待ち（承認済み）', hidden: !canSettle },
  ]
  const visible = views.filter((v) => !v.hidden)
  const wanted = (list.get('view') || visible[0]?.value || 'mine') as ExpenseView
  const view = visible.some((v) => v.value === wanted) ? wanted : (visible[0]?.value ?? 'mine')
  const q = list.get('q')
  const status = list.get('status')
  const sorter = listSorter(list, EXPENSE_SORTS)
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const filters = {
    mine: view === 'mine' ? 1 : undefined,
    status: view === 'settle' ? 'approved' : status || undefined,
    q,
    ...sorter.params,
  }
  const params = query({ ...filters, page: list.page, per_page: 50 })
  const exportLabel = view === 'mine' ? '自分の経費（明細ごと）' : view === 'settle' ? '精算待ちの経費（明細ごと）' : '見られる範囲の経費（明細ごと）'
  const { data, isLoading, error } = useQuery({
    queryKey: ['expenses', params],
    queryFn: () => api.get<ListResponse<ExpenseClaim>>(`/api/expenses${params}`),
  })
  const [selected, setSelected] = useState<Set<number>>(new Set())
  const [settling, setSettling] = useState(false)
  const [paidOn, setPaidOn] = useState(todayISO())
  // 精算の送信の識別子（api/submit.ts の決まり。押し直しても精算は 1 回だけ。選んだ経費が変われば別の識別子）
  const settleKey = useSubmitKey()
  const settle = useMutation({
    mutationFn: () => {
      const ids = [...selected].sort((a, b) => a - b)
      return settleKey.run((key) =>
        api.post<{ message: string }>('/api/expenses/settle', { ids, paid_on: paidOn, request_key: key }), ids.join(','))
    },
    onSuccess: async (res) => {
      setSettling(false)
      setSelected(new Set())
      saved.succeed(res.message)
      await queryClient.invalidateQueries({ queryKey: ['expenses'] })
    },
  })
  const items = data?.items ?? []
  const selectedTotal = items.filter((c) => selected.has(c.id)).reduce((s, c) => s + c.total, 0)
  const toggle = (id: number, on: boolean) => {
    const next = new Set(selected)
    if (on) next.add(id)
    else next.delete(id)
    setSelected(next)
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>経費</h1>
          <p className="page-description">立て替えた交通費・消耗品などを申請します。領収書は写真や PDF で付けられます。案件を選んだ明細は、承認されると案件の原価に入ります。</p>
        </div>
        <div className="spacer" />
        <Link to="/expenses/summary" className="btn">月ごとの集計</Link>
        <ExportButtons path={`/api/expenses/export${query(filters)}`} label={exportLabel} />
        {canCreate && <Link to="/expenses/new" className="btn btn-save">＋ 経費を申請する</Link>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {canCreate && !hasEmployee && <EmployeeLinkNotice what="自分の経費の申請" />}
      {visible.length > 1 && (
        <Tabs value={view} onChange={(v) => { setSelected(new Set()); list.set({ view: v === visible[0]?.value ? undefined : v }) }} items={views} />
      )}
      <div className="card">
        {view !== 'settle' && (
          <div className="toolbar">
            <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="経費番号・件名・申請した人で探す" />
            <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
              <option value="">すべての状態</option>
              <option value="draft">下書き</option>
              <option value="pending">承認待ち</option>
              <option value="returned">差戻し</option>
              <option value="approved">承認済み（精算待ち）</option>
              <option value="paid">精算済み</option>
              <option value="rejected">却下</option>
              <option value="withdrawn">取下げ</option>
            </select>
          </div>
        )}
        {view === 'settle' && items.length > 0 && (
          <div className="btn-row" style={{ marginBottom: 12 }}>
            <span>{selected.size} 件を選んでいます（合計 {formatYen(selectedTotal)}）</span>
            <button type="button" className="btn btn-approve" disabled={selected.size === 0} onClick={() => setSettling(true)}>選んだ経費を精算済みにする</button>
          </div>
        )}
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="🧾" title={view === 'settle' ? '精算待ちの経費はありません' : '経費はありません'}
            hint={view === 'mine' && canCreate ? '「経費を申請する」から、使った日・内容・金額を入れて申請します。' : undefined} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  {view === 'settle' && <th><span className="sr-only">選ぶ</span></th>}
                  <SortTh sorter={sorter} k="claim_no" /><SortTh sorter={sorter} k="title" />
                  {view !== 'mine' && <SortTh sorter={sorter} k="employee" />}
                  <SortTh sorter={sorter} k="total" className="num" /><th>状態</th><SortTh sorter={sorter} k="submitted_at" />
                </tr>
              </thead>
              <tbody>
                {items.map((c) => (
                  <tr key={c.id}>
                    {view === 'settle' && (
                      <td><input type="checkbox" aria-label={`${c.claim_no} を選ぶ`} checked={selected.has(c.id)} onChange={(e) => toggle(c.id, e.target.checked)} /></td>
                    )}
                    <td className="mono nowrap"><Link to={`/expenses/${c.id}`}>{c.claim_no}</Link></td>
                    <td>{c.title}<div className="text-sm text-weak">明細 {c.line_count} 件</div></td>
                    {view !== 'mine' && <td>{c.employee_name}<div className="text-sm text-weak">{c.department_name}</div></td>}
                    <td className="num">{formatYen(c.total)}</td>
                    <td><Badge tone={expenseTone(c.status)}>{c.status_label}</Badge></td>
                    <td className="nowrap">{c.submitted_at ? formatDateTime(c.submitted_at) : <span className="text-weak">まだ</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={list.page} perPage={50} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>
      {settling && (
        <Dialog
          title={`${selected.size} 件を精算済みにします`} onClose={() => setSettling(false)} busy={settle.isPending}
          actions={(
            <>
              <button type="button" className="btn" onClick={() => setSettling(false)} disabled={settle.isPending}>キャンセル</button>
              <button type="button" className="btn btn-approve" disabled={settle.isPending || !paidOn} onClick={() => settle.mutate()}>
                {settle.isPending ? '記録しています…' : '精算済みにする'}
              </button>
            </>
          )}
        >
          <p>合計 <strong>{formatYen(selectedTotal)}</strong> を支払ったことを記録します。</p>
          <TextField label="支払った日" type="date" required value={paidOn} onChange={setPaidOn} error={fieldError(settle.error, 'paid_on')} />
          <ErrorBox error={settle.error} />
        </Dialog>
      )}
    </>
  )
}

/* ------------------------------------------------------------------ 作成・修正 */

interface LineState {
  key: number
  spent_on: string
  category: string
  description: string
  amount: string
  tax_rate: number
  project_id: number | null
  note: string
}

let lineSeq = 0

function newLine(): LineState {
  lineSeq += 1
  return { key: lineSeq, spent_on: todayISO(), category: 'transport', description: '', amount: '', tax_rate: 10, project_id: null, note: '' }
}

export function ExpenseEditPage() {
  const { id } = useParams()
  const session = useSession()
  const existing = useQuery({
    queryKey: ['expense', id],
    queryFn: () => api.get<ExpenseDetail>(`/api/expenses/${id ?? 0}`),
    enabled: Boolean(id),
  })
  // 社員名簿とひも付いていない人は、経費を申請できない（保存しても断られる）。入力させる前に、ひも付けの案内を出す
  if (!id && !session.user?.employee_id) return <EmployeeLinkNotice what="自分の経費の申請" />
  if (id && existing.isLoading) return <Loading />
  if (id && (existing.error || !existing.data)) return <ErrorBox error={existing.error} />
  if (id && existing.data && !existing.data.can.edit) {
    return (
      <Notice tone="warn" title="この経費は、いまは直せません">
        <p>申請中・承認済み・精算済みの経費は直せません。直すときは、申請を取り下げてください。</p>
        <p className="mb-0"><Link to={`/expenses/${id}`}>経費の画面へ戻る</Link></p>
      </Notice>
    )
  }
  return <ExpenseForm detail={existing.data ?? null} />
}

function ExpenseForm({ detail }: { detail: ExpenseDetail | null }) {
  const session = useSession()
  const claim = detail?.claim ?? null
  const nav = useNavigateAfterSave()
  const [title, setTitle] = useState(claim?.title ?? '')
  const [note, setNote] = useState(claim?.note ?? '')
  const [lines, setLines] = useState<LineState[]>(() => (claim?.lines?.length
    ? claim.lines.map((l) => {
      lineSeq += 1
      return {
        key: lineSeq, spent_on: l.spent_on, category: l.category, description: l.description, amount: String(l.amount),
        tax_rate: l.tax_rate, project_id: l.project_id, note: l.note,
      }
    })
    : [newLine()]))
  const [dirty, setDirty] = useState(false)
  // 登録・申請の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても、経費は 1 件だけ・申請は 1 回だけ）
  const createKey = useSubmitKey()
  const submitKey = useSubmitKey()
  const blocker = useUnsavedGuard(dirty && !nav.leaving)
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const useProjects = session.hasModule('project') && session.can('project.project:read')
  const update = (i: number, patch: Partial<LineState>) => {
    setDirty(true)
    setLines((ls) => ls.map((l, j) => (j === i ? { ...l, ...patch } : l)))
  }
  const amounts = lines.map((l) => parseYen(l.amount))
  const total = amounts.reduce<number>((s, a) => s + (a ?? 0), 0)
  const invalid = !title.trim() || lines.length === 0 || amounts.some((a) => a === null || a <= 0)
    || lines.some((l) => !l.description.trim() || !l.spent_on)
  const save = useMutation({
    mutationFn: async (submit: boolean) => {
      const body = {
        title, note, version: claim?.version ?? 0,
        lines: lines.map((l, i) => ({
          spent_on: l.spent_on, category: l.category, description: l.description, amount: amounts[i] ?? 0,
          tax_rate: l.tax_rate, project_id: l.project_id, note: l.note,
        })),
      }
      const res = claim
        ? await api.put<{ id: number; message: string }>(`/api/expenses/${claim.id}`, body)
        : await createKey.run((key) => api.post<{ id: number; message: string }>('/api/expenses', { ...body, request_key: key }))
      if (!submit) return res
      try {
        const s = await submitKey.run((key) =>
          api.post<{ message: string }>(`/api/expenses/${res.id}/submit`, { request_key: key }), res.id)
        return { id: res.id, message: s.message }
      } catch (e) {
        // 申請の返事が届かなかったときは、申請できたかどうか分からない（経費の画面で確かめてもらう）
        if (submitOutcome(e) === 'unknown') {
          return {
            id: res.id,
            message: '下書きとして保存しました。申請は、通信が途中で切れたため、できたかどうか分かりません。'
              + 'この経費の画面で状態を確かめてください（「申請する」をもう一度押しても、二重には申請されません）。',
          }
        }
        const reason = e instanceof ApiError ? e.cause_ : '申請できませんでした。'
        return { id: res.id, message: `下書きとして保存しました。申請はできませんでした（${reason}）` }
      }
    },
    onSuccess: async (res) => {
      setDirty(false)
      // 詳細の画面が直す前の内容（キャッシュ）を出さないよう、読み直してから移る
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['expense'] }),
        queryClient.invalidateQueries({ queryKey: ['expenses'] }),
      ])
      nav.go(`/expenses/${res.id}`, { saved: res.message })
    },
  })
  const fe = (n: string) => fieldError(save.error, n)

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to={claim ? `/expenses/${claim.id}` : '/expenses'}>← 戻る</Link></p>
          <h1>{claim ? `経費 ${claim.claim_no} を直す` : '経費を申請する'}</h1>
          <p className="page-description">使った日・内容・金額（税込）を入れます。領収書は、保存した後の画面で付けられます。</p>
        </div>
      </div>
      {claim?.status === 'returned' && <Notice tone="warn" title="差し戻された経費です">承認者のコメントを確かめて、直してから申請し直してください。</Notice>}
      <div className="card">
        <ApprovalRouteNotice target="expense_request" />
        <TextField label="件名" required value={title} onChange={(v) => { setTitle(v); setDirty(true) }} placeholder="例）9 月の交通費" error={fe('title')} />
        <h2>明細</h2>
        {lines.map((l, i) => (
          <div className="line-card" key={l.key}>
            <div className="line-card-head">
              <strong>{i + 1}.</strong>
              {lines.length > 1 && (
                <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => { setDirty(true); setLines((ls) => ls.filter((_, j) => j !== i)) }}>この行を消す</button>
              )}
            </div>
            <div className="form-grid">
              <TextField label="使った日" type="date" required value={l.spent_on} onChange={(v) => update(i, { spent_on: v })} error={fe(`lines.${i}.spent_on`)} />
              <SelectField label="区分" value={l.category} onChange={(v) => update(i, { category: v })} options={EXPENSE_CATEGORIES} error={fe(`lines.${i}.category`)} />
              <TextField label="金額（税込・円）" required value={l.amount} onChange={(v) => update(i, { amount: v })} placeholder="例）1200"
                error={l.amount && parseYen(l.amount) === null ? '金額は数字で入力してください。' : fe(`lines.${i}.amount`)} />
              <SelectField label="税率" value={String(l.tax_rate)} onChange={(v) => update(i, { tax_rate: Number(v) })}
                options={TAX_RATES.map((t) => ({ value: String(t.value), label: t.label }))} error={fe(`lines.${i}.tax_rate`)} />
            </div>
            <TextField label="内容" required value={l.description} onChange={(v) => update(i, { description: v })} placeholder="例）〇〇駅〜△△駅 往復（お客様訪問）" error={fe(`lines.${i}.description`)} />
            <div className="form-grid">
              {useProjects && (
                <ProjectPick value={l.project_id} onChange={(v) => update(i, { project_id: v })} error={fe(`lines.${i}.project_id`)}
                  hint="案件のための経費なら選びます（承認されると案件の原価に入ります）。" />
              )}
              <TextField label="メモ（任意）" value={l.note} onChange={(v) => update(i, { note: v })} />
            </div>
          </div>
        ))}
        <button type="button" className="btn" onClick={() => { setDirty(true); setLines((ls) => [...ls, newLine()]) }}>＋ 明細の行を足す</button>
        <p className="doc-amount" style={{ marginTop: 16 }}>合計 {formatYen(total)}</p>
        <TextAreaField label="メモ（任意・承認する人へ）" value={note} onChange={(v) => { setNote(v); setDirty(true) }} rows={2} error={fe('note')} />
        <ErrorBox error={save.error} />
        <div className="btn-row">
          <button
            type="button" className="btn btn-submit" disabled={save.isPending || invalid}
            onClick={async () => {
              // 申請もするため、新しく作るときも、登録済みの経費を直すときも、保存の前に確かめる
              const ok = await confirm({
                title: 'この内容で経費を申請しますか？',
                message: (
                  <p>
                    {claim ? `経費 ${claim.claim_no} を入力した内容に直して、` : '入力した内容で保存して、'}合計 {formatYen(total)} を申請します。
                    申請している間は直せません（取り下げると直せます）。
                  </p>
                ),
                confirmLabel: '保存して申請する', variant: 'submit',
              })
              if (ok) save.mutate(true)
            }}
          >
            {save.isPending ? '送っています…' : '保存して申請する'}
          </button>
          <button
            type="button" className="btn btn-save" disabled={save.isPending || invalid}
            onClick={async () => {
              // 登録済みの経費を直すときは、保存の前に確かめる（新しく作るときは、そのまま保存する）
              if (claim && !(await confirm({
                title: 'この内容で経費を保存しますか？',
                message: <p>経費 {claim.claim_no} を、入力した内容（合計 {formatYen(total)}）に更新します。まだ申請はしません。</p>,
                confirmLabel: '下書きとして保存する', variant: 'save',
              }))) return
              save.mutate(false)
            }}
          >
            下書きとして保存する
          </button>
        </div>
      </div>
      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------------ 詳細 */

type ExpenseAction = 'submit' | 'withdraw' | 'delete' | 'settle' | 'unsettle'

export function ExpenseDetailPage() {
  const { id = '' } = useParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const queryClient = useQueryClient()
  const nav = useNavigateAfterSave()
  const detail = useQuery({ queryKey: ['expense', id], queryFn: () => api.get<ExpenseDetail>(`/api/expenses/${id}`) })
  const [confirm, setConfirm] = useState<ExpenseAction | null>(null)
  const [paidOn, setPaidOn] = useState(todayISO())
  // 申請・取下げ・精算・精算の取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る。
  // 操作の種類が変われば別の識別子）
  const actKey = useSubmitKey()
  const act = useMutation({
    mutationFn: ({ kind, reason }: { kind: ExpenseAction; reason?: string }) => {
      return actKey.run((key) => {
        switch (kind) {
          case 'submit': return api.post<{ message: string }>(`/api/expenses/${id}/submit`, { request_key: key })
          case 'withdraw': return api.post<{ message: string }>(`/api/expenses/${id}/withdraw`, { request_key: key })
          case 'settle': return api.post<{ message: string }>('/api/expenses/settle', { ids: [Number(id)], paid_on: paidOn, request_key: key })
          default: return api.post<{ message: string }>(`/api/expenses/${id}/unsettle`, { reason, request_key: key })
        }
      }, kind)
    },
    onSuccess: async (res) => {
      setConfirm(null)
      saved.succeed(res.message)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['expense', id] }),
        queryClient.invalidateQueries({ queryKey: ['expenses'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
    },
  })

  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { claim: c, approval: appr, approval_required: approvalRequired, can } = detail.data

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/expenses">← 経費の一覧へ</Link></p>
          <h1><span className="mono">{c.claim_no}</span> {c.title}</h1>
          <p className="page-description"><Badge tone={expenseTone(c.status)}>{c.status_label}</Badge>　{c.employee_name}{c.department_name && `（${c.department_name}）`}</p>
        </div>
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {c.status === 'returned' && <Notice tone="warn" title="差し戻されました">承認者のコメントを確かめて、「直す」から直して申請し直してください。</Notice>}
      {c.status === 'rejected' && <Notice tone="danger" title="却下されました">この経費は精算されません。</Notice>}
      <div className="card">
        <div className="stat-grid">
          <div className="stat stat-strong"><div className="stat-label">合計（税込）</div><div className="stat-value">{formatYen(c.total)}</div></div>
          <div className="stat"><div className="stat-label">申請した日時</div><div>{c.submitted_at ? formatDateTime(c.submitted_at) : 'まだ申請していません'}</div></div>
          <div className="stat"><div className="stat-label">承認・却下の日時</div><div>{c.decided_at ? formatDateTime(c.decided_at) : '—'}</div></div>
          <div className="stat"><div className="stat-label">精算した日</div><div>{c.paid_on ? jpDate(c.paid_on) : '—'}</div></div>
        </div>
        {appr && (
          <p className="text-sm">承認の状況: <Badge tone={expenseTone(appr.status)}>{appr.status_label}</Badge> <GuardedLink to={`/approvals/${appr.id}`} fallback={null}>申請・承認の画面で経過を見る</GuardedLink></p>
        )}
        {can.submit && !approvalRequired && <p className="text-sm text-weak">承認を使わない設定のため、申請するとすぐに精算待ちになります。</p>}
        {can.submit && <ApprovalRouteNotice target="expense_request" />}
        <div className="btn-row">
          {can.edit && <Link to={`/expenses/${c.id}/edit`} className="btn">直す</Link>}
          {can.submit && <button type="button" className="btn btn-submit" onClick={() => setConfirm('submit')}>申請する</button>}
          {can.withdraw && <button type="button" className="btn btn-outline-warn" onClick={() => setConfirm('withdraw')}>申請を取り下げる</button>}
          {can.delete && <button type="button" className="btn btn-outline-danger" onClick={() => setConfirm('delete')}>削除する</button>}
          {can.settle && <button type="button" className="btn btn-approve" onClick={() => setConfirm('settle')}>精算済みにする</button>}
          {can.unsettle && <button type="button" className="btn btn-outline-danger" onClick={() => setConfirm('unsettle')}>精算を取り消す</button>}
        </div>
        <ErrorBox error={act.error} />
      </div>

      <div className="card">
        <h2>明細</h2>
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>使った日</th><th>区分</th><th>内容</th><th>案件</th><th className="num">金額（税込）</th><th>税率</th></tr></thead>
            <tbody>
              {(c.lines ?? []).map((l) => (
                <tr key={l.id}>
                  <td className="nowrap">{jpDate(l.spent_on)}</td>
                  <td>{l.category_label}</td>
                  <td>{l.description}{l.note && <div className="text-sm text-weak">{l.note}</div>}</td>
                  <td>
                    {l.project_id ? <GuardedLink to={`/projects/${l.project_id}`}>{l.project_no}</GuardedLink>
                      : l.project_hidden ? <span className="text-sm text-weak">案件を指定（見る権限の範囲の外のため、番号は表示しません）</span>
                        : <span className="text-weak">—</span>}
                  </td>
                  <td className="num">{formatYen(l.amount)}</td>
                  <td>{l.tax_rate}%</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {c.note && <p style={{ whiteSpace: 'pre-wrap' }}>メモ: {c.note}</p>}
      </div>

      <div className="card">
        <h2>領収書</h2>
        <p className="text-sm text-weak">写真や PDF を付けます。付け外しできるのは、申請した本人が直せるとき（下書き・差戻し・取下げ）だけです。</p>
        <AttachmentPanel ownerType="expense_claim" ownerId={c.id} canEdit={can.edit} />
      </div>

      {confirm === 'submit' && (
        <ConfirmDialog title="この経費を申請しますか？" variant="submit" confirmLabel="申請する" busy={act.isPending} error={act.error}
          message={<p>合計 {formatYen(c.total)} を申請します。申請している間は直せません（取り下げると直せます）。</p>}
          onConfirm={() => act.mutate({ kind: 'submit' })} onCancel={() => setConfirm(null)} />
      )}
      {confirm === 'withdraw' && (
        <ConfirmDialog title="申請を取り下げますか？" variant="save" confirmLabel="取り下げる" busy={act.isPending} error={act.error}
          message={<p>承認を待っている人には、取り下げたことを知らせます。取り下げた後は、直して申請し直すか、削除できます。</p>}
          onConfirm={() => act.mutate({ kind: 'withdraw' })} onCancel={() => setConfirm(null)} />
      )}
      {confirm === 'delete' && (
        <DeleteDialog
          kind="expense_claim" id={c.id} label={`${c.claim_no} ${c.title}`} path={`/api/expenses/${c.id}`}
          note={<p className="text-sm text-weak">下書き・取下げの経費だけ削除できます。領収書も一緒にごみ箱に入ります。操作の記録は残ります。</p>}
          onCancel={() => setConfirm(null)}
          onDeleted={(_res, message) => nav.go('/expenses', { saved: message })}
        />
      )}
      {confirm === 'settle' && (
        <Dialog title="精算済みにします" onClose={() => setConfirm(null)} busy={act.isPending}
          actions={(
            <>
              <button type="button" className="btn" onClick={() => setConfirm(null)} disabled={act.isPending}>キャンセル</button>
              <button type="button" className="btn btn-approve" disabled={act.isPending || !paidOn} onClick={() => act.mutate({ kind: 'settle' })}>
                {act.isPending ? '記録しています…' : '精算済みにする'}
              </button>
            </>
          )}
        >
          <p>{c.employee_name} さんへ {formatYen(c.total)} を支払ったことを記録します。</p>
          <Field label="支払った日" required>
            {(fid) => <input id={fid} type="date" value={paidOn} max={todayISO()} onChange={(e) => setPaidOn(e.target.value)} />}
          </Field>
          <ErrorBox error={act.error} />
        </Dialog>
      )}
      {confirm === 'unsettle' && (
        <ReasonDialog title="精算を取り消しますか？" confirmLabel="精算を取り消す" busy={act.isPending} error={act.error}
          message={<p>精算待ち（承認済み）に戻します。</p>} placeholder="例）振込の金額を間違えたため"
          onConfirm={(reason) => act.mutate({ kind: 'unsettle', reason })} onCancel={() => setConfirm(null)} />
      )}
    </>
  )
}
