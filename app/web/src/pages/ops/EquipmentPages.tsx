/** 備品: 一覧（借りる・返す）・詳細（貸出と点検の記録・点検の登録）。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { Equipment, EquipmentInspection, EquipmentLoan } from '../../api/ops'
import { EQUIPMENT_STATUSES, INSPECTION_RESULTS, equipmentTone } from '../../api/ops'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { jpDate } from '../../api/people'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField, fieldError,
} from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { SearchBox, useFlash, useListParams, useNavigateAfterSave } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { Dialog, DueText, PeriodExportDialog, PersonSelect } from './common'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import type { SortDefs } from '../../components/listSort'

interface EquipmentList {
  items: Equipment[]
  self_employee_id: number | null
  can: { manage: boolean; lend: boolean }
}

interface EquipmentDetail {
  equipment: Equipment
  loans: EquipmentLoan[]
  inspections: EquipmentInspection[]
  self_employee_id: number | null
  can: { manage: boolean; lend: boolean }
}

function useEquipmentRefresh() {
  const queryClient = useQueryClient()
  return () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['equipment'] }),
    queryClient.invalidateQueries({ queryKey: ['equipment-item'] }),
    queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
  ])
}

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const EQUIPMENT_SORTS = {
  code: { label: '備品コード', kind: 'code' },
  name: { label: '名前', kind: 'text' },
  location: { label: '置き場所', kind: 'text' },
  status: { label: '状態', kind: 'text', words: { asc: '状態の順（使える → 貸出中 → 修理・点検中）', desc: '状態の逆の順' } },
  borrower: { label: '借りている人', kind: 'text' },
  inspection_due_on: { label: '点検の期限', kind: 'date' },
} satisfies SortDefs

export function EquipmentPage() {
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const refresh = useEquipmentRefresh()
  const q = list.get('q')
  const status = list.get('status')
  const mine = list.get('mine') === '1'
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const sorter = listSorter(list, EQUIPMENT_SORTS)
  const params = query({
    q, status: status || undefined, mine: mine ? 1 : undefined, all: status === 'retired' ? 1 : undefined, ...sorter.params,
  })
  const { data, isLoading, error } = useQuery({ queryKey: ['equipment', params], queryFn: () => api.get<EquipmentList>(`/api/equipment${params}`) })
  const [dialog, setDialog] = useState<{ kind: 'new' } | { kind: 'lend'; e: Equipment } | { kind: 'return'; e: Equipment } | { kind: 'export-loans' } | null>(null)
  const done = async (message: string) => {
    setDialog(null)
    saved.succeed(message)
    await refresh()
  }
  const items = data?.items ?? []
  const can = data?.can
  const self = data?.self_employee_id ?? null

  return (
    <>
      <div className="page-header">
        <div>
          <h1>備品</h1>
          <p className="page-description">プロジェクター・工具・測定器などの台帳です。借りるときと返すときに記録し、点検の期限が近づくとお知らせします。</p>
        </div>
        <div className="spacer" />
        <ExportButtons
          path={`/api/equipment/export${params}`} label="備品の一覧（貸出の状況つき）"
          more={[{ label: '貸出の記録を保存する', hint: '期間を選んで、借りた人・返した日の記録を保存します', onSelect: () => setDialog({ kind: 'export-loans' }) }]}
        />
        {can?.manage && <button type="button" className="btn btn-save" onClick={() => setDialog({ kind: 'new' })}>＋ 備品を登録する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="名前・備品コード・分類・置き場所で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
            <option value="">すべての状態（廃棄済みを除く）</option>
            <option value="available">使える</option>
            <option value="lent">貸出中</option>
            <option value="repair">修理・点検中</option>
            <option value="retired">廃棄済み</option>
          </select>
          <label className="checkbox-inline">
            <input type="checkbox" checked={mine} onChange={(e) => list.set({ mine: e.target.checked ? '1' : undefined })} />
            自分が借りているものだけ
          </label>
        </div>
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="🧰" title="備品はありません" hint={can?.manage ? '「備品を登録する」から登録します。' : undefined} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="code" /><SortTh sorter={sorter} k="name" /><SortTh sorter={sorter} k="location" />
                  <SortTh sorter={sorter} k="status" /><SortTh sorter={sorter} k="borrower" />
                  <SortTh sorter={sorter} k="inspection_due_on" /><th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((e) => {
                  const mineLoan = e.loan && self !== null && e.loan.employee_id === self
                  return (
                    <tr key={e.id}>
                      <td className="mono nowrap">{e.code}</td>
                      <td><Link to={`/equipment/${e.id}`}>{e.name}</Link>{e.category && <div className="text-sm text-weak">{e.category}</div>}</td>
                      <td>{e.location || <span className="text-weak">—</span>}</td>
                      <td><Badge tone={equipmentTone(e.status)}>{e.status_label}</Badge></td>
                      <td>
                        {e.loan ? (
                          <>
                            {e.loan.employee_name}
                            <div className="text-sm text-weak">{jpDate(e.loan.lent_on)} から{e.loan.due_on && `・${jpDate(e.loan.due_on)} まで`}</div>
                            {e.loan.late && <Badge tone="red">返す予定の日を過ぎています</Badge>}
                          </>
                        ) : <span className="text-weak">—</span>}
                      </td>
                      <td><DueText date={e.inspection_due_on} level={e.inspection_level} /></td>
                      <td className="actions">
                        {can?.lend && e.status === 'available' && <button type="button" className="btn btn-sm btn-save" onClick={() => setDialog({ kind: 'lend', e })}>借りる・貸す</button>}
                        {e.loan && (mineLoan || can?.manage) && <button type="button" className="btn btn-sm" onClick={() => setDialog({ kind: 'return', e })}>返す</button>}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {dialog?.kind === 'export-loans' && (
        <PeriodExportDialog
          title="貸出の記録を保存する" path="/api/equipment-loans/export" onClose={() => setDialog(null)}
          description={<p className="text-sm">期間の中で貸し出していた記録（期間の前から借りているもの・まだ返していないものも含みます）を保存します。</p>}
        />
      )}
      {dialog?.kind === 'new' && <EquipmentDialog equipment={null} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog?.kind === 'lend' && <LendDialog equipment={dialog.e} canManage={can?.manage ?? false} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog?.kind === 'return' && dialog.e.loan && <ReturnDialog loan={dialog.e.loan} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
    </>
  )
}

function EquipmentDialog({ equipment, onClose, onDone }: { equipment: Equipment | null; onClose: () => void; onDone: (message: string) => void }) {
  const [code, setCode] = useState(equipment?.code ?? '')
  const [name, setName] = useState(equipment?.name ?? '')
  const [category, setCategory] = useState(equipment?.category ?? '')
  const [location, setLocation] = useState(equipment?.location ?? '')
  const [status, setStatus] = useState<string>(equipment && equipment.status !== 'lent' ? equipment.status : 'available')
  const [manager, setManager] = useState<number | null>(equipment?.manager_employee_id ?? null)
  const [purchasedOn, setPurchasedOn] = useState(equipment?.purchased_on ?? '')
  const [inspectionDue, setInspectionDue] = useState(equipment?.inspection_due_on ?? '')
  const [note, setNote] = useState(equipment?.note ?? '')
  const confirm = useConfirmPopup()
  // 登録の送信の識別子（api/submit.ts の決まり。備品番号が空でも、押し直しで備品を二重に作らない）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = {
        code, name, category, location, status: equipment?.status === 'lent' ? 'lent' : status, manager_employee_id: manager,
        purchased_on: purchasedOn, inspection_due_on: inspectionDue, note, version: equipment?.version ?? 0,
      }
      return equipment
        ? api.put<{ message: string }>(`/api/equipment/${equipment.id}`, body)
        : createKey.run((key) => api.post<{ message: string }>('/api/equipment', { ...body, request_key: key }))
    },
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={equipment ? '備品を変更する' : '備品を登録する'} onClose={onClose} busy={save.isPending} wide
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={save.isPending || !name.trim()}
            onClick={async () => {
              // 登録済みの備品を変えるときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
              if (equipment && !(await confirm({
                title: 'この内容で備品を保存しますか？',
                message: (
                  <p>
                    備品「{equipment.name}」の変更（名前・置き場所・状態・点検の期限など）を保存します。
                    {status === 'retired' && equipment.status !== 'retired' && '状態を「廃棄済み」にすると、ふだんの一覧に出なくなり、貸し出し・点検の記録・点検のお知らせの対象から外れます。'}
                  </p>
                ),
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
      <div className="form-grid">
        <TextField label="名前" required value={name} onChange={setName} placeholder="例）プロジェクター" error={fe('name')} />
        <TextField label="備品コード" value={code} onChange={setCode} placeholder={equipment ? '' : '空なら自動で付けます'} error={fe('code')} />
        <TextField label="分類（任意）" value={category} onChange={setCategory} placeholder="例）電子機器・工具" error={fe('category')} />
      </div>
      <div className="form-grid">
        <TextField label="置き場所（任意）" value={location} onChange={setLocation} placeholder="例）会議室の棚" error={fe('location')} />
        {equipment?.status === 'lent' ? (
          <TextField label="状態" value="貸出中（返却の登録で変わります）" onChange={() => undefined} disabled />
        ) : (
          <SelectField label="状態" value={status} onChange={setStatus} options={EQUIPMENT_STATUSES} error={fe('status')} />
        )}
        <PersonSelect label="管理する人（任意）" value={manager} onChange={setManager} hint="点検の期限が近づくと、この人にも知らせます。" />
      </div>
      <div className="form-grid">
        <TextField label="買った日（任意）" type="date" value={purchasedOn} onChange={setPurchasedOn} error={fe('purchased_on')} />
        <TextField label="次の点検の期限（任意）" type="date" value={inspectionDue} onChange={setInspectionDue} error={fe('inspection_due_on')}
          hint="期限の 30 日前から（設定で変えられます）お知らせします。" />
      </div>
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} error={fe('note')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

function LendDialog({ equipment, canManage, onClose, onDone }: { equipment: Equipment; canManage: boolean; onClose: () => void; onDone: (message: string) => void }) {
  const [employee, setEmployee] = useState<number | null>(null)
  const [dueOn, setDueOn] = useState('')
  const [purpose, setPurpose] = useState('')
  // 貸出の送信の識別子（api/submit.ts の決まり。押し直しても貸出は 1 回だけ）
  const lendKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => lendKey.run((key) => api.post<{ message: string }>(`/api/equipment/${equipment.id}/lend`, {
      employee_id: employee ?? 0, lent_on: todayISO(), due_on: dueOn, purpose, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={`「${equipment.name}」を借りる`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : 'きょう借りたことを記録する'}
          </button>
        </>
      )}
    >
      {canManage && (
        <PersonSelect label="借りる人" value={employee} onChange={setEmployee} emptyLabel="（自分）" hint="ほかの人へ貸すときに選びます。" error={fe('employee_id')} />
      )}
      <TextField label="返す予定の日（任意）" type="date" value={dueOn} onChange={setDueOn} error={fe('due_on')} />
      <TextField label="使う目的（任意）" value={purpose} onChange={setPurpose} placeholder="例）〇〇社での説明会" error={fe('purpose')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

function ReturnDialog({ loan, onClose, onDone }: { loan: EquipmentLoan; onClose: () => void; onDone: (message: string) => void }) {
  const [returnedOn, setReturnedOn] = useState(todayISO())
  // 返却の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const returnKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => returnKey.run((key) =>
      api.post<{ message: string }>(`/api/equipment-loans/${loan.id}/return`, { returned_on: returnedOn, request_key: key })),
    onSuccess: (res) => onDone(res.message),
  })
  return (
    <Dialog
      title={`「${loan.equipment_name}」を返す`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !returnedOn} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : '返したことを記録する'}
          </button>
        </>
      )}
    >
      <p>{loan.employee_name} さんが {jpDate(loan.lent_on)} から借りています。</p>
      <TextField label="返した日" type="date" required value={returnedOn} onChange={setReturnedOn} error={fieldError(save.error, 'returned_on')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

function InspectDialog({ equipment, onClose, onDone }: { equipment: Equipment; onClose: () => void; onDone: (message: string) => void }) {
  const [date, setDate] = useState(todayISO())
  const [result, setResult] = useState('ok')
  const [next, setNext] = useState('')
  const [note, setNote] = useState('')
  // 点検の記録の送信の識別子（api/submit.ts の決まり。押し直しても記録は 1 件だけ）
  const inspectKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => inspectKey.run((key) => api.post<{ message: string }>(`/api/equipment/${equipment.id}/inspections`, {
      inspected_on: date, result, next_due_on: next, note, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={`「${equipment.name}」の点検を記録する`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !date} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : '記録する'}
          </button>
        </>
      )}
    >
      <div className="form-grid">
        <TextField label="点検した日" type="date" required value={date} onChange={setDate} error={fe('inspected_on')} />
        <SelectField label="結果" value={result} onChange={setResult} options={INSPECTION_RESULTS} error={fe('result')}
          hint="不具合があると「修理・点検中」になり、貸し出せなくなります。" />
        <TextField label="次の点検の期限（任意）" type="date" value={next} onChange={setNext} error={fe('next_due_on')} />
      </div>
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} error={fe('note')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

export function EquipmentDetailPage() {
  const { id = '' } = useParams()
  const saved = useSaveFeedback()
  const refresh = useEquipmentRefresh()
  const nav = useNavigateAfterSave()
  const detail = useQuery({ queryKey: ['equipment-item', id], queryFn: () => api.get<EquipmentDetail>(`/api/equipment/${id}`) })
  const [dialog, setDialog] = useState<'edit' | 'lend' | 'return' | 'inspect' | 'delete' | null>(null)
  const done = async (message: string) => {
    setDialog(null)
    saved.succeed(message)
    await refresh()
  }
  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { equipment: e, loans, inspections, can, self_employee_id: self } = detail.data
  const mineLoan = e.loan && self !== null && e.loan.employee_id === self

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/equipment">← 備品の一覧へ</Link></p>
          <h1>{e.name} <span className="text-sm text-weak mono">{e.code}</span></h1>
          <p className="page-description"><Badge tone={equipmentTone(e.status)}>{e.status_label}</Badge>{e.location && `　置き場所: ${e.location}`}</p>
        </div>
        <div className="spacer" />
        {can.lend && e.status === 'available' && <button type="button" className="btn btn-save" onClick={() => setDialog('lend')}>借りる・貸す</button>}
        {e.loan && (mineLoan || can.manage) && <button type="button" className="btn" onClick={() => setDialog('return')}>返す</button>}
        {can.manage && e.status !== 'retired' && <button type="button" className="btn" onClick={() => setDialog('inspect')}>点検を記録する</button>}
        {can.manage && <button type="button" className="btn" onClick={() => setDialog('edit')}>変更</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {e.inspection_level === 'overdue' && <Notice tone="danger" title="点検の期限を過ぎています">点検をして、「点検を記録する」から結果と次の期限を入れてください。</Notice>}
      {e.loan?.late && <Notice tone="warn" title="返す予定の日を過ぎています">{e.loan.employee_name} さんに返却を確かめてください。</Notice>}
      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>借りている人</th><td>{e.loan ? `${e.loan.employee_name}（${jpDate(e.loan.lent_on)} から${e.loan.due_on ? `・${jpDate(e.loan.due_on)} まで` : ''}）` : '—'}</td></tr>
            {e.loan?.purpose && <tr><th>使う目的</th><td>{e.loan.purpose}</td></tr>}
            <tr><th>分類</th><td>{e.category || '—'}</td></tr>
            <tr><th>管理する人</th><td>{e.manager_name || '—'}</td></tr>
            <tr><th>買った日</th><td>{e.purchased_on ? jpDate(e.purchased_on) : '—'}</td></tr>
            <tr><th>次の点検の期限</th><td><DueText date={e.inspection_due_on} level={e.inspection_level} /></td></tr>
            {e.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{e.note}</td></tr>}
          </tbody>
        </table>
      </div>
      <div className="card">
        <h2>貸出の記録</h2>
        {loans.length === 0 ? <p className="text-weak mb-0">まだありません。</p> : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>借りた人</th><th>借りた日</th><th>返す予定</th><th>返した日</th><th>目的</th></tr></thead>
              <tbody>
                {loans.map((l) => (
                  <tr key={l.id}>
                    <td>{l.employee_name}</td>
                    <td>{jpDate(l.lent_on)}</td>
                    <td>{l.due_on ? jpDate(l.due_on) : '—'}</td>
                    <td>{l.returned_on ? jpDate(l.returned_on) : <Badge tone="blue">貸出中</Badge>}{l.late && <> <Badge tone="red">遅れ</Badge></>}</td>
                    <td>{l.purpose}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      <div className="card">
        <h2>点検の記録</h2>
        {inspections.length === 0 ? <p className="text-weak mb-0">まだありません。</p> : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>点検した日</th><th>結果</th><th>次の期限</th><th>メモ</th><th>記録した人</th></tr></thead>
              <tbody>
                {inspections.map((x) => (
                  <tr key={x.id}>
                    <td>{jpDate(x.inspected_on)}</td>
                    <td><Badge tone={x.result === 'ok' ? 'green' : 'orange'}>{x.result_label}</Badge></td>
                    <td>{x.next_due_on ? jpDate(x.next_due_on) : '—'}</td>
                    <td>{x.note}</td>
                    <td>{x.created_by}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {can.manage && e.status !== 'lent' && (
        <p><button type="button" className="btn btn-outline-danger" onClick={() => setDialog('delete')}>この備品を削除する</button></p>
      )}
      {dialog === 'edit' && <EquipmentDialog equipment={e} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'lend' && <LendDialog equipment={e} canManage={can.manage} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'return' && e.loan && <ReturnDialog loan={e.loan} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'inspect' && <InspectDialog equipment={e} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'delete' && (
        <DeleteDialog
          kind="equipment" id={e.id} label={e.name} path={`/api/equipment/${e.id}`}
          note={<p className="text-sm text-weak">貸出と点検の記録は残ります。使わなくなっただけなら、状態を「廃棄済み」にする方法もあります。</p>}
          onCancel={() => setDialog(null)}
          onDeleted={(_res, message) => nav.go('/equipment', { saved: message })}
        />
      )}
    </>
  )
}
