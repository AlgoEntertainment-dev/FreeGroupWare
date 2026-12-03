/**
 * 検索の索引（管理）。「全データから検索」の索引の状況を確かめ、作り直す（search.index:manage）。
 *
 * - 索引は業務データから作り直せる写し。保存の対象（バックアップ）には入らない。データを戻したあとは自動で作り直す
 * - 作り直しは新しいファイルに作り、確かめてから切り替える。そのあいだも、いまの索引で検索できる（結果は欠けない）。
 *   使える索引がまだ無いとき（はじめて作る・データを戻したあと）だけは、できあがるまで検索の結果が出ない（状態の説明はサーバーの文を出す）
 * - 索引の中身（記録の本文）は、この画面にも出さない。出すのは件数と進み具合だけ
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { searchApi, secondsText } from '../../api/search'
import type { SearchJob, SearchStatus } from '../../api/search'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { Badge, ConfirmDialog, ErrorBox, Loading, formatBytes, formatDateTime } from '../../components/ui'

const STATE_VIEW: Record<SearchStatus['state'], { label: string; tone: 'green' | 'orange' | 'red' }> = {
  ready: { label: '使えます', tone: 'green' },
  rebuilding: { label: '作り直しています', tone: 'orange' },
  unavailable: { label: '使えません', tone: 'red' },
}

const n = (v: number) => v.toLocaleString('ja-JP')

export function SearchIndexPage() {
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [asking, setAsking] = useState(false)

  const status = useQuery({
    queryKey: ['search-index-status'],
    queryFn: searchApi.status,
    // 作り直しているあいだは、進み具合を少しずつ読み直す
    refetchInterval: (q) => (q.state.data?.job ? 1500 : 30_000),
  })
  const reindex = useMutation({
    mutationFn: searchApi.reindex,
    onSuccess: async (r) => {
      setAsking(false)
      saved.succeed(r.message)
      await queryClient.invalidateQueries({ queryKey: ['search-index-status'] })
    },
  })

  const st = status.data
  const running = Boolean(st?.job)
  const view = st ? STATE_VIEW[st.state] : undefined

  return (
    <>
      <div className="page-header">
        <div>
          <h1>検索の索引</h1>
          <p className="page-description">
            「全データから検索」で使う索引の状況です。索引は業務データから作り直せる写しで、保存の対象（バックアップ）には入りません。
          </p>
        </div>
        <div className="spacer" />
        <button
          type="button" className="btn btn-save" onClick={() => setAsking(true)}
          disabled={!st || running || reindex.isPending}
        >
          索引を作り直す
        </button>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={status.error} />

      {!st ? (
        status.isLoading ? <div className="card"><Loading /></div> : null
      ) : (
        <>
          <div className="card">
            <h2>いまの状況</h2>
            <table className="kv">
              <tbody>
                <tr>
                  <th>状態</th>
                  <td>
                    {view && <Badge tone={view.tone}>{view.label}</Badge>}
                    {st.message && <div className="text-sm text-weak">{st.message}</div>}
                  </td>
                </tr>
                <tr><th>索引にある記録</th><td>{n(st.documents)} 件</td></tr>
                <tr>
                  <th>反映を待っている変更</th>
                  <td>{n(st.pending)} 件 <span className="text-sm text-weak">（数秒のうちに、または次に検索したときに反映します）</span></td>
                </tr>
                <tr><th>最後に作り直した日時</th><td>{st.last_built_at ? formatDateTime(st.last_built_at) : 'まだありません'}</td></tr>
                <tr><th>索引の大きさ</th><td>{formatBytes(st.index_bytes)}</td></tr>
              </tbody>
            </table>
            {st.job && <JobProgress job={st.job} />}
          </div>

          {st.last_job && (
            <div className="card">
              <h2>前回の作り直し</h2>
              <JobSummary job={st.last_job} />
            </div>
          )}

          <div className="card">
            <h2>種類ごとの件数</h2>
            <div className="table-wrap">
              <table className="data search-index-kinds">
                <thead><tr><th>種類</th><th className="num">索引にある記録</th></tr></thead>
                <tbody>
                  {st.kinds.map((k) => (
                    <tr key={k.kind}><td>{k.label}</td><td className="num">{n(k.documents)} 件</td></tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </>
      )}

      {asking && (
        <ConfirmDialog
          title="検索の索引を作り直しますか？"
          message={(
            <>
              <p>すべての記録を読み直して、検索の索引を作り直します。業務のデータは変わりません。</p>
              <p>新しい索引を作って確かめてから切り替えます。作り直しのあいだも、いまの索引で検索できます（結果は欠けません）。記録の多い会社では数分かかります。</p>
            </>
          )}
          confirmLabel="作り直す"
          variant="save"
          busy={reindex.isPending}
          error={reindex.error}
          onCancel={() => setAsking(false)}
          onConfirm={() => reindex.mutate()}
        />
      )}
    </>
  )
}

function JobProgress({ job }: { job: SearchJob }) {
  return (
    <div className="search-job" role="status" aria-live="polite">
      <p className="mb-0"><strong>作り直しています</strong>（{job.reason}）</p>
      <div className="progress-wrap">
        <span className="progress" aria-hidden="true"><span style={{ width: `${job.percent}%` }} /></span>
        <span>{n(job.done)} / {n(job.total)} 件（{job.percent}%）</span>
      </div>
      <p className="text-sm text-weak mb-0">新しい索引を作り終えて確かめてから、切り替えます。</p>
    </div>
  )
}

function JobSummary({ job }: { job: SearchJob }) {
  return (
    <table className="kv">
      <tbody>
        <tr><th>理由</th><td>{job.reason}{job.full ? '' : '（内容の変わった種類だけ）'}</td></tr>
        <tr><th>始めた日時</th><td>{formatDateTime(job.started_at)}</td></tr>
        {job.finished_at && <tr><th>終わった日時</th><td>{formatDateTime(job.finished_at)}</td></tr>}
        <tr><th>かかった時間</th><td>{secondsText(job.seconds)}</td></tr>
        <tr><th>読み直した記録</th><td>{n(job.done)} 件</td></tr>
        {job.error && <tr><th>うまくいかなかった理由</th><td><strong>{job.error}</strong></td></tr>}
      </tbody>
    </table>
  )
}
