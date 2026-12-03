/** 案件（一覧・詳細）と作業工程表（ガント）。 */
import { useMemo, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type {
  CostEntry, CostReport, GanttTask, Item, OrderLineOption, OrderOption, Project, ProjectDetail, StockAllocation, StockMove, Task, WorkLog,
} from '../../api/ops'
import { COST_ENTRY_CATEGORIES, PROJECT_STATUSES, marginText, parseQtyMilli, parseYen, projectTone } from '../../api/ops'
import { addDaysISO, formatQty, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { hm, hoursText, jpDate } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import {
  Badge, ConfirmDialog, EmptyState, ErrorBox, Field, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatYen,
} from '../../components/ui'
import { SavedBanner, SearchSelect, useSaveFeedback } from '../../components/form'
import { ExportButtons } from '../../components/ExportButtons'
import { Pager, ReasonDialog, SearchBox, useFlash, useListParams } from '../../components/sales'
import { CustomerPick, Dialog, DueText, Gantt, PersonSelect, Progress, Tabs } from './common'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { FLOW_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const PROJECT_SORTS = {
  project_no: { label: '案件番号', kind: 'code' },
  name: { label: '案件名', kind: 'text' },
  customer: { label: 'お客様', kind: 'text' },
  status: { label: '状態', kind: 'text', words: FLOW_SORT_WORDS },
  due_on: { label: '納期', kind: 'date' },
  progress: { label: '工程の進み具合', kind: 'number' },
  revenue: { label: '売上（税抜）', kind: 'number' },
} satisfies SortDefs

export function ProjectsPage() {
  const session = useSession()
  const navigate = useNavigate()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const q = list.get('q')
  const status = list.get('status', 'open')
  const sorter = listSorter(list, PROJECT_SORTS)
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const filters = {
    q, open: status === 'open' ? 1 : undefined,
    status: status !== 'open' && status !== 'all' ? status : undefined,
    ...sorter.params,
  }
  const params = query({ ...filters, page: list.page, per_page: 50 })
  const { data, isLoading, error } = useQuery({
    queryKey: ['projects', params],
    queryFn: () => api.get<ListResponse<Project>>(`/api/projects${params}`),
  })
  const [creating, setCreating] = useState(false)
  const canCreate = session.can('project.project:create')
  const items = data?.items ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>案件</h1>
          <p className="page-description">受注から案件を作り、工程・材料・作業時間・経費をまとめて、原価と粗利を確かめます。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/projects/export${query(filters)}`} label="案件の一覧" />
        {canCreate && <button type="button" className="btn btn-save" onClick={() => setCreating(true)}>＋ 案件を作る</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="案件名・案件番号・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value === 'open' ? undefined : e.target.value })}>
            <option value="open">終わっていない案件</option>
            <option value="all">すべての案件</option>
            {PROJECT_STATUSES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
        </div>
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="🏗️" title="案件はありません" hint={canCreate ? '「案件を作る」から、受注を選んで作れます。' : undefined} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="project_no" /><SortTh sorter={sorter} k="name" /><SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="status" /><SortTh sorter={sorter} k="due_on" /><SortTh sorter={sorter} k="progress" />
                  <SortTh sorter={sorter} k="revenue" className="num" />
                </tr>
              </thead>
              <tbody>
                {items.map((p) => (
                  <tr key={p.id}>
                    <td className="nowrap mono">{p.project_no}</td>
                    <td>
                      <Link to={`/projects/${p.id}`}>{p.name}</Link>
                      {p.order_no && <div className="text-sm text-weak">受注 {p.order_no}</div>}
                      {p.order_hidden && <div className="text-sm text-weak">受注から作成</div>}
                    </td>
                    <td>{p.customer_name || <span className="text-weak">—</span>}</td>
                    <td><Badge tone={projectTone(p.status)}>{p.status_label}</Badge></td>
                    <td><DueText date={p.due_on} level={p.late ? 'overdue' : ''} /></td>
                    <td>
                      {p.task_count > 0 ? (
                        <>
                          <Progress value={p.progress} />
                          <div className="text-sm text-weak">{p.task_done}/{p.task_count} 工程が完了</div>
                        </>
                      ) : <span className="text-sm text-weak">工程なし</span>}
                    </td>
                    <td className="num">
                      {p.revenue_hidden ? <span className="text-weak" title="受注を見る権限がないため表示しません">—</span> : formatYen(p.revenue_amount)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={list.page} perPage={50} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>
      {creating && (
        <CreateProjectDialog
          onClose={() => setCreating(false)}
          onCreated={(id, message) => navigate(`/projects/${id}`, { state: { saved: message } })}
        />
      )}
    </>
  )
}

function CreateProjectDialog({ onClose, onCreated }: { onClose: () => void; onCreated: (id: number, message: string) => void }) {
  const session = useSession()
  const canOrders = session.can('sales.order:read') && session.hasModule('order')
  const [mode, setMode] = useState<'order' | 'blank'>(canOrders ? 'order' : 'blank')
  const orders = useQuery({
    queryKey: ['project-order-options'],
    queryFn: () => api.get<{ items: OrderOption[] }>('/api/projects/order-options'),
    enabled: canOrders,
  })
  const [orderId, setOrderId] = useState('')
  const [name, setName] = useState('')
  const [customerId, setCustomerId] = useState<number | null>(null)
  const [dueOn, setDueOn] = useState('')
  const [revenue, setRevenue] = useState('')
  const revenueValue = revenue.trim() === '' ? 0 : parseYen(revenue)
  // 登録の送信の識別子（api/submit.ts の決まり。押し直しても案件は 1 件だけ。受注から作るか・手で作るかで別の識別子）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ id: number; message: string }>('/api/projects', mode === 'order'
      ? { order_id: Number(orderId), request_key: key }
      : { name, customer_id: customerId, start_on: todayISO(), due_on: dueOn, status: 'active', revenue_amount: revenueValue ?? 0, request_key: key }),
    mode === 'order' ? `order:${orderId}` : 'manual'),
    onSuccess: (res) => onCreated(res.id, res.message),
  })
  const options = (orders.data?.items ?? []).map((o) => ({
    value: String(o.id), label: `${o.order_no} ${o.subject}`,
    hint: `${o.customer_name}・${formatYen(o.amount)}${o.due_on ? `・納期 ${jpDate(o.due_on)}` : ''}`,
  }))
  const ready = mode === 'order' ? orderId !== '' : name.trim() !== '' && revenueValue !== null
  return (
    <Dialog
      title="案件を作る" onClose={onClose} busy={save.isPending} wide
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={!ready || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? '作っています…' : '案件を作る'}
          </button>
        </>
      )}
    >
      {canOrders && (
        <div className="seg" role="radiogroup" aria-label="作り方">
          <label className="seg-item">
            <input type="radio" name="project-mode" checked={mode === 'order'} onChange={() => setMode('order')} /> 受注から作る（おすすめ）
            <div className="text-sm text-weak">お客様・件名・納期・売上（税抜）を受注から写します。</div>
          </label>
          <label className="seg-item">
            <input type="radio" name="project-mode" checked={mode === 'blank'} onChange={() => setMode('blank')} /> 受注なしで作る
            <div className="text-sm text-weak">社内の作業など、受注の無い案件です。</div>
          </label>
        </div>
      )}
      {mode === 'order' ? (
        orders.isLoading ? <Loading /> : options.length === 0 ? (
          <Notice tone="info">案件をまだ作っていない受注がありません。受注を登録すると、ここで選べます。</Notice>
        ) : (
          <SearchSelect
            label="受注" required value={orderId} onChange={setOrderId} options={options}
            placeholder="受注番号・件名・お客様で探す" error={fieldError(save.error, 'order_id')}
          />
        )
      ) : (
        <>
          <TextField label="案件名" required value={name} onChange={setName} placeholder="例）社内倉庫の棚の入れ替え" error={fieldError(save.error, 'name')} />
          <div className="form-grid">
            <CustomerPick value={customerId} onChange={(id) => setCustomerId(id)} error={fieldError(save.error, 'customer_id')} />
            <TextField label="納期" type="date" value={dueOn} onChange={setDueOn} error={fieldError(save.error, 'due_on')} />
            <TextField
              label="売上（税抜・円）" value={revenue} onChange={setRevenue} placeholder="例）150000"
              error={revenueValue === null ? '金額は数字で入力してください。' : fieldError(save.error, 'revenue_amount')}
            />
          </div>
        </>
      )}
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ------------------------------------------------------------------ 詳細 */

type ProjectTab = 'tasks' | 'materials' | 'work' | 'cost' | 'info'

export function ProjectDetailPage() {
  const { id = '' } = useParams()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const queryClient = useQueryClient()
  const detail = useQuery({ queryKey: ['project', id], queryFn: () => api.get<ProjectDetail>(`/api/projects/${id}`) })

  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { project: p, tasks, can } = detail.data

  const tabs: { value: ProjectTab; label: string; hidden?: boolean }[] = [
    { value: 'tasks', label: '工程', hidden: !can.task_read },
    { value: 'materials', label: '材料（在庫）', hidden: !can.stock_read },
    { value: 'work', label: '作業時間', hidden: !can.cost },
    { value: 'cost', label: '原価・粗利', hidden: !can.cost },
    { value: 'info', label: '基本情報' },
  ]
  const visible = tabs.filter((t) => !t.hidden)
  const wanted = (list.get('tab') || visible[0]?.value || 'info') as ProjectTab
  const tab = visible.some((t) => t.value === wanted) ? wanted : visible[0]?.value ?? 'info'
  const refresh = async (message: string) => {
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['project', id] }),
      queryClient.invalidateQueries({ queryKey: ['projects'] }),
      queryClient.invalidateQueries({ queryKey: ['project-cost', p.id] }),
    ])
  }

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/projects">← 案件の一覧へ</Link></p>
          <h1><span className="mono">{p.project_no}</span> {p.name}</h1>
          <p className="page-description">
            <Badge tone={projectTone(p.status)}>{p.status_label}</Badge>
            {p.customer_name && `　${p.customer_name}`}
            {p.due_on && `　納期 ${jpDate(p.due_on)}`}
            {p.late && <> <Badge tone="red">納期を過ぎています</Badge></>}
          </p>
        </div>
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="stat-grid">
          <div className="stat">
            <div className="stat-label">売上（税抜）</div>
            {p.revenue_hidden
              ? <div className="text-sm text-weak">受注を見る権限がないため表示しません</div>
              : <div className="stat-value">{formatYen(p.revenue_amount)}</div>}
          </div>
          <div className="stat">
            <div className="stat-label">工程の進み具合</div>
            <div className="stat-value">{p.task_count ? `${p.progress}%` : '—'}</div>
            <div className="text-sm text-weak">{p.task_done}/{p.task_count} 工程が完了</div>
          </div>
          <div className="stat">
            <div className="stat-label">期間</div>
            <div>{p.start_on ? jpDate(p.start_on) : '—'} 〜 {p.due_on ? jpDate(p.due_on) : '—'}</div>
          </div>
          <div className="stat">
            <div className="stat-label">担当</div>
            <div>{p.manager_name || '—'}</div>
            {p.order_no && p.source_order_id && <div className="text-sm">受注 <GuardedLink to={`/orders/${p.source_order_id}`}>{p.order_no}</GuardedLink></div>}
            {p.order_hidden && <div className="text-sm text-weak">受注から作成（受注を見る権限がないため、番号は表示しません）</div>}
          </div>
        </div>
      </div>
      <Tabs value={tab} onChange={(v) => list.set({ tab: v === visible[0]?.value ? undefined : v })} items={tabs} />
      {tab === 'tasks' && <TasksSection project={p} tasks={tasks} canEdit={can.task} onChanged={refresh} />}
      {tab === 'materials' && <MaterialsSection project={p} canMove={can.stock} onChanged={refresh} />}
      {tab === 'work' && <WorkSection project={p} canLog={can.work_log} />}
      {tab === 'cost' && <CostSection project={p} canEntry={can.cost_entry} onChanged={refresh} />}
      {tab === 'info' && <InfoSection project={p} canUpdate={can.update} canDelete={can.delete} onSaved={refresh} />}
    </>
  )
}

/* ---------------------------------------------------------------- 工程 */

function TasksSection({ project, tasks, canEdit, onChanged }: {
  project: Project
  tasks: Task[]
  canEdit: boolean
  onChanged: (message: string) => Promise<void>
}) {
  const [editing, setEditing] = useState<Task | 'new' | null>(null)
  const today = todayISO()
  const range = useMemo(() => {
    const dates = tasks.flatMap((t) => [t.planned_start_on, t.planned_end_on, t.actual_start_on, t.actual_end_on]).filter(Boolean)
    if (project.due_on) dates.push(project.due_on)
    dates.push(today)
    const min = dates.reduce((a, b) => (a < b ? a : b))
    const max = dates.reduce((a, b) => (a > b ? a : b))
    return { from: addDaysISO(min, -2), to: addDaysISO(max, 3) }
  }, [tasks, project.due_on, today])
  const editable = canEdit && project.status !== 'cancelled'

  return (
    <div className="card">
      <div className="card-head">
        <h2>工程</h2>
        {editable && <button type="button" className="btn btn-save btn-sm" onClick={() => setEditing('new')}>＋ 工程を足す</button>}
      </div>
      {tasks.length === 0 ? (
        <EmptyState icon="🗂️" title="工程はまだありません" hint={editable ? '「工程を足す」から、切断・組立・塗装などの作業を予定の日付と一緒に入れます。' : undefined} />
      ) : (
        <>
          <Gantt tasks={tasks} from={range.from} to={range.to} today={today} onOpen={editable ? (t) => setEditing(t) : undefined} />
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>工程</th><th>担当</th><th>予定</th><th>実績</th><th>進み具合</th><th></th></tr></thead>
              <tbody>
                {tasks.map((t) => (
                  <tr key={t.id}>
                    <td>
                      {t.name}{t.late && <> <Badge tone="red">遅れ</Badge></>}
                      {t.note && <div className="text-sm text-weak">{t.note}</div>}
                    </td>
                    <td>{t.assignee_name || <span className="text-weak">—</span>}</td>
                    <td className="nowrap">{jpDate(t.planned_start_on)}〜{jpDate(t.planned_end_on)}</td>
                    <td className="nowrap">
                      {t.actual_start_on ? `${jpDate(t.actual_start_on)}〜${t.actual_end_on ? jpDate(t.actual_end_on) : ''}` : <span className="text-weak">—</span>}
                    </td>
                    <td>
                      <Progress value={t.progress} />{' '}
                      <Badge tone={t.status === 'done' ? 'green' : t.status === 'doing' ? 'blue' : 'gray'}>{t.status_label}</Badge>
                    </td>
                    <td className="actions">
                      {editable && <button type="button" className="btn btn-sm" onClick={() => setEditing(t)}>変更</button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
      {editing && (
        <TaskDialog
          project={project} task={editing === 'new' ? null : editing} onClose={() => setEditing(null)}
          onSaved={async (m) => { setEditing(null); await onChanged(m) }}
        />
      )}
    </div>
  )
}

function TaskDialog({ project, projects, task, onClose, onSaved }: {
  /** 工程の案件。null のときは、ダイアログの中で projects から選ぶ（作業工程表から足すとき） */
  project: Project | null
  projects?: Project[]
  task: Task | null
  onClose: () => void
  onSaved: (message: string) => Promise<void>
}) {
  const [projectId, setProjectId] = useState(project?.id ?? 0)
  const target = project ?? projects?.find((p) => p.id === projectId) ?? null
  const [name, setName] = useState(task?.name ?? '')
  const [assignee, setAssignee] = useState<number | null>(task?.assignee_employee_id ?? null)
  const [start, setStart] = useState(task?.planned_start_on || project?.start_on || todayISO())
  const [end, setEnd] = useState(task?.planned_end_on || project?.due_on || todayISO())
  // 案件を選んだとき、日付をまだ変えていなければ、案件の画面から足すときと同じく案件の開始日と納期を入れる
  const [datesTouched, setDatesTouched] = useState(false)
  const pickProject = (value: string) => {
    const p = projects?.find((x) => String(x.id) === value)
    setProjectId(p?.id ?? 0)
    if (p && !datesTouched) {
      setStart(p.start_on || todayISO())
      setEnd(p.due_on || todayISO())
    }
  }
  const [actualStart, setActualStart] = useState(task?.actual_start_on ?? '')
  const [actualEnd, setActualEnd] = useState(task?.actual_end_on ?? '')
  const [progress, setProgress] = useState(task?.progress ?? 0)
  const [note, setNote] = useState(task?.note ?? '')
  const confirm = useConfirmPopup()
  const tasksPath = `/api/projects/${target?.id ?? 0}/tasks`
  // 工程の登録の送信の識別子（api/submit.ts の決まり。押し直しても工程は 1 つだけ）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = {
        name, assignee_employee_id: assignee, planned_start_on: start, planned_end_on: end, actual_start_on: actualStart,
        actual_end_on: actualEnd, progress, sort_order: task?.sort_order ?? 0, note, version: task?.version ?? 0,
      }
      return task
        ? api.put<{ message: string }>(`${tasksPath}/${task.id}`, body)
        : createKey.run((key) => api.post<{ message: string }>(tasksPath, { ...body, request_key: key }), tasksPath)
    },
    onSuccess: (res) => void onSaved(res.message),
  })
  const [deleting, setDeleting] = useState(false)
  const busy = save.isPending
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={task ? '工程を変更する' : '工程を足す'} onClose={onClose} busy={busy} wide
      actions={(
        <>
          {task && (
            <button
              type="button" className="btn btn-outline-danger" style={{ marginRight: 'auto' }} disabled={busy}
              onClick={() => setDeleting(true)}
            >
              この工程を削除する
            </button>
          )}
          {task && deleting && (
            <DeleteDialog
              kind="process_task" id={task.id} label={task.name} path={`${tasksPath}/${task.id}`}
              onCancel={() => setDeleting(false)}
              onDeleted={(_res, message) => {
                setDeleting(false)
                void onSaved(message)
              }}
            />
          )}
          <button type="button" className="btn" onClick={onClose} disabled={busy}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={busy || !target || !name.trim() || !start || !end}
            onClick={async () => {
              // 登録済みの工程を変えるときは、保存の前に確かめる（新しく足すときは、そのまま保存する）
              if (task && !(await confirm({
                title: 'この内容で工程を保存しますか？',
                message: <p>工程「{task.name}」の変更（名前・予定・担当・進み具合など）を保存します。</p>,
                confirmLabel: '保存する', variant: 'save',
              }))) return
              save.mutate()
            }}
          >
            {save.isPending ? '保存しています…' : '保存する'}
          </button>
        </>
      )}
    >
      {project === null && (
        <SearchSelect
          label="案件" required value={projectId ? String(projectId) : ''} onChange={pickProject}
          options={(projects ?? []).map((p) => ({ value: String(p.id), label: `${p.project_no} ${p.name}`, ...(p.customer_name ? { hint: p.customer_name } : {}) }))}
          placeholder="工程を足す案件を選んでください" hint="終わっていない案件から選びます。"
        />
      )}
      <TextField label="工程の名前" required value={name} onChange={setName} placeholder="例）切断・曲げ" error={fe('name')} />
      <div className="form-grid">
        <TextField label="予定の開始日" type="date" required value={start} onChange={(v) => { setDatesTouched(true); setStart(v) }} error={fe('planned_start_on')} />
        <TextField label="予定の終了日" type="date" required value={end} onChange={(v) => { setDatesTouched(true); setEnd(v) }} error={fe('planned_end_on')} />
        <PersonSelect label="担当" value={assignee} onChange={setAssignee} />
      </div>
      <Field label={`進み具合（${progress}%）`} hint="100% にすると完了になります。" error={fe('progress')}>
        {(fid) => <input id={fid} type="range" min={0} max={100} step={10} value={progress} onChange={(e) => setProgress(Number(e.target.value))} />}
      </Field>
      <div className="form-grid">
        <TextField label="実際に始めた日（任意）" type="date" value={actualStart} onChange={setActualStart} error={fe('actual_start_on')}
          hint="空のままなら、進み具合を入れた日になります。" />
        <TextField label="実際に終えた日（任意）" type="date" value={actualEnd} onChange={setActualEnd} error={fe('actual_end_on')}
          hint="100% にしたとき、空ならきょうになります。" />
      </div>
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ---------------------------------------------------------------- 材料（在庫） */

function useInvalidateStock() {
  const queryClient = useQueryClient()
  return () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['stock-allocations'] }),
    queryClient.invalidateQueries({ queryKey: ['stock-moves'] }),
    queryClient.invalidateQueries({ queryKey: ['items'] }),
    queryClient.invalidateQueries({ queryKey: ['item'] }),
    queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
  ])
}

/*
 * 案件の画面の表で、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。
 * 1 つの画面に並べ替えられる表が複数あるので、URL の名前を表ごとに分ける（a_sort・m_sort・w_sort）。
 */
const ALLOCATION_SORTS = {
  item: { label: '品目', kind: 'text' },
  order_no: { label: '受注の明細', kind: 'code' },
  quantity: { label: '引当', kind: 'number' },
  used: { label: '使った', kind: 'number' },
  remaining: { label: '残り', kind: 'number' },
  status: { label: '状態', kind: 'text', words: { asc: '状態の順（引当中 → 使い終わり → 解除）', desc: '状態の逆の順' } },
} satisfies SortDefs

const MOVE_SORTS = {
  moved_on: { label: '日付', kind: 'date' },
  item: { label: '品目', kind: 'text' },
  kind: { label: '種類', kind: 'text', words: { asc: '種類の順（入庫 → 出庫 → 案件で使用 → 棚卸の調整 → 取消）', desc: '種類の逆の順' } },
  quantity: { label: '数量', kind: 'number' },
  amount: { label: '金額', kind: 'number' },
  created_by: { label: '記録した人', kind: 'text' },
} satisfies SortDefs

const WORK_LOG_SORTS = {
  work_date: { label: '日付', kind: 'date' },
  employee: { label: '社員', kind: 'text' },
  task: { label: '工程', kind: 'text' },
  minutes: { label: '時間', kind: 'number' },
} satisfies SortDefs

function MaterialsSection({ project, canMove, onChanged }: {
  project: Project
  canMove: boolean
  onChanged: (message: string) => Promise<void>
}) {
  const invalidate = useInvalidateStock()
  const list = useListParams()
  const allocSorter = listSorter(list, ALLOCATION_SORTS, 'a_')
  const moveSorter = listSorter(list, MOVE_SORTS, 'm_')
  const allocParams = query({ project_id: project.id, ...allocSorter.params })
  const moveParams = query({ project_id: project.id, per_page: 200, ...moveSorter.params })
  const allocs = useQuery({
    queryKey: ['stock-allocations', 'project', project.id, allocParams],
    queryFn: () => api.get<{ items: StockAllocation[] }>(`/api/stock/allocations${allocParams}`),
  })
  const moves = useQuery({
    queryKey: ['stock-moves', 'project', project.id, moveParams],
    queryFn: () => api.get<ListResponse<StockMove>>(`/api/stock/moves${moveParams}`),
  })
  const [dialog, setDialog] = useState<{ kind: 'allocate' } | { kind: 'use'; alloc: StockAllocation | null } | null>(null)
  const [cancelling, setCancelling] = useState<StockMove | null>(null)
  const [releasing, setReleasing] = useState<StockAllocation | null>(null)
  const done = async (message: string) => {
    setDialog(null)
    setCancelling(null)
    setReleasing(null)
    await invalidate()
    await onChanged(message)
  }
  // 解除・取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const releaseKey = useSubmitKey()
  const cancelKey = useSubmitKey()
  const release = useMutation({
    mutationFn: (a: StockAllocation) =>
      releaseKey.run((key) => api.post<{ message: string }>(`/api/stock/allocations/${a.id}/release`, { request_key: key }), a.id),
    onSuccess: (res) => void done(res.message),
  })
  const cancel = useMutation({
    mutationFn: ({ m, reason }: { m: StockMove; reason: string }) =>
      cancelKey.run((key) => api.post<{ message: string }>(`/api/stock/moves/${m.id}/cancel`, { reason, request_key: key }), m.id),
    onSuccess: (res) => void done(res.message),
  })
  const open = project.status !== 'done' && project.status !== 'cancelled'
  const allocItems = allocs.data?.items ?? []
  const moveItems = moves.data?.items ?? []

  return (
    <>
      <div className="card">
        <div className="card-head">
          <h2>この案件に取っておいた材料（引当）</h2>
          {canMove && open && (
            <>
              <button type="button" className="btn btn-save btn-sm" onClick={() => setDialog({ kind: 'allocate' })}>＋ 在庫を引当てる</button>
              <button type="button" className="btn btn-sm" onClick={() => setDialog({ kind: 'use', alloc: null })}>引当てずに使う</button>
            </>
          )}
        </div>
        <p className="text-sm text-weak">
          引当てた数量は、ほかの出庫に使われないように取っておかれます。実際に使った分を「使う」で記録すると、案件の材料費に入ります。
        </p>
        {allocItems.length > 0 && <SortNote sorter={allocSorter} />}
        <ErrorBox error={allocs.error ?? release.error} />
        {allocs.isLoading ? <Loading /> : allocs.error ? null : allocItems.length === 0 ? (
          <p className="text-weak mb-0">引当はまだありません。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={allocSorter} k="item" /><SortTh sorter={allocSorter} k="order_no" />
                  <SortTh sorter={allocSorter} k="quantity" className="num" /><SortTh sorter={allocSorter} k="used" className="num" />
                  <SortTh sorter={allocSorter} k="remaining" className="num" /><SortTh sorter={allocSorter} k="status" /><th></th>
                </tr>
              </thead>
              <tbody>
                {allocItems.map((a) => (
                  <tr key={a.id}>
                    <td><GuardedLink to={`/inventory/items/${a.item_id}`}>{a.item_name}</GuardedLink><div className="text-sm text-weak mono">{a.item_code}</div></td>
                    <td>
                      {a.order_line_name
                        ? (a.order_hidden ? `受注の明細「${a.order_line_name}」` : `${a.order_no}「${a.order_line_name}」`)
                        : <span className="text-weak">—</span>}
                    </td>
                    <td className="num">{formatQty(a.quantity_milli)} {a.unit}</td>
                    <td className="num">{formatQty(a.used_milli)} {a.unit}</td>
                    <td className="num">{formatQty(a.remaining_milli)} {a.unit}</td>
                    <td><Badge tone={a.status === 'active' ? 'blue' : a.status === 'done' ? 'green' : 'gray'}>{a.status_label}</Badge></td>
                    <td className="actions">
                      {canMove && a.status === 'active' && open && (
                        <>
                          <button type="button" className="btn btn-sm btn-save" onClick={() => setDialog({ kind: 'use', alloc: a })}>使う</button>
                          <button type="button" className="btn btn-sm" onClick={() => setReleasing(a)}>解除</button>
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
        <h2>この案件で使った材料（在庫の増減の記録）</h2>
        {moveItems.length > 0 && <SortNote sorter={moveSorter} />}
        <ErrorBox error={moves.error} />
        {moves.isLoading ? <Loading /> : moves.error ? null : moveItems.length === 0 ? (
          <p className="text-weak mb-0">まだ使っていません。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={moveSorter} k="moved_on" /><SortTh sorter={moveSorter} k="item" /><SortTh sorter={moveSorter} k="kind" />
                  <SortTh sorter={moveSorter} k="quantity" className="num" /><SortTh sorter={moveSorter} k="amount" className="num" />
                  <SortTh sorter={moveSorter} k="created_by" /><th></th>
                </tr>
              </thead>
              <tbody>
                {moveItems.map((m) => (
                  <tr key={m.id} className={m.cancelled ? 'row-muted' : undefined}>
                    <td className="nowrap">{jpDate(m.moved_on)}</td>
                    <td>{m.item_name}{m.note && <div className="text-sm text-weak">{m.note}</div>}</td>
                    <td>{m.kind_label}{m.cancelled && <> <Badge tone="gray">取り消し済み</Badge></>}</td>
                    <td className="num">{formatQty(m.quantity_milli)} {m.unit}</td>
                    <td className="num">{formatYen(m.amount)}</td>
                    <td>{m.created_by}</td>
                    <td className="actions">
                      {canMove && !m.cancelled && (m.kind === 'use' || m.kind === 'issue') && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setCancelling(m)}>取り消す</button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {dialog?.kind === 'allocate' && <AllocateDialog project={project} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog?.kind === 'use' && <UseDialog project={project} alloc={dialog.alloc} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {releasing && (
        <ConfirmDialog
          title="引当を解除しますか？" variant="save" confirmLabel="解除する" busy={release.isPending} error={release.error}
          message={<p>「{releasing.item_name}」の残り {formatQty(releasing.remaining_milli)}{releasing.unit} を、ほかの用途に使えるようにします。使った分の記録は残ります。</p>}
          onConfirm={() => release.mutate(releasing)} onCancel={() => setReleasing(null)}
        />
      )}
      {cancelling && (
        <ReasonDialog
          title="この記録を取り消しますか？" confirmLabel="取り消す" busy={cancel.isPending} error={cancel.error}
          message={<p>「{cancelling.item_name}」{formatQty(-cancelling.quantity_milli)}{cancelling.unit} の{cancelling.kind_label}を取り消します。在庫と引当は元に戻り、取消の記録が残ります。</p>}
          placeholder="例）数え間違い" onConfirm={(reason) => cancel.mutate({ m: cancelling, reason })} onCancel={() => setCancelling(null)}
        />
      )}
    </>
  )
}

function useItems() {
  return useQuery({ queryKey: ['items'], queryFn: () => api.get<{ items: Item[] }>('/api/items'), staleTime: 10_000 })
}

function itemOptions(items: Item[]) {
  return items.map((i) => ({
    value: String(i.id), label: `${i.name}`,
    hint: `${i.code}・手元 ${formatQty(i.on_hand_milli)}${i.unit}・使える ${formatQty(i.available_milli)}${i.unit}`,
  }))
}

function AllocateDialog({ project, onClose, onDone }: { project: Project; onClose: () => void; onDone: (message: string) => void }) {
  const items = useItems()
  const lines = useQuery({
    queryKey: ['project-order-lines', project.id],
    queryFn: () => api.get<{ items: OrderLineOption[] }>(`/api/projects/${project.id}/order-lines`),
    // 受注を見る権限がない人にも、引当先に選ぶ明細の品名・数量は出す（受注の番号・金額はサーバーが返さない）
    enabled: project.source_order_id !== null || project.order_hidden === true,
  })
  const [itemId, setItemId] = useState('')
  const [lineId, setLineId] = useState('')
  const [qty, setQty] = useState('')
  // 引当の送信の識別子（api/submit.ts の決まり。押し直しても引当は 1 回だけ）
  const allocKey = useSubmitKey()
  const qtyMilli = parseQtyMilli(qty)
  const save = useMutation({
    mutationFn: () => allocKey.run((key) => api.post<{ message: string }>('/api/stock/allocations', {
      item_id: Number(itemId), project_id: project.id, order_line_id: lineId ? Number(lineId) : null,
      quantity_milli: qtyMilli ?? 0, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const item = (items.data?.items ?? []).find((i) => String(i.id) === itemId)
  return (
    <Dialog
      title="在庫を引当てる" onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !itemId || !qtyMilli} onClick={() => save.mutate()}>
            {save.isPending ? '引当てています…' : '引当てる'}
          </button>
        </>
      )}
    >
      <SearchSelect label="品目" required value={itemId} onChange={setItemId} options={itemOptions(items.data?.items ?? [])} placeholder="品名・品目コードで探す" />
      {(lines.data?.items ?? []).length > 0 && (
        <SelectField
          label="受注の明細（任意）" value={lineId} onChange={setLineId}
          options={[{ value: '', label: '（明細を選ばない）' }, ...(lines.data?.items ?? []).map((l) => ({
            value: String(l.id), label: `${l.line_no}. ${l.item_name}（${formatQty(l.quantity_milli)}${l.unit}）`,
          }))]}
          hint="どの明細のための材料かを残しておくと、受注からたどれます。"
        />
      )}
      <TextField
        label={`数量${item ? `（${item.unit}）` : ''}`} required value={qty} onChange={setQty} placeholder="例）6"
        hint={item ? `使える数量は ${formatQty(item.available_milli)}${item.unit} です（手元 ${formatQty(item.on_hand_milli)}${item.unit} のうち、ほかの引当を除いた数）。` : undefined}
        error={qty && qtyMilli === null ? '数量は数字で入力してください（小数は 3 桁まで）。' : fieldError(save.error, 'quantity')}
      />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

function UseDialog({ project, alloc, onClose, onDone }: {
  project: Project
  alloc: StockAllocation | null
  onClose: () => void
  onDone: (message: string) => void
}) {
  const items = useItems()
  const [itemId, setItemId] = useState(alloc ? String(alloc.item_id) : '')
  const [qty, setQty] = useState(alloc ? formatQty(alloc.remaining_milli) : '')
  const [date, setDate] = useState(todayISO())
  const [note, setNote] = useState('')
  // 使った分の送信の識別子（api/submit.ts の決まり。押し直しても在庫は 1 回だけ減る）
  const consumeKey = useSubmitKey()
  const qtyMilli = parseQtyMilli(qty)
  const save = useMutation({
    mutationFn: () => consumeKey.run((key) => api.post<{ message: string }>('/api/stock/moves', {
      item_id: Number(itemId), kind: 'use', quantity_milli: qtyMilli ?? 0, moved_on: date,
      allocation_id: alloc?.id ?? null, project_id: alloc ? null : project.id, note, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const unit = alloc?.unit ?? (items.data?.items ?? []).find((i) => String(i.id) === itemId)?.unit ?? ''
  return (
    <Dialog
      title={alloc ? `「${alloc.item_name}」を使う` : '材料を使う（引当てずに）'} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !itemId || !qtyMilli || !date} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : '使ったことを記録する'}
          </button>
        </>
      )}
    >
      {alloc ? (
        <p>引当の残り: <strong>{formatQty(alloc.remaining_milli)}{alloc.unit}</strong></p>
      ) : (
        <SearchSelect label="品目" required value={itemId} onChange={setItemId} options={itemOptions(items.data?.items ?? [])} placeholder="品名・品目コードで探す"
          hint="引当てずに使うときは、ほかの引当の分には手を付けられません。" />
      )}
      <div className="form-grid">
        <TextField label={`使った数量${unit ? `（${unit}）` : ''}`} required value={qty} onChange={setQty}
          error={qty && qtyMilli === null ? '数量は数字で入力してください（小数は 3 桁まで）。' : fieldError(save.error, 'quantity')} />
        <TextField label="使った日" type="date" required value={date} onChange={setDate} error={fieldError(save.error, 'moved_on')} />
      </div>
      <TextField label="メモ（任意）" value={note} onChange={setNote} placeholder="例）組立の工程で使用" />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ---------------------------------------------------------------- 作業時間 */

function WorkSection({ project, canLog }: { project: Project; canLog: boolean }) {
  const list = useListParams()
  const sorter = listSorter(list, WORK_LOG_SORTS, 'w_')
  const params = query({ ...sorter.params })
  const logs = useQuery({
    queryKey: ['project-work-logs', project.id, params],
    queryFn: () => api.get<{ items: WorkLog[] }>(`/api/projects/${project.id}/work-logs${params}`),
  })
  const items = logs.data?.items ?? []
  const byPerson = useMemo(() => {
    const m = new Map<string, number>()
    for (const l of items) m.set(l.employee_name, (m.get(l.employee_name) ?? 0) + l.minutes)
    return [...m.entries()].sort((a, b) => b[1] - a[1])
  }, [items])
  const total = items.reduce((s, l) => s + l.minutes, 0)
  return (
    <div className="card">
      <div className="card-head">
        <h2>作業時間（合計 {hoursText(total)}）</h2>
        {canLog && <Link to="/work-logs" className="btn btn-sm">自分の作業時間を記録する</Link>}
      </div>
      <p className="text-sm text-weak">勤怠の労働時間のうち、この案件に使った時間です。労務費（原価）はここから計算します。</p>
      <ErrorBox error={logs.error} />
      {logs.isLoading ? <Loading /> : logs.error ? null : items.length === 0 ? <p className="text-weak mb-0">まだ記録がありません。</p> : (
        <>
          <p>{byPerson.map(([name, m]) => `${name} ${hoursText(m)}`).join('　')}</p>
          <SortNote sorter={sorter} />
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="work_date" /><SortTh sorter={sorter} k="employee" /><SortTh sorter={sorter} k="task" />
                  <SortTh sorter={sorter} k="minutes" className="num" /><th>メモ</th>
                </tr>
              </thead>
              <tbody>
                {items.map((l) => (
                  <tr key={l.id}>
                    <td className="nowrap">{jpDate(l.work_date)}</td>
                    <td>{l.employee_name}</td>
                    <td>{l.task_name || <span className="text-weak">—</span>}</td>
                    <td className="num">{hm(l.minutes)}</td>
                    <td>{l.note}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  )
}

/* ---------------------------------------------------------------- 原価・粗利 */

function CostSection({ project, canEntry, onChanged }: {
  project: Project
  canEntry: boolean
  onChanged: (message: string) => Promise<void>
}) {
  const cost = useQuery({
    queryKey: ['project-cost', project.id],
    queryFn: () => api.get<{ report: CostReport; show_labor_amounts: boolean }>(`/api/projects/${project.id}/cost`),
  })
  const [adding, setAdding] = useState(false)
  const [deletingEntry, setDeletingEntry] = useState<CostEntry | null>(null)
  if (cost.isLoading) return <Loading />
  if (cost.error || !cost.data) return <ErrorBox error={cost.error} />
  const r = cost.data.report
  const showLabor = cost.data.show_labor_amounts
  const profitTone = r.gross_profit < 0 ? 'stat-alert' : ''

  return (
    <>
      <div className="card">
        <h2>原価と粗利</h2>
        <div className="stat-grid">
          <div className="stat stat-strong"><div className="stat-label">売上（税抜）</div><div className="stat-value">{formatYen(r.revenue)}</div></div>
          <div className="stat stat-strong"><div className="stat-label">原価の合計</div><div className="stat-value">{formatYen(r.total_cost)}</div></div>
          <div className={`stat stat-strong ${profitTone}`}><div className="stat-label">粗利</div><div className="stat-value">{formatYen(r.gross_profit)}</div></div>
          <div className={`stat stat-strong ${profitTone}`}><div className="stat-label">粗利率</div><div className="stat-value">{marginText(r.margin_permille)}</div></div>
        </div>
        {r.gross_profit < 0 && <Notice tone="danger" title="原価が売上を上回っています（赤字）">原価の内訳を確かめてください。</Notice>}
        {r.zero_rate_minutes > 0 && (
          <Notice tone="warn" title="単価が 0 円の作業があります">
            {hoursText(r.zero_rate_minutes)} の作業を 0 円で計算しています。「原価」の画面で標準の単価か社員ごとの単価を入れてください。
          </Notice>
        )}
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>区分</th><th className="num">予定</th><th className="num">実績</th><th className="num">予定との差</th></tr></thead>
            <tbody>
              {r.buckets.map((b) => (
                <tr key={b.key}>
                  <td>{b.label}</td>
                  <td className="num">{b.budget ? formatYen(b.budget) : <span className="text-weak">—</span>}</td>
                  <td className="num">{formatYen(b.actual)}</td>
                  <td className="num">
                    {b.budget ? (
                      <span style={b.actual > b.budget ? { color: 'var(--danger)', fontWeight: 700 } : undefined}>
                        {b.actual > b.budget ? `${formatYen(b.actual - b.budget)} 超過` : `残り ${formatYen(b.budget - b.actual)}`}
                      </span>
                    ) : <span className="text-weak">—</span>}
                  </td>
                </tr>
              ))}
              <tr className="row-total">
                <th>合計</th>
                <td className="num">{r.budget_total ? formatYen(r.budget_total) : '—'}</td>
                <td className="num">{formatYen(r.total_cost)}</td>
                <td className="num">{r.budget_total ? (r.total_cost > r.budget_total ? `${formatYen(r.total_cost - r.budget_total)} 超過` : `残り ${formatYen(r.budget_total - r.total_cost)}`) : '—'}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <p className="text-sm text-weak mb-0">
          予定は「基本情報」で入れます。経費は{r.expense_tax_mode === 'include' ? '税込のまま' : '消費税を除いて'}原価に入れています（「原価」の画面の設定）。
        </p>
      </div>

      {/* 購買からの原価（連携。**仕入を計上したものだけ**が入る） */}
      {((r.purchase_lines ?? []).length > 0 || r.order_committed > 0) && (
        <div className="card">
          <h2>購買から（仕入・発注）</h2>
          <div className="stat-grid">
            <div className="stat">
              <div className="stat-label">仕入から入った原価</div>
              <div className="stat-value">
                {formatYen(r.purchase_material + r.purchase_outsource + r.purchase_expense)}
              </div>
            </div>
            <div className="stat">
              <div className="stat-label">発注済み（まだ仕入になっていない）</div>
              <div className="stat-value">{formatYen(r.order_committed)}</div>
            </div>
          </div>
          <Notice tone="info" title="原価に入るのは「仕入を計上したとき」だけです">
            <p className="mb-0">
              発注しただけでは原価に入りません（上の「発注済み」は<strong>これから出ていくお金の目安</strong>で、
              原価の合計には入っていません）。支払を記録しても、すでに仕入で入っているので二重には入りません。
              在庫の品物は、これまでどおり<strong>案件へ出したとき</strong>に材料費として入ります。
            </p>
          </Notice>

          {(r.purchase_lines ?? []).length > 0 && (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr><th>計上日</th><th>仕入番号</th><th>仕入先</th><th>品名</th><th>区分</th><th className="num">金額</th></tr>
                </thead>
                <tbody>
                  {(r.purchase_lines ?? []).map((l, i) => (
                    <tr key={`${l.purchase_id}-${i}`}>
                      <td className="nowrap">{jpDate(l.purchased_on)}</td>
                      <td className="nowrap"><GuardedLink to={`/purchases/${l.purchase_id}`}>{l.purchase_no}</GuardedLink></td>
                      <td>{l.supplier_name}</td>
                      <td>{l.item_name}{l.kind === 'return' && <> <Badge tone="blue">返品</Badge></>}</td>
                      <td>{l.category_name}</td>
                      <td className="num">{formatYen(l.amount)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          {(r.order_commits ?? []).length > 0 && (
            <>
              <h3>発注したが、まだ仕入になっていないもの</h3>
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr><th>発注日</th><th>発注番号</th><th>仕入先</th><th>品名</th><th className="num">残りの金額</th></tr>
                  </thead>
                  <tbody>
                    {(r.order_commits ?? []).map((c, i) => (
                      <tr key={`${c.order_id}-${i}`}>
                        <td className="nowrap">{jpDate(c.ordered_on)}</td>
                        <td className="nowrap"><GuardedLink to={`/purchase-orders/${c.order_id}`}>{c.order_no}</GuardedLink></td>
                        <td>{c.supplier_name}</td>
                        <td>{c.item_name}</td>
                        <td className="num">{formatYen(c.remaining)}</td>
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
        <h2>材料費（在庫から使った分）</h2>
        {(r.material_lines ?? []).length === 0 ? (
          <p className="text-weak mb-0">ありません。「材料（在庫）」のタブで、引当てた在庫を「使う」で記録するか、「引当てずに使う」で記録すると入ります。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>品目</th><th className="num">数量</th><th className="num">金額</th></tr></thead>
              <tbody>
                {(r.material_lines ?? []).map((m) => (
                  <tr key={m.item_id}><td>{m.item_name} <span className="text-sm text-weak mono">{m.item_code}</span></td><td className="num">{formatQty(m.quantity_milli)} {m.unit}</td><td className="num">{formatYen(m.amount)}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <h2>労務費（作業時間 × 単価）</h2>
        {(r.labor_lines ?? []).length === 0 ? (
          <p className="text-weak mb-0">ありません。<GuardedLink to="/work-logs">作業時間の記録</GuardedLink>で、この案件の作業時間を記録すると入ります。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>社員</th><th className="num">作業時間</th>{showLabor && <th className="num">労務費</th>}<th></th></tr></thead>
              <tbody>
                {(r.labor_lines ?? []).map((l) => (
                  <tr key={l.employee_id}>
                    <td>{l.employee_name}</td>
                    <td className="num">{hoursText(l.minutes)}</td>
                    {showLabor && <td className="num">{formatYen(l.amount)}</td>}
                    <td>{l.uses_standard && <span className="text-sm text-weak">標準の単価で計算</span>}</td>
                  </tr>
                ))}
                <tr className="row-total"><th>合計</th><td className="num">{hoursText(r.labor_minutes)}</td>{showLabor && <td className="num">{formatYen(r.labor)}</td>}<td /></tr>
              </tbody>
            </table>
          </div>
        )}
        {!showLabor && <p className="text-sm text-weak mb-0">社員ごとの労務費は、単価を管理する人にだけ表示します（合計 {formatYen(r.labor)}）。</p>}
      </div>

      <div className="card">
        <h2>経費（承認された経費のうち、この案件の分）</h2>
        {(r.expense_lines ?? []).length === 0 ? (
          <p className="text-weak mb-0">ありません。<GuardedLink to="/expenses">経費</GuardedLink>の明細でこの案件を選んで申請し、承認されると入ります。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>使った日</th><th>経費番号</th><th>申請した人</th><th>内容</th><th className="num">金額（税込）</th><th className="num">原価に入れた金額</th></tr></thead>
              <tbody>
                {(r.expense_lines ?? []).map((x, i) => (
                  <tr key={`${x.claim_id}-${i}`}>
                    <td className="nowrap">{jpDate(x.spent_on)}</td>
                    <td><GuardedLink to={`/expenses/${x.claim_id}`}>{x.claim_no}</GuardedLink></td>
                    <td>{x.employee_name}</td>
                    <td>{x.category_label}：{x.description}</td>
                    <td className="num">{formatYen(x.amount)}</td>
                    <td className="num">{formatYen(x.cost_amount)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <div className="card-head">
          <h2>外注費など（手入力）</h2>
          {canEntry && project.status !== 'cancelled' && <button type="button" className="btn btn-save btn-sm" onClick={() => setAdding(true)}>＋ 追加する</button>}
        </div>
        {(r.entries ?? []).length === 0 ? (
          <p className="text-weak mb-0">ありません。{canEntry && project.status !== 'cancelled' && '「＋ 追加する」で、外注費・在庫を通さない材料費・直接の経費などを入れます。'}</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>日付</th><th>区分</th><th>内容</th><th className="num">金額（税抜）</th><th>入れた人</th><th></th></tr></thead>
              <tbody>
                {(r.entries ?? []).map((e) => (
                  <tr key={e.id}>
                    <td className="nowrap">{jpDate(e.spent_on)}</td>
                    <td>{e.category_label}</td>
                    <td>{e.description}{e.note && <div className="text-sm text-weak">{e.note}</div>}</td>
                    <td className="num">{formatYen(e.amount)}</td>
                    <td>{e.created_by}</td>
                    <td className="actions">
                      {canEntry && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeletingEntry(e)}>
                          取り消す
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {adding && (
        <CostEntryDialog project={project} onClose={() => setAdding(false)}
          onDone={async (m) => { setAdding(false); await cost.refetch(); await onChanged(m) }} />
      )}
      {deletingEntry && (
        <DeleteDialog
          kind="cost_entry" id={deletingEntry.id} label={`${jpDate(deletingEntry.spent_on)} ${deletingEntry.category_label}「${deletingEntry.description}」`}
          path={`/api/projects/${project.id}/cost-entries/${deletingEntry.id}`}
          confirmLabel="取り消す（ごみ箱へ）"
          note={<p className="text-sm text-weak">{formatYen(deletingEntry.amount)}。案件の原価から外れます。</p>}
          onCancel={() => setDeletingEntry(null)}
          onDeleted={async (_res, message) => {
            setDeletingEntry(null)
            await cost.refetch()
            await onChanged(message)
          }}
        />
      )}
    </>
  )
}

function CostEntryDialog({ project, projects, onClose, onDone }: {
  /** 原価を入れる案件。null のときは、ダイアログの中で projects から選ぶ（「原価・粗利」の画面から入れるとき） */
  project: Project | null
  projects?: Project[]
  onClose: () => void
  onDone: (message: string) => Promise<void>
}) {
  const [projectId, setProjectId] = useState(project?.id ?? 0)
  const target = project ?? projects?.find((p) => p.id === projectId) ?? null
  const [date, setDate] = useState(todayISO())
  const [category, setCategory] = useState('outsource')
  const [description, setDescription] = useState('')
  const [amount, setAmount] = useState('')
  const [note, setNote] = useState('')
  // 原価の記録の送信の識別子（api/submit.ts の決まり。押し直しても記録は 1 件だけ）
  const createKey = useSubmitKey()
  const yen = parseYen(amount)
  const save = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ message: string }>(`/api/projects/${target?.id ?? 0}/cost-entries`, {
      spent_on: date, category, description, amount: yen ?? 0, note, request_key: key,
    }), target?.id ?? 0),
    onSuccess: (res) => void onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title="原価を追加する（外注費など）" onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !target || !description.trim() || !yen} onClick={() => save.mutate()}>
            {save.isPending ? '追加しています…' : '追加する'}
          </button>
        </>
      )}
    >
      {project === null && (
        <SearchSelect
          label="案件" required value={projectId ? String(projectId) : ''} onChange={(v) => setProjectId(Number(v) || 0)}
          options={(projects ?? []).map((p) => ({ value: String(p.id), label: `${p.project_no} ${p.name}`, hint: p.status_label }))}
          placeholder="原価を入れる案件を選んでください" hint="中止した案件は選べません。完了した案件にも、あとから届いた請求の分を入れられます。"
        />
      )}
      <div className="form-grid">
        <TextField label="日付" type="date" required value={date} onChange={setDate} error={fe('spent_on')} />
        <SelectField label="区分" value={category} onChange={setCategory} options={COST_ENTRY_CATEGORIES} error={fe('category')} />
      </div>
      <TextField label="内容" required value={description} onChange={setDescription} placeholder="例）塗装の外注（〇〇塗装店）" error={fe('description')} />
      <TextField label="金額（税抜・円）" required value={amount} onChange={setAmount} placeholder="例）30000"
        error={amount && yen === null ? '金額は数字で入力してください。' : fe('amount')} />
      <TextField label="メモ（任意）" value={note} onChange={setNote} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/** 「原価・粗利」の画面から外注費などを追加する: 案件を選んで、案件の画面の「＋ 追加する」と同じ内容を入れる。 */
export function CostEntryAddFlow({ onClose, onDone }: { onClose: () => void; onDone: (message: string) => Promise<void> }) {
  const session = useSession()
  // 選べる案件は、案件を見る権限の範囲（サーバーが決める）
  const { data, isLoading, error } = useQuery({
    queryKey: ['projects', 'cost-targets'],
    queryFn: () => api.get<ListResponse<Project>>(`/api/projects${query({ per_page: 500 })}`),
  })
  // 中止した案件には入れない（案件の画面と同じ。完了した案件には入れられる）
  const projects = (data?.items ?? []).filter((p) => p.status !== 'cancelled')
  if (!isLoading && !error && projects.length > 0) {
    return <CostEntryDialog project={null} projects={projects} onClose={onClose} onDone={onDone} />
  }
  return (
    <Dialog title="原価を追加する（外注費など）" onClose={onClose} actions={<button type="button" className="btn" onClick={onClose}>閉じる</button>}>
      {isLoading ? <Loading /> : error ? <ErrorBox error={error} /> : (
        <p className="mb-0">
          原価は案件ごとに入れますが、入れられる案件がありません。
          {session.can('project.project:create')
            ? <>先に<Link to="/projects">案件</Link>の「＋ 案件を作る」で案件を作ってください。</>
            : '案件を作る人に、先に案件を作ってもらってください。'}
        </p>
      )}
    </Dialog>
  )
}

/* ---------------------------------------------------------------- 基本情報 */

function yenText(v: number): string {
  return v ? String(v) : ''
}

function InfoSection({ project, canUpdate, canDelete, onSaved }: {
  project: Project
  canUpdate: boolean
  canDelete: boolean
  onSaved: (message: string) => Promise<void>
}) {
  const navigate = useNavigate()
  const [name, setName] = useState(project.name)
  const [customerId, setCustomerId] = useState<number | null>(project.customer_id)
  const [managerId, setManagerId] = useState<number | null>(project.manager_employee_id)
  const [status, setStatus] = useState<string>(project.status)
  const [startOn, setStartOn] = useState(project.start_on)
  const [dueOn, setDueOn] = useState(project.due_on)
  const [completedOn, setCompletedOn] = useState(project.completed_on)
  const [revenue, setRevenue] = useState(yenText(project.revenue_amount))
  const [bm, setBm] = useState(yenText(project.budget_material))
  const [bl, setBl] = useState(yenText(project.budget_labor))
  const [be, setBe] = useState(yenText(project.budget_expense))
  const [bo, setBo] = useState(yenText(project.budget_outsource))
  const [note, setNote] = useState(project.note)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const confirm = useConfirmPopup()
  const num = (s: string) => (s.trim() === '' ? 0 : parseYen(s))
  const values = [num(revenue), num(bm), num(bl), num(be), num(bo)]
  const invalid = values.some((v) => v === null)
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>(`/api/projects/${project.id}`, {
      name, customer_id: customerId, manager_employee_id: managerId, department_id: project.department_id, status,
      start_on: startOn, due_on: dueOn, completed_on: completedOn, revenue_amount: values[0] ?? 0,
      budget_material: values[1] ?? 0, budget_labor: values[2] ?? 0, budget_expense: values[3] ?? 0, budget_outsource: values[4] ?? 0,
      note, version: project.version,
    }),
    onSuccess: (res) => void onSaved(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  const budgetError = (s: string) => (s.trim() !== '' && parseYen(s) === null ? '金額は数字で入力してください。' : undefined)

  if (!canUpdate) {
    return (
      <div className="card">
        <h2>基本情報</h2>
        <table className="kv">
          <tbody>
            <tr><th>案件名</th><td>{project.name}</td></tr>
            <tr><th>お客様</th><td>{project.customer_name || '—'}</td></tr>
            <tr><th>担当</th><td>{project.manager_name || '—'}</td></tr>
            <tr><th>状態</th><td>{project.status_label}</td></tr>
            <tr><th>期間</th><td>{project.start_on ? jpDate(project.start_on) : '—'} 〜 {project.due_on ? jpDate(project.due_on) : '—'}</td></tr>
            <tr>
              <th>売上（税抜）</th>
              <td>{project.revenue_hidden ? <span className="text-weak">受注を見る権限がないため表示しません</span> : formatYen(project.revenue_amount)}</td>
            </tr>
            {project.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{project.note}</td></tr>}
          </tbody>
        </table>
      </div>
    )
  }

  return (
    <div className="card">
      <h2>基本情報</h2>
      <TextField label="案件名" required value={name} onChange={setName} error={fe('name')} />
      <div className="form-grid">
        <CustomerPick value={customerId} onChange={(id) => setCustomerId(id)} error={fe('customer_id')} />
        <PersonSelect label="担当" value={managerId} onChange={setManagerId} error={fe('manager_employee_id')} />
        <SelectField label="状態" value={status} onChange={setStatus} options={PROJECT_STATUSES} error={fe('status')}
          hint="やめるときは「中止」にします（記録は残ります）。" />
      </div>
      <div className="form-grid">
        <TextField label="開始日" type="date" value={startOn} onChange={setStartOn} error={fe('start_on')} />
        <TextField label="納期" type="date" value={dueOn} onChange={setDueOn} error={fe('due_on')} />
        {status === 'done' && <TextField label="完了日" type="date" value={completedOn} onChange={setCompletedOn} error={fe('completed_on')} hint="空ならきょうになります。" />}
      </div>
      {project.revenue_hidden ? (
        <p className="text-sm text-weak">売上（税抜）は受注の金額を写したものです。受注を見る権限がないため表示しません（保存しても変わりません）。</p>
      ) : (
        <TextField label="売上（税抜・円）" value={revenue} onChange={setRevenue} error={budgetError(revenue) ?? fe('revenue_amount')}
          hint={project.order_no ? `受注 ${project.order_no} から写しました。変えると粗利の計算に使う売上が変わります。` : undefined} />
      )}
      <h3>予定の原価（任意・円）</h3>
      <p className="text-sm text-weak">入れておくと「原価・粗利」で予定と実績を比べられます。</p>
      <div className="form-grid">
        <TextField label="材料費" value={bm} onChange={setBm} error={budgetError(bm) ?? fe('budget_material')} />
        <TextField label="労務費" value={bl} onChange={setBl} error={budgetError(bl) ?? fe('budget_labor')} />
        <TextField label="経費" value={be} onChange={setBe} error={budgetError(be) ?? fe('budget_expense')} />
        <TextField label="外注費" value={bo} onChange={setBo} error={budgetError(bo) ?? fe('budget_outsource')} />
      </div>
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={3} />
      <ErrorBox error={save.error} />
      <div className="btn-row">
        <button
          type="button" className="btn btn-save" disabled={save.isPending || invalid || !name.trim()}
          onClick={async () => {
            const statusChanged = status !== project.status
            const cancelling = statusChanged && status === 'cancelled'
            const label = PROJECT_STATUSES.find((s) => s.value === status)?.label ?? status
            const ok = await confirm({
              title: `「${project.name}」の基本情報を保存しますか？`,
              message: (
                <>
                  {cancelling && <p><strong>状態を「中止」にします</strong>（記録は残ります）。</p>}
                  {statusChanged && !cancelling && <p>状態を「{label}」に変えます。</p>}
                  <p>売上や予定の原価を変えると、「原価・粗利」で比べる予定の金額も変わります。</p>
                </>
              ),
              confirmLabel: '保存する', variant: cancelling ? 'danger' : 'save',
            })
            if (ok) save.mutate()
          }}
        >
          {save.isPending ? '保存しています…' : '保存する'}
        </button>
        {canDelete && <button type="button" className="btn btn-outline-danger" onClick={() => setConfirmDelete(true)}>この案件を削除する</button>}
      </div>
      {confirmDelete && (
        <DeleteDialog
          kind="project" id={project.id} label={project.name} path={`/api/projects/${project.id}`}
          note={<p className="text-sm text-weak">工程も一緒にごみ箱に入ります。材料・作業時間・経費などの記録がある案件は削除できません（その場合は状態を「中止」にしてください）。</p>}
          onCancel={() => setConfirmDelete(false)}
          onDeleted={(_res, message) => navigate('/projects', { state: { saved: message } })}
        />
      )}
    </div>
  )
}

/* ------------------------------------------------------------------ 工程表 */

export function GanttPage() {
  const session = useSession()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const list = useListParams()
  const today = todayISO()
  const from = list.get('from') || addDaysISO(today, -7)
  const to = addDaysISO(from, 62)
  const mine = list.get('mine') === '1'
  const params = query({ from, to, mine: mine ? 1 : undefined })
  const { data, isLoading, error } = useQuery({
    queryKey: ['gantt', params],
    queryFn: () => api.get<{ items: GanttTask[]; from: string; to: string; today: string }>(`/api/process/gantt${params}`),
  })
  const items = data?.items ?? []
  const [adding, setAdding] = useState(false)
  // この画面からも工程を足せる（足す案件を選ぶため、案件を見る権限も要る）
  const canAdd = session.can('process.task:update') && session.can('project.project:read')
  const added = async (message: string) => {
    setAdding(false)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['gantt'] }),
      queryClient.invalidateQueries({ queryKey: ['projects'] }),
      queryClient.invalidateQueries({ queryKey: ['project'] }),
    ])
  }
  return (
    <>
      <div className="page-header">
        <div>
          <h1>作業工程表</h1>
          <p className="page-description">
            終わっていない案件の工程を、2 か月分ならべて表示します。工程の名前か、案件の見出しを押すと、その案件の画面へ移れます。
            {canAdd && '工程は「＋ 工程を足す」で案件を選んで足せます（案件の画面の「工程」からも足せます）。'}
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/process/gantt/export${params}`} label={`作業工程表（${jpDate(from)}〜${jpDate(to)}）`} />
        {canAdd && <button type="button" className="btn btn-save" onClick={() => setAdding(true)}>＋ 工程を足す</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="month-nav">
        <button type="button" className="btn" onClick={() => list.set({ from: addDaysISO(from, -28) })}>← 4 週前</button>
        <button type="button" className="btn" onClick={() => list.set({ from: undefined })}>今週から</button>
        <button type="button" className="btn" onClick={() => list.set({ from: addDaysISO(from, 28) })}>4 週後 →</button>
        <h2 className="month-title">{jpDate(from)} 〜 {jpDate(to)}</h2>
        <label className="checkbox-inline">
          <input type="checkbox" checked={mine} onChange={(e) => list.set({ mine: e.target.checked ? '1' : undefined })} />
          自分が担当の工程だけ
        </label>
      </div>
      <div className="card">
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="🗓️" title="この期間の工程はありません"
            hint={canAdd ? '「＋ 工程を足す」で案件を選び、予定の日付と一緒に工程を足してください。' : '案件に工程が入ると、ここに並びます。'} />
        ) : (
          <Gantt tasks={items} from={from} to={to} today={today} showProject onOpen={(t) => navigate(`/projects/${t.project_id}`)} />
        )}
      </div>
      {adding && <GanttAddTask onClose={() => setAdding(false)} onSaved={added} />}
    </>
  )
}

/** 作業工程表から工程を足す: 終わっていない案件を選んで、案件の画面の「工程を足す」と同じ内容を入れる。 */
function GanttAddTask({ onClose, onSaved }: { onClose: () => void; onSaved: (message: string) => Promise<void> }) {
  const session = useSession()
  // 選べる案件は、案件を見る権限の範囲（サーバーが決める）
  const { data, isLoading, error } = useQuery({
    queryKey: ['projects', 'task-targets'],
    queryFn: () => api.get<ListResponse<Project>>(`/api/projects${query({ open: 1, per_page: 500 })}`),
  })
  // 完了・中止の案件には足さない（中止した案件の工程はサーバーでも断る）
  const projects = (data?.items ?? []).filter((p) => p.status !== 'done' && p.status !== 'cancelled')
  if (!isLoading && !error && projects.length > 0) {
    return <TaskDialog project={null} projects={projects} task={null} onClose={onClose} onSaved={onSaved} />
  }
  return (
    <Dialog title="工程を足す" onClose={onClose} actions={<button type="button" className="btn" onClick={onClose}>閉じる</button>}>
      {isLoading ? <Loading /> : error ? <ErrorBox error={error} /> : (
        <p className="mb-0">
          工程は案件ごとに足しますが、終わっていない案件がありません。
          {session.can('project.project:create')
            ? <>先に<Link to="/projects">案件</Link>の「＋ 案件を作る」で案件を作ってください。</>
            : '案件を作る人に、先に案件を作ってもらってください。'}
        </p>
      )}
    </Dialog>
  )
}
