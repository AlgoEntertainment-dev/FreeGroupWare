/**
 * ごみ箱（管理 → ごみ箱）。
 *
 * - 見られる種類の、ごみ箱の中のもの（戻した・完全に消したものも選べる）を並べ、種類・状態・日付・言葉で絞り込む
 * - 戻す: 「ごみ箱から戻す」の権限の人（管理者の役割）と、自分で削除した人（その種類の削除の権限があるとき）
 * - 完全に削除: 専用の権限（管理者にも初期では無い）。対象・関連データ・元に戻せないこと・バックアップに残ることを出し、
 *   会社名の入力と、直前（5 分以内）の再認証のあとで行う。処理 ID ごとに 1 回だけ走り、止まったら同じ処理 ID で続きから消す
 * - 戻せる期間（1〜365 日）の設定
 */
import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { PurgeJob, TrashFilter, TrashItem, TrashPurgeRequest } from '../api/trash'
import { RETENTION_MAX, RETENTION_MIN, jobFinished, newPurgeJobId, purgeProgress, retentionDaysError, trashApi } from '../api/trash'
import { isReauthRequired } from '../api/reauth'
import { companyNameMatches } from '../api/erase'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { RelatedList } from '../components/DeleteDialog'
import { ReauthDialog } from '../components/ReauthDialog'
import { SavedBanner, useSaveFeedback } from '../components/form'
import { Badge, EmptyState, ErrorBox, Loading, Notice, TextField, fieldError, formatDateTime } from '../components/ui'

const STATE_LABELS: Record<string, string> = {
  trashed: 'ごみ箱の中', restored: '戻した', purging: '完全削除の途中', purged: '完全に削除した',
}

export function TrashPage() {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const saved = useSaveFeedback()
  const [filter, setFilter] = useState<TrashFilter>({})
  const [q, setQ] = useState('')
  const [selected, setSelected] = useState<number[]>([])
  const [purge, setPurge] = useState<{ ids: number[]; jobId?: string } | null>(null)

  const list = useQuery({ queryKey: ['trash', filter], queryFn: () => trashApi.list(filter) })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['trash'] })

  const restore = useMutation({
    mutationFn: (it: TrashItem) => trashApi.restore(it.id),
    onSuccess: async (res) => {
      saved.succeed(res.message)
      setSelected([])
      await refresh()
    },
  })
  const resume = useMutation({
    mutationFn: (job: PurgeJob) => trashApi.job(job.id),
    onSuccess: (job) => setPurge({ ids: job.items.map((i) => i.trash_item_id), jobId: job.id }),
  })

  const data = list.data
  const items = data?.items ?? []
  const can = data?.can ?? { restore: false, purge: false, setting: false }
  // 完全削除を申請しているものは選べない（**同じものを 2 回申請しない**）
  const selectable = items.filter((it) => it.state === 'trashed' && !it.purge_request)
  const allSelected = selectable.length > 0 && selectable.every((it) => selected.includes(it.id))
  const toggle = (id: number) => setSelected((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]))
  const set = (patch: Partial<TrashFilter>) => {
    setSelected([])
    setFilter((f) => ({ ...f, ...patch, page: 1 }))
  }
  const page = filter.page ?? 1
  const pages = data ? Math.max(1, Math.ceil(data.total / Math.max(1, data.per_page))) : 1

  return (
    <>
      <div className="page-header">
        <div>
          <h1>ごみ箱</h1>
          <p className="page-description">
            削除したものは、ここに {data?.retention_days ?? 30} 日のあいだ入っていて、元に戻せます。
            期間を過ぎると、毎日の片付けで完全に消えます（ほかのデータが使っているものは、理由を出して残します）。
          </p>
        </div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={list.error} />
      <ErrorBox error={restore.error} />
      <ErrorBox error={resume.error} />

      <div className="card">
        <form className="toolbar trash-filters" onSubmit={(e) => { e.preventDefault(); set({ q }) }}>
          <label>
            種類{' '}
            <select value={filter.kind ?? ''} onChange={(e) => set({ kind: e.target.value || undefined })}>
              <option value="">すべて</option>
              {(data?.kinds ?? []).map((k) => <option key={k.key} value={k.key}>{k.label}</option>)}
            </select>
          </label>
          <label>
            状態{' '}
            <select value={filter.state ?? ''} onChange={(e) => set({ state: e.target.value || undefined })}>
              <option value="">ごみ箱の中</option>
              <option value="all">戻した・完全に削除したものも</option>
            </select>
          </label>
          <label>
            削除した日{' '}
            <input type="date" aria-label="削除した日（から）" value={filter.from ?? ''} onChange={(e) => set({ from: e.target.value || undefined })} />
            {' 〜 '}
            <input type="date" aria-label="削除した日（まで）" value={filter.to ?? ''} onChange={(e) => set({ to: e.target.value || undefined })} />
          </label>
          <input type="text" aria-label="言葉で探す" placeholder="名前・理由・削除した人で探す" value={q} onChange={(e) => setQ(e.target.value)} />
          <button type="submit" className="btn">探す</button>
          <label className="checkbox-inline">
            <input type="checkbox" checked={Boolean(filter.blocked)} onChange={(e) => set({ blocked: e.target.checked })} />
            完全に消せずに残っているものだけ
          </label>
          <label className="checkbox-inline">
            <input type="checkbox" checked={Boolean(filter.expired)} onChange={(e) => set({ expired: e.target.checked })} />
            戻せる期限を過ぎたものだけ
          </label>
        </form>

        {can.purge && (
          <div className="btn-row trash-actions">
            <button type="button" className="btn btn-danger" disabled={selected.length === 0} onClick={() => setPurge({ ids: selected })}>
              選んだものを完全に削除する（{selected.length} 件）
            </button>
            <span className="text-sm text-weak">元に戻せません。バックアップには残ります（世代の保持の期間まで）。</span>
          </div>
        )}

        {list.isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          <EmptyState icon="🗑️" title="ごみ箱に入っているものはありません" hint="削除したものは、ここに入り、決めた日数のあいだ戻せます。" />
        ) : (
          <div className="table-wrap">
            <table className="data trash-table">
              <thead>
                <tr>
                  {can.purge && (
                    <th>
                      <input
                        type="checkbox" aria-label="すべて選ぶ" checked={allSelected}
                        onChange={(e) => setSelected(e.target.checked ? selectable.map((it) => it.id) : [])}
                      />
                    </th>
                  )}
                  <th>種類</th>
                  <th>名前・元の場所</th>
                  <th>削除した人・日時</th>
                  <th>戻せる期限</th>
                  <th>理由</th>
                  <th>状態</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((it) => (
                  <tr key={it.id}>
                    {can.purge && (
                      <td>
                        {it.state === 'trashed' && !it.purge_request && (
                          <input type="checkbox" aria-label={`${it.label}を選ぶ`} checked={selected.includes(it.id)} onChange={() => toggle(it.id)} />
                        )}
                      </td>
                    )}
                    <td className="nowrap">{it.kind_label}</td>
                    <td>
                      <strong>{it.label}</strong>
                      <span className="text-sm text-weak" style={{ display: 'block' }}>
                        {it.origin_path ? <Link to={it.origin_path}>{it.origin}</Link> : it.origin}
                      </span>
                    </td>
                    <td>
                      {it.deleted_by_name || '—'}
                      <span className="text-sm text-weak" style={{ display: 'block' }}>{formatDateTime(it.deleted_at)}</span>
                    </td>
                    <td>
                      {formatDateTime(it.restore_until)}
                      {it.expired && it.state === 'trashed' && <> <Badge tone="orange">期限を過ぎました</Badge></>}
                    </td>
                    <td className="trash-reason">{it.reason || '—'}</td>
                    <td>
                      <Badge tone={it.state === 'trashed' ? 'blue' : it.state === 'restored' ? 'green' : 'gray'}>
                        {STATE_LABELS[it.state] ?? it.state}
                      </Badge>
                      {/* 完全削除の承認を申請しているもの（承認が下りるまで消えません） */}
                      {it.purge_request && (
                        <div className="text-sm" style={{ marginTop: 4 }}>
                          <Badge tone="orange">{it.purge_request.status_label}</Badge>
                          <span className="text-weak" style={{ display: 'block' }}>完全削除の申請中（承認が下りるまで消えません）</span>
                        </div>
                      )}
                      {it.blocked_reason && <div className="text-sm trash-blocked">{it.blocked_reason}</div>}
                    </td>
                    <td className="actions">
                      {it.state === 'trashed' && it.can_restore && (
                        <button
                          type="button" className="btn btn-sm" disabled={restore.isPending}
                          onClick={async () => {
                            if (await confirm({
                              title: `${it.kind_label}「${it.label}」を元に戻しますか？`,
                              message: <p>元の場所に戻り、一覧と検索に出るようになります。</p>,
                              confirmLabel: '元に戻す', variant: 'save',
                            })) restore.mutate(it)
                          }}
                        >
                          元に戻す
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {pages > 1 && (
          <div className="btn-row" style={{ justifyContent: 'center', marginTop: 12 }}>
            <button type="button" className="btn btn-sm" disabled={page <= 1} onClick={() => setFilter((f) => ({ ...f, page: page - 1 }))}>← 前へ</button>
            <span className="text-sm">{page} / {pages} ページ（{data?.total ?? 0} 件）</span>
            <button type="button" className="btn btn-sm" disabled={page >= pages} onClick={() => setFilter((f) => ({ ...f, page: page + 1 }))}>次へ →</button>
          </div>
        )}
      </div>

      {can.purge && (data?.jobs?.length ?? 0) > 0 && <RecentJobs jobs={data?.jobs ?? []} busy={resume.isPending} onResume={(j) => resume.mutate(j)} />}
      <RetentionCard />

      {purge && (
        <PurgeDialog
          ids={purge.ids} jobId={purge.jobId} needsApproval={data?.purge_requires_approval ?? false}
          onClose={() => {
            setPurge(null)
            setSelected([])
            void refresh()
          }}
        />
      )}
    </>
  )
}

/** 最近の完全削除の処理（止まったものは、同じ処理 ID で続きから消せる）。 */
function RecentJobs({ jobs, busy, onResume }: { jobs: PurgeJob[]; busy: boolean; onResume: (job: PurgeJob) => void }) {
  return (
    <div className="card">
      <h2>完全削除の処理（最近のもの）</h2>
      <div className="table-wrap">
        <table className="data">
          <thead>
            <tr><th>始めた日時</th><th>行った人</th><th>結果</th><th></th></tr>
          </thead>
          <tbody>
            {jobs.map((j) => (
              <tr key={j.id}>
                <td>
                  {formatDateTime(j.created_at)}
                  {j.kind === 'auto' && <> <Badge tone="gray">毎日の片付け</Badge></>}
                </td>
                <td>{j.requested_by_name || '—'}</td>
                <td>{purgeProgress(j).text}</td>
                <td className="actions">
                  {j.kind !== 'auto' && !j.running && j.pending > 0 && (
                    <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onResume(j)}>続きから消す</button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

/** 完全削除の確かめと実行（会社名・再認証・進み具合・続きから）。 */
function PurgeDialog({ ids, jobId: givenJobId, needsApproval, onClose }: {
  ids: number[]; jobId?: string; needsApproval: boolean; onClose: () => void
}) {
  const preview = useQuery({
    queryKey: ['purge-preview', ids.join(',')],
    queryFn: () => trashApi.purgePreview(ids),
    staleTime: 0, gcTime: 0, retry: false,
  })
  const [jobId] = useState(() => givenJobId ?? newPurgeJobId())
  const [confirmText, setConfirmText] = useState('')
  const [agree, setAgree] = useState(false)
  const [reauth, setReauth] = useState(false)
  const [job, setJob] = useState<PurgeJob | null>(null)
  // 承認が要る会社では、消さずに申請になる（承認が下りてから消えます）
  const [reason, setReason] = useState('')
  const [requested, setRequested] = useState<TrashPurgeRequest | null>(null)
  const start = useMutation({
    mutationFn: () => trashApi.purge(ids, confirmText, jobId, reason),
    onSuccess: (res) => {
      if (res.purge_request) setRequested(res.purge_request)
      else setJob(res)
    },
    onError: (err) => { if (isReauthRequired(err)) setReauth(true) },
  })

  // 進み具合を 1 秒ごとに読む（終わるまで）
  useEffect(() => {
    if (!job || jobFinished(job)) return undefined
    const timer = window.setTimeout(() => {
      trashApi.job(job.id).then(setJob).catch(() => setJob({ ...job }))
    }, 1000)
    return () => window.clearTimeout(timer)
  }, [job])

  const items = preview.data?.items ?? []
  const company = preview.data?.company_name ?? ''
  const purgeable = items.filter((p) => p.can_purge).length
  const finished = job !== null && jobFinished(job)
  const running = job !== null && !finished
  const busy = start.isPending || running
  const ready = agree && companyNameMatches(confirmText, company) && purgeable > 0 && !busy &&
    (!needsApproval || reason.trim() !== '')
  const progress = job ? purgeProgress(job) : null

  return (
    <>
      <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label="完全に削除する" onClick={() => !busy && onClose()}>
        <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
          <h2>{needsApproval ? '選んだものの完全削除を申請します' : '選んだものを完全に削除します'}</h2>
          {requested && (
            <Notice tone="info" title="承認を申請しました">
              <p className="mb-0">
                <strong>まだ消していません。</strong>承認が下りてから消します（{requested.item_count} 件）。
                いまの状態は「{requested.status_label}」です。承認の画面で進み具合を見られます。
              </p>
            </Notice>
          )}
          {!job && !requested && (
            <>
              <Notice tone="danger" title="元に戻せません">
                <p className="mb-0">
                  完全に削除すると、ごみ箱からも消え、画面から戻す方法はありません。
                  添付ファイル・共有資料のファイルも、ほかの記録が使っていなければ消します。
                  {needsApproval && <> <strong>この会社では承認が要ります。承認が下りるまでは消えません。</strong></>}
                </p>
              </Notice>
              <Notice tone="warn" title="バックアップには残ります（世代の保持の期間まで）">
                <p className="mb-0">
                  消す前に作ったバックアップの世代の中には、消す前のデータが残ります。その世代から復元すると、消したデータが戻ります。
                </p>
              </Notice>
              {preview.isLoading && <Loading label="完全に消せるかを確かめています…" />}
              <ErrorBox error={preview.error} />
              {items.length > 0 && (
                <ul className="purge-list">
                  {items.map((p) => (
                    <li key={p.id}>
                      <strong>{p.kind_label}「{p.label}」</strong>{' '}
                      {p.can_purge ? <Badge tone="red">完全に消します</Badge> : <Badge tone="gray">消せません（残します）</Badge>}
                      {p.files > 0 && <span className="text-sm text-weak">（ファイル {p.files} 個）</span>}
                      {p.reason && <div className="text-sm">{p.reason}</div>}
                      <RelatedList related={p.related} title="関連データ" />
                    </li>
                  ))}
                </ul>
              )}
              {company && (
                <TextField
                  label={`確かめのため、会社名「${company}」をそのまま入れてください`} required
                  value={confirmText} onChange={setConfirmText} error={fieldError(start.error, 'confirm_text')}
                />
              )}
              {needsApproval && (
                <TextField
                  label="完全に削除する理由（承認する方が読みます）" required
                  value={reason} onChange={setReason} error={fieldError(start.error, 'reason')}
                />
              )}
              <div className="checkbox-row">
                <input type="checkbox" id="purge-agree" checked={agree} onChange={(e) => setAgree(e.target.checked)} />
                <label htmlFor="purge-agree" style={{ fontWeight: 400, marginBottom: 0 }}>
                  元に戻せないこと・バックアップの世代には残ることを確かめました
                </label>
              </div>
              <p className="text-sm text-weak">完全に削除する前に、パスワードをもう一度確かめます（確かめてから 5 分のあいだ有効）。</p>
            </>
          )}
          {progress && (
            <>
              <div className="progress" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={progress.percent}>
                <span style={{ width: `${progress.percent}%` }} />
              </div>
              <p>{progress.text}</p>
              {finished && job && job.items.some((i) => i.result === 'blocked') && (
                <ul className="purge-list">
                  {job.items.filter((i) => i.result === 'blocked').map((i) => (
                    <li key={i.trash_item_id}><strong>{i.kind_label}「{i.label}」</strong>: {i.message}</li>
                  ))}
                </ul>
              )}
              {job && job.files_pending > 0 && (
                <p className="text-sm text-weak">消せなかったファイルが {job.files_pending} 個あります。毎日の片付けで、もう一度消します。</p>
              )}
            </>
          )}
          <ErrorBox error={start.error && !isReauthRequired(start.error) ? start.error : null} />
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>{finished ? '閉じる' : 'キャンセル'}</button>
            {!job && !requested && (
              <button type="button" className="btn btn-danger" disabled={!ready} onClick={() => start.mutate()}>
                {start.isPending
                  ? (needsApproval ? '申請しています…' : '始めています…')
                  : (needsApproval ? `完全削除の承認を申請する（${purgeable} 件）` : `完全に削除する（${purgeable} 件）`)}
              </button>
            )}
            {finished && job?.state === 'failed' && (
              <button type="button" className="btn btn-danger" disabled={start.isPending} onClick={() => start.mutate()}>続きから消す</button>
            )}
          </div>
        </div>
      </div>
      {reauth && (
        <ReauthDialog
          onCancel={() => setReauth(false)}
          onDone={() => {
            setReauth(false)
            start.mutate()
          }}
        />
      )}
    </>
  )
}

/** 戻せる期間（1〜365 日）の設定。 */
function RetentionCard() {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const saved = useSaveFeedback()
  const settings = useQuery({ queryKey: ['trash-settings'], queryFn: trashApi.settings })
  const [days, setDays] = useState<string | null>(null)
  const save = useMutation({
    mutationFn: (n: number) => trashApi.saveSettings(n),
    onSuccess: async (res) => {
      setDays(null)
      saved.succeed(res.message)
      await queryClient.invalidateQueries({ queryKey: ['trash-settings'] })
      await queryClient.invalidateQueries({ queryKey: ['trash'] })
    },
  })
  const st = settings.data
  if (!st) return <ErrorBox error={settings.error} />
  const value = days ?? String(st.retention_days)
  const err = days !== null ? retentionDaysError(days) : null

  return (
    <div className="card">
      <h2>戻せる期間</h2>
      <p className="text-sm text-weak">
        削除したものを、ごみ箱から戻せる日数です（{RETENTION_MIN}〜{RETENTION_MAX} 日。はじめは {st.default} 日）。
        変えると、いまごみ箱にあるものの期限も、削除した日から数え直します。変えたことは操作履歴に残ります。
      </p>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {st.can_update ? (
        <form
          className="toolbar"
          onSubmit={async (e) => {
            e.preventDefault()
            if (days === null || err) return
            const n = Number(days.trim())
            if (await confirm({
              title: `戻せる期間を ${n} 日にしますか？`,
              message: <p>いまごみ箱にあるものの期限も、削除した日から {n} 日に変わります。期限を過ぎたものは、次の毎日の片付けで完全に消えます。</p>,
              confirmLabel: `${n} 日にする`, variant: 'save',
            })) save.mutate(n)
          }}
        >
          <label>
            日数{' '}
            <input type="number" min={RETENTION_MIN} max={RETENTION_MAX} value={value} style={{ width: '6em', minWidth: 0 }} onChange={(e) => setDays(e.target.value)} /> 日
          </label>
          <button type="submit" className="btn btn-save" disabled={days === null || Boolean(err) || save.isPending}>
            {save.isPending ? '保存しています…' : '保存する'}
          </button>
        </form>
      ) : (
        <p className="mb-0">いまは <strong>{st.retention_days} 日</strong> です（変えるのは管理者です）。</p>
      )}
      {err && <div className="field-error">{err}</div>}
      <ErrorBox error={save.error} />
    </div>
  )
}
