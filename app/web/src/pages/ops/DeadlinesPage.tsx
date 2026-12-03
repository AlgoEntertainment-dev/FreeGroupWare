/** 期限通知: 期限の一覧（完了・延期）と、何日前から知らせるかの設定。初期版はアプリ内の通知だけ。 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { DeadlineItem, DeadlineRule } from '../../api/ops'
import { daysLeftText, dueTone } from '../../api/ops'
import { addDaysISO, todayISO } from '../../api/sales'
import { jpDate } from '../../api/people'
import { Badge, DataCards, EmptyState, ErrorBox, Loading, TextField, fieldError, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { Pager, useListParams } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import type { SortDefs } from '../../components/listSort'
import { GuardedLink } from '../../components/GuardedLink'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { Dialog, Tabs } from './common'
import { deadlineInputs } from './deadlineInputs'
import { SCHEDULE_DEADLINE, bizLinkApi } from '../../api/bizlink'

interface DeadlineList {
  items: DeadlineItem[]
  /** 条件に合う件数（ページ送り用） */
  total: number
  sources: Record<string, string>
  self_employee_id: number | null
  can_manage: boolean
}

type DeadlineAction = 'done' | 'snooze' | 'reopen'

/**
 * 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。
 * 「状態」はまだ済んでいない期限の一覧、「完了した日時」は完了したものの一覧の見出しに使う。
 */
const DEADLINE_SORTS = {
  due_on: { label: '期限', kind: 'date' },
  source: { label: '種類', kind: 'text', words: { asc: '種類の順（知らせ方の設定の順）', desc: '種類の逆の順' } },
  title: { label: '内容', kind: 'text' },
  assignee: { label: '担当', kind: 'text' },
  status: { label: '状態', kind: 'text', words: { asc: '状態の順（未対応 → 延期中）', desc: '状態の逆の順' } },
  completed_at: { label: '完了した日時', kind: 'date' },
} satisfies SortDefs

const DEADLINES_PER_PAGE = 100

export function DeadlinesPage() {
  const list = useListParams()
  const saved = useSaveFeedback()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const view = (list.get('view') || 'active') as 'active' | 'done'
  const mine = list.get('mine') === '1'
  const sorter = listSorter(list, DEADLINE_SORTS)
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const filters = { status: view === 'done' ? 'done' : undefined, mine: mine ? 1 : undefined, ...sorter.params }
  const params = query({ ...filters, page: list.page, per_page: DEADLINES_PER_PAGE })
  const { data, isLoading, error } = useQuery({ queryKey: ['deadlines', params], queryFn: () => api.get<DeadlineList>(`/api/deadlines${params}`) })
  // 表示を切り替えるとき、切り替えた先に無い見出し（状態・完了した日時）での並べ替えは元に戻す
  const switchView = (v: string) => {
    const key = sorter.sort?.key
    const keep = !(key === 'status' && v === 'done') && !(key === 'completed_at' && v !== 'done')
    list.set({ view: v === 'active' ? undefined : v, ...(keep ? {} : { sort: undefined, order: undefined }) })
  }
  const [snoozing, setSnoozing] = useState<DeadlineItem | null>(null)
  const [until, setUntil] = useState(addDaysISO(todayISO(), 7))
  const refresh = async (message: string) => {
    saved.succeed(message)
    setSnoozing(null)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['deadlines'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
    ])
  }
  const act = useMutation({
    mutationFn: ({ item, action }: { item: DeadlineItem; action: DeadlineAction }) =>
      api.post<{ message: string }>(`/api/deadlines/${item.id}/${action}`, action === 'snooze' ? { until } : {}),
    onSuccess: (res) => void refresh(res.message),
  })

  // 予定にも表示する連携（使わない会社では、この選択肢自体を出さない）
  const { data: linkSettings } = useQuery({ queryKey: ['bizlinks-active'], queryFn: () => bizLinkApi.active(), staleTime: 60_000 })
  const useScheduleLink = Boolean(
    (linkSettings?.items ?? []).some((t) => t.code === SCHEDULE_DEADLINE),
  )
  const { data: linkState } = useQuery({
    queryKey: ['deadline-links', params],
    queryFn: () => api.get<{ links: Record<number, { event_id: number }> }>(`/api/deadlines/links${params}`),
    enabled: useScheduleLink,
  })
  const linked = linkState?.links ?? {}
  const link = useMutation({
    mutationFn: async ({ id, add }: { id: number; add: boolean }): Promise<{ message: string }> =>
      add ? bizLinkApi.addToSchedule(id) : bizLinkApi.removeFromSchedule(id),
    onSuccess: async (res) => {
      await queryClient.invalidateQueries({ queryKey: ['deadline-links'] })
      await queryClient.invalidateQueries({ queryKey: ['schedule'] })
      void refresh(res.message)
    },
  })
  const items = data?.items ?? []
  const self = data?.self_employee_id ?? null
  const canAct = (it: DeadlineItem) => Boolean(data?.can_manage) || (self !== null && it.assignee_employee_id === self)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>期限通知</h1>
          <p className="page-description">
            車検・保険・備品の点検・受注の納期・入金予定日・クレームの対応期限・工程の終了予定を、期限が近づいたらお知らせします（アプリの中のお知らせだけで、メールなどは送りません）。
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/deadlines/export${query(filters)}`} label={view === 'done' ? '完了した期限の一覧' : 'まだ済んでいない期限の一覧'} />
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <Tabs value={view} onChange={switchView} items={[
        { value: 'active', label: 'まだ済んでいない期限' },
        { value: 'done', label: '完了したもの' },
      ]} />
      <div className="card">
        <div className="toolbar">
          <label className="checkbox-inline">
            <input type="checkbox" checked={mine} onChange={(e) => list.set({ mine: e.target.checked ? '1' : undefined })} />
            自分が担当のものだけ
          </label>
        </div>
        <DeadlineInputsNote sources={data?.sources} />
        <SortNote sorter={sorter} />
        <ErrorBox error={error ?? act.error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="⏰" title={view === 'done' ? '完了したものはありません' : '近い期限はありません'}
            hint={view === 'active' ? '期限が近づくと、ここに出てきます。' : undefined} />
        ) : (
          /* スマートフォンの幅では 1 件ずつのカードになる（件名を大きく） */
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="due_on" /><SortTh sorter={sorter} k="source" /><SortTh sorter={sorter} k="title" />
                  <SortTh sorter={sorter} k="assignee" />
                  {view === 'done' ? <SortTh sorter={sorter} k="completed_at" /> : <SortTh sorter={sorter} k="status" />}
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((it) => (
                  <tr key={it.id}>
                    <td className="nowrap" data-label="期限">
                      {jpDate(it.due_on)}
                      {it.status !== 'done' && <div><Badge tone={dueTone(it.level)}>{daysLeftText(it.days_left)}</Badge></div>}
                    </td>
                    <td className="cell-more" data-label="種類">{it.source_label}</td>
                    <td className="cell-main" data-label="内容">{it.link_path ? <GuardedLink to={it.link_path}>{it.title}</GuardedLink> : it.title}</td>
                    <td data-label="担当">{it.assignee_name || <span className="text-weak">—</span>}</td>
                    <td data-label="状態">
                      {it.status_label}
                      {it.status === 'snoozed' && <div className="text-sm text-weak">{jpDate(it.snoozed_until)} まで延期</div>}
                      {it.status === 'done' && <div className="text-sm text-weak">{it.auto_closed ? '元の記録が片付いたため自動で完了' : formatDateTime(it.completed_at)}</div>}
                    </td>
                    <td className="actions">
                      {canAct(it) && it.status === 'open' && (
                        <>
                          <button
                            type="button" className="btn btn-sm btn-approve" disabled={act.isPending}
                            onClick={async () => {
                              const ok = await confirm({
                                title: `「${it.title}」を完了にしますか？`,
                                message: <p>「完了したもの」に移し、この期限のお知らせを止めます。まちがえたときは「未対応に戻す」で戻せます。</p>,
                                confirmLabel: '完了にする', variant: 'approve',
                              })
                              if (ok) act.mutate({ item: it, action: 'done' })
                            }}
                          >
                            完了にする
                          </button>
                          <button type="button" className="btn btn-sm" onClick={() => setSnoozing(it)}>延ばす</button>
                        </>
                      )}
                      {/* 予定にも表示する（連携。使わない会社では出さない。予定から作った期限にも出さない） */}
                      {useScheduleLink && it.status !== 'done' && it.source !== 'schedule_event' && (
                        linked[it.id]
                          ? (
                            <>
                              <span className="text-sm text-weak">予定に登録済み</span>{' '}
                              <GuardedLink to={`/schedule?event=${linked[it.id]?.event_id ?? 0}`}>予定を開く</GuardedLink>{' '}
                              <button
                                type="button" className="btn btn-sm" disabled={link.isPending}
                                onClick={() => link.mutate({ id: it.id, add: false })}
                              >
                                予定から外す
                              </button>
                            </>
                          )
                          : (
                            <button
                              type="button" className="btn btn-sm" disabled={link.isPending}
                              onClick={() => link.mutate({ id: it.id, add: true })}
                            >
                              予定にも表示
                            </button>
                          )
                      )}
                      {canAct(it) && it.status !== 'open' && !it.auto_closed && (
                        <button
                          type="button" className="btn btn-sm" disabled={act.isPending}
                          onClick={async () => {
                            const ok = await confirm({
                              title: `「${it.title}」を未対応に戻しますか？`,
                              message: <p>まだ済んでいない期限に戻し、期限が近づいたら、またお知らせします。</p>,
                              confirmLabel: '未対応に戻す', variant: 'save',
                            })
                            if (ok) act.mutate({ item: it, action: 'reopen' })
                          }}
                        >
                          未対応に戻す
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
        <Pager page={list.page} perPage={DEADLINES_PER_PAGE} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
        <p className="text-sm text-weak mb-0">完了・延期は、担当の人か期限通知を管理する人が操作できます。元の記録（車検の期限など）を更新すると、古い期限は自動で一覧から外れます。</p>
      </div>
      {data?.can_manage && <RulesCard onSaved={(m) => void refresh(m)} />}
      {snoozing && (
        <Dialog title="通知を延ばします" onClose={() => setSnoozing(null)} busy={act.isPending}
          actions={(
            <>
              <button type="button" className="btn" onClick={() => setSnoozing(null)} disabled={act.isPending}>キャンセル</button>
              <button type="button" className="btn btn-save" disabled={act.isPending || !until} onClick={() => act.mutate({ item: snoozing, action: 'snooze' })}>
                {act.isPending ? '保存しています…' : '延ばす'}
              </button>
            </>
          )}
        >
          <p>「{snoozing.title}」の通知を、選んだ日まで止めます。その日になったら、また知らせます。</p>
          <TextField label="この日まで延ばす" type="date" required value={until} onChange={setUntil} error={fieldError(act.error, 'until')} hint="あすから 90 日後まで選べます。" />
          <ErrorBox error={act.error} />
        </Dialog>
      )}
    </>
  )
}

/** 期限の日付を入れる画面の案内（この画面では期限を作らない。見る人が見られる種類だけを出す）。 */
function DeadlineInputsNote({ sources }: { sources: Record<string, string> | undefined }) {
  const inputs = deadlineInputs(sources)
  if (inputs.length === 0) return null
  return (
    <p className="text-sm deadline-inputs">
      新しい期限は、この画面では作りません。次の日付を入れておくと、期限が近づいたときに自動でここに出ます：
      {inputs.map((s, i) => (
        <span key={s.code}>{i > 0 && '・'}{s.to ? <GuardedLink to={s.to}>{s.text}</GuardedLink> : s.text}</span>
      ))}
    </p>
  )
}

function RulesCard({ onSaved }: { onSaved: (message: string) => void }) {
  const queryClient = useQueryClient()
  const rules = useQuery({ queryKey: ['deadline-rules'], queryFn: () => api.get<{ items: DeadlineRule[] }>('/api/deadlines/rules') })
  const scan = useMutation({
    mutationFn: () => api.post<{ message: string }>('/api/deadlines/scan'),
    onSuccess: (res) => onSaved(res.message),
  })
  const saved = async (message: string) => {
    onSaved(message)
    await queryClient.invalidateQueries({ queryKey: ['deadline-rules'] })
  }
  return (
    <div className="card">
      <div className="card-head">
        <h2>知らせ方の設定</h2>
        <button type="button" className="btn btn-sm" disabled={scan.isPending} onClick={() => scan.mutate()}>
          {scan.isPending ? '確かめています…' : '今すぐ期限を確かめる'}
        </button>
      </div>
      <p className="text-sm text-weak">ふだんは 1 時間ごとに自動で確かめます。同じものを同じ日に二度は知らせません。「知らせ直す間隔」を 0 にすると、期限の前に 1 回と、期限の当日にもう 1 回だけ知らせます。</p>
      <ErrorBox error={rules.error ?? scan.error} />
      {rules.isLoading ? <Loading /> : (
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>種類</th><th>何日前から</th><th>知らせ直す間隔（日）</th><th>管理者へ</th><th>担当者へ</th><th>知らせる</th><th></th></tr></thead>
            <tbody>
              {(rules.data?.items ?? []).map((r) => <RuleRow key={r.source} rule={r} onSaved={(m) => void saved(m)} />)}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function RuleRow({ rule, onSaved }: { rule: DeadlineRule; onSaved: (message: string) => void }) {
  const [lead, setLead] = useState(String(rule.lead_days))
  const [repeat, setRepeat] = useState(String(rule.repeat_days))
  const [admins, setAdmins] = useState(rule.notify_admins)
  const [assignee, setAssignee] = useState(rule.notify_assignee)
  const [enabled, setEnabled] = useState(rule.enabled)
  const confirm = useConfirmPopup()
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>(`/api/deadlines/rules/${rule.source}`, {
      lead_days: Number(lead), repeat_days: Number(repeat), notify_admins: admins, notify_assignee: assignee, enabled, version: rule.version,
    }),
    onSuccess: (res) => onSaved(res.message),
  })
  const dirty = lead !== String(rule.lead_days) || repeat !== String(rule.repeat_days) || admins !== rule.notify_admins
    || assignee !== rule.notify_assignee || enabled !== rule.enabled
  const valid = /^\d+$/.test(lead) && /^\d+$/.test(repeat)
  return (
    <tr>
      <td>
        {rule.label}
        {!rule.module_enabled && <div className="text-sm text-weak">この機能は使っていません</div>}
        {save.error ? <div className="field-error">{fieldError(save.error, 'lead_days') ?? fieldError(save.error, 'repeat_days') ?? '保存できませんでした。'}</div> : null}
      </td>
      <td><input type="number" min={0} max={365} aria-label={`${rule.label}: 何日前から`} value={lead} onChange={(e) => setLead(e.target.value)} style={{ width: 90 }} /></td>
      <td><input type="number" min={0} max={30} aria-label={`${rule.label}: 知らせ直す間隔`} value={repeat} onChange={(e) => setRepeat(e.target.value)} style={{ width: 90 }} /></td>
      <td><input type="checkbox" aria-label={`${rule.label}: 管理者へ知らせる`} checked={admins} onChange={(e) => setAdmins(e.target.checked)} /></td>
      <td><input type="checkbox" aria-label={`${rule.label}: 担当者へ知らせる`} checked={assignee} onChange={(e) => setAssignee(e.target.checked)} /></td>
      <td><input type="checkbox" aria-label={`${rule.label}: 知らせる`} checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /></td>
      <td className="actions">
        <button
          type="button" className="btn btn-sm btn-save" disabled={!dirty || !valid || save.isPending}
          onClick={async () => {
            const ok = await confirm({
              title: `「${rule.label}」の知らせ方を保存しますか？`,
              message: !enabled && rule.enabled
                ? <p>「知らせる」を外したため、この種類の期限はお知らせしなくなります（期限の一覧には出ます）。</p>
                : <p>何日前から・知らせ直す間隔・知らせる相手を、次の見回りから使います。</p>,
              confirmLabel: '保存', variant: 'save',
            })
            if (ok) save.mutate()
          }}
        >
          {save.isPending ? '保存中…' : '保存'}
        </button>
      </td>
    </tr>
  )
}
