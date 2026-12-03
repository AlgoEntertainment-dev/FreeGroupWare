/**
 * 「保存・バックアップ設定」。
 *
 *   - 上に、バックアップの注意（暗号化の決め・同じディスク・最後の実行・復元の結果・別の媒体へ取った日）を並べる
 *   - 準備した復元の案内と取り消し。最後の復元で元のデータに戻したときの知らせ（くわしくは「復元の案内」）
 *   - 新しい PC への復旧の結果（RecoveryCard）
 *   - アプリの版と、ファイルの使用量・置き場と記録の照らし合わせ（FileStorageCard）
 *   - 業務データの保存場所・バックアップの保存先（状態・保存先を選ぶ・詳しい設定。BackupDestinationSection）・暗号化・外付けの媒体
 *   - 今すぐ取る・すべてのデータを取り出す・一覧（状態・試しの復元）と、確かめ・試しの復元・別の媒体へ写す・復元の案内
 *
 * 試しの復元で戻せることを確かめていないバックアップに「復元できます」系の文を出さない（文の判断は api/backup.ts）。
 * パスフレーズは送ったら空にする（入力欄を空にし、送る値は takeSecret で取り出す。要求の状態には入れない）。
 * 暗号化したバックアップは、まずパスフレーズを空で送る（親機が保存したパスフレーズを使う）。backup_passphrase なら聞いて送り直す。
 * 戻すのは「復元の案内」（10 の手順。RestoreWizardPage）で行う。
 */
import { useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { BackupArchive, BackupCopyResult, BackupListResponse, BackupTestRestoreResult, VerifyResult } from '../../api/types'
import {
  archiveActions, archiveFormatLabel, archiveKindBadges, archiveSizeText, archiveStateText, authenticityText, createBackupBlocker,
  createEncryptionText, keptForLabels, needsPassphrase, newPassphraseProblems, noticeToneOf, pageWarnings, pendingRestoreLines,
  retentionText, takeSecret, testRestoreText,
} from '../../api/backup'
import { useSession } from '../../app/SessionContext'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, TextField, fieldError, formatBytes, formatDateTime,
} from '../../components/ui'
import { MoreDetails } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { StorageLocationCard } from '../storage/StorageLocationCard'
import { FileStorageCard } from '../FileStorageCard'
import { BackupDestinationSection } from './BackupDestinationSection'
import { BackupMediaCard } from './BackupMediaCard'
import { BackupEscrowCard } from './BackupEscrowCard'
import { BackupProtectionCard } from './BackupProtectionCard'
import { BackupRetentionCard } from './BackupRetentionCard'
import { CopyDialog, PassphraseDialog, TestRestoreResultDialog, VerifyResultDialog } from './BackupDialogs'
import { RecoveryCard } from './RecoveryCard'
import { DocumentExportCard } from './DocumentExportCard'

/** 確かめ・試しの復元（パスフレーズを聞いて送り直すもの）。 */
type PassOp = { op: 'verify' | 'test'; name: string }
/** 要求の変数（パスフレーズは入れない。入れて送ったかだけを持つ）。 */
type OpVars = { name: string; withPassphrase: boolean }

const archiveUrl = (name: string, action: string) => `/api/backups/${encodeURIComponent(name)}/${action}`
const wizardUrl = (name?: string) => (name ? `/settings/backup/restore?name=${encodeURIComponent(name)}` : '/settings/backup/restore')

export function BackupPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()

  const [message, setMessage] = useState('')
  // 送るパスフレーズ（送ったら空にする。要求の状態には入れない）。バックアップの操作は 1 つずつ（送っている間は、ほかを押せない）
  const secret = useRef('')
  // パスフレーズを聞く（backup_passphrase のとき）
  const [passAsk, setPassAsk] = useState<PassOp | null>(null)
  const [pass, setPass] = useState('')
  const [verified, setVerified] = useState<VerifyResult | null>(null)
  const [tested, setTested] = useState<BackupTestRestoreResult | null>(null)
  // 別の媒体へ写す
  const [copying, setCopying] = useState<string | null>(null)
  const [copyDest, setCopyDest] = useState('')
  // 今すぐ取る（このときだけ、別のパスフレーズで暗号化する）
  const [oncePass, setOncePass] = useState('')
  const [onceConfirm, setOnceConfirm] = useState('')

  const { data, isLoading, error } = useQuery({
    queryKey: ['backups'],
    queryFn: () => api.get<BackupListResponse>('/api/backups'),
  })

  const reload = async () => {
    await queryClient.invalidateQueries({ queryKey: ['backups'] })
    await queryClient.invalidateQueries({ queryKey: ['backup-destination'] })
    await queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }

  // 作る・確かめ・試しの復元・写すは親機で時間がかかるため、時間切れを長くする（api/client.ts）
  const verify = useMutation({
    mutationFn: (v: OpVars) =>
      api.post<VerifyResult>(archiveUrl(v.name, 'verify'), { passphrase: takeSecret(secret) }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (result) => {
      setPassAsk(null)
      setVerified(result)
      await reload()
    },
    onError: (err, v) => setPassAsk(needsPassphrase(err) ? { op: 'verify', name: v.name } : null),
  })
  const testRestore = useMutation({
    mutationFn: (v: OpVars) =>
      api.post<BackupTestRestoreResult>(archiveUrl(v.name, 'test-restore'), { passphrase: takeSecret(secret) }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (result) => {
      setPassAsk(null)
      setTested(result)
      await reload()
    },
    onError: (err, v) => setPassAsk(needsPassphrase(err) ? { op: 'test', name: v.name } : null),
  })
  const copy = useMutation({
    mutationFn: (v: { name: string; dest: string }) =>
      api.post<BackupCopyResult>(archiveUrl(v.name, 'copy'), { dest_dir: v.dest }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async () => { await reload() },
  })
  const cancelRestore = useMutation({
    mutationFn: () => api.del<{ ok: boolean; message: string }>('/api/backups/restore-pending'),
    onSuccess: async (res) => {
      setMessage(res.message)
      await reload()
      await queryClient.invalidateQueries({ queryKey: ['storage'] })
      await queryClient.invalidateQueries({ queryKey: ['restore-wizard'] })
      await session.refresh()
    },
  })
  const create = useMutation({
    mutationFn: () =>
      api.post<BackupArchive>('/api/backups', { note: '手動', passphrase: takeSecret(secret) }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (a) => {
      setMessage([
        `バックアップを作成しました（${a.name}）。戻せるかは、下の一覧の「試しの復元」で確かめられます。`,
        ...(a.warnings ?? []),
      ].join('\n'))
      await reload()
    },
  })

  const opBusy = verify.isPending || testRestore.isPending || copy.isPending || create.isPending

  /** 確かめ・試しの復元を送る（パスフレーズは送ったら空にする）。 */
  const run = (op: PassOp, passphrase = '') => {
    secret.current = passphrase
    setPass('')
    setMessage('')
    verify.reset()
    testRestore.reset()
    const v = { name: op.name, withPassphrase: passphrase !== '' }
    if (op.op === 'verify') verify.mutate(v)
    else testRestore.mutate(v)
  }
  const closePassAsk = () => {
    setPassAsk(null)
    setPass('')
    verify.reset()
    testRestore.reset()
  }

  const openCopy = (name: string) => {
    copy.reset()
    setCopyDest('')
    setCopying(name)
  }

  const submitCreate = () => {
    secret.current = oncePass
    setOncePass('')
    setOnceConfirm('')
    setMessage('')
    create.mutate()
  }

  const health = data?.health
  const protection = data?.protection
  const minLength = data?.min_passphrase_length ?? 8
  const pending = data?.pending_restore ?? null
  const lastRestore = data?.last_restore ?? null
  const warnings = pageWarnings(data?.warnings, lastRestore)
  const canCreate = session.can('backup.archive:create')
  const canRestore = session.can('backup.archive:restore')
  const canSettings = session.can('core.setting:update')
  // 確かめ・試しの復元の誤り（パスフレーズを聞いている間は、ダイアログの中に出す）
  const listError = passAsk ? null : (verify.error ?? testRestore.error)
  const passMutation = passAsk?.op === 'test' ? testRestore : verify
  const onceProblems = newPassphraseProblems(oncePass, onceConfirm, minLength)
  const createBlock = createBackupBlocker(protection, { passphrase: oncePass, confirm: onceConfirm }, minLength)
  const encNote = createEncryptionText(protection)
  const restoreProblems = lastRestore?.problems ?? []
  const restoreSteps = lastRestore?.steps ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>保存・バックアップ設定</h1>
          <p className="page-description">
            業務データの保存場所と、万一に備えたデータの控え（バックアップ）を管理します。
          </p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0" style={{ whiteSpace: 'pre-line' }}>{message}</p></Notice>}
      <ErrorBox error={error} />

      {warnings.map((w, i) => (
        <Notice key={`${w.kind}-${i}`} tone={noticeToneOf(w)} title={w.title}>
          <p className={w.remedy ? undefined : 'mb-0'}>{w.message}</p>
          {w.remedy && <p className="mb-0">{w.remedy}</p>}
        </Notice>
      ))}

      {pending ? (
        <Notice tone="warn" title="復元の準備ができています">
          <p>
            次にこのシステムを起動し直したときに、バックアップ「<span className="mono">{pending.archive}</span>」から復元します
            {pending.prepared_at ? `（準備した日時: ${formatDateTime(pending.prepared_at)}）` : ''}。戻し終えるまで、登録・変更は止めています。
          </p>
          <ul>{pendingRestoreLines(pending).map((l, i) => <li key={i}>{l}</li>)}</ul>
          <p><Link to={wizardUrl()}>復元の案内で、10 の手順を見る</Link></p>
          <ErrorBox error={cancelRestore.error} />
          {canRestore && (
            <p className="mb-0" style={{ marginTop: 8 }}>
              <button
                type="button" className="btn btn-sm" disabled={cancelRestore.isPending}
                onClick={async () => {
                  const ok = await confirm({
                    title: '準備した復元を取り消しますか？',
                    message: (
                      <p>
                        次に起動し直しても、バックアップ「<span className="mono">{pending.archive}</span>」からは復元しません。
                        いまのデータのまま使い続けます（止めていた登録・変更も戻します）。
                      </p>
                    ),
                    confirmLabel: '準備を取り消す',
                  })
                  if (ok) cancelRestore.mutate()
                }}
              >
                {cancelRestore.isPending ? '取り消しています…' : '準備を取り消す'}
              </button>
            </p>
          )}
        </Notice>
      ) : data?.restore_pending && (
        <Notice tone="warn" title="復元の準備ができています">
          <p className="mb-0">次にこのシステムを起動し直したときに、選んだバックアップから復元されます。</p>
        </Notice>
      )}

      {lastRestore?.rolled_back && (
        <Notice tone="danger" title="バックアップから復元できませんでした（元のデータに戻しました）">
          <p>{lastRestore.message}</p>
          {restoreProblems.length > 0 && <ul>{restoreProblems.map((p, i) => <li key={i}>{p}</li>)}</ul>}
          <p className="text-sm">
            {formatDateTime(lastRestore.at)}・バックアップ「<span className="mono">{lastRestore.archive}</span>」・
            <Link to={wizardUrl()}>復元の案内で、どの手順で通らなかったかを見る</Link>
          </p>
          {restoreSteps.length > 0 && (
            <details>
              <summary>手順の記録</summary>
              <ol className="mb-0">{restoreSteps.map((s, i) => <li key={i}>{s}</li>)}</ol>
            </details>
          )}
        </Notice>
      )}

      {/* 新しい PC への復旧の結果 */}
      <RecoveryCard />

      {health && !health.ok && (
        <Notice tone="danger" title="バックアップの保存先に問題があります">
          <p>{health.problem}</p>
          {health.remedy && <p>{health.remedy}</p>}
          <p className="mb-0 text-sm">
            業務のデータ（データベース）は問題なく使えています。下の「バックアップの保存先」で保存先を選び直すと、次のバックアップから保存されます。
          </p>
        </Notice>
      )}

      <StorageLocationCard />

      {/* アプリの版（新しい版は、新しいインストーラを親機で開いて入れる。手順はヘルプの「新しい版に更新する」） */}
      <div className="card">
        <h2>アプリの版</h2>
        <p className="mb-0">
          いまの版: <strong>{session.version || '—'}</strong>
          <span className="text-sm text-weak">（新しい版にするときは、先にバックアップを作ってから、新しいインストーラを親機で開きます）</span>
        </p>
      </div>

      <FileStorageCard />

      <BackupDestinationSection canEdit={canSettings} onMessage={setMessage} />

      {protection && canSettings && (
        <BackupProtectionCard protection={protection} minLength={minLength} onSaved={setMessage} />
      )}

      {/* 復旧の合言葉が台の外にあるか（暗号化している会社だけ出る） */}
      {data?.escrow && (
        <BackupEscrowCard escrow={data.escrow} canExport={canRestore} onSaved={setMessage} />
      )}

      {data?.retention && <BackupRetentionCard retention={data.retention} canEdit={canSettings} onSaved={setMessage} />}

      {data && <BackupMediaCard lastOffline={data.last_offline ?? null} media={data.media ?? []} />}

      {canCreate && (
        <div className="card">
          <h2>今すぐバックアップを取る</h2>
          <p>
            データベース・添付ファイル・共有資料（過去の版もすべて）・社内メールの添付を、世代として保存します。
            前の世代から変わっていないファイルは写し直さず、世代どうしで共有します（2 回めからは、増えた分だけを書きます）。
            {data?.auto_enabled && `　自動バックアップ: 毎日 ${data.auto_time}`}
          </p>
          <Notice tone={encNote.tone}><p className="mb-0">{encNote.text}</p></Notice>
          <MoreDetails label="このときだけ、別のパスフレーズで暗号化する">
            <p className="text-sm">
              このバックアップだけ、ここで入れたパスフレーズで暗号化します（「バックアップの暗号化」の決めは変わりません）。
              持ち出しやすいように、すべてを 1 つのファイル（前の形式）にまとめます（世代と同じ決まりで、古いものから片付きます）。
              忘れると、このバックアップから戻せません。紙に書くなど、パソコンとは別の場所に控えてください。
            </p>
            <div className="form-grid">
              <TextField
                label="パスフレーズ" type="password" autoComplete="new-password"
                value={oncePass} onChange={setOncePass}
                hint={`${minLength} 文字以上。送ったら、この欄は空にします。`}
                error={fieldError(create.error, 'passphrase') ?? (oncePass ? onceProblems.passphrase : undefined)}
              />
              <TextField
                label="パスフレーズ（もう一度）" type="password" autoComplete="new-password"
                value={onceConfirm} onChange={setOnceConfirm}
                error={onceConfirm ? onceProblems.passphrase_confirm : undefined}
              />
            </div>
          </MoreDetails>
          <ErrorBox error={create.error} />
          <div className="btn-row">
            <button
              type="button" className="btn btn-save"
              onClick={submitCreate}
              disabled={opBusy || Boolean(createBlock)}
            >
              {create.isPending ? '作成しています…' : 'バックアップを作成する'}
            </button>
            {createBlock && <span className="text-sm text-weak">{createBlock}</span>}
          </div>
        </div>
      )}

      {canRestore && (
        <div className="card">
          <h2>バックアップから戻す（復元の案内）</h2>
          <p>
            前の時点へ戻すときは、「復元の案内」で 10 の手順を順に進めます。いまの状態を自動で保存し、戻すものをすべて確かめてから戻し、
            どこかで通らなければ、自動で戻す前の状態に戻します。
          </p>
          <Link className="btn" to={wizardUrl()}>復元の案内を開く</Link>
        </div>
      )}

      {session.can('core.export:all') && (
        <div className="card">
          <h2>すべてのデータを取り出す</h2>
          <p>
            登録されているデータを、Excel で開ける形（CSV）と添付ファイルにまとめて 1 つのファイルにします。
            ほかのソフトへ移すときや、記録として保管するときにお使いください。
          </p>
          <Notice tone="warn">
            <p className="mb-0">
              社員や取引先の個人情報が含まれます。保管場所と共有範囲にご注意ください。
              安全のため、パスワードの情報は含まれません。
            </p>
          </Notice>
          <div className="btn-row">
            <a className="btn" href="/api/export/all">
              <span aria-hidden="true">⬇</span> すべてのデータを保存する
            </a>
          </div>
        </div>
      )}

      {session.can('core.export:all') && <DocumentExportCard />}

      <div className="card">
        <h2>保存されているバックアップ</h2>
        <p className="text-sm text-weak">
          保存先: <span className="mono">{data?.backup_dir}</span>
          {data?.retention
            ? `　世代を残す決まり: ${retentionText(data.retention.policy)}（復元前の退避と、戻せることを確かめた最新の世代は消しません）。`
            : data && `　${data.keep_generations} 世代まで保存します（古いものから自動で削除します。復元前の退避は消しません）。`}
        </p>
        <p className="text-sm">
          「中身を確かめる」は、壊れていないかを記録と照らします（データは変わりません）。
          戻せるかは「試しの復元」で確かめます（作業用の場所へ戻して確かめ、いまのデータには触りません）。
        </p>
        {testRestore.isPending && (
          <Notice tone="info">
            <p className="mb-0">
              試しの復元をしています。データの大きさによっては数分かかります。終わると結果を出します（一覧の「試しの復元」にも残ります）。
            </p>
          </Notice>
        )}
        <ErrorBox error={listError} />

        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState
            title="バックアップがまだありません"
            hint="「バックアップを作成する」から、最初の控えを取っておきましょう。"
          />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>作成日時</th>
                  <th>種類</th>
                  <th className="num">大きさ</th>
                  <th>暗号化</th>
                  <th>状態</th>
                  <th>試しの復元</th>
                  <th><span className="sr-only">操作</span></th>
                </tr>
              </thead>
              <tbody>
                {data.items.map((b) => {
                  const st = archiveStateText(b)
                  const tr = testRestoreText(b.test_restore, formatDateTime)
                  const acts = archiveActions(b, session.can)
                  // 真正性は、気をつけるもの（確かめられない・書き換えられている）だけを一覧に添える
                  const au = b.authenticity === 'unverifiable' || b.authenticity === 'tampered'
                    ? authenticityText(b.authenticity, { ok: b.state !== 'broken' }) : null
                  const verifying = verify.isPending && verify.variables?.name === b.name
                  const testing = testRestore.isPending && testRestore.variables?.name === b.name
                  return (
                    <tr key={b.name}>
                      <td className="nowrap">{formatDateTime(b.created_at)}</td>
                      <td>
                        {b.note || '—'}
                        {archiveKindBadges(b).map((k) => <span key={k}>{' '}<Badge tone="gray">{k}</Badge></span>)}
                        {b.format && <span>{' '}<Badge tone={b.format === 'store' ? 'blue' : 'gray'}>{archiveFormatLabel(b)}</Badge></span>}
                        {keptForLabels(b.kept_for).length > 0 && (
                          <span className="text-sm text-weak" style={{ display: 'block' }}>残す理由: {keptForLabels(b.kept_for).join('・')}</span>
                        )}
                      </td>
                      <td className="num">{archiveSizeText(b, formatBytes)}</td>
                      <td>{b.encrypted ? <Badge tone="blue">あり</Badge> : <Badge tone="gray">なし</Badge>}</td>
                      <td>
                        <Badge tone={st.tone}>{st.label}</Badge>
                        {st.detail && <span className="text-sm" style={{ display: 'block' }}>{st.detail}</span>}
                        {b.state === 'ok' && b.checked_at && (
                          <span className="text-sm text-weak" style={{ display: 'block' }}>{formatDateTime(b.checked_at)} に確かめました</span>
                        )}
                        {au && <span className="text-sm" style={{ display: 'block' }}>{au.label}</span>}
                      </td>
                      <td>
                        <Badge tone={tr.tone}>{tr.label}</Badge>
                        {tr.detail && <span className="text-sm" style={{ display: 'block' }}>{tr.detail}</span>}
                      </td>
                      <td className="actions">
                        {acts.verify && (
                          <button
                            type="button" className="btn btn-sm" disabled={opBusy}
                            onClick={() => run({ op: 'verify', name: b.name })}
                          >
                            {verifying ? '確かめています…' : '中身を確かめる'}
                          </button>
                        )}{' '}
                        {acts.testRestore && (
                          <button
                            type="button" className="btn btn-sm" disabled={opBusy || Boolean(acts.blocked)}
                            title={acts.blocked || undefined}
                            onClick={() => run({ op: 'test', name: b.name })}
                          >
                            {testing ? '試しています…' : '試しの復元'}
                          </button>
                        )}{' '}
                        {acts.copy && (
                          <button
                            type="button" className="btn btn-sm" disabled={opBusy || Boolean(acts.blocked)}
                            title={acts.blocked || undefined}
                            onClick={() => openCopy(b.name)}
                          >
                            別の媒体へ写す
                          </button>
                        )}{' '}
                        {acts.restore && (acts.blocked ? (
                          <button type="button" className="btn btn-sm btn-outline-danger" disabled title={acts.blocked}>復元</button>
                        ) : (
                          <Link className="btn btn-sm btn-outline-danger" to={wizardUrl(b.name)}>復元</Link>
                        ))}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {passAsk && (
        <PassphraseDialog
          op={passAsk.op} name={passAsk.name}
          value={pass} onChange={setPass}
          busy={passMutation.isPending}
          error={passMutation.variables?.withPassphrase && !passMutation.isPending ? passMutation.error : null}
          onCancel={() => { if (!passMutation.isPending) closePassAsk() }}
          onSubmit={() => run(passAsk, pass)}
        />
      )}

      {verified && (
        <VerifyResultDialog
          result={verified} canTest={canCreate} busy={opBusy}
          onTest={() => {
            const name = verified.name
            setVerified(null)
            run({ op: 'test', name })
          }}
          onClose={() => setVerified(null)}
        />
      )}

      {tested && <TestRestoreResultDialog result={tested} onClose={() => setTested(null)} />}

      {copying && (
        <CopyDialog
          name={copying} dest={copyDest} onDest={setCopyDest}
          busy={copy.isPending} error={copy.error}
          result={copy.data && copy.variables?.name === copying ? copy.data : null}
          onSubmit={() => copy.mutate({ name: copying, dest: copyDest.trim() })}
          onClose={() => {
            if (copy.isPending) return
            setCopying(null)
            copy.reset()
          }}
        />
      )}
    </>
  )
}
