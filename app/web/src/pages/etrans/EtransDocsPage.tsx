/**
 * 電子取引データの「備え付ける書類」と設定。
 *
 * 電帳規は、電子取引データの保存について「システム概要書の備付け」と「画面・書面に整然とした形式かつ明瞭な状態で
 * 速やかに出力できること」を求める（電帳規 2 条 2 項一・二、4 条 1 項）。真実性の確保の方法のひとつに
 * 「訂正・削除の防止に関する事務処理規程を定め、これに沿って運用し、備え付ける」がある（電帳規 4 条 1 項四）。
 * ここでは、この製品の仕組みの説明・操作の説明と、会社が定めるための規程のひな型を出す。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { EtransMeta } from '../../api/etrans'
import { ErrorBox, Loading, Notice, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { downloadFile } from '../../components/sales'

interface DocSummary {
  key: string
  title: string
  summary: string
  fill: boolean
}

interface DocBody extends DocSummary {
  body: string
}

interface Settings {
  retention_years: number
  updated_at: string
  options: number[]
  note: string
}

export function EtransDocsPage() {
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [open, setOpen] = useState<string | null>(null)

  const metaQuery = useQuery({ queryKey: ['etrans-meta'], queryFn: () => api.get<EtransMeta>('/api/etrans/meta') })
  const docsQuery = useQuery({
    queryKey: ['etrans-documents'],
    queryFn: () => api.get<{ items: DocSummary[] }>('/api/etrans-documents'),
  })
  const settingsQuery = useQuery({
    queryKey: ['etrans-settings'],
    queryFn: () => api.get<Settings>('/api/etrans/settings'),
  })
  const bodyQuery = useQuery({
    queryKey: ['etrans-document', open],
    enabled: open !== null,
    queryFn: () => api.get<DocBody>(`/api/etrans-documents/${open ?? ''}`),
  })

  const saveSettings = useMutation({
    mutationFn: (years: number) => api.put<Settings>('/api/etrans/settings', { retention_years: years }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['etrans-settings'] })
      await queryClient.invalidateQueries({ queryKey: ['etrans-meta'] })
      saved.succeed('保存期間を変えました。これから登録する記録に使われます。')
    },
  })

  const meta = metaQuery.data
  const settings = settingsQuery.data

  return (
    <>
      <div className="page-header">
        <div>
          <h1>電子取引データ：備え付ける書類・設定</h1>
          <p className="page-description">
            税務調査のときに備え付ける書類と、保存期間の設定です。
          </p>
        </div>
        <div className="spacer" />
        <Link className="btn" to="/etrans">電子取引データの一覧へ</Link>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={metaQuery.error} />

      {meta && (
        <Notice tone="info" title="この機能で扱うこと・扱わないこと">
          <p className="mb-0">{meta.scope_notice}</p>
        </Notice>
      )}

      <div className="card">
        <h2>保存期間</h2>
        {settingsQuery.isLoading ? <Loading /> : settings && (
          <>
            <p>
              いまの設定: <strong>{settings.retention_years} 年</strong>
              {settings.updated_at && <>（更新: {formatDateTime(settings.updated_at)}）</>}
            </p>
            {meta?.can.setting ? (
              <div className="toolbar">
                {settings.options.map((y) => (
                  <button
                    key={y} type="button"
                    className={`btn${y === settings.retention_years ? ' btn-save' : ''}`}
                    disabled={saveSettings.isPending || y === settings.retention_years}
                    onClick={() => saveSettings.mutate(y)}
                  >
                    {y} 年にする
                  </button>
                ))}
              </div>
            ) : (
              <p className="hint">保存期間を変えられるのは、その権限がある方だけです。</p>
            )}
            <ErrorBox error={saveSettings.error} />
            <Notice tone="warn" title="保存期間は、顧問税理士等にご確認ください">
              <p className="mb-0">{settings.note}</p>
            </Notice>
          </>
        )}
      </div>

      <div className="card">
        <h2>備え付ける書類</h2>
        <ErrorBox error={docsQuery.error} />
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>書類</th><th>内容</th><th></th></tr></thead>
            <tbody>
              {(docsQuery.data?.items ?? []).map((d) => (
                <tr key={d.key}>
                  <td>{d.title}</td>
                  <td>{d.summary}</td>
                  <td className="actions nowrap">
                    <button type="button" className="btn btn-sm" onClick={() => setOpen(d.key)}>画面で見る</button>
                    {' '}
                    <button
                      type="button" className="btn btn-sm"
                      onClick={() => downloadFile(`/api/etrans-documents/${d.key}?download=1`)}
                    >
                      取り出す
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <p className="hint">
          事務処理規程は、会社が中身を決めて定め、備え付けるものです。このひな型は、そのための下書きであり、
          この製品が会社に代わって規程を定めることはできません。
        </p>
      </div>

      {open !== null && (
        <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => setOpen(null)}>
          <div className="dialog dialog-wide" onClick={(e) => e.stopPropagation()}>
            <h2>{bodyQuery.data?.title ?? '読み込んでいます…'}</h2>
            <ErrorBox error={bodyQuery.error} />
            {bodyQuery.isLoading ? <Loading /> : (
              <pre className="doc-body">{bodyQuery.data?.body}</pre>
            )}
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setOpen(null)}>閉じる</button>
              <button type="button" className="btn" onClick={() => window.print()}>印刷する</button>
              <button
                type="button" className="btn btn-save"
                onClick={() => downloadFile(`/api/etrans-documents/${open}?download=1`)}
              >
                取り出す
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  )
}
