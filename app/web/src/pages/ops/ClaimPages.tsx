/** クレーム: 一覧・受付と修正・詳細（対応の経過・原因と再発防止）。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { ClaimCredits } from '../../components/ClaimCredits'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { Claim } from '../../api/ops'
import { CLAIM_ACTION_KINDS, CLAIM_CHANNELS, CLAIM_SEVERITIES, CLAIM_STATUSES, claimTone } from '../../api/ops'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { jpDate } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField, fieldError, formatDateTime,
} from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { Pager, SearchBox, useFlash, useListParams, useNavigateAfterSave } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { CustomerPick, DueText, PersonSelect, ProjectPick } from './common'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { FLOW_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

function severityTone(s: string): 'red' | 'orange' | 'gray' {
  return s === 'high' ? 'red' : s === 'medium' ? 'orange' : 'gray'
}

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const CLAIM_SORTS = {
  claim_no: { label: '番号', kind: 'code' },
  title: { label: '件名', kind: 'text' },
  customer: { label: 'お客様', kind: 'text' },
  received_on: { label: '受け付けた日', kind: 'date' },
  severity: { label: '重さ', kind: 'text', words: { asc: '軽い順', desc: '重い順' } },
  status: { label: '状態', kind: 'text', words: FLOW_SORT_WORDS },
  assignee: { label: '担当', kind: 'text' },
  response_due_on: { label: '対応期限', kind: 'date' },
} satisfies SortDefs

export function ClaimsPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const q = list.get('q')
  // 「対応が終わっていないもの」は active（状態の「受付」〈open〉と同じ値にすると、受付だけに絞れなかった。全画面の監査で発見）
  const status = list.get('status', 'active')
  const mine = list.get('mine') === '1'
  const sorter = listSorter(list, CLAIM_SORTS)
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const filters = {
    q, open: status === 'active' ? 1 : undefined, status: status !== 'active' && status !== 'all' ? status : undefined,
    mine: mine ? 1 : undefined, ...sorter.params,
  }
  const params = query({ ...filters, page: list.page, per_page: 50 })
  const { data, isLoading, error } = useQuery({ queryKey: ['claims', params], queryFn: () => api.get<ListResponse<Claim>>(`/api/claims${params}`) })
  const items = data?.items ?? []
  const canCreate = session.can('claim.claim:create')
  return (
    <>
      <div className="page-header">
        <div>
          <h1>クレーム</h1>
          <p className="page-description">お客様からの苦情・不具合の連絡を受け付け、対応の経過・原因・再発防止策まで記録します。対応期限が近づくと担当者へ知らせます。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/claims/export${query(filters)}`} label="クレームの一覧" />
        {canCreate && <Link to="/claims/new" className="btn btn-save">＋ クレームを受け付ける</Link>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="番号・件名・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value === 'active' ? undefined : e.target.value })}>
            <option value="active">対応が終わっていないもの</option>
            <option value="all">すべて</option>
            {CLAIM_STATUSES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
          <label className="checkbox-inline">
            <input type="checkbox" checked={mine} onChange={(e) => list.set({ mine: e.target.checked ? '1' : undefined })} />
            自分が担当のものだけ
          </label>
        </div>
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="📣" title="クレームはありません" hint={canCreate ? '連絡を受けたら「クレームを受け付ける」から記録します。' : undefined} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="claim_no" /><SortTh sorter={sorter} k="title" /><SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="received_on" /><SortTh sorter={sorter} k="severity" /><SortTh sorter={sorter} k="status" />
                  <SortTh sorter={sorter} k="assignee" /><SortTh sorter={sorter} k="response_due_on" />
                </tr>
              </thead>
              <tbody>
                {items.map((c) => (
                  <tr key={c.id}>
                    <td className="mono nowrap">{c.claim_no}</td>
                    <td><Link to={`/claims/${c.id}`}>{c.title}</Link><div className="text-sm text-weak">対応の経過 {c.action_count} 件</div></td>
                    <td>{c.customer_name || <span className="text-weak">—</span>}</td>
                    <td className="nowrap">{jpDate(c.received_on)}</td>
                    <td><Badge tone={severityTone(c.severity)}>{c.severity_label}</Badge></td>
                    <td><Badge tone={claimTone(c.status)}>{c.status_label}</Badge></td>
                    <td>{c.assignee_name || <span className="text-weak">—</span>}</td>
                    <td><DueText date={c.response_due_on} level={c.late ? 'overdue' : ''} /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={list.page} perPage={50} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>
    </>
  )
}

/* ------------------------------------------------------------------ 受付・修正 */

export function ClaimEditPage() {
  const { id } = useParams()
  const existing = useQuery({
    queryKey: ['claim', id],
    queryFn: () => api.get<{ claim: Claim; can: { update: boolean } }>(`/api/claims/${id ?? 0}`),
    enabled: Boolean(id),
  })
  if (id && existing.isLoading) return <Loading />
  if (id && (existing.error || !existing.data)) return <ErrorBox error={existing.error} />
  return <ClaimForm claim={existing.data?.claim ?? null} />
}

function ClaimForm({ claim }: { claim: Claim | null }) {
  const nav = useNavigateAfterSave()
  const [customerId, setCustomerId] = useState<number | null>(claim?.customer_id ?? null)
  const [customerName, setCustomerName] = useState(claim && !claim.customer_id ? claim.customer_name : '')
  const [receivedOn, setReceivedOn] = useState(claim?.received_on ?? todayISO())
  const [channel, setChannel] = useState(claim?.channel ?? 'phone')
  const [severity, setSeverity] = useState<string>(claim?.severity ?? 'medium')
  const [title, setTitle] = useState(claim?.title ?? '')
  const [detail, setDetail] = useState(claim?.detail ?? '')
  const [status, setStatus] = useState<string>(claim?.status ?? 'open')
  const [assignee, setAssignee] = useState<number | null>(claim?.assignee_employee_id ?? null)
  const [dueOn, setDueOn] = useState(claim?.response_due_on ?? '')
  const [cause, setCause] = useState(claim?.cause ?? '')
  const [countermeasure, setCountermeasure] = useState(claim?.countermeasure ?? '')
  const [projectId, setProjectId] = useState<number | null>(claim?.project_id ?? null)
  const [dirty, setDirty] = useState(false)
  // 登録の送信の識別子（api/submit.ts の決まり。通信が切れて押し直してもクレームは 1 件だけ）
  const createKey = useSubmitKey()
  const blocker = useUnsavedGuard(dirty && !nav.leaving)
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const set = <T,>(fn: (v: T) => void) => (v: T) => { fn(v); setDirty(true) }
  const save = useMutation({
    mutationFn: () => {
      const body = {
        customer_id: customerId, customer_name: customerId ? '' : customerName, received_on: receivedOn, channel, severity, title, detail,
        status, assignee_employee_id: assignee, response_due_on: dueOn, resolved_on: claim?.resolved_on ?? '', cause, countermeasure,
        project_id: projectId, order_id: claim?.order_id ?? null, version: claim?.version ?? 0,
        received_by_employee_id: claim?.received_by_employee_id ?? null,
      }
      return claim
        ? api.put<{ id: number; message: string }>(`/api/claims/${claim.id}`, body)
        : createKey.run((key) => api.post<{ id: number; message: string }>('/api/claims', { ...body, request_key: key }))
    },
    onSuccess: async (res) => {
      setDirty(false)
      // 詳細の画面が直す前の内容（キャッシュ）を出さないよう、読み直してから移る
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['claim'] }),
        queryClient.invalidateQueries({ queryKey: ['claims'] }),
      ])
      nav.go(`/claims/${res.id}`, { saved: res.message })
    },
  })
  const fe = (n: string) => fieldError(save.error, n)
  const resolving = status === 'resolved' || status === 'closed'
  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to={claim ? `/claims/${claim.id}` : '/claims'}>← 戻る</Link></p>
          <h1>{claim ? `クレーム ${claim.claim_no} を直す` : 'クレームを受け付ける'}</h1>
        </div>
      </div>
      <div className="card">
        <h2>受け付けた内容</h2>
        <div className="form-grid">
          <CustomerPick value={customerId} onChange={(v) => { setCustomerId(v); setDirty(true) }} error={fe('customer_id')}
            hint="お客様の台帳に無いときは、右の欄に名前を入れます。" />
          {!customerId && <TextField label="お客様の名前（台帳に無いとき）" value={customerName} onChange={set(setCustomerName)} error={fe('customer_name')} />}
          <TextField label="受け付けた日" type="date" required value={receivedOn} onChange={set(setReceivedOn)} error={fe('received_on')} />
        </div>
        <div className="form-grid">
          <SelectField label="受け付けた方法" value={channel} onChange={set(setChannel)} options={CLAIM_CHANNELS} error={fe('channel')} />
          <SelectField label="重さ" value={severity} onChange={set(setSeverity)} options={CLAIM_SEVERITIES} error={fe('severity')} />
          {claim && <SelectField label="状態" value={status} onChange={set(setStatus)} options={CLAIM_STATUSES} error={fe('status')} />}
        </div>
        <TextField label="件名" required value={title} onChange={set(setTitle)} placeholder="例）納品した部品に傷があった" error={fe('title')} />
        <TextAreaField label="内容（お客様から聞いたこと）" value={detail} onChange={set(setDetail)} rows={4} error={fe('detail')} />
      </div>
      <div className="card">
        <h2>担当と期限</h2>
        <div className="form-grid">
          <PersonSelect label="担当する人" value={assignee} onChange={set(setAssignee)} hint="対応期限が近づくと、この人へ知らせます。" error={fe('assignee_employee_id')} />
          <TextField label="対応期限（任意）" type="date" value={dueOn} onChange={set(setDueOn)} error={fe('response_due_on')} />
          {session.hasModule('project') && session.can('project.project:read') && (
            <ProjectPick value={projectId} onChange={set(setProjectId)} label="関係する案件（任意）" error={fe('project_id')} />
          )}
        </div>
      </div>
      <div className="card">
        <h2>原因と再発防止</h2>
        {resolving && <Notice tone="info">解決・完了にするときは、対応内容（再発防止策）を必ず書いてください。</Notice>}
        <TextAreaField label="原因（わかったら）" value={cause} onChange={set(setCause)} rows={3} error={fe('cause')} />
        <TextAreaField label="対応内容・再発防止策" value={countermeasure} onChange={set(setCountermeasure)} rows={3} error={fe('countermeasure')} />
        <ErrorBox error={save.error} />
        <button
          type="button" className="btn btn-save" disabled={save.isPending || !title.trim() || !receivedOn}
          onClick={async () => {
            // 受け付け済みのクレームを直すときは、保存の前に確かめる（新しく受け付けるときは、そのまま保存する）
            if (claim && !(await confirm({
              title: 'この内容でクレームを保存しますか？',
              message: (
                <>
                  <p>クレーム {claim.claim_no} を、入力した内容に更新します。</p>
                  {status !== claim.status && (
                    <p>
                      状態を「{CLAIM_STATUSES.find((s) => s.value === status)?.label ?? status}」にします。
                      {status === 'resolved' && '解決した日が記録され、対応が終わったものとして扱います（対応期限の知らせは送りません）。'}
                      {status === 'closed' && '対応が終わったものとして扱い、経過を足せなくなります（対応期限の知らせは送りません）。'}
                    </p>
                  )}
                </>
              ),
              confirmLabel: '保存する', variant: 'save',
            }))) return
            save.mutate()
          }}
        >
          {save.isPending ? '保存しています…' : claim ? '保存する' : '受け付ける'}
        </button>
      </div>
      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------------ 詳細 */

export function ClaimDetailPage() {
  const { id = '' } = useParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const queryClient = useQueryClient()
  const nav = useNavigateAfterSave()
  const detail = useQuery({ queryKey: ['claim', id], queryFn: () => api.get<{ claim: Claim; can: { update: boolean; delete?: boolean } }>(`/api/claims/${id}`) })
  const [actedOn, setActedOn] = useState(todayISO())
  const [kind, setKind] = useState('contact')
  const [note, setNote] = useState('')
  // 対応の記録の送信の識別子（api/submit.ts の決まり。押し直しても記録は 1 件だけ）
  const actionKey = useSubmitKey()
  const [confirmDelete, setConfirmDelete] = useState(false)
  const refresh = async (message: string) => {
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['claim', id] }),
      queryClient.invalidateQueries({ queryKey: ['claims'] }),
    ])
  }
  const add = useMutation({
    mutationFn: () => actionKey.run((key) =>
      api.post<{ message: string }>(`/api/claims/${id}/actions`, { acted_on: actedOn, kind, note, request_key: key })),
    onSuccess: (res) => {
      setNote('')
      void refresh(res.message)
    },
  })
  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { claim: c, can } = detail.data
  const actions = c.actions ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/claims">← クレームの一覧へ</Link></p>
          <h1><span className="mono">{c.claim_no}</span> {c.title}</h1>
          <p className="page-description">
            <Badge tone={claimTone(c.status)}>{c.status_label}</Badge> <Badge tone={severityTone(c.severity)}>重さ: {c.severity_label}</Badge>
            {c.late && <> <Badge tone="red">対応期限を過ぎています</Badge></>}
          </p>
        </div>
        <div className="spacer" />
        {can.update && <Link to={`/claims/${c.id}/edit`} className="btn">直す・状態を変える</Link>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>お客様</th><td>{c.customer_name || '—'}</td></tr>
            <tr><th>受け付けた日</th><td>{jpDate(c.received_on)}（{c.channel_label}）{c.received_by_name && `・${c.received_by_name}`}</td></tr>
            <tr><th>担当</th><td>{c.assignee_name || '—'}</td></tr>
            <tr><th>対応期限</th><td><DueText date={c.response_due_on} level={c.late ? 'overdue' : ''} /></td></tr>
            {c.project_id && <tr><th>関係する案件</th><td><GuardedLink to={`/projects/${c.project_id}`}>{c.project_no}</GuardedLink></td></tr>}
            {!c.project_id && c.project_hidden && <tr><th>関係する案件</th><td className="text-weak">ひも付け済み（案件を見る権限の範囲の外のため、番号は表示しません）</td></tr>}
            {c.order_id && <tr><th>受注</th><td><GuardedLink to={`/orders/${c.order_id}`}>{c.order_no}</GuardedLink></td></tr>}
            {!c.order_id && c.order_hidden && <tr><th>受注</th><td className="text-weak">ひも付け済み（受注を見る権限がないため、番号は表示しません）</td></tr>}
            <tr><th>内容</th><td style={{ whiteSpace: 'pre-wrap' }}>{c.detail || '—'}</td></tr>
            <tr><th>原因</th><td style={{ whiteSpace: 'pre-wrap' }}>{c.cause || '—'}</td></tr>
            <tr><th>対応内容・再発防止策</th><td style={{ whiteSpace: 'pre-wrap' }}>{c.countermeasure || '—'}</td></tr>
            {c.resolved_on && <tr><th>解決した日</th><td>{jpDate(c.resolved_on)}</td></tr>}
          </tbody>
        </table>
      </div>
      {/* 返品・返還請求（連携。使わない会社・請求書を見る権限が無い人には出ません） */}
      <ClaimCredits claimID={c.id} />

      <div className="card">
        <h2>対応の経過</h2>
        {actions.length === 0 ? <p className="text-weak">まだ記録はありません。</p> : (
          <ul className="timeline">
            {actions.map((a) => (
              <li key={a.id}>
                <div className="when">{jpDate(a.acted_on)}・{a.kind_label}・{a.employee_name || a.created_by}</div>
                <div style={{ whiteSpace: 'pre-wrap' }}>{a.note}</div>
                <div className="text-sm text-weak">記録 {formatDateTime(a.created_at)}</div>
              </li>
            ))}
          </ul>
        )}
        {can.update && c.status !== 'closed' && (
          <div className="activity-form" style={{ marginTop: 16 }}>
            <h3>経過を記録する</h3>
            <div className="form-grid">
              <TextField label="対応した日" type="date" required value={actedOn} onChange={setActedOn} error={fieldError(add.error, 'acted_on')} />
              <SelectField label="対応の種類" value={kind} onChange={setKind} options={CLAIM_ACTION_KINDS} error={fieldError(add.error, 'kind')} />
            </div>
            <TextAreaField label="対応した内容" value={note} onChange={setNote} rows={3} error={fieldError(add.error, 'note')} />
            <ErrorBox error={add.error} />
            <button type="button" className="btn btn-save" disabled={add.isPending || !note.trim()} onClick={() => add.mutate()}>
              {add.isPending ? '記録しています…' : '記録する'}
            </button>
            {c.status === 'open' && <p className="text-sm text-weak mb-0">記録すると、状態が「対応中」になります。</p>}
          </div>
        )}
        {c.status === 'closed' && <p className="text-sm text-weak mb-0">完了したクレームには経過を足せません。足すときは、状態を「対応中」に戻してください。</p>}
      </div>
      {/* 削除は、対応の記録（変更）とは別の権限（強い操作） */}
      {can.delete && c.status === 'open' && actions.length === 0 && (
        <p><button type="button" className="btn btn-outline-danger" onClick={() => setConfirmDelete(true)}>このクレームを削除する（二重に登録したときなど）</button></p>
      )}
      {confirmDelete && (
        <DeleteDialog
          kind="claim" id={c.id} label={`${c.claim_no} ${c.title}`} path={`/api/claims/${c.id}`}
          note={<p className="text-sm text-weak">対応を始めていないクレームだけ削除できます。操作の記録は残ります。</p>}
          onCancel={() => setConfirmDelete(false)}
          onDeleted={(_res, message) => nav.go('/claims', { saved: message })}
        />
      )}
    </>
  )
}
