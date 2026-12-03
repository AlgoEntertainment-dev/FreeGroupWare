/**
 * 「保存・バックアップ設定」のバックアップの保存先。
 *
 *   - いまの状態: 保存先・媒体・状態（正常・保存中・接続されていない・容量不足・書き込み不可）・最後に作れた日時・次の予定・
 *     使っている大きさ・空き・最後の試しの復元・戻せることを確かめた世代（DestinationStatusView）
 *   - 「保存先を選ぶ」: 親機の画面に Windows の「フォルダーの選択」の窓を出す → 選んだ場所を親機が確かめる（書き込み・読み戻し・
 *     一時ファイル・上書きしない名前の付け替え。何も残さない）→ 結果を見て「この場所に決める」（前の保存先のバックアップは消さない）→
 *     「最初のバックアップを今すぐ作る」
 *   - 「詳しい設定」: 場所を入力して、同じ確かめ
 *   - 選ぶ・決めるは、親機の画面（localhost）・管理者・直前の再認証（5 分）だけ。子機では理由を出し、手立ては出さない
 * 再認証を求められたら、パスワードを確かめてから、同じ操作をもう一度送る。
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { BackupArchive } from '../../api/types'
import type { DestinationCheck, DestinationStatus } from '../../api/backupDestination'
import {
  checkLevelText, decideBlocker, destinationApi, destinationCheckHeadline, destinationFacts, destinationNoticeTone, destinationStateTone,
  pickOutcomeText,
} from '../../api/backupDestination'
import { isReauthRequired } from '../../api/reauth'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ReauthDialog } from '../../components/ReauthDialog'
import { MoreDetails } from '../../components/form'
import { Badge, ErrorBox, Loading, Notice, TextField, formatBytes, formatDateTime } from '../../components/ui'

export function BackupDestinationSection({ canEdit, onMessage }: {
  /** 保存先を変える権限（core.setting:update）。親機の画面・管理者・再認証は、親機が確かめる */
  canEdit: boolean
  onMessage: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const view = useQuery({ queryKey: ['backup-destination'], queryFn: destinationApi.view })
  const [check, setCheck] = useState<DestinationCheck | null>(null)
  const [note, setNote] = useState('')
  const [manual, setManual] = useState('')
  const [offerFirst, setOfferFirst] = useState(false)
  // 直前の再認証を求められたときに、確かめたあとで送り直す操作
  const [retry, setRetry] = useState<(() => void) | null>(null)

  const reload = async () => {
    await queryClient.invalidateQueries({ queryKey: ['backup-destination'] })
    await queryClient.invalidateQueries({ queryKey: ['backups'] })
    await queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }
  const askReauth = (err: unknown, again: () => void) => {
    if (isReauthRequired(err)) setRetry(() => again)
  }

  const pick = useMutation({
    mutationFn: destinationApi.pick,
    onSuccess: (res) => {
      setNote(pickOutcomeText(res))
      setCheck(res.canceled ? null : res.check ?? null)
    },
    onError: (err) => askReauth(err, () => pick.mutate()),
  })
  const checkPath = useMutation({
    mutationFn: (path: string) => destinationApi.check(path),
    onSuccess: (res) => {
      setNote('')
      setCheck(res.check)
    },
    onError: (err, path) => askReauth(err, () => checkPath.mutate(path)),
  })
  const change = useMutation({
    mutationFn: (path: string) => destinationApi.change(path),
    onSuccess: async (res) => {
      onMessage(res.message)
      setCheck(null)
      setManual('')
      setOfferFirst(res.offer_first_backup)
      await reload()
    },
    onError: (err, path) => askReauth(err, () => change.mutate(path)),
  })
  const first = useMutation({
    mutationFn: () => api.post<BackupArchive>('/api/backups', { note: '最初のバックアップ' }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (a) => {
      setOfferFirst(false)
      onMessage(`新しい保存先に、最初のバックアップを作りました（${a.name}）。戻せるかは、一覧の「試しの復元」で確かめられます。`)
      await reload()
    },
  })
  const recheck = useMutation({
    mutationFn: () => api.post('/api/backups/health-check', {}, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async () => { await reload() },
  })

  const v = view.data
  const busy = pick.isPending || checkPath.isPending || change.isPending
  const blocker = decideBlocker(check)
  const decide = async () => {
    if (!check) return
    const ok = await confirm({
      title: 'バックアップの保存先を変えますか？',
      message: (
        <>
          <p>これからのバックアップは <span className="mono">{check.path}</span> に作ります（確かめをもう一度すべてしてから切り替えます）。</p>
          <p className="mb-0">いまの保存先（<span className="mono">{v?.status.dir}</span>）のバックアップは、消さずにそのまま残します。</p>
        </>
      ),
      confirmLabel: 'この場所に決める', variant: 'save',
    })
    if (ok) change.mutate(check.path)
  }

  return (
    <div className="card">
      <h2>バックアップの保存先</h2>
      <ErrorBox error={view.error} />
      {view.isLoading && <Loading />}
      {v && <DestinationStatusView status={v.status} />}
      {v && canEdit && !v.can_change && v.change_blocked && <p className="text-sm text-weak">{v.change_blocked}</p>}
      {v && canEdit && v.can_change && (
        <>
          <p className="text-sm text-weak">
            外付けの SSD・HDD・USB メモリ・別のドライブ・（設定ファイルで許可した）NAS を選べます。業務データと別のディスクにすると、
            パソコンの故障にも備えられます。
          </p>
          <div className="btn-row">
            <button
              type="button" className="btn btn-save" disabled={busy || !v.picker_available}
              onClick={() => { setCheck(null); setNote(''); pick.mutate() }}
            >
              {pick.isPending ? '親機の画面で選んでいます…' : '保存先を選ぶ'}
            </button>
            <button type="button" className="btn" disabled={recheck.isPending} onClick={() => recheck.mutate()}>
              {recheck.isPending ? '確かめています…' : 'いまの保存先をもう一度確かめる'}
            </button>
          </div>
          {pick.isPending && (
            <p className="text-sm text-weak">
              親機の画面に「フォルダーの選択」の窓を出しました。窓でフォルダを選んで「このフォルダにする」を押してください。
            </p>
          )}
          {!v.picker_available && v.picker_reason && (
            <p className="text-sm text-weak">{v.picker_reason} 下の「詳しい設定」で、場所を入力してください。</p>
          )}
          {note && <Notice tone="info"><p className="mb-0">{note}</p></Notice>}
          <ErrorBox error={isReauthRequired(pick.error) ? null : pick.error} />
          <ErrorBox error={recheck.error} />
          {check && <DestinationCheckView check={check} />}
          {check && (
            <div className="btn-row">
              <button type="button" className="btn btn-save" disabled={Boolean(blocker) || busy} onClick={() => { void decide() }}>
                {change.isPending ? '切り替えています…' : 'この場所に決める'}
              </button>
              <button type="button" className="btn" disabled={busy} onClick={() => setCheck(null)}>やめる</button>
              {blocker && <span className="text-sm text-weak">{blocker}</span>}
            </div>
          )}
          <ErrorBox error={isReauthRequired(change.error) ? null : change.error} />
          {offerFirst && (
            <Notice tone="info" title="新しい保存先には、まだバックアップがありません">
              <p>いまのうちに、最初のバックアップを作っておきましょう（2 回めからは、増えた分だけを書きます）。</p>
              <ErrorBox error={first.error} />
              <p className="mb-0">
                <button type="button" className="btn btn-save" disabled={first.isPending} onClick={() => first.mutate()}>
                  {first.isPending ? '作っています…' : '最初のバックアップを今すぐ作る'}
                </button>
              </p>
            </Notice>
          )}
          <MoreDetails label="詳しい設定（場所を入力する）">
            <TextField
              label="保存先のフォルダの場所" value={manual} onChange={setManual}
              placeholder="例）E:\バックアップ　NAS なら \\サーバー\共有\フォルダ"
              hint={'「保存先を選ぶ」と同じ確かめをします。NAS は、設定ファイルの backup.allowed_network_paths に書いた場所だけ選べます' +
                (v.allowed_network_paths.length > 0 ? `（${v.allowed_network_paths.join('・')}）。` : '（いまは、ありません）。')}
            />
            <ErrorBox error={isReauthRequired(checkPath.error) ? null : checkPath.error} />
            <div className="btn-row">
              <button type="button" className="btn" disabled={!manual.trim() || busy} onClick={() => checkPath.mutate(manual.trim())}>
                {checkPath.isPending ? '確かめています…' : 'この場所を確かめる'}
              </button>
            </div>
          </MoreDetails>
        </>
      )}
      {v && v.previous_dirs.length > 0 && (
        <details className="text-sm">
          <summary>前の保存先（バックアップは消していません）</summary>
          <ul className="mb-0">
            {v.previous_dirs.map((p) => (
              <li key={p.dir}><span className="mono">{p.dir}</span>（{formatDateTime(p.until)} まで）</li>
            ))}
          </ul>
        </details>
      )}
      {retry && (
        <ReauthDialog
          description="バックアップの保存先を選ぶ・変えるときは、本人であることを確かめます（5 分のあいだ有効）。"
          onDone={() => {
            const again = retry
            setRetry(null)
            again()
          }}
          onCancel={() => setRetry(null)}
        />
      )}
    </div>
  )
}

/** いまの保存先の状態（状態の印・知らせ・表・同じディスクの注意）。 */
export function DestinationStatusView({ status }: { status: DestinationStatus }) {
  const tone = destinationNoticeTone(status)
  return (
    <>
      <p>
        状態: <Badge tone={destinationStateTone(status.state)}>{status.state_label}</Badge>
        {status.activity && <span className="text-sm text-weak">（{status.activity.label}）</span>}
      </p>
      {tone && (status.message || status.remedy) && (
        <Notice tone={tone}>
          {status.message && <p className={status.remedy ? undefined : 'mb-0'}>{status.message}</p>}
          {status.remedy && <p className="mb-0">{status.remedy}</p>}
        </Notice>
      )}
      <table className="kv text-sm">
        <tbody>
          {destinationFacts(status, formatDateTime, formatBytes).map((r) => (
            <tr key={r.label}>
              <th>{r.label}</th>
              <td>{r.label === 'いまの保存先' ? <span className="mono">{r.value}</span> : r.value}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {status.same_disk && status.same_disk_warning && (
        <Notice tone="warn" title="業務データと同じディスクにあります">
          <p className="mb-0">{status.same_disk_warning}</p>
        </Notice>
      )}
    </>
  )
}

/** 選んだ・入れた場所の確かめの結果（見出しと、確かめ 1 つずつの段階）。 */
export function DestinationCheckView({ check }: { check: DestinationCheck }) {
  const head = destinationCheckHeadline(check)
  return (
    <div className="destination-check">
      <Notice tone={head.tone} title={head.title}>
        <p className={head.lines.length > 0 ? undefined : 'mb-0'}>
          場所: <span className="mono">{check.path || check.requested}</span>{check.media_label && `（${check.media_label}）`}
        </p>
        {head.lines.length > 0 && <ul className="mb-0">{head.lines.map((l, i) => <li key={i}>{l}</li>)}</ul>}
      </Notice>
      <ul className="check-list">
        {check.items.map((it, i) => {
          const lv = checkLevelText(it.level)
          return (
            <li key={`${it.key}-${i}`}>
              <Badge tone={lv.tone}>{lv.label}</Badge>
              <span><strong>{it.label}</strong>　{it.message}</span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}
