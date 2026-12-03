/**
 * 招待のリンクを開いた人の画面（/join?code=…。ログインなしで開く。2026-09-28）。
 *
 * - ここでは会社は作らず、招待した会社のユーザーとして参加するだけ（ログインID・表示名・パスワードを本人が決める）
 * - リンクの合言葉は、開いたらすぐに URL から消し、このページを開いているあいだだけメモリーの中に控える
 *   （アドレス欄と、ブラウザの永続の置き場には残さない。この画面の入り口は no-store で返し、キャッシュにも残さない。
 *   ただし、開いた URL そのものを閲覧の履歴に記録するかはブラウザが決めるため、共有の端末では、参加のあと履歴を消すよう案内する）
 * - パスワードの決まりは、ほかの画面と同じ（10 文字以上）。参加したら、ログインの画面からログインする
 * - ログインしたまま開いたときは、ほかの人として参加しないよう、先にログアウトを求める
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api } from '../api/client'
import type { JoinPreview } from '../api/invitations'
import { dropJoinCode, heldJoinCodeValue, holdJoinCode, wellFormedJoinCode } from '../api/invitations'
import { useSession } from '../app/SessionContext'
import { clearOfflineCache } from '../app/pwa'
import { ErrorBox, Loading, Notice, TextField, fieldError, formatDateTime } from '../components/ui'

/** 使えない招待（期限切れ・使用済み・取り消し・使えなくなった）の答えか。 */
function unusable(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.status === 409 || error.status === 410)
}

export function JoinPage() {
  const session = useSession()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [params] = useSearchParams()
  // リンクの合言葉は、開いたときに 1 回だけ読む（URL にあればメモリーに控え、無ければ控えから）
  const [code] = useState(() => {
    const fromUrl = (params.get('code') ?? '').trim()
    if (fromUrl) {
      holdJoinCode(fromUrl)
      return fromUrl
    }
    return heldJoinCodeValue()
  })
  const [loginId, setLoginId] = useState('')
  const [displayName, setDisplayName] = useState<string | null>(null)
  const [password, setPassword] = useState('')
  const [password2, setPassword2] = useState('')
  const [joined, setJoined] = useState<{ login_id: string; message: string } | null>(null)

  // 合言葉を URL から消す（アドレス欄に残さない。いまの履歴の項目も書き換える）
  useEffect(() => {
    if (params.get('code')) navigate('/join', { replace: true })
  }, [params, navigate])

  const loggedIn = session.authenticated
  const preview = useQuery({
    queryKey: ['join-preview', code],
    queryFn: () => api.post<JoinPreview>('/api/join/preview', { code }),
    enabled: !loggedIn && wellFormedJoinCode(code) && joined === null,
    retry: false,
    staleTime: Infinity,
  })

  const join = useMutation({
    mutationFn: () => api.post<{ login_id: string; message: string }>('/api/join', {
      code, login_id: loginId, display_name: displayName ?? preview.data?.display_name ?? '', password,
    }),
    onSuccess: (res) => {
      dropJoinCode()
      setJoined(res)
    },
  })

  const logout = useMutation({
    mutationFn: () => api.post('/api/auth/logout'),
    onSuccess: async () => {
      await queryClient.cancelQueries()
      // 合言葉はメモリーに控えてあるので、ログアウトしたあとも、この画面のまま続けられる
      session.endSession()
      // 共有の端末で次に使う人へ残さないよう、控えてある画面の入れ物も消す（ふつうのログアウトと同じ）
      clearOfflineCache()
    },
  })

  // 使えない招待だったときは、控えた合言葉を消す（あとで開き直しても、同じ案内になるだけのため）
  useEffect(() => {
    if (unusable(preview.error) || unusable(join.error)) dropJoinCode()
  }, [preview.error, join.error])

  const name = displayName ?? preview.data?.display_name ?? ''
  const mismatch = password2 !== '' && password !== password2
  const p = preview.data

  return (
    <div className="centered-page">
      <div className="centered-card">
        <h1>{session.branding.displayName}</h1>
        <h2>招待による参加</h2>

        {joined ? (
          <>
            <Notice tone="ok" title="参加しました">
              <p className="mb-0">{joined.message}</p>
            </Notice>
            <p>ログインID: <strong className="mono">{joined.login_id}</strong></p>
            <Link to="/login" className="btn btn-save" style={{ width: '100%', justifyContent: 'center' }}>ログインの画面へ</Link>
          </>
        ) : loggedIn ? (
          <>
            <Notice tone="warn">
              <p>いまは「{session.user?.display_name}」さんとしてログインしています。</p>
              <p className="mb-0">招待で参加するのは、招待された本人です。本人が参加するときは、ログアウトしてから続けてください。</p>
            </Notice>
            <ErrorBox error={logout.error} />
            <div className="btn-row">
              <button type="button" className="btn btn-save" onClick={() => logout.mutate()} disabled={logout.isPending}>
                {logout.isPending ? 'ログアウトしています…' : 'ログアウトして続ける'}
              </button>
              <Link to="/" className="btn">ホームへ戻る</Link>
            </div>
          </>
        ) : !wellFormedJoinCode(code) ? (
          <Notice tone="warn" title="招待のリンクが見つかりません">
            <p className="mb-0">
              受け取った招待のリンクを、途中で切れないように、そのまま開き直してください（画面を読み込み直したときも、リンクを開き直します）。
              直らないときは、招待した人に新しいリンクを作ってもらってください。
            </p>
          </Notice>
        ) : preview.isLoading ? (
          <Loading label="招待を確かめています…" />
        ) : preview.error || !p ? (
          <>
            <ErrorBox error={preview.error} />
            <p className="text-sm"><Link to="/login">ログインの画面へ</Link></p>
          </>
        ) : (
          <>
            <table className="kv" style={{ marginBottom: 16 }}>
              <tbody>
                <tr><th>会社</th><td>{p.company_name}</td></tr>
                <tr><th>役割</th><td>{p.role_names.join('・')}</td></tr>
                {p.department_name ? <tr><th>部署</th><td>{p.department_name}</td></tr> : null}
                {p.employee_name ? <tr><th>社員名簿の名前</th><td>{p.employee_name}</td></tr> : null}
                <tr><th>リンクの期限</th><td>{formatDateTime(p.expires_at)}</td></tr>
              </tbody>
            </table>
            <ErrorBox error={join.error} />
            <form
              onSubmit={(e) => {
                e.preventDefault()
                if (mismatch) return
                join.mutate()
              }}
            >
              <TextField
                label="ログインID" required value={loginId} onChange={setLoginId} autoComplete="username"
                hint={`${p.login_id_min} 文字以上。空白は使えません。あとから変えられません。`}
                error={fieldError(join.error, 'login_id')}
              />
              <TextField
                label="表示名" required value={name} onChange={setDisplayName} autoComplete="name"
                hint="画面に出るあなたの名前です（例: 山田 太郎）。"
                error={fieldError(join.error, 'display_name')}
              />
              <TextField
                label="パスワード" required type="password" value={password} onChange={setPassword} autoComplete="new-password"
                hint={`${p.password_min} 文字以上。ほかのサービスと同じものは使わないでください。`}
                error={fieldError(join.error, 'password')}
              />
              <TextField
                label="パスワード（確認）" required type="password" value={password2} onChange={setPassword2} autoComplete="new-password"
                error={mismatch ? 'パスワードが一致しません。同じものを入れてください。' : undefined}
              />
              <button
                type="submit" className="btn btn-save" style={{ width: '100%', marginTop: 8 }}
                disabled={join.isPending || !loginId || !name || !password || !password2 || mismatch}
              >
                {join.isPending ? '参加しています…' : '参加する'}
              </button>
            </form>
          </>
        )}

        <p className="text-sm text-weak" style={{ marginTop: 20, marginBottom: 0 }}>
          この画面は、招待された社員が、その会社のユーザーとして参加するためのものです。
        </p>
        <p className="text-sm text-weak" style={{ marginTop: 8, marginBottom: 0 }}>
          共有のパソコンで開いたときは、参加が済んだら（参加しないで閉じるときも）、ブラウザの閲覧の履歴からこの画面を消してください。招待のリンクは 1 回だけ使え、期限が過ぎると使えなくなります。
        </p>
      </div>
    </div>
  )
}
