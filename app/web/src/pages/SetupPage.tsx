/**
 * はじめの設定。
 *
 * （はじめての起動なら 業務データの保存場所 →）会社 → 管理者 → 使う機能 → 完了 の順に、1 画面ずつ案内する。
 * あとから変えられるものは飛ばせるようにして、最初の負担を軽くする。
 * 保存場所は、親機がデータベースを開く前に決める（親機が storage_required を返している間だけ出す）。
 */
import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../api/client'
import { useSession } from '../app/SessionContext'
import { ErrorBox, Notice, TextField, fieldError } from '../components/ui'
import { SaveButton } from '../components/form'
import { StorageSetupStep } from './storage/StorageSetupStep'

/** 初回設定で選べる業務パッケージ。「何ができるか」を 1 文で添える。 */
const PACKAGES = [
  {
    id: 'employee',
    name: '社員名簿',
    what: '社員の連絡先・部署・入社日をまとめて管理できます。',
    icon: '👥',
    recommended: true,
  },
  {
    id: 'customer',
    name: '顧客管理',
    what: '取引先の情報と、これまでのやりとりを記録できます。',
    icon: '🏢',
    recommended: true,
  },
  {
    id: 'quote',
    name: '見積',
    what: '見積書を作って、そのまま受注に引き継げます。',
    icon: '📄',
    recommended: false,
  },
  {
    id: 'invoice',
    name: '請求・入金',
    what: '請求書を発行し、入金があったかを管理できます。',
    icon: '💰',
    recommended: false,
  },
  {
    id: 'attendance',
    name: '勤怠',
    what: '出勤・退勤を記録し、月ごとの勤務表を作れます。',
    icon: '⏰',
    recommended: false,
  },
  {
    id: 'schedule',
    name: '予定表',
    what: '個人・部署・全社の予定を共有できます。',
    icon: '📅',
    recommended: false,
  },
  {
    id: 'inventory',
    name: '在庫',
    what: '商品や材料の在庫数を管理できます。',
    icon: '📦',
    recommended: false,
  },
  {
    id: 'expense',
    name: '経費',
    what: '交通費や消耗品費を申請・集計できます。',
    icon: '🧾',
    recommended: false,
  },
]

type Step = 'storage' | 'company' | 'admin' | 'packages' | 'done'

const STEP_LABELS: { key: Step; label: string }[] = [
  { key: 'storage', label: '保存場所' },
  { key: 'company', label: '会社・組織情報' },
  { key: 'admin', label: '管理者' },
  { key: 'packages', label: '使う機能' },
  { key: 'done', label: '利用開始' },
]

export function SetupPage() {
  const session = useSession()
  const navigate = useNavigate()

  // 保存場所の手順は、はじめての起動（親機がまだ保存場所を決めていない）ときだけ出す。決めたあとも進み具合の表示には残す
  const [showStorage] = useState(() => session.storageRequired)
  const steps = showStorage ? STEP_LABELS : STEP_LABELS.filter((s) => s.key !== 'storage')
  const [step, setStep] = useState<Step>(() => (session.storageRequired ? 'storage' : 'company'))

  // 会社
  const [companyName, setCompanyName] = useState('')
  const [representative, setRepresentative] = useState('')
  const [phone, setPhone] = useState('')

  // 管理者
  const [loginId, setLoginId] = useState('')
  const [adminName, setAdminName] = useState('')
  const [password, setPassword] = useState('')
  const [passwordConfirm, setPasswordConfirm] = useState('')

  // 使う機能
  const [selected, setSelected] = useState<string[]>(
    PACKAGES.filter((p) => p.recommended).map((p) => p.id),
  )
  const [withDemo, setWithDemo] = useState(false)

  const [localError, setLocalError] = useState('')
  const [result, setResult] = useState<{ demoAccounts?: string[]; demoPassword?: string } | null>(null)

  const setup = useMutation({
    mutationFn: async () => {
      // 1) 会社と管理者を登録する
      await api.post('/api/setup', {
        company_name: companyName,
        representative,
        phone,
        admin_login_id: loginId,
        admin_name: adminName,
        admin_password: password,
      })
      // 2) そのままログインして、選んだ機能を有効にする
      await api.post('/api/auth/login', { login_id: loginId, password })

      for (const id of selected) {
        try {
          await api.post(`/api/modules/${id}/enable?with_dependencies=true`)
        } catch {
          // 1 つ失敗しても初期設定全体は止めない。あとから設定画面で有効にできる。
        }
      }

      let demo: { accounts?: string[]; password?: string } | null = null
      if (withDemo) {
        try {
          // お試し用データの作成は親機で時間がかかるため、時間切れを長くする
          demo = await api.post<{ accounts: string[]; password?: string }>('/api/demo', {}, { timeoutMs: LONG_TIMEOUT_MS })
        } catch {
          demo = null
        }
      }
      return demo
    },
    onSuccess: (demo) => {
      setResult({
        demoAccounts: demo?.accounts,
        // 共通のパスワードはサーバーが知らせる（付けないときは空のことがある）
        demoPassword: demo?.password,
      })
      // ここで session.refresh() を呼ばない。
      // 呼ぶとログイン済みと判定されて画面が切り替わり、
      // 完了画面（ログインIDの控えとお試しアカウントの案内）が出せなくなる。
      setStep('done')
    },
  })

  const companyValid = companyName.trim().length > 0
  const adminValid =
    loginId.trim().length >= 3 &&
    adminName.trim().length > 0 &&
    password.length >= 10 &&
    password === passwordConfirm

  const goToAdmin = () => {
    setLocalError('')
    if (!companyValid) {
      setLocalError('会社名を入力してください。')
      return
    }
    setStep('admin')
  }

  const goToPackages = () => {
    setLocalError('')
    if (loginId.trim().length < 3) {
      setLocalError('ログインIDは3文字以上にしてください。')
      return
    }
    if (!adminName.trim()) {
      setLocalError('お名前を入力してください。')
      return
    }
    if (password.length < 10) {
      setLocalError('パスワードは10文字以上にしてください。')
      return
    }
    if (password !== passwordConfirm) {
      setLocalError('パスワードが一致しません。同じものを2回入力してください。')
      return
    }
    setStep('packages')
  }

  const toggle = (id: string) => {
    setSelected((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const currentIndex = steps.findIndex((s) => s.key === step)

  return (
    <div className="centered-page">
      <div className="centered-card wide">
        <h1>はじめの設定</h1>
        <p className="tagline">
          {showStorage
            ? 'データの保存場所と、3つのことを決めれば、すぐに使いはじめられます。あとから変更できます。'
            : '3つだけ決めれば、すぐに使いはじめられます。あとから変更できます。'}
        </p>

        <div className="wizard-steps" aria-label="設定の進み具合">
          {steps.map((s, i) => (
            <div
              key={s.key}
              className={`wizard-step${s.key === step ? ' current' : ''}${i < currentIndex ? ' done' : ''}`}
              aria-current={s.key === step ? 'step' : undefined}
            >
              <span className="num">{i < currentIndex ? '✓' : i + 1}</span>
              {s.label}
            </div>
          ))}
        </div>

        {localError && (
          <div className="error-box" role="alert">
            <p className="cause">{localError}</p>
          </div>
        )}
        <ErrorBox error={setup.error} />

        {/* ------------------------------------ 0. 業務データの保存場所（はじめての起動だけ） */}
        {step === 'storage' && (
          <StorageSetupStep
            onDone={async () => {
              // 親機がいつもの起動を終えた。状態を読み直してから、会社・組織情報へ進む
              await session.refresh()
              setStep('company')
            }}
          />
        )}

        {/* ------------------------------------------------ 1. 会社・組織情報 */}
        {step === 'company' && (
          <form
            onSubmit={(e) => {
              e.preventDefault()
              goToAdmin()
            }}
          >
            <h2>まず、会社・組織の情報を入れてください</h2>
            <p className="text-sm text-weak">
              ここで入れた会社名は、見積書や請求書に印刷されます。
            </p>

            <TextField
              label="会社名"
              required
              value={companyName}
              onChange={setCompanyName}
              placeholder="例）株式会社サンプル製作所"
            />
            <div className="form-grid">
              <TextField
                label="代表者名"
                value={representative}
                onChange={setRepresentative}
                hint="あとで入力してもかまいません"
                placeholder="例）山田 太郎"
              />
              <TextField
                label="電話番号"
                type="tel"
                value={phone}
                onChange={setPhone}
                hint="あとで入力してもかまいません"
                placeholder="例）03-1234-5678"
              />
            </div>

            <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 20 }}>
              <button type="submit" className="btn btn-save" disabled={!companyValid}>
                次へ進む →
              </button>
            </div>
          </form>
        )}

        {/* ---------------------------------------------- 2. 管理者 */}
        {step === 'admin' && (
          <form
            onSubmit={(e) => {
              e.preventDefault()
              goToPackages()
            }}
          >
            <h2>次に、設定を管理する方を登録します</h2>
            <Notice tone="info">
              <p className="mb-0">
                この方が、社員の追加や各種設定を行います。
                <strong>パスワードは必ず控えておいてください。</strong>
                忘れると設定を変更できなくなります。
              </p>
            </Notice>

            <div className="form-grid">
              <TextField
                label="ログインID"
                required
                value={loginId}
                onChange={setLoginId}
                autoComplete="username"
                hint="ログインするときに入力します。半角英数字、3文字以上。"
                placeholder="例）yamada"
                error={fieldError(setup.error, 'admin_login_id')}
              />
              <TextField
                label="お名前"
                required
                value={adminName}
                onChange={setAdminName}
                placeholder="例）山田 太郎"
                error={fieldError(setup.error, 'admin_name')}
              />
            </div>
            <TextField
              label="パスワード"
              required
              type="password"
              value={password}
              onChange={setPassword}
              autoComplete="new-password"
              hint="10文字以上。長いほど安全です。日本語も使えます。"
              error={fieldError(setup.error, 'admin_password')}
            />
            <TextField
              label="パスワード（もう一度）"
              required
              type="password"
              value={passwordConfirm}
              onChange={setPasswordConfirm}
              autoComplete="new-password"
              hint="打ち間違いを防ぐため、同じものをもう一度入力してください。"
            />

            <div className="btn-row" style={{ justifyContent: 'space-between', marginTop: 20 }}>
              <button type="button" className="btn" onClick={() => setStep('company')}>
                ← 戻る
              </button>
              <button type="submit" className="btn btn-save" disabled={!adminValid}>
                次へ進む →
              </button>
            </div>
          </form>
        )}

        {/* ---------------------------------------------- 3. 使う機能 */}
        {step === 'packages' && (
          <div>
            <h2>どの機能を使いますか？</h2>
            <p className="text-sm text-weak">
              いま必要なものだけ選んでください。
              <strong>あとから増やしたり減らしたりできます。</strong>
              使わない機能はメニューに出ないので、画面がすっきりします。
            </p>

            <div className="action-grid" style={{ marginBottom: 20 }}>
              {PACKAGES.map((pkg) => {
                const on = selected.includes(pkg.id)
                return (
                  <button
                    key={pkg.id}
                    type="button"
                    className={`action-tile${on ? ' primary' : ''}`}
                    aria-pressed={on}
                    onClick={() => toggle(pkg.id)}
                  >
                    <span className="tile-icon" aria-hidden="true">{pkg.icon}</span>
                    <span className="tile-title">
                      {on ? '✓ ' : ''}{pkg.name}
                    </span>
                    <span className="tile-desc">{pkg.what}</span>
                  </button>
                )
              })}
            </div>

            <div className="checkbox-row">
              <input
                type="checkbox"
                id="with-demo"
                checked={withDemo}
                onChange={(e) => setWithDemo(e.target.checked)}
              />
              <label htmlFor="with-demo" style={{ fontWeight: 400, marginBottom: 0 }}>
                お試し用のデータを入れて、操作を試せるようにする
                <span className="text-sm text-weak" style={{ display: 'block' }}>
                  架空の部署・社員・承認ルートと、お客様・見積・受注・請求・案件・在庫の練習用の取引が入ります
                  （見るための機能も使うようにします）。あとからまとめて削除できます。
                  実際に使いはじめる前の練習におすすめです。
                </span>
              </label>
            </div>

            <div className="btn-row" style={{ justifyContent: 'space-between', marginTop: 20 }}>
              <button type="button" className="btn" onClick={() => setStep('admin')} disabled={setup.isPending}>
                ← 戻る
              </button>
              <div className="btn-row">
                <button
                  type="button"
                  className="btn"
                  onClick={() => {
                    setSelected([])
                    setup.mutate()
                  }}
                  disabled={setup.isPending}
                >
                  あとで決める
                </button>
                <SaveButton
                  type="button"
                  busy={setup.isPending}
                  busyLabel="準備しています…"
                  onClick={() => setup.mutate()}
                >
                  この内容ではじめる
                </SaveButton>
              </div>
            </div>
          </div>
        )}

        {/* ------------------------------------------------------ 4. 完了 */}
        {step === 'done' && (
          <div>
            <Notice tone="ok" title="設定が終わりました">
              <p className="mb-0">
                お疲れさまでした。このまま使いはじめられます。
                次からは、下のログインIDとパスワードでログインしてください。
              </p>
            </Notice>

            <div className="card" style={{ background: 'var(--brand-light)' }}>
              <h3 className="mt-0">ログイン情報（控えておいてください）</h3>
              <p style={{ fontSize: '1.1rem', marginBottom: 4 }}>
                ログインID：<strong className="mono">{loginId}</strong>
              </p>
              <p className="text-sm text-weak mb-0">
                パスワードは、設定時に入力したものです。
              </p>
            </div>

            {result?.demoAccounts && result.demoAccounts.length > 0 && (
              <Notice tone="info" title="お試し用のアカウント">
                <p>次のアカウントでログインすると、一般社員から見た画面を確認できます。</p>
                <ul>
                  <li><span className="mono">demo-kacho</span>（承認する人）</li>
                  <li><span className="mono">demo-eigyo</span>（一般社員）</li>
                </ul>
                {result.demoPassword ? (
                  <p className="mb-0">
                    パスワードはどれも <strong className="mono">{result.demoPassword}</strong> です。
                  </p>
                ) : (
                  <p className="mb-0">
                    共通のパスワードは付けていません。「ユーザー」の画面で、そのアカウントのパスワードを再設定してから使ってください。
                  </p>
                )}
              </Notice>
            )}

            <h3>このあとの進め方</h3>
            <ol>
              <li>「部署」を登録する</li>
              <li>「社員名簿」で社員を登録する</li>
              <li>社員がログインできるよう「ユーザー」を作る</li>
              <li>子機から使う場合は「接続設定」で社内LANへ公開する</li>
            </ol>

            <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
              <button
                type="button"
                className="btn btn-save"
                onClick={async () => {
                  // ここではじめてログイン状態を反映し、そのまま使いはじめる
                  await session.refresh()
                  navigate('/', { replace: true })
                }}
              >
                使いはじめる →
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
