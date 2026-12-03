/**
 * 会社のデータの全消去（使うのをやめるとき。管理 → 会社のデータの全消去）。
 *
 * 9 の手順で進める:
 *   1 再認証 → 2 会社名の入力 → 3 対象の保存先 → 4 バックアップを作る案内 → 5 消すものの一覧 → 6 確認 →
 *   7 サービスの停止（予約。親機はほかの操作をすべて断る）→
 *   8 削除（親機のアプリを起動し直したとき、DB を開く前に消す）→ 9 結果の確かめ（はじめての起動の画面に出る）
 * 1〜7 はこの画面、8〜9 は予約のあとの案内の画面（EraseScheduledScreen）で出す。
 * 権限（company.data:erase）は強い操作で、管理者にも初期では無い。決まりはすべて親機が確かめる（画面はその案内）。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ApiError, api } from '../api/client'
import type { EraseWizardState } from '../api/erase'
import { ERASE_STEPS, companyNameMatches, eraseApi, eraseStepReady, eraseTotalText } from '../api/erase'
import { isReauthRequired } from '../api/reauth'
import { useSession } from '../app/SessionContext'
import { ReauthForm } from '../components/ReauthDialog'
import { ConfirmDialog, ErrorBox, Loading, Notice, TextField, formatBytes, formatDateTime } from '../components/ui'

/** 9 の手順の進み具合。 */
export function EraseSteps({ current }: { current: number }) {
  return (
    <div className="wizard-steps erase-steps" aria-label="全消去の手順">
      {ERASE_STEPS.map((label, i) => (
        <div
          key={label}
          className={`wizard-step${i === current ? ' current' : ''}${i < current ? ' done' : ''}`}
          aria-current={i === current ? 'step' : undefined}
        >
          <span className="num">{i < current ? '✓' : i + 1}</span>
          {label}
        </div>
      ))}
    </div>
  )
}

const INITIAL: EraseWizardState = {
  reauthed: false, companyInput: '', companyName: '', backupAcknowledged: false, listReviewed: false,
  confirmIrreversible: false, confirmBackups: false, scheduled: false,
}

export function EraseWizardPage() {
  const session = useSession()
  const plan = useQuery({ queryKey: ['erase-plan'], queryFn: eraseApi.plan, retry: false, staleTime: 0 })
  const [step, setStep] = useState(0)
  const [s, setS] = useState<EraseWizardState>(INITIAL)
  const [asking, setAsking] = useState(false)
  const [startMessage, setStartMessage] = useState('')
  const start = useMutation({
    mutationFn: () => eraseApi.start(s.companyInput, plan.data?.plan.hash ?? ''),
    onSuccess: (res) => {
      setAsking(false)
      setS((x) => ({ ...x, scheduled: true }))
      setStartMessage(res.message)
    },
    onError: (err) => {
      setAsking(false)
      // 再認証から 5 分を過ぎた: はじめの手順からやり直す
      if (isReauthRequired(err)) {
        setS((x) => ({ ...x, reauthed: false }))
        setStep(0)
      }
    },
  })

  const header = (
    <div className="page-header">
      <div>
        <h1>会社のデータの全消去</h1>
        <p className="page-description">
          このアプリを使うのをやめるときに、この親機の業務データ（データベース・添付ファイル・共有資料・社内メール・検索の索引・一時ファイル）を消します。
          元に戻せません。
        </p>
      </div>
    </div>
  )
  if (plan.isLoading) return <>{header}<Loading /></>
  const p = plan.data
  if (!p) {
    return (
      <>
        {header}
        <ErrorBox error={plan.error} />
        <Notice tone="info">
          <p className="mb-0">
            この画面は、業務データの保存場所を画面で決めているときだけ使えます。
            開発・試験の環境では使えません。
          </p>
        </Notice>
      </>
    )
  }
  const state: EraseWizardState = { ...s, companyName: p.company_name }
  const planChanged = start.error instanceof ApiError && start.error.code === 'erase_plan_changed'
  const check = (key: keyof EraseWizardState, label: string) => (
    <div className="checkbox-row">
      <input type="checkbox" id={`erase-${key}`} checked={Boolean(s[key])} onChange={(e) => setS((x) => ({ ...x, [key]: e.target.checked }))} />
      <label htmlFor={`erase-${key}`} style={{ fontWeight: 400, marginBottom: 0 }}>{label}</label>
    </div>
  )

  return (
    <>
      {header}
      <EraseSteps current={step} />
      <div className="card erase-card">
        {step === 0 && (
          <>
            <h2>1. 再認証</h2>
            <p>
              取り消せない操作のため、いまログインしている方のパスワードで、本人であることを確かめます
              （{Math.round(p.reauth_window_seconds / 60)} 分のあいだ有効。過ぎたら、予約の前にもう一度求めます）。
            </p>
            {s.reauthed
              ? <Notice tone="ok"><p className="mb-0">確かめました。</p></Notice>
              : <ReauthForm submitLabel="確かめて次へ" onDone={() => { setS((x) => ({ ...x, reauthed: true })); setStep(1) }} />}
          </>
        )}

        {step === 1 && (
          <>
            <h2>2. 会社名の入力</h2>
            <p>確かめのため、会社情報の会社名「<strong>{p.company_name}</strong>」を、そのまま入れてください。</p>
            <TextField
              label="会社名" required value={s.companyInput} onChange={(v) => setS((x) => ({ ...x, companyInput: v }))}
              error={s.companyInput && !companyNameMatches(s.companyInput, p.company_name) ? '会社名が、まだ合っていません。' : undefined}
            />
          </>
        )}

        {step === 2 && (
          <>
            <h2>3. 対象の保存先</h2>
            <table className="kv">
              <tbody>
                <tr><th>業務データの場所</th><td className="mono">{p.plan.root}</td></tr>
                <tr><th>記録の置き場</th><td className="mono">{p.control_dir}</td></tr>
              </tbody>
            </table>
            <ul>
              {p.notes.map((n) => <li key={n}>{n}</li>)}
            </ul>
          </>
        )}

        {step === 3 && (
          <>
            <h2>4. バックアップを作る</h2>
            <p>
              消したあとで必要になるかもしれないデータ（帳簿・請求の記録など、法令で保存が要るもの）は、消す前にバックアップを作り、
              会社の外（外付けの媒体など）に保管してください。全消去では、バックアップの世代は消しません。
            </p>
            {p.latest_backup ? (
              <Notice tone="info" title="いちばん新しいバックアップ">
                <p className="mb-0">
                  {p.latest_backup.name}（{formatDateTime(p.latest_backup.created_at)}・{formatBytes(p.latest_backup.size_bytes)}）
                  <br />保存先: <span className="mono">{p.backup_dir}</span>（{p.backup_count ?? 0} 世代）
                </p>
              </Notice>
            ) : (
              <Notice tone="warn" title="バックアップがまだありません">
                <p className="mb-0">残したいデータがあるときは、先にバックアップを作ってください。</p>
              </Notice>
            )}
            <p>
              <Link to="/settings/backup">保存・バックアップ設定を開く（バックアップを作る・別の媒体へ写す）</Link>
            </p>
            {check('backupAcknowledged', '必要なバックアップを作って保管しました（または、残さないことを決めました）')}
          </>
        )}

        {step === 4 && (
          <>
            <h2>5. 消すものの一覧</h2>
            <p>消すのは、業務データの場所の中の、この製品が作った次のものだけです。合計: {eraseTotalText(p.plan, formatBytes)}</p>
            <div className="table-wrap">
              <table className="data erase-targets">
                <thead><tr><th>消すもの</th><th>名前</th><th className="num">ファイル</th><th className="num">大きさ</th></tr></thead>
                <tbody>
                  {p.plan.targets.map((t) => (
                    <tr key={t.rel}>
                      <td>{t.label}</td>
                      <td className="mono">{t.rel}</td>
                      <td className="num">{t.files.toLocaleString('ja-JP')}</td>
                      <td className="num">{formatBytes(t.bytes)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {p.plan.kept.length > 0 && (
              <>
                <h3>消さずに残すもの</h3>
                <ul>
                  {p.plan.kept.map((t) => <li key={t.rel}><span className="mono">{t.rel}</span> — {t.label}</li>)}
                </ul>
              </>
            )}
            {p.plan.backup_dirs.length > 0 && (
              <>
                <h3>バックアップの保存先（消しません）</h3>
                <ul>{p.plan.backup_dirs.map((d) => <li key={d} className="mono">{d}</li>)}</ul>
              </>
            )}
            {check('listReviewed', '消すものと、残すものを確かめました')}
          </>
        )}

        {step === 5 && (
          <>
            <h2>6. 確認</h2>
            {check('confirmIrreversible', '消したデータは、元に戻せないことを確かめました')}
            {check('confirmBackups', 'バックアップの世代は消えない（消すときは、保存先のファイルを手作業で消す）ことを確かめました')}
          </>
        )}

        {step === 6 && (
          <>
            <h2>7. サービスの停止（予約）</h2>
            <p>
              予約すると、いまから親機は、ほかの操作をすべて断ります（ログインしている人の画面にも案内が出ます）。
              実際に消すのは、親機のアプリを起動し直したときです（開いているデータベースは消せないため）。
            </p>
            {s.scheduled ? (
              <Notice tone="ok" title="予約しました">
                <p>{startMessage}</p>
                <p className="mb-0">
                  <button type="button" className="btn btn-save" onClick={() => { void session.refresh() }}>次へ（削除の手順を見る）→</button>
                </p>
              </Notice>
            ) : (
              <>
                <ErrorBox error={start.error && !isReauthRequired(start.error) ? start.error : null} />
                {planChanged && (
                  <p>
                    <button type="button" className="btn" onClick={() => { setS((x) => ({ ...x, listReviewed: false })); void plan.refetch(); setStep(4); start.reset() }}>
                      消すものの一覧を出し直す
                    </button>
                  </p>
                )}
                <button type="button" className="btn btn-danger" disabled={start.isPending} onClick={() => setAsking(true)}>
                  全消去を予約する（ほかの操作を止める）
                </button>
              </>
            )}
          </>
        )}

        {!s.scheduled && (
          <div className="btn-row" style={{ justifyContent: 'space-between', marginTop: 20 }}>
            <button type="button" className="btn" disabled={step === 0} onClick={() => setStep((i) => Math.max(0, i - 1))}>← 戻る</button>
            {step < 6 && step > 0 && (
              <button type="button" className="btn btn-save" disabled={!eraseStepReady(step, state)} onClick={() => setStep((i) => Math.min(6, i + 1))}>
                次へ →
              </button>
            )}
          </div>
        )}
      </div>

      {asking && (
        <ConfirmDialog
          title="会社のデータの全消去を予約しますか？"
          message={
            <p>
              予約すると、ほかの操作はすべて止まります。親機のアプリを起動し直すと、{eraseTotalText(p.plan, formatBytes)}を消します。
              消したデータは元に戻せません。
            </p>
          }
          confirmLabel="予約する" busy={start.isPending} error={start.error}
          onCancel={() => setAsking(false)} onConfirm={() => start.mutate()}
        />
      )}
    </>
  )
}

/**
 * 全消去を予約しているあいだの画面（だれがログインしても、この案内だけを出す。親機もほかの操作を断る）。
 * 手順の 8〜9（削除・結果の確かめ）を案内し、全消去の権限の人は予約を取りやめられる。
 */
export function EraseScheduledScreen() {
  const session = useSession()
  const canErase = session.can('company.data:erase')
  const status = useQuery({ queryKey: ['erase-status'], queryFn: eraseApi.status, enabled: canErase, retry: false })
  const [asking, setAsking] = useState(false)
  const cancel = useMutation({
    mutationFn: eraseApi.cancel,
    onSuccess: async () => {
      setAsking(false)
      await session.refresh()
    },
    onError: () => setAsking(false),
  })
  const logout = useMutation({
    mutationFn: () => api.post('/api/auth/logout'),
    onSuccess: async () => { await session.refresh() },
  })
  const journal = status.data?.journal

  return (
    <div className="centered-page">
      <div className="centered-card wide">
        <h1>会社のデータの全消去を予約しています</h1>
        <EraseSteps current={7} />
        <Notice tone="danger" title="いまは、ほかの操作はできません">
          <p className="mb-0">親機のアプリを起動し直すと、業務データを消します。消したデータは元に戻せません。</p>
        </Notice>
        {journal?.last_error && (
          <Notice tone="warn" title="前の起動で、全消去を始められませんでした（何も消していません）">
            <p className="mb-0">{journal.last_error}</p>
          </Notice>
        )}
        <h2>このあとの手順</h2>
        <ol className="erase-next">
          <li>
            <strong>8. 削除</strong>: 親機のパソコンで、通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」を選びます
            （パソコンを再起動しても構いません）。消している間は、親機のパソコンの電源を切らないでください。
            途中で止まっても、次の起動で続きから消します。
          </li>
          <li>
            <strong>9. 結果の確かめ</strong>: 消し終えると、親機のブラウザ（この端末の localhost）に、はじめての起動の画面が出て、
            消したもの・残したもの・バックアップの場所を出します。
          </li>
        </ol>
        {journal && (
          <details>
            <summary>消すもの（{journal.targets.length} 個・{formatBytes(journal.total_bytes)}）と、予約した人</summary>
            <p className="text-sm">予約: {journal.requested_by}（{formatDateTime(journal.requested_at)}）・場所: <span className="mono">{journal.root}</span></p>
            <ul>{journal.targets.map((t) => <li key={t.rel}>{t.label}（<span className="mono">{t.rel}</span>）</li>)}</ul>
          </details>
        )}
        <ErrorBox error={status.error} />
        <ErrorBox error={cancel.error} />
        <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 20 }}>
          <button type="button" className="btn" disabled={logout.isPending} onClick={() => logout.mutate()}>ログアウト</button>
          {canErase && (
            <button type="button" className="btn btn-outline-danger" disabled={cancel.isPending} onClick={() => setAsking(true)}>
              全消去の予約を取りやめる
            </button>
          )}
        </div>
        {!canErase && (
          <p className="text-sm text-weak">取りやめるときは、全消去の権限のある人（管理者）に連絡してください。</p>
        )}
      </div>
      {asking && (
        <ConfirmDialog
          title="全消去の予約を取りやめますか？"
          message={<p>予約を取りやめると、いつもどおり使えるようになります（何も消していません）。</p>}
          confirmLabel="予約を取りやめる" variant="save" busy={cancel.isPending} error={cancel.error}
          onCancel={() => setAsking(false)} onConfirm={() => cancel.mutate()}
        />
      )}
    </div>
  )
}
