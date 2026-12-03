/**
 * 会社のデータの全消去のあとの、はじめての起動の画面に出す結果。
 * 消したもの・消せなかったもの・残したもの・バックアップの場所を出し、「確かめました」で片付ける。
 * 消し終えていないものがあれば「完了していない」と出す。
 */
import { useMutation } from '@tanstack/react-query'
import type { EraseResult } from '../../api/erase'
import { eraseApi, eraseCompleted } from '../../api/erase'
import { ErrorBox, Notice, formatDateTime } from '../../components/ui'

export function EraseResultCard({ result, onDismissed }: { result: EraseResult; onDismissed: () => void | Promise<void> }) {
  const dismiss = useMutation({
    mutationFn: eraseApi.dismissResult,
    onSuccess: async () => { await onDismissed() },
  })
  const notErased = result.not_erased ?? []
  const completed = eraseCompleted(result)
  return (
    <div className="card erase-result">
      <h2 className="mt-0">会社のデータの全消去の結果</h2>
      <Notice tone={completed ? 'ok' : 'warn'} title={result.message}>
        {!completed && (
          <p><strong>全消去は完了していません。</strong>下の「消せなかったもの」を確かめてください。</p>
        )}
        <p className="mb-0">
          消した日時: {formatDateTime(result.at)}・業務データの場所: <span className="mono">{result.root}</span>
        </p>
      </Notice>
      <h3>消したもの</h3>
      <ul>
        {result.erased.map((t) => <li key={t.rel}>{t.label}（<span className="mono">{t.rel}</span>）</li>)}
      </ul>
      {notErased.length > 0 && (
        <>
          <h3>消せなかったもの（中身を確かめて、手作業で消してください）</h3>
          <ul>
            {notErased.map((t) => (
              <li key={t.rel}><span className="mono">{t.rel}</span>: {t.reason}</li>
            ))}
          </ul>
        </>
      )}
      {result.kept.length > 0 && (
        <>
          <h3>消さずに残したもの</h3>
          <ul>{result.kept.map((t) => <li key={t.rel}><span className="mono">{t.rel}</span> — {t.label}</li>)}</ul>
        </>
      )}
      <h3>バックアップの世代（消していません）</h3>
      {result.backup_dirs.length > 0
        ? <ul>{result.backup_dirs.map((d) => <li key={d} className="mono">{d}</li>)}</ul>
        : <p>バックアップの保存先はありません。</p>}
      <p className="text-sm text-weak">
        バックアップの中には、消す前のデータが残っています。要らなくなったら、保存先のファイルを手作業で消してください。
      </p>
      <p>
        このあと、また使い始めるときは、下で業務データの保存場所を決めます。使い終えるときは、アプリをアンインストールしてください。
      </p>
      <ErrorBox error={dismiss.error} />
      <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
        <button type="button" className="btn" disabled={dismiss.isPending} onClick={() => dismiss.mutate()}>
          結果を確かめました（この表示を閉じる）
        </button>
      </div>
    </div>
  )
}
