/**
 * 会計ソフトへ渡す（利用者の依頼 §14）。
 *
 * 流れ: 対応表を決める → 仕訳の候補を作る → 内容を確かめて承認する → 書き出す。
 * 対応表に無い区分は「未設定」のままで、承認も書き出しもできません（勘定科目を勝手に決めません）。
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  AccountingMeta, AccountingPreview, JournalBuildResult, JournalEntry, MappingNeed, MappingOverview, MappingRow,
} from '../../api/integrations'
import { journalTodoText } from '../../api/integrations'
import { ErrorBox, Loading, Notice, formatYen } from '../../components/ui'

function monthRange(): { from: string; to: string } {
  const now = new Date()
  const first = new Date(now.getFullYear(), now.getMonth() - 1, 1)
  const last = new Date(now.getFullYear(), now.getMonth(), 0)
  const fmt = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
  return { from: fmt(first), to: fmt(last) }
}

/** 対応表の 1 行の入力。参考の案は、保存するまで使われません。 */
function emptyRow(need: MappingNeed): MappingRow {
  return {
    id: 0, source: need.source, source_label: need.source_label, detail: need.detail,
    detail_label: need.detail_label, label: '',
    debit_account: '', debit_sub: '', debit_tax: '',
    credit_account: '', credit_sub: '', credit_tax: '',
    department: '', partner: '', memo_rule: '', enabled: true, note: '', version: 0, configured: false,
  }
}

export function AccountingPage() {
  const queryClient = useQueryClient()
  const initial = monthRange()
  const [from, setFrom] = useState(initial.from)
  const [to, setTo] = useState(initial.to)
  const [editing, setEditing] = useState<MappingRow | null>(null)
  const [selected, setSelected] = useState<number[]>([])
  const [preview, setPreview] = useState<AccountingPreview | null>(null)
  const [built, setBuilt] = useState<JournalBuildResult | null>(null)

  const metaQuery = useQuery({
    queryKey: ['integration-accounting-meta'],
    queryFn: () => api.get<AccountingMeta>('/api/integrations/accounting/meta'),
  })
  const mapQuery = useQuery({
    queryKey: ['integration-accounting-mappings'],
    queryFn: () => api.get<MappingOverview>('/api/integrations/accounting/mappings'),
  })
  const journalsQuery = useQuery({
    queryKey: ['integration-journals', from, to],
    queryFn: () => api.get<{ entries: JournalEntry[] }>(`/api/integrations/journals${query({ from, to })}`),
  })

  const saveMapping = useMutation({
    mutationFn: (row: MappingRow) => api.post<MappingOverview>('/api/integrations/accounting/mappings', row),
    onSuccess: () => {
      setEditing(null)
      void queryClient.invalidateQueries({ queryKey: ['integration-accounting-mappings'] })
    },
  })
  const build = useMutation({
    mutationFn: () => api.post<JournalBuildResult>('/api/integrations/journals/build', { from, to }),
    onSuccess: (res) => {
      setBuilt(res)
      void queryClient.invalidateQueries({ queryKey: ['integration-journals'] })
      void queryClient.invalidateQueries({ queryKey: ['integration-accounting-mappings'] })
    },
  })
  const approve = useMutation({
    mutationFn: (ids: number[]) => api.post<{ approved: number; skipped: string[] }>(
      '/api/integrations/journals/approve', { ids }),
    onSuccess: () => {
      setSelected([])
      void queryClient.invalidateQueries({ queryKey: ['integration-journals'] })
    },
  })
  const check = useMutation({
    mutationFn: () => api.post<AccountingPreview>('/api/integrations/accounting/preview', { from, to }),
    onSuccess: (res) => setPreview(res),
  })

  if (metaQuery.isLoading || mapQuery.isLoading) return <Loading />
  if (metaQuery.error) return <ErrorBox error={metaQuery.error} />
  if (mapQuery.error) return <ErrorBox error={mapQuery.error} />

  const overview = mapQuery.data
  const entries = journalsQuery.data?.entries ?? []
  const approvable = entries.filter((e) => e.status === 'draft' && !e.unmapped && e.balanced)
  const href = `/api/integrations/accounting/export${query({ from, to })}`

  return (
    <>
      <div className="page-header">
        <div>
          <h1>会計ソフトへ渡す</h1>
          <p className="page-description">
            売上・入金・返還・経費から仕訳の候補を作り、内容を確かめて承認したものだけを書き出します。
          </p>
        </div>
      </div>

      <section className="card">
        <h2>1. 対応表</h2>
        <p className="hint">{overview?.notice}</p>
        {overview && overview.needs.length > 0 && (
          <Notice tone="warn" title="まだ決めていない区分があります">
            <p>この区分の仕訳は「未設定」のままで、承認も書き出しもできません。</p>
            <table className="data-table">
              <thead><tr><th>取引区分</th><th>細目</th><th>件数</th><th>参考の案</th><th /></tr></thead>
              <tbody>
                {overview.needs.map((n) => (
                  <tr key={`${n.source}-${n.detail}`}>
                    <td>{n.source_label}</td>
                    <td>{n.detail_label}</td>
                    <td>{n.count} 件</td>
                    <td>
                      借方 {n.suggestion.debit_account} / 貸方 {n.suggestion.credit_account}
                      {n.suggestion.credit_tax && <> / 税区分 {n.suggestion.credit_tax}</>}
                      <div className="hint">{n.suggestion.caution}</div>
                    </td>
                    <td>
                      <button
                        type="button"
                        className="btn"
                        onClick={() => setEditing({
                          ...emptyRow(n),
                          debit_account: n.suggestion.debit_account,
                          credit_account: n.suggestion.credit_account,
                          debit_tax: n.suggestion.debit_tax,
                          credit_tax: n.suggestion.credit_tax,
                          memo_rule: n.suggestion.memo_rule,
                        })}
                      >
                        決める
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Notice>
        )}

        {editing && (
          <div className="card-section">
            <h3>{editing.source_label} / {editing.detail_label}</h3>
            <div className="form-row">
              <label>借方 勘定科目<input value={editing.debit_account} onChange={(e) => setEditing({ ...editing, debit_account: e.target.value })} /></label>
              <label>借方 補助科目<input value={editing.debit_sub} onChange={(e) => setEditing({ ...editing, debit_sub: e.target.value })} /></label>
              <label>借方 税区分<input value={editing.debit_tax} onChange={(e) => setEditing({ ...editing, debit_tax: e.target.value })} /></label>
            </div>
            <div className="form-row">
              <label>貸方 勘定科目<input value={editing.credit_account} onChange={(e) => setEditing({ ...editing, credit_account: e.target.value })} /></label>
              <label>貸方 補助科目<input value={editing.credit_sub} onChange={(e) => setEditing({ ...editing, credit_sub: e.target.value })} /></label>
              <label>貸方 税区分<input value={editing.credit_tax} onChange={(e) => setEditing({ ...editing, credit_tax: e.target.value })} /></label>
            </div>
            <div className="form-row">
              <label>部門<input value={editing.department} onChange={(e) => setEditing({ ...editing, department: e.target.value })} /></label>
              <label>取引先<input value={editing.partner} onChange={(e) => setEditing({ ...editing, partner: e.target.value })} /></label>
              <label>
                摘要の規則
                <input value={editing.memo_rule} onChange={(e) => setEditing({ ...editing, memo_rule: e.target.value })} />
              </label>
            </div>
            <p className="hint">摘要には {'{取引先}'} {'{伝票番号}'} {'{日付}'} {'{件名}'} {'{品目}'} {'{区分}'} を差し込めます。</p>
            {saveMapping.error && <ErrorBox error={saveMapping.error} />}
            <div className="form-actions">
              <button type="button" className="btn btn-primary" onClick={() => saveMapping.mutate(editing)}>保存する</button>
              <button type="button" className="btn" onClick={() => setEditing(null)}>やめる</button>
            </div>
          </div>
        )}

        {overview && overview.rows.length > 0 && (
          <table className="data-table">
            <thead><tr><th>取引区分</th><th>細目</th><th>借方</th><th>貸方</th><th>税区分</th><th /></tr></thead>
            <tbody>
              {overview.rows.map((r) => (
                <tr key={r.id}>
                  <td>{r.source_label}</td>
                  <td>{r.detail_label}</td>
                  <td>{r.debit_account}{r.debit_sub && ` / ${r.debit_sub}`}</td>
                  <td>{r.credit_account}{r.credit_sub && ` / ${r.credit_sub}`}</td>
                  <td>{r.credit_tax || r.debit_tax || '—'}</td>
                  <td><button type="button" className="btn" onClick={() => setEditing(r)}>直す</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="card">
        <h2>2. 仕訳の候補を作る</h2>
        <div className="form-row">
          <label>期間（から）<input type="date" value={from} onChange={(e) => setFrom(e.target.value)} /></label>
          <label>期間（まで）<input type="date" value={to} onChange={(e) => setTo(e.target.value)} /></label>
          <button type="button" className="btn btn-primary" onClick={() => build.mutate()}>候補を作る</button>
        </div>
        {build.error && <ErrorBox error={build.error} />}
        {built && (
          <Notice tone="info" title={`新しい候補 ${built.created} 件・作り直し ${built.updated} 件`}>
            <ul>
              {built.messages.map((m) => <li key={m}>{m}</li>)}
            </ul>
          </Notice>
        )}
        <p className="hint">
          同じ売上・入金からは、候補を 1 つだけ作ります（二重計上を防ぐため）。
          取り消した請求書・入金には、取消の逆仕訳の候補を作ります。
        </p>
      </section>

      <section className="card">
        <h2>3. 内容を確かめて承認する</h2>
        {journalsQuery.isLoading && <Loading />}
        {journalsQuery.error && <ErrorBox error={journalsQuery.error} />}
        {entries.length === 0 && !journalsQuery.isLoading && <p className="hint">この期間の候補はありません。</p>}
        {entries.length > 0 && (
          <>
            <div className="form-row">
              <button
                type="button"
                className="btn"
                onClick={() => setSelected(approvable.map((e) => e.id))}
              >
                承認できるものを全部選ぶ（{approvable.length} 件）
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={selected.length === 0}
                onClick={() => approve.mutate(selected)}
              >
                選んだ {selected.length} 件を承認する
              </button>
            </div>
            {approve.error && <ErrorBox error={approve.error} />}
            {approve.data && approve.data.skipped.length > 0 && (
              <Notice tone="warn" title="承認できなかったもの">
                <ul>{approve.data.skipped.map((s) => <li key={s}>{s}</li>)}</ul>
              </Notice>
            )}
            <table className="data-table">
              <thead>
                <tr>
                  <th />
                  <th>日付</th><th>元</th><th>取引先</th><th>金額</th><th>借方 / 貸方</th><th>状態</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((e) => (
                  <tr key={e.id}>
                    <td>
                      <input
                        type="checkbox"
                        checked={selected.includes(e.id)}
                        disabled={e.status !== 'draft' || e.unmapped || !e.balanced}
                        onChange={(ev) => setSelected(ev.target.checked
                          ? [...selected, e.id]
                          : selected.filter((id) => id !== e.id))}
                      />
                    </td>
                    <td>{e.entry_date}</td>
                    <td>{e.source_label} {e.source_no}</td>
                    <td>{e.customer_name}</td>
                    <td>{formatYen(e.total)}</td>
                    <td>
                      {e.lines.map((l) => (
                        <div key={l.id}>
                          {l.side === 'debit' ? '借' : '貸'} {l.account || '（未設定）'}
                          {l.tax_category && ` / ${l.tax_category}`} {formatYen(l.amount)}
                        </div>
                      ))}
                    </td>
                    <td>
                      {e.status_label}
                      <div className="hint">{journalTodoText(e)}</div>
                      {e.remote_id && <div className="hint">相手側の番号: {e.remote_id}</div>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </section>

      <section className="card">
        <h2>4. 書き出す</h2>
        <div className="form-row">
          <button type="button" className="btn" onClick={() => check.mutate()}>書き出す内容を確かめる</button>
          {preview && preview.entry_count > 0 && preview.encode_problems.length === 0 && (
            <a className="btn btn-primary" href={href}>CSV で保存する</a>
          )}
        </div>
        {check.error && <ErrorBox error={check.error} />}
        {preview && (
          <>
            <dl className="summary-grid">
              <div><dt>仕訳</dt><dd>{preview.entry_count} 件（{preview.row_count} 行）</dd></div>
              <div><dt>借方の合計</dt><dd>{formatYen(preview.debit_total)}</dd></div>
              <div><dt>貸方の合計</dt><dd>{formatYen(preview.credit_total)}</dd></div>
              <div><dt>ひな型</dt><dd>{preview.template.name}</dd></div>
            </dl>
            {preview.warnings.map((wmsg) => (
              <Notice key={wmsg} tone="warn" title="確かめてください"><p>{wmsg}</p></Notice>
            ))}
            {preview.blocked.length > 0 && (
              <Notice tone="info" title={`入れられないもの（${preview.blocked.length} 件）`}>
                <ul>{preview.blocked.map((b) => <li key={b}>{b}</li>)}</ul>
              </Notice>
            )}
            {preview.rows.length > 0 && (
              <div style={{ overflowX: 'auto' }}>
                <table className="data-table">
                  <thead><tr>{preview.headers.map((h) => <th key={h}>{h}</th>)}</tr></thead>
                  <tbody>
                    {preview.rows.slice(0, 10).map((row, i) => (
                      <tr key={`row-${i}`}>{row.map((c, n) => <td key={`c-${n}`}>{c}</td>)}</tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </>
        )}
      </section>
    </>
  )
}
