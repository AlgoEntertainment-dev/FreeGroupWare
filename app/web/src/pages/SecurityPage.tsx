/**
 * ログインの安全。
 *
 * - ログインの失敗の記録（ログインID ごと・接続元ごとのまとめと、ロックを解いた記録）
 * - 前の版から引き継いだ「ユーザーの管理」の範囲のうち、確かめ待ちのものを決め直す
 *
 * 出るのは、自分が「ユーザーの管理」を任されている範囲の人の分だけ。
 * 接続元ごとのまとめと、登録の無いログインID への試みは、全社を任された人にだけ出す。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import type { ManageKind, ManageScope, NamedRef } from '../api/access'
import { Badge, ErrorBox, Loading, Notice } from '../components/ui'

interface AccountFailure {
  login_id: string
  user_id: number | null
  display_name?: string
  count: number
  sources: number
  first_at: string
  last_at: string
  locked: boolean
  known: boolean
}

interface SourceFailure {
  source_net: string
  count: number
  accounts: number
  first_at: string
  last_at: string
}

interface UnlockRow {
  id: number
  login_id: string
  actor_login_id: string
  reason: string
  reason_label: string
  cleared: number
  unlocked_at: string
}

interface LoginFailures {
  days: number
  since: string
  accounts: AccountFailure[]
  sources?: SourceFailure[]
  unlocks: UnlockRow[]
  whole_company: boolean
  policy: { max_failures: number; lockout_minutes: number; per_source_rate: number; rate_window_sec: number }
  retention_days: number
  unlock_retention_days: number
  max_rows: number
  rows?: number
  source_note: string
}

interface PendingItem {
  user_id: number
  login_id: string
  display_name: string
  scope: ManageScope
}

interface PendingList {
  items: PendingItem[]
  total: number
  options?: { kinds: { value: ManageKind; label: string }[]; departments: NamedRef[]; note: string }
}

export function SecurityPage() {
  const [days, setDays] = useState(30)
  const failures = useQuery({
    queryKey: ['login-failures', days],
    queryFn: () => api.get<LoginFailures>(`/api/security/login-failures?days=${days}`),
  })
  const pending = useQuery({
    queryKey: ['manage-scope-pending'],
    queryFn: () => api.get<PendingList>('/api/users/manage-scope/pending'),
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>ログインの安全</h1>
          <p className="page-description">
            ログインの失敗の記録と、ロックの解除の記録です。あなたが「ユーザーの管理」を任されている範囲の人の分だけが出ます。
          </p>
        </div>
      </div>

      {pending.data && pending.data.total > 0 && (
        <PendingScopes list={pending.data} />
      )}

      <div className="card">
        <h2>ログインの失敗</h2>
        <ErrorBox error={failures.error} />
        {failures.isLoading ? <Loading /> : failures.data && (
          <>
            <p className="text-sm text-weak">
              {failures.data.policy.max_failures} 回続けて失敗すると、そのログインID を {failures.data.policy.lockout_minutes} 分ロックします
              （接続元ではロックしません）。短い時間に {failures.data.policy.per_source_rate} 回を超える失敗があった接続元は、少しのあいだ断ります。
              記録は {failures.data.retention_days} 日で片付けます。{failures.data.source_note}
            </p>
            <label className="text-sm">
              集計する期間{' '}
              <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
                <option value={1}>1 日</option>
                <option value={7}>7 日</option>
                <option value={30}>30 日</option>
                <option value={90}>90 日</option>
              </select>
            </label>
            <div className="table-wrap">
              <table className="data cards">
                <thead>
                  <tr>
                    <th scope="col">ログインID</th>
                    <th scope="col">回数</th>
                    <th scope="col">接続元の数</th>
                    <th scope="col">はじめ</th>
                    <th scope="col">最後</th>
                    <th scope="col">状態</th>
                  </tr>
                </thead>
                <tbody>
                  {failures.data.accounts.length === 0 && (
                    <tr><td colSpan={6} className="text-weak">この期間に、ログインの失敗はありません。</td></tr>
                  )}
                  {failures.data.accounts.map((a) => (
                    <tr key={a.login_id}>
                      <th scope="row" data-label="ログインID" className="cell-main">
                        {a.known ? <>{a.display_name}<span className="text-weak">（{a.login_id}）</span></> : (
                          <>{a.login_id} <Badge tone="gray">登録の無いログインID</Badge></>
                        )}
                      </th>
                      <td data-label="回数">{a.count}</td>
                      <td data-label="接続元の数" className="cell-more">{a.sources}</td>
                      <td data-label="はじめ" className="cell-more">{a.first_at}</td>
                      <td data-label="最後">{a.last_at}</td>
                      <td data-label="状態">
                        {a.locked ? <Badge tone="red">ロック中</Badge> : <span className="text-weak">—</span>}
                        {a.locked && a.user_id && (
                          <> <Link to="/settings/users" className="btn btn-sm">ユーザーの画面で解除</Link></>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
      </div>

      {failures.data?.whole_company && (
        <div className="card">
          <h2>接続元ごとの失敗</h2>
          <p className="text-sm text-weak">
            接続元は丸めた形（IPv4 は /24・IPv6 は /48）で数えます。だれの端末かまでは分かりません。
            {typeof failures.data.rows === 'number' && (
              <>　記録の量: {failures.data.rows} 件 / 上限 {failures.data.max_rows} 件（上限を超えると古いものから捨てます）</>
            )}
          </p>
          <div className="table-wrap">
            <table className="data cards">
              <thead>
                <tr>
                  <th scope="col">接続元</th>
                  <th scope="col">回数</th>
                  <th scope="col">ログインIDの数</th>
                  <th scope="col">最後</th>
                </tr>
              </thead>
              <tbody>
                {(failures.data.sources ?? []).length === 0 && (
                  <tr><td colSpan={4} className="text-weak">この期間に、ログインの失敗はありません。</td></tr>
                )}
                {(failures.data.sources ?? []).map((s) => (
                  <tr key={s.source_net}>
                    <th scope="row" data-label="接続元" className="cell-main mono">{s.source_net}</th>
                    <td data-label="回数">{s.count}</td>
                    <td data-label="ログインIDの数">{s.accounts}</td>
                    <td data-label="最後" className="cell-more">{s.last_at}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      <div className="card">
        <h2>ロックの解除の記録</h2>
        <p className="text-sm text-weak">
          だれが・だれのロックを解いたかの記録です（{failures.data?.unlock_retention_days ?? 365} 日で片付けます）。
        </p>
        <div className="table-wrap">
          <table className="data cards">
            <thead>
              <tr>
                <th scope="col">いつ</th>
                <th scope="col">だれの</th>
                <th scope="col">だれが</th>
                <th scope="col">きっかけ</th>
                <th scope="col">消した失敗</th>
              </tr>
            </thead>
            <tbody>
              {(failures.data?.unlocks ?? []).length === 0 && (
                <tr><td colSpan={5} className="text-weak">ロックを解いた記録はありません。</td></tr>
              )}
              {(failures.data?.unlocks ?? []).map((u) => (
                <tr key={u.id}>
                  <th scope="row" data-label="いつ" className="cell-main">{u.unlocked_at}</th>
                  <td data-label="だれの">{u.login_id}</td>
                  <td data-label="だれが">{u.actor_login_id || '—'}</td>
                  <td data-label="きっかけ">{u.reason_label}</td>
                  <td data-label="消した失敗" className="cell-more">{u.cleared}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </>
  )
}

/** 前の版から引き継いだ「ユーザーの管理」の範囲のうち、確かめ待ちのもの。 */
function PendingScopes({ list }: { list: PendingList }) {
  return (
    <Notice tone="warn">
      <p>
        <strong>確かめてください:</strong> 「ユーザーの管理」を個別に任せている {list.total} 人の範囲を、
        前の版から仮に引き継ぎました。いまは、いちばん狭い範囲（これまで実際に操作していた相手だけ）で動いています。
      </p>
      {list.items.map((it) => (
        <PendingRow key={it.user_id} item={it} options={list.options} />
      ))}
    </Notice>
  )
}

function PendingRow({ item, options }: { item: PendingItem; options?: PendingList['options'] }) {
  const queryClient = useQueryClient()
  const [kind, setKind] = useState<ManageKind>(item.scope.kind)
  const [depts, setDepts] = useState<number[]>(item.scope.department_ids ?? [])
  const [userIDs] = useState<number[]>(item.scope.user_ids ?? [])
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>(`/api/users/${item.user_id}/manage-scope`, {
      kind, department_ids: depts, user_ids: userIDs,
    }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['manage-scope-pending'] })
      await queryClient.invalidateQueries({ queryKey: ['user-access', item.user_id] })
    },
  })
  const toggle = (id: number) => setDepts((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]))
  return (
    <div className="card" style={{ marginTop: '0.5rem' }}>
      <p className="mb-0">
        <strong>{item.display_name}</strong><span className="text-weak">（{item.login_id}）</span>
        　いまの範囲: {item.scope.text}
        {item.scope.granted_by_name && <span className="text-weak">　任せた人: {item.scope.granted_by_name}</span>}
      </p>
      {item.scope.note && <p className="text-sm text-weak">{item.scope.note}</p>}
      {item.scope.users.length > 0 && (
        <p className="text-sm">これまで扱っていた人: {item.scope.users.map((u) => u.name).join('、')}</p>
      )}
      <div className="access-levels" role="radiogroup" aria-label="扱ってよい範囲">
        {(options?.kinds ?? []).map((k) => (
          <label key={k.value}>
            <input
              type="radio" name={`kind-${item.user_id}`} value={k.value}
              checked={kind === k.value} onChange={() => setKind(k.value)}
            />
            {k.label}
          </label>
        ))}
      </div>
      {kind === 'departments' && (
        <div className="access-strong">
          {(options?.departments ?? []).map((d) => (
            <label key={d.id}>
              <input type="checkbox" checked={depts.includes(d.id)} onChange={() => toggle(d.id)} />
              <span>{d.name}</span>
            </label>
          ))}
        </div>
      )}
      <ErrorBox error={save.error} />
      <div className="dialog-actions">
        <Link to={`/settings/users/${item.user_id}/access`} className="btn">使える機能の画面で見る</Link>
        <button type="button" className="btn btn-save" disabled={save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? '決めています…' : 'この範囲で決める'}
        </button>
      </div>
    </div>
  )
}
