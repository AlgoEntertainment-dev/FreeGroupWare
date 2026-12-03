/**
 * 仕入先（買う側の取引先）。2026-09-25 の持ち主の指示。
 *
 * **売る側の「取引先」とは別に持つ。**持つ項目が違う（締日・支払条件・支払方法）ため。
 * 同じ会社が販売先も兼ねるときは結び付けて行き来できるが、**情報は同期しない**
 * （締日も支払条件も、売る側と買う側で別々に決まるため）。
 */
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  PAYMENT_METHODS, SUPPLIER_TYPES, emptySupplier, purchaseApi,
} from '../../api/purchase'
import type { Supplier, SupplierContact, SupplierInput } from '../../api/purchase'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'

const DAY_HINT = '31 を入れると「月末」になります。'

const MONTH_WORDS = ['当月', '翌月', '翌々月']

function payTerms(s: Supplier): string {
  const close = s.closing_day >= 31 ? '月末' : `${s.closing_day} 日`
  const pay = s.payment_day >= 31 ? '月末' : `${s.payment_day} 日`
  const month = MONTH_WORDS[s.payment_month_offset] ?? `${s.payment_month_offset} か月後の`
  return `${close}締め・${month}${pay}払い`
}

/* ------------------------------------------------------------ 一覧 */

export function SuppliersPage() {
  const [keyword, setKeyword] = useState('')
  const [activeOnly, setActiveOnly] = useState(true)
  const { data, isLoading, error } = useQuery({
    queryKey: ['suppliers', { keyword, activeOnly }],
    queryFn: () => purchaseApi.listSuppliers({ q: keyword || undefined, active: activeOnly ? '1' : undefined }),
  })
  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>仕入先</h1>
        <Link className="btn btn-primary" to="/suppliers/new">仕入先を登録する</Link>
      </header>

      <p className="text-sm text-weak">
        買う相手（仕入先）です。売る相手は「取引先」の画面で管理します。
        同じ会社が両方にあたるときは、この画面で「販売先」を選んで結び付けられます
        （<strong>締日や支払条件は、売る側とは別に持ちます</strong>）。
      </p>

      <div className="filters">
        <TextField label="名前・番号でさがす" value={keyword} onChange={setKeyword} />
        <label className="check">
          <input type="checkbox" checked={activeOnly} onChange={(e) => setActiveOnly(e.target.checked)} />
          取引している仕入先だけ
        </label>
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState
          title="仕入先がありません"
          hint="発注や仕入を入れるには、先に仕入先を登録します。"
          action={<Link className="btn btn-primary" to="/suppliers/new">仕入先を登録する</Link>}
        />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>番号</th><th>名前</th><th>支払条件</th><th>電話</th><th>担当</th><th>販売先</th><th></th>
              </tr>
            </thead>
            <tbody>
              {items.map((s) => (
                <tr key={s.id}>
                  <td className="nowrap">{s.code}</td>
                  <td>
                    <Link to={`/suppliers/${s.id}`}>{s.name}</Link>
                    {!s.is_active && <> <Badge tone="gray">取引しない</Badge></>}
                    {s.name_kana && <div className="text-sm text-weak">{s.name_kana}</div>}
                  </td>
                  <td className="nowrap">{payTerms(s)}</td>
                  <td className="nowrap">{s.phone}</td>
                  <td className="nowrap">{s.staff_name}</td>
                  <td>{s.customer_name && <Badge tone="blue">{s.customer_name}</Badge>}</td>
                  <td className="nowrap"><Link className="btn btn-sm" to={`/suppliers/${s.id}/edit`}>直す</Link></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function SupplierDetailPage() {
  const { id } = useParams()
  const supplierID = Number(id)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [deleteError, setDeleteError] = useState<unknown>(null)
  const { data, isLoading, error } = useQuery({
    queryKey: ['supplier', supplierID],
    queryFn: () => purchaseApi.getSupplier(supplierID),
    enabled: Number.isFinite(supplierID),
  })
  const del = useMutation({
    mutationFn: () => purchaseApi.deleteSupplier(supplierID),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
      navigate('/suppliers')
    },
    onError: setDeleteError,
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const s = data?.supplier
  if (!s) return null
  const addr = [s.postal_code ? `〒${s.postal_code}` : '', s.address1, s.address2].filter(Boolean).join(' ')

  return (
    <div className="page">
      <header className="page-head">
        <h1>{s.name}</h1>
        <div className="head-actions">
          <Link className="btn" to={`/purchase-orders/new?supplier=${s.id}`}>この仕入先へ発注する</Link>
          <Link className="btn btn-primary" to={`/suppliers/${s.id}/edit`}>直す</Link>
        </div>
      </header>

      <ErrorBox error={deleteError} />
      {!s.is_active && (
        <Notice tone="warn" title="この仕入先とは取引しない設定です">
          <p className="mb-0">新しい発注の相手には出てきません。これまでの記録は残ります。</p>
        </Notice>
      )}
      {s.customer_name && (
        <Notice tone="info" title={`この仕入先は、販売先「${s.customer_name}」と同じ会社です`}>
          <p className="mb-0">
            <Link to={`/customers/${s.customer_id}`}>販売先の画面を開く</Link>
            　※ 締日・支払条件は<strong>売る側とは別に持っています</strong>。片方を直しても、もう片方は変わりません。
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>基本の情報</h2>
        <table className="kv">
          <tbody>
            <tr><th>番号</th><td>{s.code}</td></tr>
            <tr><th>名前</th><td>{s.name}{s.name_kana && <span className="text-sm text-weak">（{s.name_kana}）</span>}</td></tr>
            <tr><th>区分</th><td>{SUPPLIER_TYPES.find((t) => t.value === s.supplier_type)?.label ?? s.supplier_type}</td></tr>
            <tr><th>住所</th><td>{addr || <span className="text-weak">（未入力）</span>}</td></tr>
            <tr><th>電話 / FAX</th><td>{s.phone || '—'} / {s.fax || '—'}</td></tr>
            <tr><th>メール</th><td>{s.email || '—'}</td></tr>
            <tr><th>先方の部署</th><td>{s.contact_department || '—'}</td></tr>
            <tr><th>自社の担当者</th><td>{s.staff_name || '—'}</td></tr>
            <tr><th>登録番号</th><td>{s.reg_no || <span className="text-weak">（適格請求書発行事業者の登録番号は未入力）</span>}</td></tr>
            {s.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{s.note}</td></tr>}
          </tbody>
        </table>
      </div>

      <div className="card">
        <h2>支払の条件</h2>
        <p className="text-lg">{payTerms(s)}</p>
        <p className="text-sm text-weak">
          仕入を計上すると、この条件から<strong>支払予定日</strong>を決めます。
          ここは<strong>記録のための条件</strong>で、振込や口座引落しを自動では行いません。
        </p>
        <table className="kv">
          <tbody>
            <tr><th>支払方法</th><td>{PAYMENT_METHODS.find((m) => m.value === s.payment_method)?.label ?? s.payment_method}</td></tr>
          </tbody>
        </table>
      </div>

      {(s.contacts ?? []).length > 0 && (
        <div className="card">
          <h2>先方の担当者</h2>
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>名前</th><th>部署・役職</th><th>電話</th><th>メール</th></tr></thead>
              <tbody>
                {(s.contacts ?? []).map((c) => (
                  <tr key={c.id}>
                    <td>{c.name}{c.is_primary && <> <Badge tone="blue">主担当</Badge></>}</td>
                    <td>{[c.department, c.title].filter(Boolean).join('　')}</td>
                    <td className="nowrap">{c.phone}</td>
                    <td>{c.email}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      <div className="card">
        <h2>この仕入先を消す</h2>
        <p className="text-sm text-weak">
          発注や仕入のある仕入先は消せません。これから使わないだけなら、
          「直す」から<strong>「この仕入先と取引する」のチェックを外して</strong>ください。記録は残ります。
        </p>
        <button type="button" className="btn btn-danger" disabled={del.isPending} onClick={() => del.mutate()}>
          消す
        </button>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 登録・変更 */

export function SupplierEditPage() {
  const { id } = useParams()
  const supplierID = id && id !== 'new' ? Number(id) : 0
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [form, setForm] = useState<SupplierInput>(emptySupplier())
  const [contacts, setContacts] = useState<Partial<SupplierContact>[]>([])
  const [loaded, setLoaded] = useState(supplierID === 0)
  const [saveError, setSaveError] = useState<unknown>(null)

  const { isLoading, error } = useQuery({
    queryKey: ['supplier', supplierID],
    queryFn: async () => {
      const res = await purchaseApi.getSupplier(supplierID)
      const s = res.supplier
      setForm({
        name: s.name, name_kana: s.name_kana, supplier_type: s.supplier_type,
        postal_code: s.postal_code, address1: s.address1, address2: s.address2,
        phone: s.phone, fax: s.fax, email: s.email, contact_department: s.contact_department,
        staff_employee_id: s.staff_employee_id,
        closing_day: s.closing_day, payment_month_offset: s.payment_month_offset,
        payment_day: s.payment_day, payment_method: s.payment_method, reg_no: s.reg_no,
        customer_id: s.customer_id, note: s.note, is_active: s.is_active, contacts: [],
      })
      setContacts(s.contacts ?? [])
      setLoaded(true)
      return res
    },
    enabled: supplierID > 0,
  })

  const save = useMutation({
    mutationFn: () => {
      const body = { ...form, contacts }
      return supplierID > 0 ? purchaseApi.updateSupplier(supplierID, body) : purchaseApi.createSupplier(body)
    },
    onSuccess: (res) => {
      setSaveError(null)
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
      void qc.invalidateQueries({ queryKey: ['supplier'] })
      feedback.succeed('保存しました。')
      navigate(`/suppliers/${res.supplier.id}`)
    },
    onError: setSaveError,
  })

  const set = <K extends keyof SupplierInput>(key: K, value: SupplierInput[K]) =>
    setForm((f) => ({ ...f, [key]: value }))

  if (supplierID > 0 && isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  if (!loaded) return <Loading />

  return (
    <div className="page">
      <header className="page-head">
        <h1>{supplierID > 0 ? '仕入先を直す' : '仕入先を登録する'}</h1>
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={saveError} />

      <form onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <div className="card">
          <h2>基本の情報</h2>
          <div className="form-grid">
            <TextField label="名前" required value={form.name} onChange={(v) => set('name', v)}
              error={fieldError(saveError, 'name')} />
            <TextField label="ふりがな" value={form.name_kana} onChange={(v) => set('name_kana', v)} />
            <SelectField label="区分" value={form.supplier_type} options={SUPPLIER_TYPES}
              onChange={(v) => set('supplier_type', v)} />
            <TextField label="郵便番号" value={form.postal_code} onChange={(v) => set('postal_code', v)} />
            <TextField label="住所" value={form.address1} onChange={(v) => set('address1', v)} />
            <TextField label="建物・部屋番号など" value={form.address2} onChange={(v) => set('address2', v)} />
            <TextField label="電話" value={form.phone} onChange={(v) => set('phone', v)} />
            <TextField label="FAX" value={form.fax} onChange={(v) => set('fax', v)} />
            <TextField label="メール" value={form.email} onChange={(v) => set('email', v)} />
            <TextField label="先方の部署" value={form.contact_department}
              onChange={(v) => set('contact_department', v)} />
            <TextField
              label="登録番号" value={form.reg_no} onChange={(v) => set('reg_no', v)}
              hint="適格請求書発行事業者の登録番号（T と数字 13 桁）。分からなければ空のままで構いません。"
              error={fieldError(saveError, 'reg_no')}
            />
          </div>
          <label className="check">
            <input type="checkbox" checked={form.is_active} onChange={(e) => set('is_active', e.target.checked)} />
            この仕入先と取引する（外すと、新しい発注の相手に出てこなくなります。記録は残ります）
          </label>
        </div>

        <div className="card">
          <h2>支払の条件</h2>
          <p className="text-sm text-weak">
            仕入を計上したとき、この条件から支払予定日を決めます。{DAY_HINT}
            <strong>振込や口座引落しは行いません。</strong>
          </p>
          <div className="form-grid">
            <TextField
              label="締日" type="number" value={String(form.closing_day)}
              onChange={(v) => set('closing_day', Number(v) || 0)}
              error={fieldError(saveError, 'closing_day')} hint={DAY_HINT}
            />
            <SelectField
              label="支払月" value={String(form.payment_month_offset)}
              options={[
                { value: '0', label: '当月' }, { value: '1', label: '翌月' },
                { value: '2', label: '翌々月' }, { value: '3', label: '3 か月後' },
              ]}
              onChange={(v) => set('payment_month_offset', Number(v))}
              error={fieldError(saveError, 'payment_month_offset')}
            />
            <TextField
              label="支払日" type="number" value={String(form.payment_day)}
              onChange={(v) => set('payment_day', Number(v) || 0)}
              error={fieldError(saveError, 'payment_day')} hint={DAY_HINT}
            />
            <SelectField label="支払方法" value={form.payment_method} options={PAYMENT_METHODS}
              onChange={(v) => set('payment_method', v)} />
          </div>
        </div>

        <div className="card">
          <h2>先方の担当者</h2>
          {contacts.map((c, i) => (
            <div className="form-grid" key={i}>
              <TextField label="名前" value={c.name ?? ''}
                onChange={(v) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, name: v } : x)))} />
              <TextField label="部署" value={c.department ?? ''}
                onChange={(v) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, department: v } : x)))} />
              <TextField label="役職" value={c.title ?? ''}
                onChange={(v) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, title: v } : x)))} />
              <TextField label="電話" value={c.phone ?? ''}
                onChange={(v) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, phone: v } : x)))} />
              <TextField label="メール" value={c.email ?? ''}
                onChange={(v) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, email: v } : x)))} />
              <div>
                <label className="check">
                  <input
                    type="checkbox" checked={Boolean(c.is_primary)}
                    onChange={(e) => setContacts((cs) => cs.map((x, j) => (i === j ? { ...x, is_primary: e.target.checked } : x)))}
                  />
                  主担当
                </label>
                <button type="button" className="btn btn-sm"
                  onClick={() => setContacts((cs) => cs.filter((_, j) => j !== i))}>
                  この行を消す
                </button>
              </div>
            </div>
          ))}
          <button type="button" className="btn" onClick={() => setContacts((cs) => [...cs, { name: '' }])}>
            担当者を足す
          </button>
        </div>

        <div className="card">
          <TextAreaField label="メモ" value={form.note} onChange={(v) => set('note', v)} rows={3} />
        </div>

        <div className="form-actions">
          <SaveButton busy={save.isPending}>保存する</SaveButton>
          <Link className="btn" to={supplierID > 0 ? `/suppliers/${supplierID}` : '/suppliers'}>やめる</Link>
        </div>
      </form>
    </div>
  )
}
