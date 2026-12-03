/** ログイン画面。 */
import { useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation } from '@tanstack/react-query'
import { api } from '../api/client'
import { useSession } from '../app/SessionContext'
import { ErrorBox, TextField } from '../components/ui'
import { safeNext } from './loginNext'

export function LoginPage() {
  const session = useSession()
  const navigate = useNavigate()
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))

  const [loginId, setLoginId] = useState('')
  const [password, setPassword] = useState('')

  const login = useMutation({
    mutationFn: () => api.post('/api/auth/login', { login_id: loginId, password }),
    onSuccess: async (result: unknown) => {
      await session.refresh()
      const mustChange = (result as { must_change_password?: boolean } | null)?.must_change_password
      // ログインが切れる前に開いていた画面へ戻る（パスワードの変更が要るときは、先に変更の画面へ）
      navigate(mustChange ? '/password' : next, { replace: true })
    },
  })

  return (
    <div className="centered-page">
      <div className="centered-card">
        <h1>{session.branding.displayName}</h1>
        {session.branding.tagline && <p className="tagline">{session.branding.tagline}</p>}

        {next !== '/' && (
          <p className="text-sm text-weak">ログインすると、前に開いていた画面に戻ります。</p>
        )}
        <ErrorBox error={login.error} />

        <form
          onSubmit={(e) => {
            e.preventDefault()
            login.mutate()
          }}
        >
          <TextField
            label="ログインID"
            required
            value={loginId}
            onChange={setLoginId}
            autoComplete="username"
          />
          <TextField
            label="パスワード"
            required
            type="password"
            value={password}
            onChange={setPassword}
            autoComplete="current-password"
          />
          <button
            type="submit"
            className="btn btn-save"
            style={{ width: '100%', marginTop: 8 }}
            disabled={login.isPending || !loginId || !password}
          >
            {login.isPending ? 'ログインしています…' : 'ログイン'}
          </button>
        </form>

        <p className="text-sm text-weak" style={{ marginTop: 20, marginBottom: 0 }}>
          パスワードが分からない場合は、社内の管理者に再設定を依頼してください。
        </p>
      </div>
    </div>
  )
}
