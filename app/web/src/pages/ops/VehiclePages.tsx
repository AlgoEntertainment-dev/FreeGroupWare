/** 車両: 一覧・詳細（これからの予約・運転の記録・車検と保険の期限）。予約は予定と同じ仕組みで、重なりは登録できない。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { Vehicle, VehicleLog } from '../../api/ops'
import type { PeopleOptions, ScheduleEvent } from '../../api/schedule'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { jpDate } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import { Badge, EmptyState, ErrorBox, Loading, Notice, TextAreaField, TextField, fieldError } from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useFlash, useListParams, useNavigateAfterSave } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import type { SortDefs } from '../../components/listSort'
import { EventDialog } from '../people/EventDialog'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { Dialog, DueText, PeriodExportDialog, PersonSelect } from './common'

interface VehicleList {
  items: Vehicle[]
  can: { manage: boolean; use: boolean }
}

interface VehicleDetail {
  vehicle: Vehicle
  logs: VehicleLog[]
  reservations: ScheduleEvent[]
  self_employee_id: number | null
  can: { manage: boolean; use: boolean }
}

function kmText(km: number): string {
  return `${km.toLocaleString('ja-JP')} km`
}

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const VEHICLE_SORTS = {
  name: { label: '車', kind: 'text' },
  capacity: { label: '定員', kind: 'number' },
  inspection_due_on: { label: '車検の期限', kind: 'date' },
  insurance_due_on: { label: '保険の期限', kind: 'date' },
  odometer_km: { label: '走行距離', kind: 'number' },
  upcoming: { label: 'これからの予約', kind: 'number' },
} satisfies SortDefs

export function VehiclesPage() {
  const saved = useSaveFeedback()
  useFlash(saved)
  const queryClient = useQueryClient()
  // 並び順は URL に持ち、一覧と「保存・印刷」で同じ並び順にする（使わない車も出す: all=1）
  const list = useListParams()
  const sorter = listSorter(list, VEHICLE_SORTS)
  const params = query({ all: 1, ...sorter.params })
  const { data, isLoading, error } = useQuery({ queryKey: ['vehicles', 'all', params], queryFn: () => api.get<VehicleList>(`/api/vehicles${params}`) })
  const [adding, setAdding] = useState(false)
  const [exportingLogs, setExportingLogs] = useState(false)
  const items = data?.items ?? []
  return (
    <>
      <div className="page-header">
        <div>
          <h1>車両</h1>
          <p className="page-description">社用車の予約・運転の記録と、車検・保険の期限です。予約は「予定」と同じ仕組みで、同じ車の時間の重なりは登録できません。</p>
        </div>
        <div className="spacer" />
        <Link to="/schedule" className="btn">予定の画面で見る</Link>
        <ExportButtons
          path={`/api/vehicles/export${params}`} label="車両の一覧"
          more={[{ label: '運転の記録を保存する', hint: '期間を選んで、すべての車の運転の記録を保存します', onSelect: () => setExportingLogs(true) }]}
        />
        {data?.can.manage && <button type="button" className="btn btn-save" onClick={() => setAdding(true)}>＋ 車を登録する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="🚗" title="車はまだ登録されていません" hint={data?.can.manage ? '「車を登録する」から登録します。' : '管理者に車の登録を依頼してください。'} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="name" /><SortTh sorter={sorter} k="capacity" className="num" />
                  <SortTh sorter={sorter} k="inspection_due_on" /><SortTh sorter={sorter} k="insurance_due_on" />
                  <SortTh sorter={sorter} k="odometer_km" className="num" /><SortTh sorter={sorter} k="upcoming" className="num" />
                </tr>
              </thead>
              <tbody>
                {items.map((v) => (
                  <tr key={v.id} className={v.is_active ? undefined : 'row-muted'}>
                    <td><Link to={`/vehicles/${v.id}`}>{v.name}</Link>{v.plate_no && <div className="text-sm text-weak">{v.plate_no}</div>}{!v.is_active && <Badge tone="gray">使わない</Badge>}</td>
                    <td className="num">{v.capacity ? `${v.capacity}人` : '—'}</td>
                    <td><DueText date={v.inspection_due_on} level={v.inspection_level} /></td>
                    <td><DueText date={v.insurance_due_on} level={v.insurance_level} /></td>
                    <td className="num">{kmText(v.odometer_km)}</td>
                    <td className="num">{v.upcoming_count} 件</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {exportingLogs && (
        <PeriodExportDialog
          title="運転の記録を保存する" path="/api/vehicles/logs/export" onClose={() => setExportingLogs(false)}
          description={<p className="text-sm">期間の中の運転の記録（運転した人・メーター・走った距離・行き先）を、日付の新しい順に保存します。</p>}
        />
      )}
      {adding && (
        <VehicleDialog vehicle={null} onClose={() => setAdding(false)}
          onDone={async (m) => { setAdding(false); saved.succeed(m); await queryClient.invalidateQueries({ queryKey: ['vehicles'] }) }} />
      )}
    </>
  )
}

function VehicleDialog({ vehicle, onClose, onDone }: { vehicle: Vehicle | null; onClose: () => void; onDone: (message: string) => void | Promise<void> }) {
  const [name, setName] = useState(vehicle?.name ?? '')
  const [plate, setPlate] = useState(vehicle?.plate_no ?? '')
  const [capacity, setCapacity] = useState(vehicle?.capacity ? String(vehicle.capacity) : '')
  const [inspection, setInspection] = useState(vehicle?.inspection_due_on ?? '')
  const [insurance, setInsurance] = useState(vehicle?.insurance_due_on ?? '')
  const [odometer, setOdometer] = useState(vehicle ? String(vehicle.odometer_km) : '')
  const [active, setActive] = useState(vehicle?.is_active ?? true)
  const [note, setNote] = useState(vehicle?.note ?? '')
  const confirm = useConfirmPopup()
  // 登録の送信の識別子（api/submit.ts の決まり。押し直しても車は 1 台だけ登録される）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = {
        name, plate_no: plate, capacity: Number(capacity) || 0, inspection_due_on: inspection, insurance_due_on: insurance,
        odometer_km: Number(odometer) || 0, is_active: active, note, version: vehicle?.version ?? 0,
      }
      return vehicle
        ? api.put<{ message: string }>(`/api/vehicles/${vehicle.id}`, body)
        : createKey.run((key) => api.post<{ message: string }>('/api/vehicles', { ...body, request_key: key }))
    },
    onSuccess: (res) => void onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={vehicle ? '車を変更する' : '車を登録する'} onClose={onClose} busy={save.isPending} wide
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={save.isPending || !name.trim()}
            onClick={async () => {
              // 登録済みの車を変えるときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
              if (vehicle) {
                const ok = await confirm({
                  title: `「${vehicle.name}」を変更しますか？`,
                  message: vehicle.is_active && !active
                    ? <p>「使う車」を外したため、この車は予約できなくなります（これまでの予約と運転の記録は残ります）。</p>
                    : <p>車「{name}」の内容を保存します。車検・保険の期限を変えると、お知らせの日も変わります。</p>,
                  confirmLabel: '保存する', variant: 'save',
                })
                if (!ok) return
              }
              save.mutate()
            }}
          >
            {save.isPending ? '保存しています…' : '保存する'}
          </button>
        </>
      )}
    >
      <div className="form-grid">
        <TextField label="車の名前" required value={name} onChange={setName} placeholder="例）営業車 1 号" error={fe('name')} />
        <TextField label="ナンバー（任意）" value={plate} onChange={setPlate} placeholder="例）品川 500 あ 12-34" error={fe('plate_no')} />
        <TextField label="乗車定員（任意）" value={capacity} onChange={setCapacity} placeholder="例）5" error={fe('capacity')} />
      </div>
      <div className="form-grid">
        <TextField label="車検の期限" type="date" value={inspection} onChange={setInspection} error={fe('inspection_due_on')} hint="60 日前から（設定で変えられます）お知らせします。" />
        <TextField label="保険の期限" type="date" value={insurance} onChange={setInsurance} error={fe('insurance_due_on')} />
        <TextField label="いまの走行距離（km）" value={odometer} onChange={setOdometer} error={fe('odometer_km')} hint="運転の記録を付けると自動で進みます。" />
      </div>
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} error={fe('note')} />
      {vehicle && (
        <div className="checkbox-row">
          <input type="checkbox" id="vehicle-active" checked={active} onChange={(e) => setActive(e.target.checked)} />
          <label htmlFor="vehicle-active">使う車（手放した・長く修理に出すときは外します。予約できなくなります）</label>
        </div>
      )}
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

function LogDialog({ vehicle, canManage, onClose, onDone }: { vehicle: Vehicle; canManage: boolean; onClose: () => void; onDone: (message: string) => void }) {
  const [date, setDate] = useState(todayISO())
  const [startKm, setStartKm] = useState(String(vehicle.odometer_km))
  const [endKm, setEndKm] = useState('')
  const [purpose, setPurpose] = useState('')
  const [employee, setEmployee] = useState<number | null>(null)
  // 運転の記録の送信の識別子（api/submit.ts の決まり。押し直しても記録は 1 件だけ）
  const logKey = useSubmitKey()
  const start = Number(startKm)
  const end = Number(endKm)
  const valid = startKm !== '' && endKm !== '' && Number.isInteger(start) && Number.isInteger(end) && end >= start
  const save = useMutation({
    mutationFn: () => logKey.run((key) => api.post<{ message: string }>(`/api/vehicles/${vehicle.id}/logs`, {
      employee_id: employee, driven_on: date, start_km: start, end_km: end, purpose, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={`「${vehicle.name}」の運転を記録する`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !valid} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : '記録する'}
          </button>
        </>
      )}
    >
      {canManage && <PersonSelect label="運転した人" value={employee} onChange={setEmployee} emptyLabel="（自分）" />}
      <div className="form-grid">
        <TextField label="運転した日" type="date" required value={date} onChange={setDate} error={fe('driven_on')} />
        <TextField label="出発時のメーター（km）" required value={startKm} onChange={setStartKm} error={fe('start_km')} />
        <TextField label="到着時のメーター（km）" required value={endKm} onChange={setEndKm}
          hint={valid ? `走った距離: ${kmText(end - start)}` : undefined}
          error={endKm && !valid ? '出発時と同じか大きい数を入れてください。' : fe('end_km')} />
      </div>
      <TextField label="行き先・目的（任意）" value={purpose} onChange={setPurpose} placeholder="例）〇〇社へ納品" error={fe('purpose')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

export function VehicleDetailPage() {
  const { id = '' } = useParams()
  const session = useSession()
  const saved = useSaveFeedback()
  const queryClient = useQueryClient()
  const nav = useNavigateAfterSave()
  const detail = useQuery({ queryKey: ['vehicle', id], queryFn: () => api.get<VehicleDetail>(`/api/vehicles/${id}`) })
  const opts = useQuery({
    queryKey: ['schedule-people'], queryFn: () => api.get<PeopleOptions>('/api/schedule/people'),
    enabled: session.can('schedule.event:read') && session.hasModule('schedule'),
  })
  const [dialog, setDialog] = useState<'edit' | 'log' | 'delete' | { event: ScheduleEvent | null } | null>(null)
  const [warnings, setWarnings] = useState<string[]>([])
  const [deletingLog, setDeletingLog] = useState<VehicleLog | null>(null)
  const refresh = async (message: string, w: string[] = []) => {
    setDialog(null)
    setWarnings(w)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['vehicle', id] }),
      queryClient.invalidateQueries({ queryKey: ['vehicles'] }),
      queryClient.invalidateQueries({ queryKey: ['schedule-events'] }),
    ])
  }
  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { vehicle: v, logs, reservations, can } = detail.data
  // 予約は予定と同じ仕組み（予定を入れる権限が要る）。使える人なのに予約できないときは、ボタンを黙って消さずに理由を出す
  const canReserve = can.use && v.is_active && session.can('schedule.event:create') && opts.data !== undefined
  const reserveNote = !can.use || !v.is_active ? ''
    : !session.hasModule('schedule') ? '予約は「予定」の機能で行います。会社で「予定」を使う設定になっていないため、いまは予約できません（管理者に依頼してください）。'
      : !session.can('schedule.event:create') || !session.can('schedule.event:read') ? '予約は、予定を入れられる人が行います。あなたには予定を入れる権限がないため、予約のボタンを出していません。'
        : ''

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/vehicles">← 車両の一覧へ</Link></p>
          <h1>{v.name}</h1>
          <p className="page-description">{v.plate_no}{v.capacity > 0 && `　定員 ${v.capacity}人`}　走行距離 {kmText(v.odometer_km)}{!v.is_active && '（使わない車）'}</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/vehicles/logs/export?vehicle_id=${v.id}`} label={`「${v.name}」の運転の記録`} />
        {canReserve && <button type="button" className="btn btn-save" onClick={() => setDialog({ event: null })}>＋ 予約する</button>}
        {can.use && <button type="button" className="btn" onClick={() => setDialog('log')}>運転を記録する</button>}
        {can.manage && <button type="button" className="btn" onClick={() => setDialog('edit')}>変更</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {warnings.length > 0 && (
        <Notice tone="warn" title="参加者の予定と重なっています（予約はしました）">
          <ul>{warnings.map((w) => <li key={w}>{w}</li>)}</ul>
        </Notice>
      )}
      {v.inspection_level === 'overdue' && <Notice tone="danger" title="車検の期限を過ぎています">車検を受けて、「変更」から次の期限を入れてください。</Notice>}
      {v.insurance_level === 'overdue' && <Notice tone="danger" title="保険の期限を過ぎています">保険を更新して、「変更」から次の期限を入れてください。</Notice>}
      <div className="card">
        <div className="stat-grid">
          <div className="stat"><div className="stat-label">車検の期限</div><div><DueText date={v.inspection_due_on} level={v.inspection_level} /></div></div>
          <div className="stat"><div className="stat-label">保険の期限</div><div><DueText date={v.insurance_due_on} level={v.insurance_level} /></div></div>
          <div className="stat"><div className="stat-label">走行距離</div><div className="stat-value">{kmText(v.odometer_km)}</div></div>
        </div>
      </div>
      <div className="card">
        <h2>これから 60 日の予約</h2>
        {reserveNote && <p className="text-sm text-weak">{reserveNote}</p>}
        {reservations.length === 0 ? <p className="text-weak mb-0">予約はありません。</p> : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>日付</th><th>時間</th><th>件名</th><th>予約した人</th><th></th></tr></thead>
              <tbody>
                {reservations.map((ev) => (
                  <tr key={`${ev.id}@${ev.occurrence_date}`}>
                    <td className="nowrap">{jpDate(ev.start_date)}</td>
                    <td className="nowrap">{ev.time_text}{ev.recurring && <span className="ev-repeat" title="くり返しの予定"> ↻</span>}</td>
                    <td>{ev.title}{ev.location && <div className="text-sm text-weak">{ev.location}</div>}</td>
                    <td>{ev.owner_name || ev.created_by}</td>
                    <td className="actions">
                      {opts.data && <button type="button" className="btn btn-sm" onClick={() => setDialog({ event: ev })}>{ev.can_edit ? '変更' : '見る'}</button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      <div className="card">
        <h2>運転の記録</h2>
        {logs.length === 0 ? <p className="text-weak mb-0">まだありません。</p> : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>日付</th><th>運転した人</th><th className="num">出発</th><th className="num">到着</th><th className="num">距離</th><th>行き先・目的</th><th></th></tr></thead>
              <tbody>
                {logs.map((l) => (
                  <tr key={l.id}>
                    <td className="nowrap">{jpDate(l.driven_on)}</td>
                    <td>{l.employee_name || <span className="text-weak">—</span>}</td>
                    <td className="num">{kmText(l.start_km)}</td>
                    <td className="num">{kmText(l.end_km)}</td>
                    <td className="num">{kmText(l.distance_km)}</td>
                    <td>{l.purpose}</td>
                    <td className="actions">
                      {can.manage && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeletingLog(l)}>
                          削除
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
      {can.manage && <p><button type="button" className="btn btn-outline-danger" onClick={() => setDialog('delete')}>この車を削除する</button></p>}

      {dialog === 'edit' && <VehicleDialog vehicle={v} onClose={() => setDialog(null)} onDone={(m) => refresh(m)} />}
      {dialog === 'log' && <LogDialog vehicle={v} canManage={can.manage} onClose={() => setDialog(null)} onDone={(m) => void refresh(m)} />}
      {dialog === 'delete' && (
        <DeleteDialog
          kind="vehicle" id={v.id} label={v.name} path={`/api/vehicles/${v.id}`}
          note={<p className="text-sm text-weak">これからの予約がある車は削除できません。過去の予約と運転の記録は残ります。</p>}
          onCancel={() => setDialog(null)}
          onDeleted={(_res, message) => nav.go('/vehicles', { saved: message })}
        />
      )}
      {deletingLog && (
        <DeleteDialog
          kind="vehicle_log" id={deletingLog.id} label={`${jpDate(deletingLog.driven_on)}の運転の記録`}
          path={`/api/vehicles/${v.id}/logs/${deletingLog.id}`}
          note={<p className="text-sm text-weak">{deletingLog.employee_name || '運転した人の記録なし'}・{kmText(deletingLog.start_km)} 〜 {kmText(deletingLog.end_km)}（{kmText(deletingLog.distance_km)}）</p>}
          onCancel={() => setDeletingLog(null)}
          onDeleted={(_res, message) => {
            setDeletingLog(null)
            void refresh(message)
          }}
        />
      )}
      {dialog !== null && typeof dialog === 'object' && opts.data && (
        <EventDialog
          event={dialog.event} defaults={{ date: todayISO(), vehicleId: v.id }} opts={opts.data} rooms={[]} canReserve={false}
          vehicles={[v]} canReserveVehicle={can.use}
          onClose={() => setDialog(null)} onSaved={(m, w) => void refresh(m, w)}
        />
      )}
    </>
  )
}
