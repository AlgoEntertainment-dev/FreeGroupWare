/**
 * 給与・会計ソフトとの連携（利用者の依頼 §13・§15）。
 *
 * - ID・パスワードは預かりません。相手のサービスの公式の認可（OAuth 2.0 + PKCE）だけを使います
 * - 相手からの戻りを親機で受けず、画面で受け取った認可コードを貼る形にしています
 *   （外向きの通信だけで、外から親機へは接続させません）
 * - 本物の接続はまだ確かめていないため、その案内をそのまま出します
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  Connection, EmployeeMap, ProviderDef, SendBatch, SendPreview,
} from '../../api/integrations'
import { periodText, sendItemText } from '../../api/integrations'
import { ErrorBox, Loading, Notice, StatusBadge } from '../../components/ui'

interface ConnectionsResponse {
  connections: Connection[]
  providers: ProviderDef[]
  notice: string
}

function defaultPeriod(): string {
  const now = new Date()
  const d = new Date(now.getFullYear(), now.getMonth() - 1, 1)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`
}

export function IntegrationConnectionsPage() {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<Partial<Connection> & { client_secret?: string } | null>(null)
  const [authState, setAuthState] = useState<{ id: number; url: string; state: string; notice: string } | null>(null)
  const [code, setCode] = useState('')
  const [mapping, setMapping] = useState<{ id: number; rows: EmployeeMap[] } | null>(null)
  const [sendFor, setSendFor] = useState<Connection | null>(null)
  const [period, setPeriod] = useState(defaultPeriod())
  const [preview, setPreview] = useState<SendPreview | null>(null)

  const listQuery = useQuery({
    queryKey: ['integration-connections'],
    queryFn: () => api.get<ConnectionsResponse>('/api/integrations/connections'),
  })
  const batchQuery = useQuery({
    queryKey: ['integration-batches'],
    queryFn: () => api.get<{ batches: SendBatch[] }>(`/api/integrations/batches${query({ limit: 20 })}`),
  })

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['integration-connections'] })
    void queryClient.invalidateQueries({ queryKey: ['integration-batches'] })
  }

  const save = useMutation({
    mutationFn: (c: Partial<Connection> & { client_secret?: string }) => (c.id
      ? api.put<Connection>(`/api/integrations/connections/${c.id}`, c)
      : api.post<Connection>('/api/integrations/connections', c)),
    onSuccess: () => { setForm(null); invalidate() },
  })
  const authorize = useMutation({
    mutationFn: (id: number) => api.post<{ url: string; state: string; notice: string }>(
      `/api/integrations/connections/${id}/authorize`),
    onSuccess: (res, id) => setAuthState({ id, ...res }),
  })
  const complete = useMutation({
    mutationFn: (v: { id: number; state: string; code: string }) => api.post<Connection>(
      `/api/integrations/connections/${v.id}/complete`, { state: v.state, code: v.code }),
    onSuccess: () => { setAuthState(null); setCode(''); invalidate() },
  })
  const disconnect = useMutation({
    mutationFn: (v: { id: number; reason: string }) => api.post<Connection>(
      `/api/integrations/connections/${v.id}/disconnect`, { reason: v.reason }),
    onSuccess: invalidate,
  })
  const loadMaps = useMutation({
    mutationFn: (id: number) => api.get<{ employees: EmployeeMap[] }>(
      `/api/integrations/connections/${id}/employees`),
    onSuccess: (res, id) => setMapping({ id, rows: res.employees }),
  })
  const saveMaps = useMutation({
    mutationFn: (v: { id: number; rows: EmployeeMap[] }) => api.put<{ employees: EmployeeMap[] }>(
      `/api/integrations/connections/${v.id}/employees`, { employees: v.rows }),
    onSuccess: () => setMapping(null),
  })
  const checkSend = useMutation({
    mutationFn: (v: { id: number; kind: string }) => api.post<SendPreview>('/api/integrations/send/preview', {
      connection_id: v.id, kind: v.kind, period,
    }),
    onSuccess: (res) => setPreview(res),
  })
  const send = useMutation({
    mutationFn: (v: { id: number; kind: string; key: string }) => api.post<SendBatch>('/api/integrations/send', {
      connection_id: v.id, kind: v.kind, period, idempotency_key: v.key,
    }),
    onSuccess: () => { setPreview(null); setSendFor(null); invalidate() },
  })
  const retry = useMutation({
    mutationFn: (id: number) => api.post<SendBatch>(`/api/integrations/batches/${id}/retry`),
    onSuccess: invalidate,
  })

  if (listQuery.isLoading) return <Loading />
  if (listQuery.error) return <ErrorBox error={listQuery.error} />
  const data = listQuery.data

  return (
    <>
      <div className="page-header">
        <div>
          <h1>給与・会計ソフトとの連携</h1>
          <p className="page-description">
            相手のサービスの公式の認可でつなぎ、締めた勤怠と承認した仕訳を送ります。
          </p>
        </div>
      </div>

      <Notice tone="warn" title="連携の準備（本物の接続は未確認）">
        <p>{data?.notice}</p>
      </Notice>

      <section className="card">
        <h2>つなぎ先</h2>
        <table className="data-table">
          <thead>
            <tr><th>サービス</th><th>種類</th><th>状態</th><th>トークン</th><th /></tr>
          </thead>
          <tbody>
            {data?.providers.map((p) => {
              const c = data.connections.find((x) => x.provider === p.code)
              return (
                <tr key={p.code}>
                  <td>
                    {p.name}
                    {p.docs_url && (
                      <div className="hint">
                        <a href={p.docs_url} target="_blank" rel="noreferrer noopener">相手の説明ページ</a>
                      </div>
                    )}
                  </td>
                  <td>{p.kind === 'payroll' ? '給与' : p.kind === 'accounting' ? '会計' : '給与・会計'}</td>
                  <td>
                    {c ? <StatusBadge status={c.status} label={c.status_label} /> : p.status}
                    {c?.last_error && <div className="hint">{c.last_error}</div>}
                    {p.notes.map((n) => <div key={n} className="hint">{n}</div>)}
                  </td>
                  <td>
                    {c?.has_access_token
                      ? (c.access_token_expired ? '期限切れ（送るときに取り直します）' : `期限 ${c.access_expires_at}`)
                      : '—'}
                    {p.token_life && <div className="hint">{p.token_life}</div>}
                  </td>
                  <td>
                    {!p.available && <span className="hint">つなげません</span>}
                    {p.available && (
                      <div className="form-row">
                        <button
                          type="button"
                          className="btn"
                          onClick={() => setForm(c ? { ...c } : { provider: p.code, name: p.name })}
                        >
                          {c ? '設定を直す' : '設定する'}
                        </button>
                        {c && c.client_id !== '' && (
                          <button type="button" className="btn" onClick={() => authorize.mutate(c.id)}>
                            連携を始める
                          </button>
                        )}
                        {c?.has_access_token && (
                          <>
                            <button type="button" className="btn" onClick={() => loadMaps.mutate(c.id)}>
                              社員コードの対応
                            </button>
                            <button type="button" className="btn" onClick={() => { setSendFor(c); setPreview(null) }}>
                              送る
                            </button>
                            <button
                              type="button"
                              className="btn btn-danger"
                              onClick={() => {
                                const reason = window.prompt('連携を解除する理由を入れてください（記録に残します）')
                                if (reason) disconnect.mutate({ id: c.id, reason })
                              }}
                            >
                              連携を解除
                            </button>
                          </>
                        )}
                      </div>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
        {save.error && <ErrorBox error={save.error} />}
        {authorize.error && <ErrorBox error={authorize.error} />}
        {disconnect.error && <ErrorBox error={disconnect.error} />}
      </section>

      {form && (
        <section className="card">
          <h2>連携の設定</h2>
          <p className="hint">
            相手のサービスの開発者向けの画面で作ったアプリの値を入れてください。
            シークレットは、この PC の中だけで開ける形にして保存します（画面には出しません）。
          </p>
          <div className="form-row">
            <label>クライアント ID<input value={form.client_id ?? ''} onChange={(e) => setForm({ ...form, client_id: e.target.value })} /></label>
            <label>
              クライアントシークレット
              <input
                type="password"
                value={form.client_secret ?? ''}
                placeholder={form.has_client_secret ? '（保存済み。変えるときだけ入れてください）' : ''}
                onChange={(e) => setForm({ ...form, client_secret: e.target.value })}
              />
            </label>
            <label>リダイレクト URI<input value={form.redirect_uri ?? ''} onChange={(e) => setForm({ ...form, redirect_uri: e.target.value })} /></label>
          </div>
          <div className="form-row">
            <label>認可の入口<input value={form.auth_base ?? ''} onChange={(e) => setForm({ ...form, auth_base: e.target.value })} /></label>
            <label>API の入口<input value={form.api_base ?? ''} onChange={(e) => setForm({ ...form, api_base: e.target.value })} /></label>
            <label>権限（scope）<input value={form.scopes ?? ''} onChange={(e) => setForm({ ...form, scopes: e.target.value })} /></label>
          </div>
          <div className="form-actions">
            <button type="button" className="btn btn-primary" onClick={() => save.mutate(form)}>保存する</button>
            <button type="button" className="btn" onClick={() => setForm(null)}>やめる</button>
          </div>
        </section>
      )}

      {authState && (
        <section className="card">
          <h2>連携を始める</h2>
          <p>{authState.notice}</p>
          <p>
            <a href={authState.url} target="_blank" rel="noreferrer noopener">相手のサービスの許可の画面を開く</a>
          </p>
          <div className="form-row">
            <label>認可コード<input value={code} onChange={(e) => setCode(e.target.value)} /></label>
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => complete.mutate({ id: authState.id, state: authState.state, code })}
            >
              つなぐ
            </button>
            <button type="button" className="btn" onClick={() => setAuthState(null)}>やめる</button>
          </div>
          {complete.error && <ErrorBox error={complete.error} />}
        </section>
      )}

      {mapping && (
        <section className="card">
          <h2>社員コードの対応</h2>
          <p className="hint">相手のサービスの従業員 ID を入れてください。入れていない人は送りません。</p>
          <table className="data-table">
            <thead><tr><th>社員コード</th><th>氏名</th><th>部署</th><th>相手側の従業員 ID</th></tr></thead>
            <tbody>
              {mapping.rows.map((m, i) => (
                <tr key={m.employee_id}>
                  <td>{m.employee_no}</td><td>{m.name}</td><td>{m.department}</td>
                  <td>
                    <input
                      value={m.remote_id}
                      onChange={(e) => setMapping({
                        ...mapping,
                        rows: mapping.rows.map((r, n) => (n === i ? { ...r, remote_id: e.target.value } : r)),
                      })}
                    />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {saveMaps.error && <ErrorBox error={saveMaps.error} />}
          <div className="form-actions">
            <button type="button" className="btn btn-primary" onClick={() => saveMaps.mutate(mapping)}>保存する</button>
            <button type="button" className="btn" onClick={() => setMapping(null)}>やめる</button>
          </div>
        </section>
      )}

      {sendFor && (
        <section className="card">
          <h2>{sendFor.provider_name} へ送る</h2>
          <div className="form-row">
            {sendFor.kind === 'payroll' && (
              <label>対象年月<input type="month" value={period} onChange={(e) => setPeriod(e.target.value)} /></label>
            )}
            <button
              type="button"
              className="btn"
              onClick={() => checkSend.mutate({ id: sendFor.id, kind: sendFor.kind === 'payroll' ? 'payroll' : 'journal' })}
            >
              送る内容を確かめる
            </button>
            <button type="button" className="btn" onClick={() => { setSendFor(null); setPreview(null) }}>やめる</button>
          </div>
          {checkSend.error && <ErrorBox error={checkSend.error} />}
          {preview && (
            <>
              <p>送れるもの {preview.sendable} 件 / 送れないもの {preview.blocked} 件</p>
              {preview.warnings.map((wmsg) => (
                <Notice key={wmsg} tone="warn" title="確かめてください"><p>{wmsg}</p></Notice>
              ))}
              <table className="data-table">
                <thead><tr><th>対象</th><th>中身</th><th>送れるか</th></tr></thead>
                <tbody>
                  {preview.rows.map((r) => (
                    <tr key={`${r.target_kind}-${r.target_id}`}>
                      <td>{r.label}</td>
                      <td>{r.detail}</td>
                      <td>{r.sendable ? '送ります' : r.reason}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {send.error && <ErrorBox error={send.error} />}
              <div className="form-actions">
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={preview.sendable === 0}
                  onClick={() => send.mutate({
                    id: sendFor.id,
                    kind: sendFor.kind === 'payroll' ? 'payroll' : 'journal',
                    key: preview.idempotency_key,
                  })}
                >
                  {preview.sendable} 件を送る
                </button>
              </div>
            </>
          )}
        </section>
      )}

      <section className="card">
        <h2>送信の履歴</h2>
        {batchQuery.data?.batches.length === 0 && <p className="hint">まだ送っていません。</p>}
        {batchQuery.data?.batches.map((b) => (
          <div key={b.id} className="card-section">
            <h3>
              {b.provider_name}・{b.kind === 'payroll' ? '勤怠' : '仕訳'}
              {b.period && <> （{periodText(b.period)}）</>}
              {' '}
              <StatusBadge status={b.status} label={b.status_label} />
              {b.mock && <> （模擬のサーバーへ送りました）</>}
            </h3>
            <p className="hint">{b.created_at}・{b.created_by}・{b.message}</p>
            <ul className="plain-list">
              {b.items.map((it) => (
                <li key={it.id}>{it.label}: {sendItemText(it)}</li>
              ))}
            </ul>
            {b.items.some((it) => it.retryable && it.status === 'failed') && (
              <button type="button" className="btn" onClick={() => retry.mutate(b.id)}>送り直す</button>
            )}
          </div>
        ))}
        {retry.error && <ErrorBox error={retry.error} />}
      </section>
    </>
  )
}
