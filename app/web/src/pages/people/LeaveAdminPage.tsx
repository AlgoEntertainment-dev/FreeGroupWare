/** 休暇の管理: 年次有給休暇の付与（提案）・年5日の取得・残りの一覧・管理簿・休暇の種類。 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type {
  LeaveEmployee, LeaveOverviewRow, LeaveProposal, LeaveRequest, LeaveType, MandatoryItem, ProposalView,
} from '../../api/people'
import { daysText, hoursText, leaveAdminAccess, leaveStatusTone, levelLabel, levelTone } from '../../api/people'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { useSession } from '../../app/SessionContext'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextField, fieldError, formatDate,
} from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { ExportButtons } from '../../components/ExportButtons'
import { GuardedLink } from '../../components/GuardedLink'
import { useListParams } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import type { SortDefs } from '../../components/listSort'

/** 承認待ちの休暇の申請の表で、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const LEAVE_REQUEST_SORTS = {
  employee: { label: '社員', kind: 'text' },
  start_date: { label: '休む日', kind: 'date' },
  type: { label: '種類', kind: 'text', words: { asc: '休暇の種類の順', desc: '休暇の種類の逆の順' } },
  days: { label: '日数', kind: 'number' },
} satisfies SortDefs

interface GrantTarget {
  employee: LeaveEmployee
  proposal?: LeaveProposal
}

const LEVEL_ORDER: Record<string, number> = { exceeded: 0, caution: 1, info: 2, ok: 3 }

function toNumber(text: string): number {
  const t = text.trim().replace(/[０-９．]/g, (c) => (c === '．' ? '.' : String.fromCharCode(c.charCodeAt(0) - 0xfee0)))
  return t === '' ? NaN : Number(t)
}

export function LeaveAdminPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [granting, setGranting] = useState<GrantTarget | null>(null)
  const [pattern, setPattern] = useState<LeaveEmployee | null>(null)
  const [editingType, setEditingType] = useState<LeaveType | 'new' | null>(null)

  // 欄ごとに要る権限はサーバーと同じ。持っていない権限の欄は読み込まず、出さない
  // （付与の権限の無い承認者には、見られる範囲の社員の年5日の取得・承認待ち・残り・休暇の種類だけを出し、付与や変更のボタンも出さない）
  const access = leaveAdminAccess(session.can)
  const proposals = useQuery({
    queryKey: ['leave-admin', 'proposals'], queryFn: () => api.get<ProposalView>('/api/leave/proposals'), enabled: access.manage,
  })
  const mandatory = useQuery({
    queryKey: ['leave-admin', 'mandatory'], queryFn: () => api.get<{ items: MandatoryItem[] }>('/api/leave/mandatory'), enabled: access.view,
  })
  const overview = useQuery({
    queryKey: ['leave-admin', 'overview'], queryFn: () => api.get<{ items: LeaveOverviewRow[] }>('/api/leave/overview'), enabled: access.view,
  })
  // 承認待ちの申請の表の並び順は URL に持つ（sort・order）。並べ替えても画面全体を読み込み直さないよう、前の結果を出したまま読む
  const list = useListParams()
  const pendingSorter = listSorter(list, LEAVE_REQUEST_SORTS)
  const pendingParams = query({ status: 'pending', per_page: 100, ...pendingSorter.params })
  const pending = useQuery({
    queryKey: ['leave-admin', 'pending', pendingParams],
    queryFn: () => api.get<ListResponse<LeaveRequest>>(`/api/leave/requests${pendingParams}`),
    placeholderData: keepPreviousData,
    enabled: access.view,
  })
  const types = useQuery({
    queryKey: ['leave-admin', 'types'], queryFn: () => api.get<{ items: LeaveType[] }>('/api/leave/types?all=1'), enabled: access.view,
  })

  const done = async (message: string) => {
    setGranting(null)
    setPattern(null)
    setEditingType(null)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['leave-admin'] }),
      queryClient.invalidateQueries({ queryKey: ['leave-summary'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
    ])
  }

  const pv = proposals.data
  const mand = [...(mandatory.data?.items ?? [])].sort((a, b) => (LEVEL_ORDER[a.level] ?? 9) - (LEVEL_ORDER[b.level] ?? 9))
  const rows = overview.data?.items ?? []
  const typeList = types.data?.items ?? []
  const annualTypeId = typeList.find((t) => t.code === 'annual')?.id ?? pv?.type_id ?? 0
  const balanceTypes = typeList.filter((t) => t.uses_balance && t.is_active)

  const header = (
    <div className="page-header">
      <div>
        <h1>休暇の管理</h1>
        <p className="page-description">年次有給休暇の付与、年5日の取得の確認、残りの日数の一覧です。</p>
      </div>
      {access.manage && (
        <>
          <div className="spacer" />
          <ExportButtons path="/api/leave/ledger/export" label="年次有給休暇管理簿" />
        </>
      )}
    </div>
  )
  if (!access.view && !access.manage) {
    return (
      <>
        {header}
        <Notice tone="warn" title="この画面を使う権限がありません">
          <p className="mb-0">休暇の申請と残日数を見る権限か、休暇を付与する権限が必要です。管理者にお問い合わせください。</p>
        </Notice>
      </>
    )
  }
  // はじめの読み込みは全部そろってから出す（欄ごとに出すと、あとから中身が出た欄に押されて位置がずれる）。読まない欄は待たない
  if ((access.manage && proposals.isLoading)
    || (access.view && (mandatory.isLoading || overview.isLoading || pending.isLoading || types.isLoading))) {
    return <>{header}<Loading /></>
  }

  return (
    <>
      {header}

      <SavedBanner message={saved.message} onClose={saved.clear} />

      {!access.manage && (
        <Notice tone="info" title="見るだけの表示です">
          <p className="mb-0">
            付与・週の所定の変更・休暇の種類の追加と変更・管理簿の書き出しは、「休暇を付与する・休暇の種類を管理する」権限のある人が行います。
            ここでは、見られる範囲の社員の年5日の取得・承認待ちの申請・残りの日数を確かめられます。
          </p>
        </Notice>
      )}

      {access.manage && (
        <div className="card">
          <h2>年次有給休暇の付与</h2>
          {proposals.isLoading ? <Loading /> : proposals.error ? <ErrorBox error={proposals.error} /> : pv && (
            <>
              <p className="text-sm">{pv.note}</p>
              {pv.items.length === 0 ? (
                <p className="text-weak">付与の日を過ぎて付与していない人・30日以内に付与の日が来る人はいません。</p>
              ) : (
                <div className="table-wrap">
                  <table className="data">
                    <thead>
                      <tr><th>社員</th><th>入社日</th><th>週の所定</th><th>付与の日</th><th>勤続</th><th className="num">付与日数</th><th>状態</th><th></th></tr>
                    </thead>
                    <tbody>
                      {pv.items.map((p) => (
                        <tr key={`${p.employee.id}-${p.due_on}`}>
                          <td className="nowrap">{p.employee.name}<div className="text-sm text-weak">{p.employee.department}</div></td>
                          <td className="nowrap">{formatDate(p.employee.hired_on)}</td>
                          <td className="nowrap">週{p.employee.weekly_days}日・{hoursText(p.employee.weekly_minutes)}</td>
                          <td className="nowrap">{formatDate(p.due_on)}</td>
                          <td>{p.service_text}</td>
                          <td className="num">{p.days}日{p.proportional && <div className="text-sm">比例付与</div>}</td>
                          <td>{p.overdue ? <Badge tone="orange">付与の日を過ぎています</Badge> : <Badge tone="blue">もうすぐ</Badge>}</td>
                          <td className="actions">
                            <button type="button" className="btn btn-sm btn-save" onClick={() => setGranting({ employee: p.employee, proposal: p })}>
                              確かめて付与する
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              {pv.missing_hired_on.length > 0 && (
                <Notice tone="warn" title="入社日が入っていない社員がいます">
                  <p>{pv.missing_hired_on.map((e) => e.name).join('、')}</p>
                  <p className="mb-0">入社日が無いと、付与の日を計算できません。<GuardedLink to="/employees">社員名簿</GuardedLink>で入社日を入れてください。</p>
                </Notice>
              )}
            </>
          )}
        </div>
      )}

      {access.view && (
        <>
          <div className="card" id="mandatory">
            <h2>年5日の取得</h2>
            <p className="text-sm text-weak">付与日数が10日以上の付与ごとに、付与した日から1年の間に5日を取得しているかを確かめます（承認済みの予定を含みます）。</p>
            {mandatory.isLoading ? <Loading /> : mandatory.error ? <ErrorBox error={mandatory.error} /> : mand.length === 0 ? (
              <p className="text-weak mb-0">対象になる付与はありません。</p>
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead><tr><th>社員</th><th>付与した日（日数）</th><th>期限</th><th className="num">取得</th><th className="num">足りない日数</th><th>状態</th></tr></thead>
                  <tbody>
                    {mand.map((m) => (
                      <tr key={m.grant_id}>
                        <td className="nowrap">{m.employee.name}<div className="text-sm text-weak">{m.employee.department}</div></td>
                        <td className="nowrap">{formatDate(m.granted_on)}（{daysText(m.grant_days_milli)}）</td>
                        <td className="nowrap">{formatDate(m.deadline)}</td>
                        <td className="num">{daysText(m.taken_milli)}</td>
                        <td className="num">{m.short_milli > 0 ? daysText(m.short_milli) : '—'}</td>
                        <td><Badge tone={levelTone(m.level)}>{levelLabel(m.level)}</Badge><div className="text-sm">{m.message}</div></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="card">
            <h2>承認待ちの休暇の申請</h2>
            {pending.isLoading ? <Loading /> : (pending.data?.items ?? []).length === 0 ? (
              <p className="text-weak mb-0">承認待ちの申請はありません。</p>
            ) : (
              <>
                <SortNote sorter={pendingSorter} />
                <div className="table-wrap">
                  <table className="data">
                    <thead>
                      <tr>
                        <SortTh sorter={pendingSorter} k="employee" /><SortTh sorter={pendingSorter} k="start_date" />
                        <SortTh sorter={pendingSorter} k="type" /><SortTh sorter={pendingSorter} k="days" className="num" /><th>状態</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(pending.data?.items ?? []).map((r) => (
                        <tr key={r.id}>
                          <td>{r.employee_name}</td>
                          <td className="nowrap"><Link to={`/leave/requests/${r.id}`}>{r.period_text}</Link></td>
                          <td>{r.type_name}</td>
                          <td className="num">{daysText(r.days_milli)}</td>
                          <td><Badge tone={leaveStatusTone(r.status)}>{r.status_label}</Badge></td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                <p className="text-sm mb-0">承認は <Link to="/approvals?view=pending">申請・承認</Link> の画面で行います。</p>
              </>
            )}
          </div>

          <div className="card">
            <h2>年次有給休暇の残り（一覧）</h2>
            {access.manage && (
              <p className="text-sm text-weak">付与を間違えたときは、名前を押して開く画面の「付与の内訳を見る」の「取り消す」で取り消せます（その付与から休暇を取っていないときだけ）。</p>
            )}
            {overview.isLoading ? <Loading /> : overview.error ? <ErrorBox error={overview.error} /> : rows.length === 0 ? (
              <EmptyState icon="👥" title="社員がいません" />
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>社員</th><th>部署</th><th className="num">残り</th><th className="num">承認待ち</th><th>次の期限</th><th>週の所定</th>
                      {access.manage && <th></th>}
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr key={r.employee.id}>
                        <td className="nowrap"><Link to={`/leave?employee_id=${r.employee.id}`}>{r.employee.name}</Link></td>
                        <td>{r.employee.department}</td>
                        <td className="num">{r.grant_count === 0 ? <span className="text-weak">付与なし</span> : daysText(r.remaining_milli)}</td>
                        <td className="num">{r.pending_milli > 0 ? daysText(r.pending_milli) : '—'}</td>
                        <td className="nowrap">{r.next_expiry_on ? `${formatDate(r.next_expiry_on)}（${daysText(r.next_expiry_milli)}）` : '—'}</td>
                        <td className="nowrap">
                          週{r.employee.weekly_days}日・{hoursText(r.employee.weekly_minutes)}
                          {access.manage && (
                            <>{' '}<button type="button" className="btn btn-sm" onClick={() => setPattern(r.employee)}>変更</button></>
                          )}
                        </td>
                        {access.manage && (
                          <td className="actions">
                            <button type="button" className="btn btn-sm" onClick={() => setGranting({ employee: r.employee })}>付与する</button>
                          </td>
                        )}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="card">
            <div className="card-head">
              <h2>休暇の種類</h2>
              {access.manage && <button type="button" className="btn btn-sm" onClick={() => setEditingType('new')}>＋ 種類を追加する</button>}
            </div>
            {types.isLoading ? <Loading /> : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr><th>名前</th><th>有給・無給</th><th>残りの日数を管理</th><th>半日</th><th>状態</th>{access.manage && <th></th>}</tr>
                  </thead>
                  <tbody>
                    {typeList.map((t) => (
                      <tr key={t.id}>
                        <td>{t.name}</td>
                        <td>{t.paid ? '有給' : '無給'}</td>
                        <td>{t.uses_balance ? '管理する（付与が必要）' : '管理しない'}</td>
                        <td>{t.allow_half ? '取れる' : '取れない'}</td>
                        <td>{t.is_active ? <Badge tone="green">使う</Badge> : <Badge tone="gray">使わない</Badge>}</td>
                        {access.manage && (
                          <td className="actions"><button type="button" className="btn btn-sm" onClick={() => setEditingType(t)}>変更</button></td>
                        )}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </>
      )}


      {granting && (
        <GrantDialog
          target={granting} types={balanceTypes} annualTypeId={annualTypeId}
          onClose={() => setGranting(null)} onDone={(m) => void done(m)}
        />
      )}
      {pattern && <PatternDialog employee={pattern} onClose={() => setPattern(null)} onDone={(m) => void done(m)} />}
      {editingType && <TypeDialog type={editingType} onClose={() => setEditingType(null)} onDone={(m) => void done(m)} />}
    </>
  )
}

function Dialog({ title, children, onClose, busy }: { title: string; children: React.ReactNode; onClose: () => void; busy: boolean }) {
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!busy) onClose() }}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {children}
      </div>
    </div>
  )
}

function GrantDialog({ target, types, annualTypeId, onClose, onDone }: {
  target: GrantTarget
  types: LeaveType[]
  annualTypeId: number
  onClose: () => void
  onDone: (message: string) => void
}) {
  const p = target.proposal
  const [typeId, setTypeId] = useState(String(annualTypeId))
  const [grantedOn, setGrantedOn] = useState(p?.due_on ?? todayISO())
  const [days, setDays] = useState(p ? String(p.days) : '')
  const [expiresOn, setExpiresOn] = useState('')
  const [basis, setBasis] = useState(
    p ? `入社 ${formatDate(target.employee.hired_on)}・勤続${p.service_text}（${p.proportional ? '比例付与' : '通常の付与'}）` : '',
  )
  const [confirmed, setConfirmed] = useState(false)
  const daysValue = toNumber(days)
  const daysMilli = Number.isFinite(daysValue) ? Math.round(daysValue * 1000) : 0
  const needConfirm = Boolean(p) && Number(typeId) === annualTypeId

  // 付与の送信の識別子（api/submit.ts の決まり。押し直しても付与は 1 回だけ）
  const grantKey = useSubmitKey()
  const grant = useMutation({
    mutationFn: () => grantKey.run((key) => api.post<{ message: string }>('/api/leave/grants', {
      employee_id: target.employee.id, type_id: Number(typeId), granted_on: grantedOn, expires_on: expiresOn,
      days_milli: daysMilli, basis, source: p ? 'auto' : 'manual', attendance_confirmed: confirmed, request_key: key,
    })),
    onSuccess: (res) => onDone(`${target.employee.name} さんに${res.message}`),
  })

  return (
    <Dialog title={`${target.employee.name} さんに休暇を付与する`} onClose={onClose} busy={grant.isPending}>
      {p && (
        <Notice tone="info" title="付与の予定">
          <p className="mb-0">付与の日 {formatDate(p.due_on)}・勤続 {p.service_text}・{p.days}日（{p.basis}）</p>
        </Notice>
      )}
      {!p && Number(typeId) === annualTypeId && (
        <Notice tone="info" title="予定に無い付与です">
          <p className="mb-0">
            法定の年次有給休暇（入社から6か月・その後1年ごと）は、「年次有給休暇の付与」の表の「確かめて付与する」から付与します（前の期間の出勤率が8割以上かを確かめる欄があります）。
            ここでは、導入前の残り日数の移し替えや、法定より多く付与するときなどに使います。
          </p>
        </Notice>
      )}
      <div className="form-grid">
        <SelectField label="休暇の種類" value={typeId} onChange={setTypeId}
          options={types.map((t) => ({ value: String(t.id), label: t.name }))} error={fieldError(grant.error, 'type_id')} />
        <TextField label="付与する日（基準日）" type="date" required value={grantedOn} onChange={setGrantedOn} error={fieldError(grant.error, 'granted_on')} />
        <TextField label="日数" required value={days} onChange={setDays} placeholder="例）10　半日は 0.5"
          error={fieldError(grant.error, 'days_milli')} hint="0.5日単位で入力します。" />
        <TextField label="使える期限（任意）" type="date" value={expiresOn} onChange={setExpiresOn}
          error={fieldError(grant.error, 'expires_on')} hint="空なら、年次有給休暇は時効（2年）に合わせて決めます。" />
      </div>
      <TextField label="根拠・メモ" value={basis} onChange={setBasis} placeholder="例）導入前の残り日数の移し替え" error={fieldError(grant.error, 'basis')} />
      {needConfirm && (
        <div className="checkbox-row">
          <input type="checkbox" id="grant-confirm" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} />
          <label htmlFor="grant-confirm">
            前の期間（初回は入社から6か月）の出勤率が8割以上であることを確かめました（労働基準法 第39条）
          </label>
        </div>
      )}
      {fieldError(grant.error, 'attendance_confirmed') && (
        <div className="field-error" role="alert">{fieldError(grant.error, 'attendance_confirmed')}</div>
      )}
      <ErrorBox error={grant.error} />
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={grant.isPending}>キャンセル</button>
        <button type="button" className="btn btn-save" disabled={grant.isPending || daysMilli <= 0 || (needConfirm && !confirmed)}
          onClick={() => grant.mutate()}>
          {grant.isPending ? '付与しています…' : '付与する'}
        </button>
      </div>
    </Dialog>
  )
}

function PatternDialog({ employee, onClose, onDone }: { employee: LeaveEmployee; onClose: () => void; onDone: (message: string) => void }) {
  const [days, setDays] = useState(String(employee.weekly_days))
  const [hours, setHours] = useState(String(Math.round((employee.weekly_minutes / 60) * 100) / 100))
  const confirm = useConfirmPopup()
  const h = toNumber(hours)
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>(`/api/leave/work-pattern/${employee.id}`, {
      weekly_days: Number(days), weekly_minutes: Number.isFinite(h) ? Math.round(h * 60) : -1,
    }),
    onSuccess: (res) => onDone(`${employee.name} さんの${res.message}`),
  })
  return (
    <Dialog title={`${employee.name} さんの週の所定労働`} onClose={onClose} busy={save.isPending}>
      <p className="text-sm">
        週の所定労働時間・日数が少ない人（パート・アルバイトなど）は、年次有給休暇が比例付与になります。
        基準の時間・日数は「勤怠の設定」の法令上の基準で確かめられます。
      </p>
      <div className="form-grid">
        <SelectField label="週の所定労働日数" value={days} onChange={setDays}
          options={Array.from({ length: 8 }, (_, i) => ({ value: String(i), label: `${i}日` }))} error={fieldError(save.error, 'weekly_days')} />
        <TextField label="週の所定労働時間（時間）" value={hours} onChange={setHours} error={fieldError(save.error, 'weekly_minutes')} placeholder="例）40" />
      </div>
      <ErrorBox error={save.error} />
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
        <button
          type="button" className="btn btn-save" disabled={save.isPending || !Number.isFinite(h)}
          onClick={async () => {
            const ok = await confirm({
              title: `${employee.name} さんの週の所定労働を保存しますか？`,
              message: <p>週{days}日・{hours}時間にします。これからの年次有給休暇の付与日数（比例付与になるか）の計算に使います。</p>,
              confirmLabel: '保存する', variant: 'save',
            })
            if (ok) save.mutate()
          }}
        >
          {save.isPending ? '保存しています…' : '保存する'}
        </button>
      </div>
    </Dialog>
  )
}

function TypeDialog({ type, onClose, onDone }: { type: LeaveType | 'new'; onClose: () => void; onDone: (message: string) => void }) {
  const init = type === 'new'
    ? { name: '', paid: true, uses_balance: false, allow_half: true, sort_order: 50, is_active: true }
    : type
  const [name, setName] = useState(init.name)
  const [paid, setPaid] = useState(init.paid)
  const [usesBalance, setUsesBalance] = useState(init.uses_balance)
  const [allowHalf, setAllowHalf] = useState(init.allow_half)
  const [active, setActive] = useState(init.is_active)
  const confirm = useConfirmPopup()
  const isAnnual = type !== 'new' && type.code === 'annual'
  // 種類の登録の送信の識別子（api/submit.ts の決まり。押し直しても 1 つだけ作る）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = { name, paid, uses_balance: usesBalance, allow_half: allowHalf, sort_order: init.sort_order, is_active: active }
      return type === 'new'
        ? createKey.run((key) => api.post<{ message: string }>('/api/leave/types', { ...body, request_key: key }))
        : api.patch<{ message: string }>(`/api/leave/types/${type.id}`, body)
    },
    onSuccess: (res) => onDone(res.message),
  })
  const check = (id: string, label: string, value: boolean, set: (v: boolean) => void, disabled = false) => (
    <div className="checkbox-row">
      <input type="checkbox" id={id} checked={value} disabled={disabled} onChange={(e) => set(e.target.checked)} />
      <label htmlFor={id}>{label}</label>
    </div>
  )
  return (
    <Dialog title={type === 'new' ? '休暇の種類を追加する' : `「${init.name}」を変更する`} onClose={onClose} busy={save.isPending}>
      <TextField label="名前" required value={name} onChange={setName} placeholder="例）夏季休暇" error={fieldError(save.error, 'name')} />
      {check('lt-paid', '有給の休暇', paid, setPaid)}
      {check('lt-balance', '残りの日数を管理する（付与した日数の中から使う）', usesBalance, setUsesBalance, isAnnual)}
      {check('lt-half', '半日単位で取れる', allowHalf, setAllowHalf)}
      {check('lt-active', 'この種類を使う（申請の選択肢に出す）', active, setActive, isAnnual)}
      {isAnnual && <p className="text-sm text-weak">年次有給休暇は、残りの日数の管理をやめたり、使わなくしたりできません。</p>}
      {fieldError(save.error, 'uses_balance') && <div className="field-error" role="alert">{fieldError(save.error, 'uses_balance')}</div>}
      <ErrorBox error={save.error} />
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
        <button
          type="button" className="btn btn-save" disabled={save.isPending || !name.trim()}
          onClick={async () => {
            // 登録済みの種類を変えるときは、保存の前に確かめる（新しく足すときは、そのまま保存する）
            if (type !== 'new') {
              const ok = await confirm({
                title: `「${init.name}」を変更しますか？`,
                message: init.is_active && !active
                  ? <p>「この種類を使う」を外したため、申請の選択肢に出なくなります（これまでの申請と記録は残ります）。</p>
                  : <p>休暇の種類「{name}」の設定を保存します。</p>,
                confirmLabel: '保存する', variant: 'save',
              })
              if (!ok) return
            }
            save.mutate()
          }}
        >
          {save.isPending ? '保存しています…' : '保存する'}
        </button>
      </div>
    </Dialog>
  )
}
