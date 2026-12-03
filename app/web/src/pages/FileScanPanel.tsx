/**
 * 「操作履歴」の画面の下に出す「ウイルス検査」（受け取るファイルの検査器の状態と、最近受け付けなかったファイル）。
 * 画面の行き先は増やさない（行き先ごとのヘルプの決まりを変えずに済むよう、操作履歴の画面に並べる部品にする）。
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../api/client'
import type { FileScanStatus } from '../api/fileScan'
import { scannerHealth, unscannableCount, verdictTone } from '../api/fileScan'
import { Badge, EmptyState, ErrorBox, Loading, Notice, formatBytes, formatDateTime } from '../components/ui'

export function FileScanPanel() {
  const queryClient = useQueryClient()
  // 開いたときに、しばらく確かめていなければ、害の無い小さなファイルで試しの検査をする（時間の上限まで待つことがある）
  const status = useQuery({
    queryKey: ['file-scan'],
    queryFn: () => api.get<FileScanStatus>('/api/file-scan', { timeoutMs: LONG_TIMEOUT_MS }),
  })
  const check = useMutation({
    mutationFn: () => api.post<FileScanStatus>('/api/file-scan/check', {}, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (data) => queryClient.setQueryData(['file-scan'], data),
  })
  if (status.isLoading) {
    return <div className="card"><h2>ウイルス検査</h2><Loading /></div>
  }
  if (status.error || !status.data) {
    return <div className="card"><h2>ウイルス検査</h2><ErrorBox error={status.error} /></div>
  }
  const st = status.data
  const health = scannerHealth(st)
  const counts = st.summary.counts

  return (
    <section id="file-scan" aria-label="ウイルス検査">
      <div className="card">
        <h2>ウイルス検査</h2>
        <p>
          添付ファイル・共有資料・バックアップから戻すファイルは、隔離の場所に置いて形式を確かめ、ウイルスの検査器で検査してから保存します。
          検査器を使えない・時間切れのときは、ファイルを受け付けません。
        </p>
        <p><Badge tone={health.tone}>{health.label}</Badge> {health.description}</p>
        {!st.scanner.ready && st.scanner.detail && (
          <Notice tone="danger" title="使えない理由"><p className="mb-0">{st.scanner.detail}</p></Notice>
        )}
        {/* 検査はできるが気をつけること（例: 検査の命令が版を答えない設定） */}
        {st.scanner.ready && st.scanner.detail && (
          <Notice tone="warn" title="お知らせ"><p className="mb-0">{st.scanner.detail}</p></Notice>
        )}
        {st.scanner.ready && st.probe && !st.probe.ok && st.probe.message && (
          <Notice tone="danger" title="試しの検査の結果"><p className="mb-0">{st.probe.message}</p></Notice>
        )}
        <table className="kv">
          <tbody>
            <tr><th>検査器</th><td>{st.scanner.name}</td></tr>
            <tr><th>エンジンの版</th><td>{st.scanner.engine_version || '分かりません'}</td></tr>
            <tr><th>定義の版</th><td>{st.scanner.signature_version || '分かりません'}</td></tr>
            <tr>
              <th>定義を更新した日時</th>
              <td>{st.scanner.signature_updated ? formatDateTime(st.scanner.signature_updated) : '分かりません'}</td>
            </tr>
            <tr>
              <th>最後に検査した日時</th>
              <td>{st.summary.last_scanned_at ? formatDateTime(st.summary.last_scanned_at) : 'まだありません'}</td>
            </tr>
            <tr>
              <th>最後に確かめた日時</th>
              <td>{st.probe ? `${formatDateTime(st.probe.checked_at)}（${st.probe.duration_ms} ミリ秒）` : 'まだ確かめていません'}</td>
            </tr>
            <tr><th>1 回の検査の時間の上限</th><td>{st.timeout_seconds} 秒</td></tr>
            <tr><th>検査できないとき</th><td>受け付けません（検査を省いて受け付ける設定はありません）</td></tr>
            <tr>
              <th>最近 30 日</th>
              <td>
                安全 {counts.clean ?? 0} 件・ウイルスを検出 {counts.infected ?? 0} 件・形式で拒否 {counts.rejected ?? 0} 件・
                検査できない {unscannableCount(counts)} 件
              </td>
            </tr>
            <tr>
              <th>添付ファイルの形式</th>
              <td>{st.attachment.allowed_ext.join(' / ')}（1 つ {formatBytes(st.attachment.max_bytes)} まで）</td>
            </tr>
            <tr>
              <th>共有資料の形式</th>
              <td>{st.documents.allowed_text}（1 つ {formatBytes(st.documents.max_bytes)} まで）</td>
            </tr>
          </tbody>
        </table>
        {st.attachment.ignored_ext.length > 0 && (
          <Notice tone="warn" title="設定で許していても受け付けない拡張子">
            <p className="mb-0">
              {st.attachment.ignored_ext.join(' / ')} は、危険な形式か、中身を確かめられない形式のため受け付けません
              （設定ファイルの storage.attachment_allowed_ext から外してください）。
            </p>
          </Notice>
        )}
        <p className="text-sm">
          実行ファイル・スクリプト・HTML・SVG・マクロ付きの Office・パスワード付きのファイルは、どの設定でも受け付けません。
          古い形式の Office（.xls・.doc）と ZIP は、管理者が設定ファイルで明示したときだけ受け付けます（そのときも検査は省きません）。
        </p>
        <ErrorBox error={check.error} />
        <div className="actions">
          <button type="button" className="btn" disabled={check.isPending} onClick={() => check.mutate()}>
            {check.isPending ? '確かめています…' : 'いま確かめる'}
          </button>
        </div>
      </div>

      <div className="card">
        <h2>ウイルス検査で受け付けなかったファイル（最近 50 件）</h2>
        {st.recent.length === 0 ? (
          <EmptyState title="受け付けなかったファイルはありません" icon="✅" />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>日時</th><th>ファイル</th><th>経路</th><th>判定</th><th>理由</th><th>操作した人</th></tr>
              </thead>
              <tbody>
                {st.recent.map((r) => (
                  <tr key={r.id}>
                    <td>{formatDateTime(r.scanned_at)}</td>
                    <td>
                      {r.file_name}
                      <div className="text-sm">
                        {formatBytes(r.size_bytes)}
                        {r.sha256 && <>・SHA-256 {r.sha256.slice(0, 16)}…</>}
                      </div>
                    </td>
                    <td>{r.channel_label}</td>
                    <td><Badge tone={verdictTone(r.verdict)}>{r.verdict_label}</Badge></td>
                    <td>
                      {r.reason}
                      {r.scanner && (
                        <div className="text-sm">
                          検査器: {r.scanner}
                          {r.signature_version && `（定義 ${r.signature_version}）`}
                        </div>
                      )}
                    </td>
                    <td>{r.actor_name || r.actor_login_id || '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <p className="text-sm">
          上の操作履歴にも残ります（操作「ファイルの受け付けの拒否」）。受け付けなかったファイルの中身は残していません。
        </p>
      </div>
    </section>
  )
}
