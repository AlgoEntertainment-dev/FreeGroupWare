/**
 * ホーム画面（日常の業務の入口）。
 *
 * 普段の操作にすぐ入れるよう、次のものだけを出す。中身の無い欄は出さない。
 *   - よく使う画面へのショートカット
 *   - 自分の対応（自分が対応する申請・承認、自分に関係するお知らせ・期限）
 *   - 使える業務の状況と、次の操作（件数はサーバーが、見る人の権限と会社で使う機能の分だけ返す）
 * 初めて使うときの手引き・初期設定の案内は「ヘルプ」に、承認する人が未設定の手続きは、その手続きの画面の近くに出す
 * （ホームでまとめて警告しない）。バックアップが取れない・復元が待っているなど、すぐ直すべきことだけは上に出す。
 */
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import { serverNow } from '../api/clock'
import type { Dashboard } from '../api/types'
import { noticeToneOf } from '../api/backup'
import type { OperationsSummary } from '../api/ops'
import { daysLeftText, dueTone } from '../api/ops'
import { daysText, jpDate } from '../api/people'
import { useSession } from '../app/SessionContext'
import { PunchPanel } from './people/AttendancePage'
import { HomeShortcuts } from '../components/HomeShortcuts'
import { GuardedLink } from '../components/GuardedLink'
import {
  Badge, ErrorBox, Loading, Notice, StatusBadge, formatDateTime, formatYen,
} from '../components/ui'

type Session = ReturnType<typeof useSession>

/** ホームの 1 行（件数・状況）か、次の操作（ボタン）。 */
interface HomeRow {
  key: string
  to: string
  icon: string
  title: string
  desc?: string
  count?: number
  /** 件数の単位（既定は「件」） */
  unit?: string
  /** 件数の代わりに出す値（有給休暇の残り・最後のバックアップなど） */
  value?: string
  /** 対応が要るもの（強調する） */
  primary?: boolean
  /** 件数ではなく、次の操作のボタンとして出す */
  action?: boolean
  /** 出すのに要る権限・会社で使う機能 */
  permission?: string
  module?: string
}

export function DashboardPage() {
  const session = useSession()
  const { data, isLoading, error } = useQuery({
    queryKey: ['dashboard'],
    queryFn: () => api.get<Dashboard>('/api/dashboard'),
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null

  const visible = (r: HomeRow) =>
    (!r.permission || session.can(r.permission)) && (!r.module || session.hasModule(r.module))
  const groups = [
    { key: 'sales', title: '販売', rows: salesRows(data, session) },
    { key: 'people', title: '勤怠・休暇', rows: peopleRows(data) },
    { key: 'ops', title: 'ものづくり・管理', rows: opsRows(data.operations, session) },
    { key: 'admin', title: '管理', rows: adminRows(data) },
  ]
    .map((g) => ({ ...g, rows: g.rows.filter(visible) }))
    .filter((g) => g.rows.length > 0)

  const pp = data.people
  const ops = data.operations
  const health = data.backup_health
  const showPunch = pp?.attendance && !pp.attendance_unlinked && session.can('attendance.punch:create')
  const todays = pp?.schedule_today ?? []
  const unreadPosts = (pp?.board_latest ?? []).filter((b) => !b.read && b.status === 'published')
  // 自分が担当の期限は「自分の対応」に出す。社員に結びついていない人（管理者など）には、見られる近い期限を出す
  const nearDeadlines = ops?.deadline_mine_items === undefined ? (ops?.deadline_items ?? []) : []
  const loans = ops?.my_loans ?? []
  const hasStatus = groups.length > 0 || nearDeadlines.length > 0 || loans.length > 0

  return (
    <>
      <div className="home-head">
        <h1>{timeGreeting()}、{session.user?.display_name} さん</h1>
        <span className="text-weak">{todayLabel()}</span>
      </div>

      {health && !health.ok && (
        <Notice tone="danger" title="バックアップを保存できない状態です">
          <p>{health.problem}</p>
          {health.remedy && <p>{health.remedy}</p>}
          <p className="mb-0">
            業務はこのまま続けられますが、バックアップが取れていません。
            <Link to="/settings/backup">バックアップの画面で保存先を直す</Link>
          </p>
        </Notice>
      )}

      {/* バックアップの注意（暗号化の決め・同じディスク・最後の実行・復元の結果・別の媒体へ取った日） */}
      {(data.backup_warnings ?? []).map((w, i) => (
        <Notice key={`${w.kind}-${i}`} tone={noticeToneOf(w)} title={w.title}>
          <p>{w.message}</p>
          {w.remedy && <p>{w.remedy}</p>}
          <p className="mb-0"><Link to="/settings/backup">保存・バックアップ設定を開く</Link></p>
        </Notice>
      ))}

      {data.restore_pending && (
        <Notice tone="warn" title="バックアップからの復元が待機中です">
          <p className="mb-0">このシステムを再起動すると、選んだバックアップの内容に戻ります。</p>
        </Notice>
      )}

      <div className="home-grid">
        <div className="home-main">
          {showPunch && (
            <section className="card home-card">
              <div className="card-head">
                <h2>今日の打刻</h2>
                <Link to="/attendance" className="text-sm">勤務表・打刻の修正</Link>
              </div>
              <PunchPanel compact />
            </section>
          )}

          {/* ホームに置いた「よく使う画面」（利用者ごと。開けなくなった画面は出さない） */}
          <HomeShortcuts />

          {hasStatus && (
            <section className="card home-card" aria-labelledby="home-status-title">
              <h2 id="home-status-title">業務の状況と次の操作</h2>
              {groups.map((g) => <StatusGroup key={g.key} title={g.title} rows={g.rows} />)}
              {nearDeadlines.length > 0 && (
                <div className="home-group">
                  <div className="home-group-head">
                    <h3>近い期限</h3>
                    <Link to="/deadlines" className="text-sm">期限の一覧を開く</Link>
                  </div>
                  <DeadlineList items={nearDeadlines} />
                </div>
              )}
              {loans.length > 0 && (
                <p className="text-sm home-loans">
                  借りている備品：
                  {loans.map((l, i) => (
                    <span key={l.id}>
                      {i > 0 && '、'}
                      <GuardedLink to={`/equipment/${l.equipment_id}`}>{l.equipment_name}</GuardedLink>
                      {l.late && '（返す予定の日を過ぎています）'}
                    </span>
                  ))}
                </p>
              )}
            </section>
          )}
        </div>

        <aside className="home-side" aria-label="自分の対応と予定">
          <MyTasks data={data} session={session} />

          {todays.length > 0 && (
            <section className="card home-card">
              <div className="card-head">
                <h2>今日の予定</h2>
                <Link to="/schedule" className="text-sm">予定を開く</Link>
              </div>
              <ul className="home-list">
                {todays.map((e) => (
                  <li key={e.id}>
                    <span>{e.title}{e.room_name && `（${e.room_name}）`}</span>
                    <span className="text-sm text-weak">{e.time_text}</span>
                  </li>
                ))}
              </ul>
            </section>
          )}

          {unreadPosts.length > 0 && (
            <section className="card home-card">
              <div className="card-head">
                <h2>掲示板の未読（{pp?.board_unread ?? unreadPosts.length} 件）</h2>
                <Link to="/board" className="text-sm">掲示板を開く</Link>
              </div>
              <ul className="home-list">
                {unreadPosts.slice(0, 3).map((b) => (
                  <li key={b.id}>
                    <Link to={`/board/${b.id}`}>{b.title}</Link>
                    {b.published_at && <span className="text-sm text-weak">{formatDateTime(b.published_at)}</span>}
                  </li>
                ))}
              </ul>
            </section>
          )}
        </aside>
      </div>
    </>
  )
}

/** 自分の対応（承認待ち・手続き中の自分の申請・未読のお知らせ・自分が担当の期限）。 */
function MyTasks({ data, session }: { data: Dashboard; session: Session }) {
  const ops = data.operations
  const rows: HomeRow[] = [
    {
      key: 'approve', to: '/approvals?view=pending', icon: '✅', title: '承認待ち',
      count: data.pending_approvals, primary: data.pending_approvals > 0, permission: 'approval.request:approve',
    },
    {
      key: 'mine', to: '/approvals?view=mine', icon: '📝', title: '手続き中の自分の申請',
      count: data.my_open_requests, permission: 'approval.request:read',
    },
    {
      key: 'unread', to: '/notifications', icon: '🔔', title: '未読のお知らせ',
      count: data.unread_notifications, primary: data.unread_notifications > 0, permission: 'notification.item:read',
    },
  ]
  // 未読の社内メール（お知らせの数とは別に数える。社内メールを使っていて、見る権限がある人だけに親機が返す）
  if (data.unread_mail !== undefined) {
    rows.push({
      key: 'mail', to: '/mail/unread', icon: '✉️', title: '未読の社内メール',
      count: data.unread_mail, primary: data.unread_mail > 0, permission: 'mail.message:read', module: 'mail',
    })
  }
  const myDeadlines = ops?.deadline_mine_items ?? []
  if (ops?.deadline_mine_open !== undefined) {
    rows.push({
      key: 'deadline', to: '/deadlines?mine=1', icon: '⏰', title: '自分が担当の期限',
      count: ops.deadline_mine_open, primary: myDeadlines.some((d) => d.level === 'overdue' || d.level === 'today'),
    })
  }
  const shown = rows.filter((r) => (!r.permission || session.can(r.permission)) && (!r.module || session.hasModule(r.module)))
  const queue = data.approval_queue ?? []
  const notes = data.recent_notifications ?? []
  const nothing = shown.every((r) => !r.count) && queue.length === 0 && myDeadlines.length === 0

  return (
    <section className="card home-card home-tasks" aria-labelledby="home-tasks-title">
      <h2 id="home-tasks-title">自分の対応</h2>
      {shown.length > 0 && (
        <ul className="home-rows">
          {shown.map((r) => <RowItem key={r.key} row={r} />)}
        </ul>
      )}
      {nothing && <p className="text-sm text-weak mb-0 home-nothing">いま対応が必要なものはありません。</p>}

      {queue.length > 0 && (
        <>
          <h3>あなたの承認を待っている申請</h3>
          <ul className="home-list">
            {queue.map((q) => (
              <li key={q.id}>
                <Link to={`/approvals/${q.id}`}>{q.target_type_name}：{q.title}</Link>
                <span className="text-sm text-weak">
                  {q.requester_name}・{formatDateTime(q.requested_at)}{q.amount ? `・${formatYen(q.amount)}` : ''}
                </span>
              </li>
            ))}
          </ul>
        </>
      )}

      {myDeadlines.length > 0 && (
        <>
          <h3>自分が担当の期限</h3>
          <DeadlineList items={myDeadlines} />
        </>
      )}

      {notes.length > 0 && (
        <>
          <h3>最近のお知らせ</h3>
          <ul className="home-list">
            {notes.map((n) => (
              <li key={n.id}>
                <span>
                  {!n.is_read && <StatusBadge status="pending" label="未読" />}{' '}
                  {n.link_path ? <Link to={n.link_path}>{n.title}</Link> : n.title}
                </span>
                <span className="text-sm text-weak">{formatDateTime(n.created_at)}</span>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  )
}

function DeadlineList({ items }: { items: NonNullable<OperationsSummary['deadline_items']> }) {
  return (
    <ul className="home-list">
      {items.map((d) => (
        <li key={d.id}>
          <span>
            <Badge tone={dueTone(d.level)}>{daysLeftText(d.days_left)}</Badge>{' '}
            {d.link_path ? <GuardedLink to={d.link_path}>{d.title}</GuardedLink> : d.title}
          </span>
          <span className="text-sm text-weak">{jpDate(d.due_on)}・{d.source_label}</span>
        </li>
      ))}
    </ul>
  )
}

/** 業務の 1 つのまとまり（次の操作のボタンと、件数の行）。 */
function StatusGroup({ title, rows }: { title: string; rows: HomeRow[] }) {
  const actions = rows.filter((r) => r.action)
  const stats = rows.filter((r) => !r.action)
  return (
    <div className="home-group">
      <div className="home-group-head">
        <h3>{title}</h3>
        {actions.map((a) => (
          <Link key={a.key} to={a.to} className="btn btn-sm btn-save">
            <span aria-hidden="true">{a.icon}</span> {a.title}
          </Link>
        ))}
      </div>
      {stats.length > 0 && (
        <ul className="home-rows home-rows-grid">
          {stats.map((r) => <RowItem key={r.key} row={r} />)}
        </ul>
      )}
    </div>
  )
}

function RowItem({ row }: { row: HomeRow }) {
  return (
    <li>
      <Link to={row.to} className={`home-row${row.primary ? ' is-primary' : ''}`}>
        <span className="home-row-icon" aria-hidden="true">{row.icon}</span>
        <span className="home-row-text">
          <span className="home-row-title">{row.title}</span>
          {row.desc && <span className="home-row-desc">{row.desc}</span>}
        </span>
        {row.count !== undefined ? (
          <span className={`home-row-count${row.count === 0 ? ' is-zero' : ''}`}>
            {row.count}<small> {row.unit ?? '件'}</small>
          </span>
        ) : row.value ? (
          <span className="home-row-value">{row.value}</span>
        ) : null}
      </Link>
    </li>
  )
}

/** 販売（件数はサーバーが、見られる権限・使っている機能の分だけ返す）。 */
function salesRows(data: Dashboard, session: Session): HomeRow[] {
  const s = data.sales
  if (!s) return []
  const rows: HomeRow[] = [
    { key: 'quote-new', to: '/quotes/new', icon: '📄', title: '見積を作る', action: true, permission: 'sales.quote:create', module: 'quote' },
  ]
  if (s.quotes_draft !== undefined) {
    rows.push({ key: 'quotes-draft', to: '/quotes?status=draft', icon: '✏️', title: '作成中の見積', count: s.quotes_draft })
  }
  if (s.quotes_pending !== undefined) {
    rows.push({ key: 'quotes-pending', to: '/quotes?status=pending', icon: '⏳', title: '承認待ちの見積', count: s.quotes_pending })
  }
  if (s.quotes_to_order !== undefined) {
    rows.push({
      key: 'quotes-to-order', to: '/quotes?status=confirmed', icon: '🤝', title: '受注にできる見積',
      count: s.quotes_to_order, primary: s.quotes_to_order > 0,
    })
  }
  if (s.orders_open !== undefined) {
    rows.push({ key: 'orders-open', to: '/orders?open=1', icon: '🚚', title: '納品がまだの受注', count: s.orders_open })
  }
  if (s.deliveries_uninvoiced !== undefined) {
    const canCreate = session.can('sales.invoice:create')
    rows.push({
      key: 'uninvoiced', to: canCreate ? '/invoices/new' : '/deliveries', icon: '🧾', title: 'まだ請求していない納品',
      desc: canCreate ? '請求書を作る' : undefined, count: s.deliveries_uninvoiced, primary: canCreate && s.deliveries_uninvoiced > 0,
    })
  }
  if (s.invoices_unpaid !== undefined) {
    rows.push({
      key: 'unpaid', to: '/invoices?payment=unpaid', icon: '💴', title: '入金待ちの請求書',
      desc: s.unpaid_amount ? `未入金 ${formatYen(s.unpaid_amount)}` : undefined, count: s.invoices_unpaid,
    })
  }
  if (s.invoices_overdue) {
    rows.push({
      key: 'overdue', to: '/invoices?overdue=1', icon: '⚠️', title: '入金予定日を過ぎた請求書',
      count: s.invoices_overdue, primary: true,
    })
  }
  return rows
}

/** 勤怠・休暇（件数はサーバーが、見られる権限・使っている機能の分だけ返す）。 */
function peopleRows(data: Dashboard): HomeRow[] {
  const pp = data.people
  if (!pp) return []
  const rows: HomeRow[] = []
  if (pp.leave) {
    rows.push({ key: 'leave-new', to: '/leave', icon: '🌴', title: '休暇を申請する', action: true, permission: 'leave.request:create', module: 'leave' })
    if (pp.leave_remaining_milli !== undefined) {
      rows.push({ key: 'leave-remaining', to: '/leave', icon: '📆', title: '年次有給休暇の残り', value: daysText(pp.leave_remaining_milli) })
    }
    if (pp.leave_proposals !== undefined) {
      rows.push({
        key: 'leave-proposals', to: '/leave/admin', icon: '🎁', title: '年次有給休暇の付与', desc: '付与の日を過ぎた人・もうすぐの人',
        count: pp.leave_proposals, unit: '人', primary: pp.leave_proposals > 0,
      })
    }
    if (pp.leave_mandatory_alerts !== undefined) {
      rows.push({
        key: 'leave-mandatory', to: '/leave/admin#mandatory', icon: '📅', title: '年5日の取得', desc: '期限が近い・過ぎた人',
        count: pp.leave_mandatory_alerts, unit: '人', primary: pp.leave_mandatory_alerts > 0,
      })
    }
  }
  if (pp.team_total !== undefined) {
    // 未対応の労働時間制では時間外などを計算しないため、「確認が必要な人」の数は出さない（0 人と見せない）
    const computed = pp.team_calc_supported !== false
    rows.push({
      key: 'team', to: '/attendance/team', icon: '📋', title: '勤怠の一覧',
      desc: computed
        ? `いま勤務中 ${pp.team_working ?? 0}人／${pp.team_total}人。数字は確認が必要な人`
        : `いま勤務中 ${pp.team_working ?? 0}人／${pp.team_total}人（未対応の労働時間制のため、時間外などは計算していません）`,
      ...(computed ? { count: pp.team_warnings ?? 0, primary: (pp.team_warnings ?? 0) > 0 } : {}),
      unit: '人',
    })
    if ((pp.team_incomplete_days ?? 0) > 0) {
      rows.push({
        key: 'incomplete', to: '/attendance/team', icon: '⚠️', title: '退勤の打刻が無い日', desc: '直さないと月を締められません',
        count: pp.team_incomplete_days, unit: '日', primary: true,
      })
    }
  }
  return rows
}

/** ものづくり・管理（件数はサーバーが、見られる権限・使っている機能の分だけ返す）。 */
function opsRows(ops: OperationsSummary | undefined, session: Session): HomeRow[] {
  if (!ops) return []
  const rows: HomeRow[] = []
  if (session.can('cost.worklog:create') && session.hasModule('cost')) {
    rows.push({ key: 'worklog', to: '/work-logs', icon: '⏱️', title: '作業時間を記録する', action: true })
  }
  if (ops.expense_mine) {
    const m = ops.expense_mine
    rows.push({ key: 'expense-new', to: '/expenses/new', icon: '🧾', title: '経費を申請する', action: true })
    if ((m.returned ?? 0) > 0) {
      rows.push({ key: 'expense-returned', to: '/expenses?status=returned', icon: '↩️', title: '差し戻された経費', count: m.returned, primary: true })
    }
    rows.push({
      key: 'expense-mine', to: '/expenses', icon: '🧾', title: '自分の経費',
      value: `承認待ち ${m.pending ?? 0}・精算待ち ${m.approved ?? 0}`,
    })
  }
  if (ops.expense_to_settle !== undefined) {
    rows.push({
      key: 'expense-settle', to: '/expenses?view=settle', icon: '💴', title: '経費の精算', desc: '承認済みで、まだ支払っていない経費',
      count: ops.expense_to_settle, primary: ops.expense_to_settle > 0,
    })
  }
  if (ops.deadline_open !== undefined) {
    rows.push({
      key: 'deadlines', to: '/deadlines', icon: '⏰', title: '期限が近いもの',
      desc: ops.deadline_overdue ? `うち ${ops.deadline_overdue} 件は期限を過ぎています` : '車検・点検・納期・入金予定日など',
      count: ops.deadline_open, primary: (ops.deadline_overdue ?? 0) > 0,
    })
  }
  if (ops.projects_open !== undefined) {
    rows.push({ key: 'projects', to: '/projects', icon: '🏗️', title: '進行中の案件', desc: '準備中・進行中・保留の案件', count: ops.projects_open })
  }
  if (ops.stock_below_reorder !== undefined) {
    rows.push({
      key: 'stock', to: '/inventory?below=1', icon: '📦', title: '発注点を下回った品目',
      count: ops.stock_below_reorder, primary: ops.stock_below_reorder > 0,
    })
  }
  if (ops.claims_open !== undefined) {
    rows.push({ key: 'claims', to: '/claims', icon: '📣', title: '対応中のクレーム', count: ops.claims_open, primary: ops.claims_open > 0 })
  }
  return rows
}

/** 管理（バックアップを見られる人にだけ）。 */
function adminRows(data: Dashboard): HomeRow[] {
  if (data.backup_count === undefined) return []
  return [{
    key: 'backup', to: '/settings/backup', icon: '💾', title: '最後のバックアップ',
    value: data.last_backup_at ? formatDateTime(data.last_backup_at) : 'まだありません',
    primary: !data.last_backup_at, permission: 'backup.archive:read',
  }]
}

/** 親機の時計・日本時間で決める（パソコンの時計がずれていても）。 */
function timeGreeting(): string {
  const h = Number(new Intl.DateTimeFormat('en-GB', { hour: '2-digit', hourCycle: 'h23', timeZone: 'Asia/Tokyo' }).format(serverNow()))
  if (h < 5) return 'こんばんは'
  if (h < 11) return 'おはようございます'
  if (h < 18) return 'こんにちは'
  return 'こんばんは'
}

function todayLabel(): string {
  return new Intl.DateTimeFormat('ja-JP', {
    year: 'numeric', month: 'long', day: 'numeric', weekday: 'long',
    timeZone: 'Asia/Tokyo',
  }).format(serverNow())
}
