/** 会議室・応接室: 1 日の予約の状況と、部屋の登録（管理する人だけ）。 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import { useSubmitKey } from '../../api/submit'
import type { PeopleOptions, Room, ScheduleEvent } from '../../api/schedule'
import { addDaysISO, onDay } from '../../api/schedule'
import { jpDate } from '../../api/people'
import { todayISO } from '../../api/sales'
import { useSession } from '../../app/SessionContext'
import { Badge, EmptyState, ErrorBox, Loading, Notice, TextField, fieldError } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useListParams } from '../../components/sales'
import { EventDialog } from './EventDialog'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import { EventChip } from './SchedulePage'

export function RoomsPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const list = useListParams()
  const saved = useSaveFeedback()
  const date = list.get('date') || todayISO()
  const [editing, setEditing] = useState<{ event: ScheduleEvent | null; roomId: number | null } | null>(null)
  const [warnings, setWarnings] = useState<string[]>([])

  const rooms = useQuery({ queryKey: ['rooms', 'all'], queryFn: () => api.get<{ items: Room[]; can_manage: boolean }>('/api/rooms?all=1') })
  const opts = useQuery({ queryKey: ['schedule-people'], queryFn: () => api.get<PeopleOptions>('/api/schedule/people') })
  const events = useQuery({
    queryKey: ['schedule-events', 'rooms', date],
    queryFn: () => api.get<{ items: ScheduleEvent[] }>(`/api/schedule/events?rooms=1&from=${date}&to=${date}`),
  })

  const refresh = async (message: string, w: string[] = []) => {
    setEditing(null)
    setWarnings(w)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['schedule-events'] }),
      queryClient.invalidateQueries({ queryKey: ['rooms'] }),
    ])
  }

  const all = rooms.data?.items ?? []
  const active = all.filter((r) => r.is_active)
  const items = events.data?.items ?? []
  const canReserve = session.can('room.reservation:create')
  const o = opts.data

  return (
    <>
      <div className="page-header">
        <div>
          <h1>会議室・応接室</h1>
          <p className="page-description">部屋ごとの予約の状況です。同じ部屋・同じ時間の予約は重ねられません。</p>
        </div>
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {warnings.length > 0 && (
        <Notice tone="warn" title="参加者の予定と重なっています（予約はしました）">
          <ul>{warnings.map((w) => <li key={w}>{w}</li>)}</ul>
        </Notice>
      )}
      <ErrorBox error={rooms.error ?? events.error} />

      <div className="month-nav">
        <button type="button" className="btn" onClick={() => list.set({ date: addDaysISO(date, -1) })}>← 前の日</button>
        <h2 className="month-title">{jpDate(date)}</h2>
        <button type="button" className="btn" onClick={() => list.set({ date: addDaysISO(date, 1) })}>次の日 →</button>
        <input type="date" aria-label="日付を選ぶ" value={date} onChange={(e) => list.set({ date: e.target.value })} style={{ width: 'auto' }} />
      </div>

      <div className="card">
        {rooms.isLoading || events.isLoading ? <Loading /> : active.length === 0 ? (
          <EmptyState icon="🚪" title="部屋が登録されていません" hint={rooms.data?.can_manage ? '下の「部屋の登録」から追加してください。' : '管理者に部屋の登録を依頼してください。'} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>部屋</th><th>この日の予約</th><th></th></tr></thead>
              <tbody>
                {active.map((r) => {
                  const mine = items.filter((e) => e.room_id === r.id && onDay(e, date))
                  return (
                    <tr key={r.id}>
                      <th className="nowrap">{r.name}{r.capacity > 0 && <div className="text-sm text-weak">定員 {r.capacity}人</div>}</th>
                      <td>
                        {mine.length === 0 ? <span className="text-sm text-weak">予約なし（空いています）</span> : mine.map((e) => (
                          <div key={`${e.id}@${e.occurrence_date}`} className="room-booking">
                            <EventChip e={e} onOpen={(ev) => setEditing({ event: ev, roomId: r.id })} />
                            <span className="text-sm text-weak"> {e.time_text}・{e.owner_name || e.created_by}</span>
                          </div>
                        ))}
                      </td>
                      <td className="actions">
                        {canReserve && o && (
                          <button type="button" className="btn btn-sm btn-save" onClick={() => setEditing({ event: null, roomId: r.id })}>
                            ＋ 予約する
                          </button>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {rooms.data?.can_manage && <RoomAdmin rooms={all} onDone={(m) => void refresh(m)} />}

      {editing && o && (
        <EventDialog
          event={editing.event} defaults={{ date, roomId: editing.roomId }} opts={o} rooms={active}
          canReserve={canReserve} onClose={() => setEditing(null)} onSaved={(m, w) => void refresh(m, w)}
        />
      )}
    </>
  )
}

function RoomAdmin({ rooms, onDone }: { rooms: Room[]; onDone: (message: string) => void }) {
  const [name, setName] = useState('')
  const [capacity, setCapacity] = useState('')
  const [deleting, setDeleting] = useState<Room | null>(null)
  const confirm = useConfirmPopup()
  // 登録の送信の識別子（api/submit.ts の決まり。押し直しても部屋は 1 つだけ）
  const addKey = useSubmitKey()
  const add = useMutation({
    mutationFn: () => addKey.run((key) => api.post<{ message: string }>('/api/rooms', {
      id: 0, name, capacity: Number(capacity) || 0, note: '', is_active: true, sort_order: rooms.length + 1, version: 0,
      request_key: key,
    })),
    onSuccess: (res) => { setName(''); setCapacity(''); onDone(res.message) },
  })
  const toggle = useMutation({
    mutationFn: (r: Room) => api.patch<{ message: string }>(`/api/rooms/${r.id}`, { ...r, is_active: !r.is_active }),
    onSuccess: (res) => onDone(res.message),
  })
  return (
    <div className="card">
      <h2>部屋の登録</h2>
      <div className="form-grid">
        <TextField label="部屋の名前" value={name} onChange={setName} placeholder="例）会議室A" error={fieldError(add.error, 'name')} />
        <TextField label="定員（人・任意）" value={capacity} onChange={setCapacity} placeholder="例）6" error={fieldError(add.error, 'capacity')} />
        <div className="field" style={{ alignSelf: 'end' }}>
          <button type="button" className="btn btn-save" disabled={!name.trim() || add.isPending} onClick={() => add.mutate()}>追加する</button>
        </div>
      </div>
      <ErrorBox error={toggle.error} />
      <div className="table-wrap">
        <table className="data">
          <thead><tr><th>名前</th><th className="num">定員</th><th>状態</th><th></th></tr></thead>
          <tbody>
            {rooms.map((r) => (
              <tr key={r.id}>
                <td>{r.name}</td>
                <td className="num">{r.capacity || '—'}</td>
                <td>{r.is_active ? <Badge tone="green">使う</Badge> : <Badge tone="gray">使わない</Badge>}</td>
                <td className="actions">
                  <button
                    type="button" className="btn btn-sm" disabled={toggle.isPending}
                    onClick={async () => {
                      const ok = await confirm(r.is_active
                        ? {
                            title: `「${r.name}」を使わないにしますか？`,
                            message: <p>予約の画面に出なくなり、新しく予約できなくなります。入っている予約の記録は残ります。あとで「使うにする」で戻せます。</p>,
                            confirmLabel: '使わないにする',
                          }
                        : {
                            title: `「${r.name}」を使うにしますか？`,
                            message: <p>予約の画面に出て、予約できるようになります。</p>,
                            confirmLabel: '使うにする', variant: 'save',
                          })
                      if (ok) toggle.mutate(r)
                    }}
                  >
                    {r.is_active ? '使わないにする' : '使うにする'}
                  </button>
                  <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeleting(r)}>
                    削除
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {deleting && (
        <DeleteDialog
          kind="room" id={deleting.id} label={deleting.name} path={`/api/rooms/${deleting.id}`}
          note={<p className="text-sm text-weak">これからの予約がある部屋は削除できません。しばらく使わないだけなら「使わないにする」を使ってください。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={(_res, message) => {
            setDeleting(null)
            onDone(message)
          }}
        />
      )}
    </div>
  )
}
