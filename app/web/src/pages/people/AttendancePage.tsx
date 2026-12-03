/** 勤怠: 打刻と勤務表（1 人・1 か月）。 */
import { useEffect, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  AttendanceWarning, CalculationStatus, DayView, GPSNotice, GPSPunchInput, MonthResponse, MonthSummary, PunchResponse,
  Settlement, TodayResponse,
} from '../../api/people'
import {
  PUNCH_LABELS, hm, hoursText, levelLabel, levelTone, parseMinutesInput, toTimeInput,
} from '../../api/people'
import { useSubmitKey } from '../../api/submit'
import { serverNow } from '../../api/clock'
import { Badge, DataCards, ErrorBox, Field, Loading, Notice, formatDate, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ExportButtons } from '../../components/ExportButtons'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { EmployeeLinkNotice, isNoEmployee } from '../../components/EmployeeLink'
import { useSession } from '../../app/SessionContext'
import { NOT_COMPUTED, isComputed, summaryItems } from './attendanceCalc'
import { PunchLocationsCard } from './AttendanceWorkSystem'

/* --------------------------------------------------------------- 打刻 */

function useClock(): string {
  // 親機の時計で表示する（記録される時刻と同じ。パソコンの時計がずれていても）
  const [now, setNow] = useState(() => serverNow())
  useEffect(() => {
    const t = window.setInterval(() => setNow(serverNow()), 15_000)
    return () => window.clearInterval(t)
  }, [])
  return new Intl.DateTimeFormat('ja-JP', { hour: '2-digit', minute: '2-digit', timeZone: 'Asia/Tokyo' }).format(now)
}

/**
 * readPosition は、打刻したときの位置を 1 回だけ端末から取る。
 *
 * 取れなかった理由は分けて返す（拒否・取得できない・時間切れ・この端末は未対応）。
 * 常に位置を追うことはしない（このとき 1 回だけ）。
 */
function readPosition(): Promise<GPSPunchInput> {
  if (typeof navigator === 'undefined' || !navigator.geolocation) {
    return Promise.resolve({ status: 'unsupported' })
  }
  return new Promise((resolve) => {
    navigator.geolocation.getCurrentPosition(
      (pos) => resolve({
        status: 'ok', lat: pos.coords.latitude, lng: pos.coords.longitude,
        accuracy: pos.coords.accuracy, at: new Date(pos.timestamp).toISOString(),
      }),
      (err) => {
        if (err.code === err.PERMISSION_DENIED) return resolve({ status: 'denied' })
        if (err.code === err.TIMEOUT) return resolve({ status: 'timeout' })
        resolve({ status: 'unavailable' })
      },
      { enableHighAccuracy: true, timeout: 10_000, maximumAge: 0 },
    )
  })
}

/** GPS 打刻の説明（会社が有効にしたときだけ、打刻の前に従業員へ示す）。 */
export function GPSPanel({ gps, use, onUse }: { gps: GPSNotice; use: boolean; onUse: (v: boolean) => void }) {
  if (!gps.enabled) return null
  return (
    <div className="notice notice-info" role="note">
      <strong>位置情報について</strong>
      <ul className="compact-list mb-0">
        <li>何のために：{gps.purpose}</li>
        <li>取る内容：{gps.collect}</li>
        <li>保存する期間：{gps.retention}</li>
        <li>見られる人：{gps.who_can_see}</li>
        <li>{gps.if_denied}</li>
        <li className="text-weak">{gps.spoof_note}</li>
      </ul>
      {!gps.required && (
        <label className="check mb-0">
          <input type="checkbox" checked={use} onChange={(ev) => onUse(ev.target.checked)} />
          打刻するときに位置情報を送る
        </label>
      )}
    </div>
  )
}

/**
 * 打刻の欄。押せるボタンだけを大きく出す（押せない操作は理由が分かるよう薄く表示する）。
 * 記録される時刻はサーバー（親機）の時計で決まる。
 */
export function PunchPanel({ compact = false }: { compact?: boolean }) {
  const queryClient = useQueryClient()
  const clock = useClock()
  const today = useQuery({
    queryKey: ['attendance-today'],
    queryFn: () => api.get<TodayResponse>('/api/attendance/today'),
    refetchInterval: 60_000,
  })
  // 同じ打刻の二重送信（二度押し・通信の再試行）を防ぐための識別子（api/submit.ts の決まり）。
  // 通信が途中で切れたときは同じ識別子のまま（押し直しても二重に記録しない）。打刻の種類が変われば別の識別子
  const punchKey = useSubmitKey()
  const [message, setMessage] = useState('')
  const [useGPS, setUseGPS] = useState(true)
  const gps = today.data?.status?.gps
  const punch = useMutation({
    mutationFn: async (kind: string) => {
      let pos: GPSPunchInput | undefined
      if (gps?.enabled) {
        pos = (gps.required || useGPS) ? await readPosition() : { status: 'skipped' }
      }
      return punchKey.run((key) => api.post<PunchResponse>('/api/attendance/punch', { kind, request_key: key, gps: pos }), kind)
    },
    onSuccess: async (res) => {
      setMessage(res.message)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['attendance-today'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
    },
  })

  if (today.isLoading) return <Loading />
  if (today.error) return <ErrorBox error={today.error} />
  const t = today.data
  if (!t) return null
  // 社員とひも付いていない人には、エラーではなく、ひも付け方を出す（管理者はその場で自分をひも付けられる）
  if (!t.linked) return <EmployeeLinkNotice what="打刻と勤務表" />
  if (!t.status) {
    return <Notice tone="info" title="打刻できません"><p className="mb-0">{t.message}</p></Notice>
  }
  const st = t.status
  const kinds = ['in', 'break_start', 'break_end', 'out'] as const

  return (
    <div className={`punch-panel state-${st.state}`}>
      <div className="punch-head">
        <div>
          <div className="punch-state">{st.state_label}</div>
          <div className="text-sm text-weak">
            {st.work_date_text}
            {st.clock_in && `　出勤 ${st.clock_in}`}
            {st.clock_out && `　退勤 ${st.clock_out}`}
          </div>
        </div>
        <div className="punch-clock" aria-label="いまの時刻">{clock}</div>
      </div>

      {st.stale && (
        <Notice tone="warn" title="退勤の押し忘れがあります">
          <p>{st.stale.text}</p>
          <p className="mb-0">
            <Link to={`/attendance?period=${st.stale.work_date}`}>その日の勤務表を開いて、修正を申請する</Link>
          </p>
        </Notice>
      )}

      {t.can_punch && <GPSPanel gps={st.gps} use={useGPS} onUse={setUseGPS} />}

      {t.can_punch ? (
        <div className="punch-buttons">
          {kinds.map((k) => {
            const enabled = st.buttons.includes(k)
            if (!enabled && compact) return null
            return (
              <button
                key={k} type="button" className={`btn punch-btn punch-${k}`}
                disabled={!enabled || punch.isPending}
                onClick={() => { setMessage(''); punch.mutate(k) }}
              >
                {PUNCH_LABELS[k]}
              </button>
            )
          })}
        </div>
      ) : (
        <p className="text-sm text-weak">打刻する権限がありません。</p>
      )}

      {st.state === 'done' && (
        <p className="mb-0">今日の勤務は終わりました（労働時間 {hoursText(st.work_minutes)}）。おつかれさまでした。</p>
      )}
      {message && <p className="punch-message" role="status">✓ {message}</p>}
      <ErrorBox error={punch.error} />
      {st.punches.length > 0 && (
        <p className="text-sm text-weak mb-0">
          この日の打刻：{st.punches.map((p) => `${p.label} ${p.time}`).join('、')}
        </p>
      )}
      <p className="text-sm text-weak mb-0">記録される時刻は、親機の時計で決まります。</p>
      {!compact && st.inputs.length > 0 && (
        <p className="text-sm text-weak mb-0">
          打刻の方法：{st.inputs.map((i) => i.name).join('・')}。{st.input_note}
        </p>
      )}
    </div>
  )
}

/** 清算期間（フレックス）・対象期間（変形労働時間制）の精算。 */
export function SettlementCard({ rows }: { rows: Settlement[] }) {
  if (rows.length === 0) return null
  return (
    <div className="card">
      <h2>清算期間・対象期間の精算</h2>
      <ul className="compact-list">
        {rows.map((s) => (
          <li key={s.kind}>
            <strong>{s.system_label}・{s.kind_label}</strong>（{s.label}）
            <div>
              実労働 {hoursText(s.work_minutes)}
              {s.leave_minutes > 0 && `（休暇 ${hoursText(s.leave_minutes)}）`}
              ／法定の枠 {hoursText(s.frame_minutes)}
              {s.planned_minutes > 0 && `／総労働時間 ${hoursText(s.planned_minutes)}`}
            </div>
            <div>
              {s.over_minutes > 0
                ? <><strong>この期間の法定時間外 {hoursText(s.over_minutes)}</strong>（月の時間外に足しています）</>
                : 'この期間の法定時間外はありません。'}
              {s.counted_minutes > 0 && `　すでに数えた分 ${hoursText(s.counted_minutes)} を差し引いています。`}
            </div>
            {s.short_minutes > 0 && <div>不足時間 {hoursText(s.short_minutes)}（次の期間へ繰り越しません）</div>}
            {s.excess_minutes > 0 && <div>総労働時間を超えた分 {hoursText(s.excess_minutes)}</div>}
            {s.notes.map((n) => <div key={n} className="text-sm text-weak">{n}</div>)}
            {s.basis && <div className="text-sm text-weak">根拠：{s.basis}</div>}
          </li>
        ))}
      </ul>
    </div>
  )
}

/* --------------------------------------------------------------- 勤務表 */

export function WarningList({ warnings }: { warnings: AttendanceWarning[] }) {
  if (warnings.length === 0) return null
  return (
    <ul className="warn-list">
      {warnings.map((w, i) => (
        <li key={`${w.title}-${i}`} className={`warn-item warn-${w.level}`}>
          <div>
            <Badge tone={levelTone(w.level)}>{levelLabel(w.level)}</Badge> <strong>{w.title}</strong>
          </div>
          <div>{w.message}</div>
          {w.basis && <div className="text-sm text-weak">根拠：{w.basis}</div>}
        </li>
      ))}
    </ul>
  )
}

/** この月の集計。未対応の労働時間制では、時間の区分を「計算していません」の 1 欄にまとめる（0 と見せない）。 */
export function SummaryGrid({ s, calc }: { s: MonthSummary; calc?: CalculationStatus }) {
  const items = summaryItems(s, calc)
  return (
    <div className="stat-grid">
      {items.map((it) => (
        <div
          key={it.label} className={`stat${it.strong ? ' stat-strong' : ''}${it.alert ? ' stat-alert' : ''}`}
          style={it.alert ? { gridColumn: 'span 2' } : undefined}
        >
          <div className="stat-label">{it.label}</div>
          <div className="stat-value">{it.value}</div>
        </div>
      ))}
      {s.incomplete_days > 0 && (
        <div className="stat stat-alert">
          <div className="stat-label">退勤の打刻が無い日</div>
          <div className="stat-value">{s.incomplete_days}日</div>
        </div>
      )}
    </div>
  )
}

function dayRowClass(d: DayView, today: string): string {
  const cls = [`tc-${d.day_type}`]
  if (d.date === today) cls.push('tc-today')
  if (d.incomplete || d.absent || d.unconfirmed) cls.push('tc-alert')
  return cls.join(' ')
}

/** 打刻の時刻（表示の丸めを使う型では、丸めた時刻のうしろに打刻の時刻をかっこで出す）。 */
function punchCell(shown: string, rounded?: string) {
  if (!shown) return ''
  if (!rounded) return <>{shown}</>
  return (
    <>
      {rounded}
      <span className="text-sm text-weak">（打刻 {shown}）</span>
    </>
  )
}

export function AttendancePage() {
  const [params, setParams] = useSearchParams()
  const period = params.get('period') ?? ''
  const employeeId = params.get('employee_id') ?? ''
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const session = useSession()
  const [editing, setEditing] = useState<{ day: DayView; mode: 'request' | 'edit' } | null>(null)

  const month = useQuery({
    queryKey: ['attendance-month', employeeId, period],
    queryFn: () => api.get<MonthResponse>(`/api/attendance/month${query({ employee_id: employeeId, period })}`),
  })

  const goPeriod = (label: string) => {
    const next = new URLSearchParams(params)
    next.set('period', label)
    setParams(next)
  }

  const done = async (message: string) => {
    setEditing(null)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
      queryClient.invalidateQueries({ queryKey: ['attendance-today'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
    ])
  }

  if (month.isLoading) return <Loading />
  if (month.error) {
    if (!isNoEmployee(month.error)) return <ErrorBox error={month.error} />
    // 本人の勤務表を開いたが、社員とひも付いていない（社員名簿に居ない管理者など）
    const wide = session.permissions['attendance.record:read'] !== undefined && session.permissions['attendance.record:read'] !== 'self'
    return (
      <>
        <div className="page-header"><div><h1>勤怠（わたしの勤務表）</h1></div></div>
        <EmployeeLinkNotice what="打刻と勤務表" />
        {wide && <p className="text-sm">ほかの人の勤務表は、<Link to="/attendance/team">勤怠の一覧</Link>で名前を押して開きます。</p>}
      </>
    )
  }
  const data = month.data
  if (!data) return null
  const m = data.month
  const closed = m.status === 'closed'
  const computed = isComputed(m.calculation)
  // 未対応の労働時間制では、同じ内容を上の知らせに出すため「確認してほしいこと」からは外す
  const warnings = computed ? m.warnings : m.warnings.filter((w) => w.level !== 'unsupported')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{data.is_self ? '勤怠（わたしの勤務表）' : `${m.employee.name} さんの勤務表`}</h1>
          <p className="page-description">
            {data.is_self
              ? '出勤・退勤を押すと、ここに記録されます。打刻を忘れたり間違えたりしたときは、その日の「修正を申請」から直せます。'
              : `${m.employee.department || '部署なし'}　社員番号 ${m.employee.employee_no}`}
          </p>
        </div>
        <div className="spacer" />
        {!data.is_self && <Link to={`/attendance/team?period=${m.period.label}`} className="btn">← 一覧に戻る</Link>}
        <ExportButtons
          path={`/api/attendance/month/export${query({ employee_id: employeeId, period: m.period.label })}`}
          label="勤務表"
        />
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />

      {data.is_self && <PunchPanel />}

      <div className="month-nav">
        <button type="button" className="btn" onClick={() => goPeriod(m.prev)}>← 前の月</button>
        <h2 className="month-title">{m.title}</h2>
        <button type="button" className="btn" onClick={() => goPeriod(m.next)}>次の月 →</button>
      </div>

      {closed && (
        <Notice tone="ok" title="この月は締め済みです">
          <p className="mb-0">
            {m.closed_by && `${m.closed_by} さんが `}{formatDateTime(m.closed_at)} に締めました。
            変更が必要なときは、管理者に締めの解除を依頼してください。
          </p>
        </Notice>
      )}
      {m.status === 'reopened' && (
        <Notice tone="warn" title="この月は締めを解除しています">
          <p className="mb-0">理由：{m.reopen_reason}。直し終わったら、もう一度締めてください。</p>
        </Notice>
      )}

      {!computed && (
        <Notice tone="danger" title={`時間外・休日・深夜などは計算していません（${m.calculation.system_label}）`}>
          <p className="mb-0">{m.calculation.message}</p>
        </Notice>
      )}

      {warnings.length > 0 && (
        <div className="card">
          <h2>確認してほしいこと</h2>
          <WarningList warnings={warnings} />
        </div>
      )}

      {m.system_notices.length > 0 && (
        <Notice tone="info" title="この月の労働時間制について">
          <ul className="compact-list mb-0">
            {m.system_notices.map((n) => <li key={n}>{n}</li>)}
          </ul>
        </Notice>
      )}

      <div className="card">
        <h2>この月の集計</h2>
        <SummaryGrid s={m.summary} calc={m.calculation} />
      </div>

      <SettlementCard rows={m.settlements} />

      {session.can('attendance.location:read') && (
        <PunchLocationsCard employeeID={m.employee.id} period={m.period.label} />
      )}

      {m.patterns.length > 0 && (
        <div className="card">
          <h2>{data.is_self ? 'あなたの勤務の型' : '適用している勤務の型'}</h2>
          <ul className="compact-list">
            {m.patterns.map((p) => (
              <li key={`${p.from}-${p.pattern_name}-${p.version_from}`}>
                <strong>{p.pattern_name}</strong>（{p.source}）：{p.summary}
                <div className="text-sm text-weak">
                  {p.from === p.to ? formatDate(p.from) : `${formatDate(p.from)} 〜 ${formatDate(p.to)}`}
                  {p.shift_days > 0 && `　シフトで決めた日 ${p.shift_days} 日`}
                </div>
              </li>
            ))}
          </ul>
          <p className="text-sm text-weak mb-0">
            遅刻・早退は、この所定の始業・終業（シフトのある日はシフト）で判定します。所定労働時間の合計は {hoursText(m.summary.scheduled_minutes)} です。
          </p>
        </div>
      )}

      {m.summary.unconfirmed_days > 0 && (
        <Notice tone="warn" title={`未確認の日が ${m.summary.unconfirmed_days} 日あります（このままでは月を締められません）`}>
          <p>{m.unconfirmed_note}</p>
          {session.can('attendance.record:update') && (
            <p className="mb-0">
              「<Link to={`/attendance/unconfirmed?period=${m.period.label}`}>未確認の日</Link>」の画面で、
              欠勤・確認済み・代替記録のどれかを選んで片づけられます（何人ものぶんをまとめて片づけられます）。
            </p>
          )}
        </Notice>
      )}

      {m.rounding_notes?.length > 0 && (
        <Notice tone="info" title="打刻の丸めについて">
          <ul className="compact-list mb-0">
            {m.rounding_notes.map((n) => <li key={n}>{n}</li>)}
          </ul>
        </Notice>
      )}

      {m.pending_days > 0 && (
        <Notice tone="warn" title="設定の変更が、この月の勤怠に反映されていません">
          <p className="mb-0">
            勤務の型・シフト・会社カレンダーの変更で計算が変わる日が {m.pending_days} 日あります。
            {session.can('attendance.setting:update') ? (
              <>「<Link to="/attendance/patterns">勤務の型</Link>」の「設定の変更を反映」で、変わる前と後を確かめてから反映してください。</>
            ) : '管理者に確認を依頼してください。'}
          </p>
        </Notice>
      )}

      {/* 自分の勤務表の「修正を申請」の前に、承認する人が未設定なら知らせる */}
      {data.is_self && session.can('attendance.correction:create') && <ApprovalRouteNotice target="attendance_correction" />}

      <div className="card">
        <h2>勤務表</h2>
        {/* スマートフォンの幅では 1 日ずつのカードになる（日付を大きく） */}
        <DataCards more>
          <table className="data timecard cards">
            <thead>
              <tr>
                <th>日付</th><th>区分</th><th>出勤</th><th>退勤</th>
                <th className="num">休憩</th><th className="num">労働時間</th>
                {computed && <><th className="num">時間外</th><th className="num">深夜</th></>}
                <th>休暇・メモ</th><th><span className="sr-only">操作</span></th>
              </tr>
            </thead>
            <tbody>
              {m.days.map((d) => {
                const complete = d.has_record && d.clock_out !== ''
                const pc = d.pending_correction
                return (
                  <tr key={d.date} className={dayRowClass(d, m.today)}>
                    <td className="cell-main" data-label="日付">{d.date_text}</td>
                    <td className="nowrap" data-label="区分">
                      {d.day_type !== 'workday' && (
                        <Badge tone={d.day_type === 'legal_holiday' ? 'red' : 'orange'}>{d.holiday_name || d.day_type_label}</Badge>
                      )}
                      {d.day_type === 'workday' && d.holiday_name && <span className="text-sm">{d.holiday_name}</span>}
                      {d.out_of_employment
                        ? <div className="text-sm text-weak">在籍外</div>
                        : <div className="text-sm text-weak">{d.schedule}{d.shift && '（シフト）'}</div>}
                    </td>
                    <td className="mono" data-label="出勤">{punchCell(d.clock_in, d.display_in)}</td>
                    <td className="mono" data-label="退勤">
                      {d.clock_out ? punchCell(d.clock_out, d.display_out) : (d.working ? <span className="text-weak">勤務中</span> : '')}
                    </td>
                    <td className="num cell-more" data-label="休憩">{complete ? hm(d.break_minutes) : ''}</td>
                    <td className="num" data-label="労働時間">{complete ? hm(d.work_minutes) : ''}</td>
                    {computed && (
                      <>
                        <td className="num cell-more" data-label="時間外">
                          {d.overtime_minutes > 0 ? hm(d.overtime_minutes) : ''}
                          {d.holiday_minutes > 0 && <span className="text-sm">休日 {hm(d.holiday_minutes)}</span>}
                        </td>
                        <td className="num cell-more" data-label="深夜">{d.night_minutes > 0 ? hm(d.night_minutes) : ''}</td>
                      </>
                    )}
                    <td data-label="休暇・メモ">
                      {d.leave.map((l) => (
                        <Badge key={l.request_id} tone={l.status === 'approved' ? 'green' : 'blue'}>
                          {l.name}（{l.unit_label}）{l.status === 'pending' ? '・承認待ち' : ''}
                        </Badge>
                      ))}
                      {d.mark && (
                        <>
                          <Badge tone={d.mark.kind === 'absent' ? 'orange' : 'gray'}>{d.mark.kind_label}</Badge>
                          <div className="text-sm text-weak">{d.mark.reason}</div>
                        </>
                      )}
                      {d.unconfirmed && <Badge tone="red">未確認</Badge>}
                      {d.no_punch && <span className="text-sm text-weak"> 打刻の要らない型</span>}
                      {d.late_minutes > 0 && <span className="text-sm"> 遅刻 {d.late_minutes}分</span>}
                      {d.early_minutes > 0 && <span className="text-sm"> 早退 {d.early_minutes}分</span>}
                      {d.source === 'correction' && <span className="text-sm text-weak"> （修正済み）</span>}
                      {pc && (
                        <div className="text-sm">
                          <Badge tone="blue">修正の承認待ち</Badge> 出勤 {pc.clock_in}・退勤 {pc.clock_out || 'なし'}
                        </div>
                      )}
                      {d.notes.map((n, i) => <div key={i} className="text-sm tc-note">{n}</div>)}
                    </td>
                    <td className="actions">
                      {!d.future && !closed && data.can_edit && (
                        <button type="button" className="btn btn-sm" onClick={() => setEditing({ day: d, mode: 'edit' })}>
                          修正する
                        </button>
                      )}
                      {!d.future && !closed && !data.can_edit && data.can_request && !pc && (
                        <button type="button" className="btn btn-sm" onClick={() => setEditing({ day: d, mode: 'request' })}>
                          修正を申請
                        </button>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </DataCards>
        <p className="text-sm text-weak mb-0">
          {computed
            ? '時間外は「1日8時間・週40時間」を超えた時間です（法定休日の労働は「休日」として別に数えます）。'
            : `時間外・休日・深夜の欄は出していません（${NOT_COMPUTED}）。`}
          休憩の打刻が無い日は、6時間を超える勤務のとき会社の設定の休憩時間を差し引いています。
        </p>
      </div>

      {m.corrections.length > 0 && (
        <div className="card">
          <h2>修正の履歴</h2>
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr><th>日付</th><th>種類</th><th>修正後</th><th>修正前</th><th>理由</th><th>状態</th><th>申請した人</th><th>日時</th></tr>
              </thead>
              <tbody>
                {m.corrections.map((c) => (
                  <tr key={c.id}>
                    <td className="cell-main" data-label="日付">{c.work_date_text}</td>
                    <td data-label="種類">{c.kind_label}</td>
                    <td className="nowrap" data-label="修正後">
                      {c.clock_in ? `出勤 ${c.clock_in}・退勤 ${c.clock_out || 'なし'}` : '記録を消す'}
                      {c.break_minutes !== null && `・休憩 ${c.break_minutes}分`}
                    </td>
                    <td className="text-sm cell-more" data-label="修正前">{c.before}</td>
                    <td className="text-sm" data-label="理由">{c.reason}</td>
                    <td data-label="状態"><Badge tone={c.status === 'applied' ? 'green' : c.status === 'pending' ? 'blue' : 'gray'}>{c.status_label}</Badge></td>
                    <td className="cell-more" data-label="申請した人">{c.requested_by}</td>
                    <td className="nowrap text-sm cell-more" data-label="日時">{formatDateTime(c.decided_at || c.created_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        </div>
      )}

      <p className="text-sm text-weak">{m.disclaimer}</p>
      <p className="text-sm text-weak">
        参照した法令ルール：{m.legal.name}（{m.legal.effective_from} から適用・{m.legal.confirmed_on} 確認）
      </p>


      {editing && (
        <CorrectionDialog
          day={editing.day} mode={editing.mode} employeeId={m.employee.id}
          approvalRequired={m.approval_required}
          onClose={() => setEditing(null)} onDone={(msg) => void done(msg)}
        />
      )}
    </>
  )
}

/* --------------------------------------------------------------- 修正 */

function CorrectionDialog({ day, mode, employeeId, approvalRequired, onClose, onDone }: {
  day: DayView
  mode: 'request' | 'edit'
  employeeId: number
  approvalRequired: boolean
  onClose: () => void
  onDone: (message: string) => void
}) {
  const [clockIn, setClockIn] = useState(toTimeInput(day.clock_in) || '')
  const [clockOut, setClockOut] = useState(toTimeInput(day.clock_out) || '')
  const [nextDay, setNextDay] = useState(day.clock_out.startsWith('翌'))
  const [breakText, setBreakText] = useState('')
  const [reason, setReason] = useState('')
  const [clear, setClear] = useState(false)
  // 修正の申請の送信の識別子（api/submit.ts の決まり。押し直しても申請は 1 件だけ）
  const requestKey = useSubmitKey()
  const confirm = useConfirmPopup()

  const breakValue = parseMinutesInput(breakText)
  const breakInvalid = breakText.trim() !== '' && breakValue === null

  const save = useMutation({
    mutationFn: () => {
      const body = {
        work_date: day.date, clock_in: clockIn, clock_out: clockOut, clock_out_next_day: nextDay,
        break_minutes: breakValue, reason,
      }
      return mode === 'request'
        ? requestKey.run((key) => api.post<{ message: string }>('/api/attendance/corrections', { ...body, request_key: key }))
        : api.post<{ message: string }>('/api/attendance/edit', { ...body, employee_id: employeeId, clear })
    },
    onSuccess: (res) => onDone(res.message),
  })

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape' && !save.isPending) onClose() }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose, save.isPending])

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!save.isPending) onClose() }}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>{mode === 'request' ? '勤怠の修正を申請する' : '勤怠を修正する'}（{day.date_text}）</h2>
        <p>
          いまの記録：出勤 {day.clock_in || 'なし'}・退勤 {day.clock_out || 'なし'}
          {day.has_record && day.clock_out && `・休憩 ${day.break_minutes}分`}
        </p>
        {mode === 'request' && <ApprovalRouteNotice target="attendance_correction" />}
        {mode === 'request' && (
          <p className="text-sm text-weak">
            {approvalRequired ? '申請すると承認する人に届きます。承認されると勤務表に反映されます。' : '申請するとすぐに勤務表に反映されます（承認を使わない設定です）。'}
          </p>
        )}
        {mode === 'edit' && <p className="text-sm text-weak">管理者の修正は、すぐに勤務表に反映され、修正の履歴と操作履歴に残ります。</p>}

        {!clear && (
          <div className="form-grid">
            <Field label="出勤の時刻" required>
              {(id) => <input id={id} type="time" value={clockIn} onChange={(e) => setClockIn(e.target.value)} />}
            </Field>
            <Field label="退勤の時刻" hint="今日の勤務中なら空のままでかまいません。">
              {(id) => (
                <div className="inline-field">
                  <input id={id} type="time" value={clockOut} onChange={(e) => setClockOut(e.target.value)} />
                  <label className="checkbox-inline">
                    <input type="checkbox" checked={nextDay} onChange={(e) => setNextDay(e.target.checked)} /> 翌日
                  </label>
                </div>
              )}
            </Field>
            <Field
              label="休憩（分）" error={breakInvalid ? '休憩は分の数字で入力してください（例: 60）。' : undefined}
              hint="空のままなら、休憩の打刻（無ければ会社の設定）で計算します。"
            >
              {(id) => (
                <input id={id} type="text" inputMode="numeric" value={breakText} placeholder="例）60"
                  onChange={(e) => setBreakText(e.target.value)} />
              )}
            </Field>
          </div>
        )}

        <Field label={mode === 'request' ? '修正の理由' : '修正の理由（記録に残ります）'} required>
          {(id) => (
            <textarea id={id} rows={2} value={reason} placeholder="例）退勤を押し忘れたため"
              onChange={(e) => setReason(e.target.value)} />
          )}
        </Field>

        {mode === 'edit' && day.has_record && (
          <div className="checkbox-row">
            <input type="checkbox" id="tc-clear" checked={clear} onChange={(e) => setClear(e.target.checked)} />
            <label htmlFor="tc-clear">この日の記録を消す（間違って打刻した日など）</label>
          </div>
        )}

        <ErrorBox error={save.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button
            type="button" className={`btn ${clear ? 'btn-danger' : 'btn-submit'}`}
            disabled={save.isPending || !reason.trim() || breakInvalid || (!clear && !clockIn)}
            onClick={async () => {
              // 管理者の修正で、いまある記録を書き換える・消すときは、送る前に確かめる（申請と、記録の無い日に入れるときは、そのまま送る）
              if (mode === 'edit' && day.has_record) {
                const current = `出勤 ${day.clock_in || 'なし'}・退勤 ${day.clock_out || 'なし'}`
                const ok = clear
                  ? await confirm({
                    title: `${day.date_text} の勤怠の記録を消しますか？`,
                    message: <p>この日の打刻の記録（{current}）を、休憩も含めてすべて消します。消した記録は元に戻せません（消す前の内容は修正の履歴に残ります）。</p>,
                    confirmLabel: '記録を消す',
                  })
                  : await confirm({
                    title: `この内容で ${day.date_text} の勤怠を修正しますか？`,
                    message: <p>いまの記録（{current}）を、入力した内容で上書きします。修正前の内容は修正の履歴に残ります。</p>,
                    confirmLabel: '修正を保存する', variant: 'save',
                  })
                if (!ok) return
              }
              save.mutate()
            }}
          >
            {save.isPending ? '送っています…' : clear ? '記録を消す' : mode === 'request' ? '修正を申請する' : '修正を保存する'}
          </button>
        </div>
      </div>
    </div>
  )
}
