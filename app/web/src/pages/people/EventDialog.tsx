/**
 * 予定の登録・変更・取消のダイアログ（予定・会議室・車両の画面で使う）。くり返しの予定にも対応する。
 *
 * - 「誰の予定」: 自分と、予定を「作る・変える」以上で任せてくれた人から選ぶ（決まりはサーバーが確かめる）
 * - 参加者: 名前・部署・ログイン ID で探し、まとめて選べる（AttendeePicker）。無効の人は新しく選べない
 * - 持ち主・作った人・最後に変えた人を出し、持ち主と違う人には「代理」の印を付ける
 * - ほかの人が先に変えていたら（409）、「ほかの人が先に変えました。読み直します」と出して最新の内容を入れ直す（黙って上書きしない）
 */
import { Fragment, useEffect, useId, useRef, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { useSubmitKey } from '../../api/submit'
import type { PeopleOptions, Room, ScheduleEvent } from '../../api/schedule'
import { addDaysISO } from '../../api/schedule'
import type { Vehicle } from '../../api/ops'
import { jpDate } from '../../api/people'
import { SCHEDULE_DEADLINE, bizLinkApi } from '../../api/bizlink'
import { ErrorBox, Field, Loading, Notice, SelectField, TextAreaField, TextField, fieldError } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import type { ApplyScope, RepeatForm } from './repeatForm'
import {
  APPLY_LABELS, FREQ_OPTIONS, WEEKDAY_NAMES, WEEKDAY_ORDER, defaultRepeat, formFromRepeat, maxUntil, monthlySkipNote,
  repeatSummary, slashDate, toRepeatPayload, weekdayOf,
} from './repeatForm'
import { AttendeePicker } from './AttendeePicker'
import { CONFLICT_RELOAD_TEXT, isVersionConflict, ownerChoices, recordLines } from './eventPeople'

interface Defaults {
  date?: string
  roomId?: number | null
  vehicleId?: number | null
  startTime?: string
  endTime?: string
  /** 「誰の予定」のはじめの値（予定を任せてくれた人の行の「＋」から開いたとき。無ければ自分） */
  ownerEmployeeId?: number | null
}

interface SaveResponse {
  message: string
  warnings: string[]
}

/** 2 つの日付の間の日数。 */
function daysBetween(from: string, to: string): number {
  const [y1, m1, d1] = from.split('-').map(Number)
  const [y2, m2, d2] = to.split('-').map(Number)
  return Math.round((Date.UTC(y2 ?? 1970, (m2 ?? 1) - 1, d2 ?? 1) - Date.UTC(y1 ?? 1970, (m1 ?? 1) - 1, d1 ?? 1)) / 86400000)
}

/** 予定の持ち主・作った人・最後に変えた人（持ち主と違う人には「代理」の印）。 */
function EventRecord({ e }: { e: ScheduleEvent }) {
  return (
    <div className="event-record">
      <dl>
        {e.scope === 'personal' && (
          <>
            <dt>持ち主</dt>
            <dd>
              {e.owner_name || '（決まっていない）'}
              {e.via_delegation && <span className="badge badge-blue">予定を任されています</span>}
            </dd>
          </>
        )}
        {recordLines(e).map((l) => (
          <Fragment key={l.label}>
            <dt>{l.label}</dt>
            <dd>{l.name || '—'}{l.proxy && <span className="badge badge-blue">代理</span>}</dd>
          </Fragment>
        ))}
      </dl>
    </div>
  )
}

export function EventDialog({
  event, defaults, opts, rooms, canReserve, vehicles = [], canReserveVehicle = false, onClose, onSaved,
}: {
  event: ScheduleEvent | null
  defaults?: Defaults
  opts: PeopleOptions
  rooms: Room[]
  canReserve: boolean
  /** 予約に選べる車（車両の機能を使っていて、車を使う権限がある人だけ）。 */
  vehicles?: Vehicle[]
  canReserveVehicle?: boolean
  onClose: () => void
  onSaved: (message: string, warnings: string[]) => void
}) {
  const editable = event === null || event.can_edit
  // くり返しの予定の回（1 回分だけ変えた回を含む）
  const recurring = event !== null && event.recurring
  const occDate = event?.occurrence_date ?? ''
  const seriesId = event?.series_id ?? null
  // base は、いま開いている予定の最新の中身（ほかの人が先に変えていたら、読み直したものに入れ替える。版もここから送る）
  const [base, setBase] = useState<ScheduleEvent | null>(event)
  const choices = ownerChoices(opts)
  const [owner, setOwner] = useState(() => {
    if (defaults?.ownerEmployeeId && choices.some((c) => c.value === String(defaults.ownerEmployeeId))) return String(defaults.ownerEmployeeId)
    if (opts.self_employee_id !== null) return String(opts.self_employee_id)
    return choices[0]?.value ?? ''
  })
  const [apply, setApply] = useState<ApplyScope>(occDate ? 'this' : 'all')
  const [title, setTitle] = useState(event?.title ?? '')
  const [startDate, setStartDate] = useState(event?.start_date ?? defaults?.date ?? '')
  const [endDate, setEndDate] = useState(event?.end_date ?? defaults?.date ?? '')
  const [startTime, setStartTime] = useState(event?.start_time || defaults?.startTime || '10:00')
  const [endTime, setEndTime] = useState(event?.end_time || defaults?.endTime || '11:00')
  const [allDay, setAllDay] = useState(event?.all_day ?? false)
  const [scope, setScope] = useState<ScheduleEvent['scope']>(event?.scope ?? 'personal')
  const [departmentId, setDepartmentId] = useState(String(event?.department_id ?? opts.self_department_id ?? ''))
  const [roomId, setRoomId] = useState(String(event?.room_id ?? defaults?.roomId ?? ''))
  const [vehicleId, setVehicleId] = useState(String(event?.vehicle_id ?? defaults?.vehicleId ?? ''))
  const [location, setLocation] = useState(event?.location ?? '')
  const [note, setNote] = useState(event?.note ?? '')
  const [isPrivate, setIsPrivate] = useState(event?.is_private ?? false)
  // 期限通知にも登録する（連携。使わない会社では選択肢を出さない）
  const [deadlineOn, setDeadlineOn] = useState(event?.deadline_enabled ?? false)
  const [attendees, setAttendees] = useState<Set<number>>(new Set((event?.attendees ?? []).map((a) => a.id)))
  const [rep, setRep] = useState<RepeatForm>(() => formFromRepeat(event?.repeat ?? null, event?.start_date ?? defaults?.date ?? ''))
  const [confirmDelete, setConfirmDelete] = useState(false)
  // ほかの人が先に変えた・取り消したときの案内（gone は取り消されて、もう保存できないとき）
  const [conflict, setConflict] = useState('')
  const [gone, setGone] = useState(false)
  // くり返しでない予定の取消（ごみ箱へ。削除の確かめのダイアログで、戻せる期間を出す）
  const [deleting, setDeleting] = useState(false)
  const endName = useId()
  const errRef = useRef<HTMLDivElement>(null)
  const confirm = useConfirmPopup()

  // 業務のつながり（連携）の設定。**使わない会社では「期限通知にも登録」を出さない**
  const { data: linkSettings } = useQuery({ queryKey: ['bizlinks-active'], queryFn: () => bizLinkApi.active(), staleTime: 60_000 })
  const useDeadlineLink = Boolean(
    (linkSettings?.items ?? []).some((t) => t.code === SCHEDULE_DEADLINE),
  )

  // 「これ以降」「くり返しのすべて」は、くり返しの予定そのものの内容から入力し直す
  const series = useQuery({
    queryKey: ['schedule-event', seriesId],
    queryFn: () => api.get<ScheduleEvent>(`/api/schedule/events/${seriesId ?? 0}`),
    enabled: recurring && editable && apply !== 'this' && seriesId !== null,
    staleTime: Infinity,
    // ダイアログを閉じたら覚えておかない（次に開いたときは最新の版で入力し直す）
    gcTime: 0,
    refetchOnWindowFocus: false,
  })

  const load = (src: ScheduleEvent, date?: string, withRepeat = false) => {
    const start = date ?? src.start_date
    setTitle(src.title)
    setStartDate(start)
    setEndDate(addDaysISO(start, Math.max(0, daysBetween(src.start_date, src.end_date))))
    setStartTime(src.start_time || '10:00')
    setEndTime(src.end_time || '11:00')
    setAllDay(src.all_day)
    setScope(src.scope)
    setDepartmentId(String(src.department_id ?? opts.self_department_id ?? ''))
    setRoomId(String(src.room_id ?? ''))
    setVehicleId(String(src.vehicle_id ?? ''))
    setLocation(src.location)
    setNote(src.note)
    setIsPrivate(src.is_private)
    setDeadlineOn(Boolean(src.deadline_enabled))
    setAttendees(new Set(src.attendees.map((a) => a.id)))
    if (withRepeat) setRep(formFromRepeat(src.repeat, start, date ? event?.occurrence_no ?? 0 : 0))
  }

  // 範囲を選び直したとき・くり返しの予定を読み込んだとき（読み直したときを含む）だけ、その範囲の内容を入れ直す
  useEffect(() => {
    if (!event || !recurring) return
    if (apply === 'this') load(base ?? event)
    else if (series.data) load(series.data, apply === 'following' ? occDate : undefined, true)
  }, [apply, series.data?.id, series.data?.version]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (endDate < startDate) setEndDate(startDate)
  }, [startDate, endDate])

  // ほかの人が先に変えていたとき: 最新の内容を読み直して入れ直す（入力していた内容は、読み直した内容で置き換わる）
  const reload = async () => {
    if (!event) return
    const path = recurring && seriesId === event.id && occDate
      ? `/api/schedule/events/${event.id}${query({ date: occDate })}`
      : `/api/schedule/events/${event.id}`
    try {
      const fresh = await api.get<ScheduleEvent>(path)
      setBase(fresh)
      if (!recurring || apply === 'this') load(fresh)
      if (recurring && apply !== 'this') await series.refetch()
      setConflict(`${CONFLICT_RELOAD_TEXT}。最新の内容を入れ直しました。もう一度直してから保存してください。`)
    } catch {
      setGone(true)
      setConflict('ほかの人がこの予定を取り消したか、見られなくなりました。閉じてから、予定の画面を読み込み直してください。')
    }
  }

  // 登録の送信の識別子（api/submit.ts の決まり。押し直しても予定は 1 件だけ）
  const createKey = useSubmitKey()
  const save = useMutation({
    onMutate: () => setConflict(''),
    mutationFn: () => {
      // 持ち主: 入れるときは「誰の予定」で選んだ人。変えるときは今の持ち主のまま（代理でも持ち主は変えない）
      const ownerId = scope !== 'personal' ? null : event ? (base?.owner_employee_id ?? null) : owner ? Number(owner) : null
      const body = {
        title, start_date: startDate, start_time: allDay ? '' : startTime, end_date: endDate,
        end_time: allDay ? '' : endTime, all_day: allDay, scope, owner_employee_id: ownerId,
        department_id: scope === 'department' && departmentId ? Number(departmentId) : null,
        room_id: roomId ? Number(roomId) : null, vehicle_id: vehicleId ? Number(vehicleId) : null,
        location, note, is_private: isPrivate, deadline_enabled: useDeadlineLink && !isPrivate && deadlineOn,
        attendees: [...attendees], version: base?.version ?? 0,
      }
      if (!event) {
        return createKey.run((key) =>
          api.post<SaveResponse>('/api/schedule/events', { ...body, repeat: toRepeatPayload(rep), request_key: key }))
      }
      if (!recurring) return api.put<SaveResponse>(`/api/schedule/events/${event.id}`, { ...body, repeat: toRepeatPayload(rep) })
      if (apply === 'this') {
        return api.put<SaveResponse>(`/api/schedule/events/${event.id}`, { ...body, apply, occurrence_date: occDate })
      }
      return api.put<SaveResponse>(`/api/schedule/events/${seriesId ?? event.id}`, {
        ...body, version: series.data?.version ?? base?.version ?? 0, apply, occurrence_date: occDate, repeat: toRepeatPayload(rep),
      })
    },
    onSuccess: (res) => onSaved(res.message, res.warnings ?? []),
    onError: (err) => {
      if (isVersionConflict(err)) void reload().then(() => save.reset())
    },
  })
  // くり返しの予定を取り消す範囲（選んだら、ほかの削除と同じ共通の削除のダイアログで確かめる）
  const [deletingScope, setDeletingScope] = useState<ApplyScope | null>(null)
  // 選んだ範囲で確かめる予定の ID と、取り消しの経路（「この予定だけ」は、くり返しの回ならその日だけ・1 回分だけ変えた予定はその予定）
  const scopedTarget = (a: ApplyScope) => {
    const id = event?.id ?? 0
    if (a === 'this') {
      return seriesId === id
        ? { id, path: `/api/schedule/events/${id}${query({ apply: 'this', date: occDate })}` }
        : { id, path: `/api/schedule/events/${id}` }
    }
    const target = seriesId ?? id
    return { id: target, path: `/api/schedule/events/${target}${query({ apply: a, date: a === 'following' ? occDate : undefined })}` }
  }

  // 保存できなかったときは、理由が見える位置まで流す（ボタンは下に固定している）
  useEffect(() => {
    if (save.error || conflict) errRef.current?.scrollIntoView?.({ block: 'nearest' })
  }, [save.error, conflict])

  const scopeOptions = [
    { value: 'personal', label: '個人の予定' },
    ...(opts.can_manage || opts.self_department_id ? [{ value: 'department', label: '部署の予定' }] : []),
    ...(opts.can_manage ? [{ value: 'company', label: '全社の予定' }] : []),
  ]
  const deptOptions = opts.can_manage
    ? opts.departments.map((d) => ({ value: String(d.id), label: d.name }))
    : opts.departments.filter((d) => d.id === opts.self_department_id).map((d) => ({ value: String(d.id), label: d.name }))
  const busy = save.isPending
  const fe = (name: string) => fieldError(save.error, name)
  const activeVehicles = vehicles.filter((v) => v.is_active || String(v.id) === vehicleId)
  const showRepeat = !recurring || apply !== 'this'
  const seriesLoading = recurring && apply !== 'this' && series.isLoading
  const repeating = showRepeat && rep.freq !== ''
  // 「誰の予定」は、入れるときだけ選ぶ（自分のほかに、任せてくれた人がいるとき・社員名簿とひも付いていないとき）
  const chooseOwner = !event && scope === 'personal' && (choices.length > 1 || (choices.length === 1 && opts.self_employee_id === null))
  const ownerIsOther = !event && scope === 'personal' && owner !== '' && owner !== String(opts.self_employee_id ?? '')
  const canDelete = (base ?? event)?.can_delete ?? false

  if (event && !editable) {
    return (
      <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={onClose}>
        <div className="dialog" onClick={(e) => e.stopPropagation()}>
          <h2>{event.masked ? '予定あり（非公開）' : event.title}</h2>
          <table className="kv">
            <tbody>
              <tr><th>日時</th><td>{jpDate(event.start_date)} {event.time_text}</td></tr>
              {event.repeat && <tr><th>くり返し</th><td><span className="ev-repeat" aria-hidden="true">↻</span>{event.repeat.text}</td></tr>}
              <tr><th>区分</th><td>{event.scope_label}{event.department_name && `（${event.department_name}）`}</td></tr>
              {event.scope === 'personal' && <tr><th>持ち主</th><td>{event.owner_name || '（決まっていない）'}</td></tr>}
              {event.room_name && <tr><th>部屋</th><td>{event.room_name}</td></tr>}
              {event.vehicle_name && <tr><th>車</th><td>{event.vehicle_name}</td></tr>}
              {!event.masked && event.location && <tr><th>場所</th><td>{event.location}</td></tr>}
              {!event.masked && event.attendees.length > 0 && (
                <tr><th>参加者</th><td>{event.attendees.map((a) => (a.inactive ? `${a.name}（無効）` : a.name)).join('、')}</td></tr>
              )}
              {!event.masked && event.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{event.note}</td></tr>}
              {recordLines(event).map((l) => (
                <tr key={l.label}><th>{l.label}</th><td>{l.name}{l.proxy && <span className="badge badge-blue">代理</span>}</td></tr>
              ))}
            </tbody>
          </table>
          {event.masked && <p className="text-sm text-weak">非公開の予定のため、時間帯だけを表示しています（予定を管理する人にも中身は見えません）。</p>}
          <div className="dialog-actions"><button type="button" className="btn" onClick={onClose}>閉じる</button></div>
        </div>
      </div>
    )
  }

  const applyHint = apply === 'this'
    ? `${jpDate(occDate)} の分だけを変えます。ほかの日はそのままです。`
    : apply === 'following'
      ? `${jpDate(occDate)} から後を変えます。それより前の日はそのままです。`
      : 'くり返しのすべて（過去の分も）を変えます。「この予定だけ」変えた日・取り消した日は、そのままです。'
  const saveLabel = !event ? '予定を入れる' : recurring ? `${APPLY_LABELS[apply]}を変更する` : '変更を保存する'
  // 確認のポップアップで言う範囲（取り消す範囲を選ぶボタンと同じ言い方）
  const scopeName = (a: ApplyScope) => a === 'this'
    ? `この予定だけ（${jpDate(occDate)}）`
    : a === 'following' ? `これ以降（${jpDate(occDate)} から）` : 'くり返しのすべて（過去の分も）'
  // くり返しの予定は、選んだ範囲でどの回がなくなるかを言ってから取り消す（確かめ・理由の入力は、ほかの削除と同じ共通の削除のダイアログ）
  const removeScoped = (a: ApplyScope) => setDeletingScope(a)
  const scopeNote = (a: ApplyScope) => {
    const name = event?.title ?? ''
    return a === 'this'
      ? `くり返しの予定「${name}」のうち、${jpDate(occDate)} の分だけを取り消します。ほかの日はそのままです。くり返しの予定の変更として記録します（ごみ箱には入らないため、戻すときは予定を入れ直します）。参加者にはお知らせが届きます。`
      : a === 'following'
        ? `くり返しの予定「${name}」のうち、${jpDate(occDate)} から後の分を、1 回分だけ変えた日も含めてすべて取り消します。それより前の日はそのままです。くり返しの予定の変更として記録します（ごみ箱には入らないため、戻すときは予定を入れ直します）。参加者にはお知らせが届きます。`
        : `くり返しの予定「${name}」を、過去の分や 1 回分だけ変えた日も含めて、すべて取り消します。ごみ箱に入り、決めた日数のあいだ戻せます。参加者にはお知らせが届きます。`
  }
  const unit = rep.freq === 'daily' ? '日' : rep.freq === 'weekly' ? '週間' : 'か月'
  const setFreq = (v: string) => {
    const freq = v as RepeatForm['freq']
    setRep(rep.freq === '' && freq !== '' ? defaultRepeat(startDate, freq) : { ...rep, freq })
  }
  const changeStartDate = (v: string) => {
    // 毎週の曜日が始まりの日の曜日のままなら、日付に合わせて曜日も変える
    if (v && rep.freq === 'weekly' && rep.weekdays.length === 1 && rep.weekdays[0] === weekdayOf(startDate)) {
      setRep({ ...rep, weekdays: [weekdayOf(v)] })
    }
    setStartDate(v)
  }
  const toggleWeekday = (w: number) => {
    setRep({ ...rep, weekdays: rep.weekdays.includes(w) ? rep.weekdays.filter((x) => x !== w) : [...rep.weekdays, w] })
  }
  const ownerName = choices.find((c) => c.value === owner)?.label ?? ''

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!busy) onClose() }}>
      <div className="dialog wide event-dialog" onClick={(e) => e.stopPropagation()}>
        <div className="event-dialog-body">
          <h2>{event ? '予定を変更する' : '予定を入れる'}</h2>
          {base && <EventRecord e={base} />}
          {recurring && (
            <div className="repeat-apply">
              <p className="mb-0">
                <span className="ev-repeat" aria-hidden="true">↻</span>
                くり返しの予定です{event.repeat ? `：${event.repeat.text}` : ''}
              </p>
              <p className="mb-0"><strong>どの予定を変えますか？</strong></p>
              <div className="seg seg-inline" role="radiogroup" aria-label="変える範囲">
                {(['this', 'following', 'all'] as const).map((a) => (
                  <button
                    key={a} type="button" role="radio" aria-checked={apply === a} disabled={busy || (a !== 'all' && !occDate)}
                    className={`seg-item${apply === a ? ' active' : ''}`} onClick={() => setApply(a)}
                  >
                    <strong>{a === 'this' && occDate ? `この予定だけ（${jpDate(occDate)}）` : APPLY_LABELS[a]}</strong>
                  </button>
                ))}
              </div>
              <p className="hint mb-0">{applyHint}</p>
            </div>
          )}

          {seriesLoading ? <Loading /> : (
            <>
              <TextField label="件名" required value={title} onChange={setTitle} placeholder="例）営業会議" error={fe('title')} />
              <div className="form-grid">
                <TextField label={repeating ? '日付（くり返しの最初の日）' : '日付'} type="date" required value={startDate} onChange={changeStartDate} error={fe('start_date')} />
                {!allDay && (
                  <>
                    <Field label="始まり" required error={fe('start_time')}>
                      {(id) => <input id={id} type="time" value={startTime} onChange={(e) => setStartTime(e.target.value)} />}
                    </Field>
                    <Field label="終わり" required error={fe('end_time')}>
                      {(id) => <input id={id} type="time" value={endTime} onChange={(e) => setEndTime(e.target.value)} />}
                    </Field>
                  </>
                )}
                <TextField label="終わりの日付" type="date" value={endDate} onChange={setEndDate} error={fe('end_date')}
                  hint="日をまたぐときだけ変えます。" />
              </div>
              <div className="checkbox-row">
                <input type="checkbox" id="ev-allday" checked={allDay} onChange={(e) => setAllDay(e.target.checked)} />
                <label htmlFor="ev-allday">終日の予定（出張・休みなど）</label>
              </div>

              {showRepeat && (
                <fieldset className="plain-fieldset repeat-box">
                  <h3>くり返し</h3>
                  <div className="form-grid">
                    <SelectField label="くり返し" value={rep.freq} onChange={setFreq} error={fe('repeat')}
                      options={recurring ? FREQ_OPTIONS.filter((o) => o.value !== '') : FREQ_OPTIONS}
                      hint={recurring ? 'くり返しをやめるときは、「取り消す」から「これ以降」を選びます。' : undefined} />
                    {rep.freq !== '' && (
                      <Field label="間隔" error={fe('repeat_interval')}>
                        {(id) => (
                          <div className="inline-field">
                            <input id={id} type="number" min={1} max={99} value={rep.interval} style={{ width: '6em' }}
                              onChange={(e) => setRep({ ...rep, interval: e.target.value })} />
                            {unit}ごと
                          </div>
                        )}
                      </Field>
                    )}
                  </div>
                  {rep.freq === 'weekly' && (
                    <Field label="曜日" error={fe('repeat_weekdays')}>
                      {() => (
                        <div className="weekday-row">
                          {WEEKDAY_ORDER.map((w) => (
                            <label key={w} className="checkbox-inline">
                              <input type="checkbox" checked={rep.weekdays.includes(w)} onChange={() => toggleWeekday(w)} /> {WEEKDAY_NAMES[w]}
                            </label>
                          ))}
                        </div>
                      )}
                    </Field>
                  )}
                  {rep.freq === 'monthly' && startDate && (
                    <p className="hint">毎月 {Number(startDate.slice(8, 10))} 日にくり返します。{monthlySkipNote(startDate)}</p>
                  )}
                  {rep.freq !== '' && (
                    <Field label="終わり" error={fe('repeat_until') ?? fe('repeat_count') ?? fe('repeat_end')}
                      hint={startDate ? `くり返しは最長 2 年・500 回までです（${slashDate(maxUntil(startDate))} まで）。` : 'くり返しは最長 2 年・500 回までです。'}>
                      {(id) => (
                        <div className="repeat-end">
                          <label className="checkbox-inline">
                            <input type="radio" name={endName} checked={rep.end === 'until'} onChange={() => setRep({ ...rep, end: 'until' })} /> 日付まで
                          </label>
                          <input id={id} type="date" aria-label="終わりの日" value={rep.until} min={startDate} max={startDate ? maxUntil(startDate) : undefined}
                            disabled={rep.end !== 'until'} onChange={(e) => setRep({ ...rep, until: e.target.value })} />
                          <label className="checkbox-inline">
                            <input type="radio" name={endName} checked={rep.end === 'count'} onChange={() => setRep({ ...rep, end: 'count' })} /> 回数
                          </label>
                          <span className="inline-field">
                            <input type="number" aria-label="回数" min={1} max={500} value={rep.count} disabled={rep.end !== 'count'}
                              onChange={(e) => setRep({ ...rep, count: e.target.value })} />
                            回
                          </span>
                        </div>
                      )}
                    </Field>
                  )}
                  {rep.freq !== '' && startDate && (
                    <p className="repeat-summary"><span className="ev-repeat" aria-hidden="true">↻</span>{repeatSummary(rep, startDate)}</p>
                  )}
                </fieldset>
              )}

              <div className="form-grid">
                <SelectField label="区分" value={scope} onChange={(v) => setScope(v as ScheduleEvent['scope'])} options={scopeOptions} error={fe('scope')} />
                {chooseOwner && (
                  <SelectField
                    label="誰の予定" value={owner} onChange={setOwner} options={choices} error={fe('owner_employee_id')}
                    hint={ownerIsOther ? 'この人の予定として入ります（あなたは「作った人」として残り、この人にお知らせが届きます）。' : '予定を任せてくれた人を選ぶと、その人の予定として入ります。'}
                  />
                )}
                {scope === 'department' && (
                  <SelectField label="部署" value={departmentId} onChange={setDepartmentId} options={deptOptions} error={fe('department_id')} />
                )}
                {canReserve && (
                  <SelectField
                    label="部屋" value={roomId} onChange={setRoomId} error={fe('room_id')}
                    options={[{ value: '', label: '（部屋を使わない）' }, ...rooms.filter((r) => r.is_active).map((r) => ({
                      value: String(r.id), label: r.capacity ? `${r.name}（${r.capacity}人）` : r.name,
                    }))]}
                    hint={repeating ? '同じ時間にほかの予約があるときは、登録できません（くり返しは、すべての回で確かめます）。' : '同じ時間にほかの予約があるときは、登録できません。'}
                  />
                )}
                {canReserveVehicle && activeVehicles.length > 0 && (
                  <SelectField
                    label="車" value={vehicleId} onChange={setVehicleId} error={fe('vehicle_id')}
                    options={[{ value: '', label: '（車を使わない）' }, ...activeVehicles.map((v) => ({
                      value: String(v.id), label: v.plate_no ? `${v.name}（${v.plate_no}）` : v.name,
                    }))]}
                    hint="同じ車・同じ時間の予約は登録できません。"
                  />
                )}
                <TextField label="場所（部屋を使わないとき）" value={location} onChange={setLocation} placeholder="例）お客様の事務所" error={fe('location')} />
              </div>

              <AttendeePicker
                people={opts.people} current={base?.attendees ?? []} selected={attendees} onChange={setAttendees}
                error={fe('attendees')} disabled={busy}
              />
              <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} error={fe('note')} />
              <div className="checkbox-row">
                <input type="checkbox" id="ev-private" checked={isPrivate} onChange={(e) => setIsPrivate(e.target.checked)} />
                <label htmlFor="ev-private">
                  非公開にする
                  <span className="hint" style={{ display: 'block' }}>
                    持ち主・参加者・非公開の中身も任された代理の人のほかには（予定を管理する人にも）「予定あり」とだけ表示し、件名・場所・メモ・参加者は見せません。
                  </span>
                </label>
              </div>

              {/* 期限通知にも登録（連携。使わない会社では、この選択肢自体を出さない） */}
              {useDeadlineLink && !isPrivate && (
                <div className="checkbox-row">
                  <input
                    type="checkbox" id="ev-deadline" checked={deadlineOn}
                    onChange={(e) => setDeadlineOn(e.target.checked)}
                  />
                  <label htmlFor="ev-deadline">
                    期限通知にも登録する
                    <span className="hint" style={{ display: 'block' }}>
                      この予定の日を期限として、期限通知の一覧に出し、近づいたらお知らせします。
                      チェックを外すと一覧からも外れます。非公開の予定は登録できません。
                    </span>
                  </label>
                </div>
              )}
            </>
          )}

          <div ref={errRef}>
            {conflict && <Notice tone={gone ? 'danger' : 'warn'} title={gone ? '保存できません' : undefined}><p className="mb-0">{conflict}</p></Notice>}
            <ErrorBox error={save.error} />
            <ErrorBox error={series.error} />
          </div>
        </div>

        <div className="dialog-actions">
          {event && recurring && confirmDelete ? (
            <>
              <p className="delete-choice">どの予定を取り消しますか？</p>
              {occDate && (
                <button type="button" className="btn btn-outline-danger" disabled={busy} onClick={() => void removeScoped('this')}>
                  この予定だけ（{jpDate(occDate)}）
                </button>
              )}
              {occDate && (
                <button type="button" className="btn btn-outline-danger" disabled={busy} onClick={() => void removeScoped('following')}>
                  これ以降（{jpDate(occDate)} から）
                </button>
              )}
              <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void removeScoped('all')}>
                くり返しのすべて（過去の分も）
              </button>
              <button type="button" className="btn" disabled={busy} onClick={() => setConfirmDelete(false)}>やめる</button>
              {event && deletingScope && (
                <DeleteDialog
                  kind="schedule_event" id={scopedTarget(deletingScope).id} label={event.title} path={scopedTarget(deletingScope).path}
                  title={`${scopeName(deletingScope)}を取り消しますか？`}
                  confirmLabel={deletingScope === 'all' ? '取り消す（ごみ箱へ）' : '取り消す'}
                  note={<p className="text-sm text-weak">{scopeNote(deletingScope)}</p>}
                  onCancel={() => setDeletingScope(null)}
                  onDeleted={(_res, message) => {
                    setDeletingScope(null)
                    setConfirmDelete(false)
                    onSaved(message, [])
                  }}
                />
              )}
            </>
          ) : (
            <>
              {event && canDelete && !gone && (
                <button
                  type="button" className="btn btn-outline-danger" style={{ marginRight: 'auto' }} disabled={busy}
                  onClick={() => {
                    // くり返しの予定は、先に取り消す範囲を選んでもらう（選んだ後にポップアップで確かめる）
                    if (recurring) {
                      setConfirmDelete(true)
                      return
                    }
                    setDeleting(true)
                  }}
                >
                  {recurring ? '取り消す…' : 'この予定を取り消す'}
                </button>
              )}
              {event && deleting && (
                <DeleteDialog
                  kind="schedule_event" id={event.id} label={event.title} path={`/api/schedule/events/${event.id}`}
                  title="この予定を取り消しますか？" confirmLabel="取り消す（ごみ箱へ）"
                  note={<p className="text-sm text-weak">{jpDate(event.start_date)} の予定です。部屋・車の予約も一緒に外れます。参加者にはお知らせが届きます。</p>}
                  onCancel={() => setDeleting(false)}
                  onDeleted={(_res, message) => {
                    setDeleting(false)
                    onSaved(message, [])
                  }}
                />
              )}
              <button type="button" className="btn" onClick={onClose} disabled={busy}>{gone ? '閉じる' : 'キャンセル'}</button>
              <button
                type="button" className="btn btn-save" disabled={busy || gone || seriesLoading || !title.trim() || !startDate}
                onClick={async () => {
                  // 登録済みの予定を変えるときは、保存の前に確かめる（新しく入れるときは、そのまま保存する。ほかの人の予定なら確かめる）
                  if (!event && ownerIsOther && !(await confirm({
                    title: `${ownerName.replace('（代理で入れる）', '')}さんの予定として入れますか？`,
                    message: <p>予定を任されている人の予定として入れます。あなたは「作った人」として残り、持ち主にお知らせが届きます。</p>,
                    confirmLabel: '予定を入れる', variant: 'save',
                  }))) return
                  if (event && !(await confirm({
                    title: recurring ? `${scopeName(apply)}を変更しますか？` : 'この内容で予定を保存しますか？',
                    message: recurring
                      ? <p>くり返しの予定「{event.title}」について、{applyHint}</p>
                      : (
                        <p>
                          予定「{event.title}」の変更（件名・日時・参加者など）を保存します。
                          {repeating && `保存すると「${repeatSummary(rep, startDate)}」のくり返しの予定になります。`}
                        </p>
                      ),
                    confirmLabel: saveLabel, variant: 'save',
                  }))) return
                  save.mutate()
                }}
              >
                {save.isPending ? '保存しています…' : saveLabel}
              </button>
            </>
          )}
        </div>
      </div>
    </div>
  )
}
