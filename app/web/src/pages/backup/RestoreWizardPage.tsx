/**
 * 同じ PC での復元の案内（「保存・バックアップ設定」→「復元の案内」）。
 *
 * 10 の手順を並べて、専門でない人にも分かるように進める:
 *   1 戻す時点を選ぶ → 2 中身・大きさ・確かめの結果を見る →（確認と直前の再認証）→
 *   3 いまの状態を自動で保存する・4 署名・暗号・ハッシュ・ウイルスの検査・データベースの整合性を確かめる・5 新しい登録・変更を止める
 *   （「戻す準備を始める」。実際には、5 の止めは 3 の前から始める）→
 *   6〜10 親機のアプリを起動し直したとき（戻す・件数とファイルを比べる・ふつうに起動できるかを確かめる・いつもどおりに・
 *   どこかで通らなければ自動で戻す）
 * 手順の状態は親機が決める（GET /api/restore-wizard）。この画面は、その案内と入力（選ぶ・パスフレーズ・確認）だけを持つ。
 * パスフレーズは送ったら空にする（takeSecret。要求の状態に入れない）。
 */
import { useRef, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { BackupListResponse } from '../../api/types'
import { archiveKindBadges, authenticityText, needsPassphrase, restoreNotes, takeSecret } from '../../api/backup'
import type { WizardContentGroup, WizardContents, WizardStep } from '../../api/restoreWizard'
import {
  localSteps, prepareBlocker, restoreWizardApi, wizardHeadline, wizardSelectable, wizardStepMark, wizardStepStateLabel,
} from '../../api/restoreWizard'
import { isReauthRequired } from '../../api/reauth'
import { useSession } from '../../app/SessionContext'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ReauthDialog } from '../../components/ReauthDialog'
import { Badge, EmptyState, ErrorBox, Loading, Notice, TextField, formatBytes, formatDateTime } from '../../components/ui'

export function RestoreWizardPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [params] = useSearchParams()
  const state = useQuery({
    queryKey: ['restore-wizard'], queryFn: restoreWizardApi.state,
    refetchInterval: (q) => (q.state.data?.phase === 'preparing' ? 2000 : false),
  })
  const list = useQuery({ queryKey: ['backups'], queryFn: () => api.get<BackupListResponse>('/api/backups') })
  // 送るパスフレーズ（送ったら空にする。要求の状態には入れない）
  const secret = useRef('')
  const [selected, setSelected] = useState(params.get('name') ?? '')
  const [again, setAgain] = useState(false)
  const [contents, setContents] = useState<WizardContents | null>(null)
  const [pass, setPass] = useState('')
  const [needPass, setNeedPass] = useState(false)
  const [agreed, setAgreed] = useState(false)
  const [accept, setAccept] = useState(false)
  const [reauth, setReauth] = useState(false)
  const [message, setMessage] = useState('')

  const reload = async () => {
    await queryClient.invalidateQueries({ queryKey: ['restore-wizard'] })
    await queryClient.invalidateQueries({ queryKey: ['backups'] })
    await session.refresh()
  }
  const inspect = useMutation({
    mutationFn: (name: string) => restoreWizardApi.inspect(name, takeSecret(secret)),
    onSuccess: (res) => {
      setContents(res)
      setAgreed(false)
      setAccept(false)
    },
    onError: (err) => { if (needsPassphrase(err)) setNeedPass(true) },
  })
  const prepare = useMutation({
    mutationFn: (v: { name: string; accept: boolean }) =>
      restoreWizardApi.prepare({ name: v.name, passphrase: takeSecret(secret), acceptUnverified: v.accept }),
    onSuccess: async (res) => {
      setMessage(res.message)
      setAgain(false)
      setContents(null)
      await reload()
    },
    onError: (err) => {
      if (isReauthRequired(err)) setReauth(true)
      if (needsPassphrase(err)) setNeedPass(true)
    },
  })
  const cancel = useMutation({
    mutationFn: restoreWizardApi.cancel,
    onSuccess: async (res) => {
      setMessage(res.message)
      await reload()
    },
  })

  const choose = (name: string) => {
    setSelected(name)
    setContents(null)
    setPass('')
    setNeedPass(false)
    setAgreed(false)
    setAccept(false)
    inspect.reset()
    prepare.reset()
  }
  const runInspect = () => {
    secret.current = pass
    setPass('')
    inspect.mutate(selected)
  }
  const runPrepare = async () => {
    const ok = await confirm({
      title: 'このバックアップから戻す準備を始めますか？',
      message: (
        <>
          <p>バックアップ「<span className="mono">{selected}</span>」から戻す準備をします。</p>
          <ul className="mb-0">
            <li>準備を始めたときから戻し終えるまで、みなさんの登録・変更を止めます（見ること・書き出すことはできます）。</li>
            <li>いまの状態を自動で保存してから、戻すものをすべて確かめます。</li>
            <li>準備ができたら、親機のアプリを起動し直すと戻します。どこかで通らなければ、自動で戻す前の状態に戻します。</li>
          </ul>
        </>
      ),
      confirmLabel: '戻す準備を始める',
    })
    if (!ok) return
    secret.current = pass
    setPass('')
    prepare.mutate({ name: selected, accept })
  }

  const st = state.data
  const phase = st?.phase ?? 'idle'
  const showPrepared = phase === 'prepared' || phase === 'preparing'
  const showResult = (phase === 'restored' || phase === 'rolled_back') && !again
  const showChoose = !showPrepared && !showResult
  const current = contents ? 2 : selected ? 1 : 0
  const steps = st ? (showChoose ? localSteps(st.steps, current) : st.steps) : []
  const head = st && !showChoose ? wizardHeadline(st, formatDateTime) : null
  const archives = (list.data?.items ?? []).filter((a) => a.readable !== false)
  const archive = archives.find((a) => a.name === selected) ?? null
  const notes = archive ? restoreNotes(archive, formatDateTime) : null
  const blocker = prepareBlocker({ contents, agreed, acceptUnverified: accept, needPassphrase: needPass, passphrase: pass })
  const busy = inspect.isPending || prepare.isPending

  return (
    <>
      <div className="page-header">
        <div>
          <h1>復元の案内</h1>
          <p className="page-description">
            バックアップから、この PC のデータを前の時点へ戻します。10 の手順で進め、どこかで通らなければ、自動で戻す前の状態に戻します。
          </p>
        </div>
        <div><Link className="btn" to="/settings/backup">保存・バックアップ設定へ戻る</Link></div>
      </div>
      <ErrorBox error={state.error} />
      {state.isLoading && <Loading />}
      {message && <Notice tone="ok"><p className="mb-0" style={{ whiteSpace: 'pre-line' }}>{message}</p></Notice>}
      {st && <WizardStepList steps={steps} />}
      {head && (
        <Notice tone={head.tone} title={head.title}>
          {head.lines.length > 0 && <ul className="mb-0">{head.lines.map((l, i) => <li key={i}>{l}</li>)}</ul>}
        </Notice>
      )}

      {showPrepared && phase === 'prepared' && (
        <div className="card">
          <h2>戻すのをやめるとき</h2>
          <p>準備を取り消すと、いまのデータのまま、登録・変更も戻ります（保存したいまの状態のバックアップは残ります）。</p>
          <ErrorBox error={cancel.error} />
          <button
            type="button" className="btn" disabled={cancel.isPending}
            onClick={async () => {
              const ok = await confirm({
                title: '戻す準備を取り消しますか？',
                message: <p className="mb-0">親機のアプリを起動し直しても、戻しません。いまのデータのまま使い続けます。</p>,
                confirmLabel: '準備を取り消す',
              })
              if (ok) cancel.mutate()
            }}
          >
            {cancel.isPending ? '取り消しています…' : '準備を取り消す'}
          </button>
        </div>
      )}

      {showResult && st && (
        <div className="card">
          {phase === 'restored' && st.restored_groups && st.restored_groups.length > 0 && (
            <>
              <h2>戻したもの</h2>
              <ContentGroupsTable groups={st.restored_groups} />
            </>
          )}
          <p className="mb-0">
            <button type="button" className="btn" onClick={() => { setAgain(true); setMessage('') }}>別の時点から戻す</button>
          </p>
        </div>
      )}

      {showChoose && (
        <>
          <div className="card">
            <h2>1. 戻す時点を選ぶ</h2>
            <ErrorBox error={list.error} />
            {list.isLoading ? <Loading /> : archives.length === 0 ? (
              <EmptyState title="バックアップがありません" hint="「保存・バックアップ設定」で、先にバックアップを作ってください。" />
            ) : (
              <fieldset className="storage-choices">
                <legend>バックアップ（新しい順）</legend>
                {archives.map((a) => {
                  const sel = wizardSelectable(a)
                  return (
                    <label key={a.name} className="storage-choice" style={sel.ok ? undefined : { cursor: 'not-allowed', opacity: 0.75 }}>
                      <input
                        type="radio" name="restore-point" disabled={!sel.ok || busy}
                        checked={selected === a.name} onChange={() => choose(a.name)}
                      />
                      <span>
                        <strong>{formatDateTime(a.created_at)}</strong>{' '}{a.note || '—'}
                        {archiveKindBadges(a).map((k) => <span key={k}>{' '}<Badge tone="gray">{k}</Badge></span>)}
                        {a.restorable && <>{' '}<Badge tone="green">戻せることを確かめてあります</Badge></>}
                        <span className="text-sm text-weak storage-choice-note">
                          <span className="mono">{a.name}</span>・{formatBytes(a.size_bytes)}
                        </span>
                        {!sel.ok && <span className="text-sm storage-choice-note" style={{ color: 'var(--danger)' }}>{sel.reason}</span>}
                      </span>
                    </label>
                  )
                })}
              </fieldset>
            )}
          </div>

          <div className="card">
            <h2>2. 中身・大きさ・確かめの結果を見る</h2>
            {!archive ? <p className="text-sm text-weak mb-0">先に、戻す時点を選んでください。</p> : (
              <>
                {notes && (
                  <Notice tone={notes.tone} title={notes.title}>
                    {notes.lines.length > 0 && <ul className="mb-0">{notes.lines.map((l, i) => <li key={i}>{l}</li>)}</ul>}
                  </Notice>
                )}
                {needPass && (
                  <TextField
                    label="パスフレーズ" required type="password" autoComplete="off" value={pass} onChange={setPass}
                    hint="暗号化したバックアップです。作ったときに決めたパスフレーズを入れてください。送ったら、この欄は空にします。"
                  />
                )}
                <div className="btn-row">
                  <button type="button" className="btn" disabled={busy || (needPass && pass === '')} onClick={runInspect}>
                    {inspect.isPending ? '確かめています…' : '中身と確かめの結果を見る'}
                  </button>
                </div>
                <ErrorBox error={needsPassphrase(inspect.error) && !needPass ? null : inspect.error} />
                {contents && <WizardContentsView contents={contents} />}
              </>
            )}
          </div>

          <div className="card">
            <h2>3〜5. 戻す準備を始める</h2>
            <p className="text-sm">
              いまの状態を自動で保存し、署名・暗号・すべてのファイルのハッシュ（SHA-256）・ウイルスの検査・データベースの整合性を確かめてから、
              新しい登録・変更を止めます（止めるのは、保存の前から戻し終えるまで）。まだ試しの復元をしていないバックアップは、先に試します。
            </p>
            {contents?.ok && contents.authenticity === 'unverifiable' && (
              <Notice tone="warn" title="このバックアップの真正性は、この PC では確かめられません">
                <p>{contents.authenticity_message || '署名を確かめる鍵がありません。'}</p>
                <div className="checkbox-row mb-0">
                  <input type="checkbox" id="wizard-accept-unverified" checked={accept} onChange={(e) => setAccept(e.target.checked)} />
                  <label htmlFor="wizard-accept-unverified" style={{ fontWeight: 400, marginBottom: 0 }}>
                    自分たちが作って保管したバックアップに間違いないことを確かめました
                  </label>
                </div>
              </Notice>
            )}
            {contents && (
              <div className="checkbox-row">
                <input type="checkbox" id="wizard-agreed" checked={agreed} onChange={(e) => setAgreed(e.target.checked)} />
                <label htmlFor="wizard-agreed" style={{ fontWeight: 400, marginBottom: 0 }}>
                  いまのデータが、この時点の内容に置き換わることを確かめました（戻すまでに入れたデータは、戻すと消えます）
                </label>
              </div>
            )}
            <ErrorBox error={isReauthRequired(prepare.error) ? null : prepare.error} />
            <div className="btn-row" style={{ marginTop: 12 }}>
              <button type="button" className="btn btn-danger" disabled={Boolean(blocker) || busy} onClick={() => { void runPrepare() }}>
                {prepare.isPending ? '準備しています（大きいデータでは時間がかかります）…' : '戻す準備を始める'}
              </button>
              {blocker && <span className="text-sm text-weak">{blocker}</span>}
            </div>
          </div>
        </>
      )}

      {reauth && (
        <ReauthDialog
          description="バックアップから戻す準備は、本人であることを確かめてから始めます（5 分のあいだ有効）。"
          onDone={() => {
            setReauth(false)
            prepare.mutate({ name: selected, accept })
          }}
          onCancel={() => setReauth(false)}
        />
      )}
    </>
  )
}

/** 10 の手順（状態の印・番号・名前・親機の説明）。 */
export function WizardStepList({ steps }: { steps: WizardStep[] }) {
  return (
    <ol className="restore-steps" aria-label="復元の 10 の手順">
      {steps.map((s) => (
        <li key={s.key} className={`restore-step ${s.state}`} aria-current={s.state === 'current' ? 'step' : undefined}>
          <span className="num" aria-hidden="true">{wizardStepMark(s)}</span>
          <span className="restore-step-body">
            <span className="restore-step-label">
              {s.no}. {s.label}<span className="sr-only">（{wizardStepStateLabel(s.state)}）</span>
            </span>
            {s.detail && <span className="restore-step-detail">{s.detail}</span>}
          </span>
        </li>
      ))}
    </ol>
  )
}

/** 戻す時点の中身・大きさ・確かめの結果（手順の 2）。 */
export function WizardContentsView({ contents }: { contents: WizardContents }) {
  const au = authenticityText(contents.authenticity, { ok: contents.ok })
  const title = !contents.ok
    ? 'このバックアップは、壊れているか足りないものがあるため、戻せません'
    : contents.restorable
      ? '記録と一致。試しの復元で、戻せることを確かめてあります'
      : '記録と一致（壊れていません）。準備のときに、試しの復元で戻せることを確かめます'
  return (
    <>
      <Notice tone={!contents.ok ? 'danger' : contents.restorable ? 'ok' : 'info'} title={title}>
        {contents.problems.length > 0 && <ul className="mb-0">{contents.problems.map((p, i) => <li key={i}>{p}</li>)}</ul>}
      </Notice>
      <table className="kv text-sm">
        <tbody>
          <tr><th>作成日時</th><td>{formatDateTime(contents.created_at)}</td></tr>
          <tr><th>種類</th><td>{contents.note || '—'}{contents.database_only && '（データベースだけを戻します）'}</td></tr>
          <tr><th>大きさ</th><td>{formatBytes(contents.size_bytes)}</td></tr>
          <tr>
            <th>真正性</th>
            <td>
              <Badge tone={au.tone}>{au.label}</Badge>
              {contents.authenticity_message && <div className="text-sm">{contents.authenticity_message}</div>}
            </td>
          </tr>
          <tr><th>暗号化</th><td>{contents.encrypted ? 'あり' : 'なし'}</td></tr>
          <tr>
            <th>ファイル</th>
            <td>添付ファイル {contents.attachments}・共有資料（すべての版） {contents.shared_documents}・社内メールの添付 {contents.mail_attachments}</td>
          </tr>
          {contents.other_place && <tr><th>作った場所</th><td>別の PC・別の業務データの場所で作ったものです。</td></tr>}
        </tbody>
      </table>
      <ContentGroupsTable groups={contents.groups} />
    </>
  )
}

/** 戻すものの、まとまりごとの件数。 */
export function ContentGroupsTable({ groups }: { groups: WizardContentGroup[] }) {
  if (groups.length === 0) return null
  return (
    <div className="table-wrap">
      <table className="data">
        <thead><tr><th>まとまり</th><th className="num">件数</th><th className="num">表の数</th></tr></thead>
        <tbody>
          {groups.map((g) => (
            <tr key={g.key}><td>{g.label}</td><td className="num">{g.rows.toLocaleString('ja-JP')}</td><td className="num">{g.tables}</td></tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
