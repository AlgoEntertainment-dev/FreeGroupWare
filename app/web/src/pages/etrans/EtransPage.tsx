/**
 * 電子取引データ（横のメニュー「資料」→「電子取引データ」）。
 *
 * メール・EDI・Web でやり取りした見積書・注文書・請求書・領収書などを、法令が求める項目とともに保存し、
 * 取引年月日・取引金額・取引先などを組み合わせて探せるようにする（電子帳簿保存法 7 条）。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { EtransMeta, EtransRecord, EtransSearch } from '../../api/etrans'
import { etransExportUrl, hasSearch, retentionText, searchProblem, searchQuery, versionText } from '../../api/etrans'
import { Badge, DataCards, EmptyState, ErrorBox, Loading, Notice, formatDateTime, formatYen } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { Pager, downloadFile, useListParams } from '../../components/sales'
import { EtransUploadDialog } from './EtransUploadDialog'

const PER_PAGE = 50

/** 一覧の条件（URL に持つ）。 */
function useSearch(): { value: EtransSearch; set: (patch: Record<string, string | undefined>) => void } {
  const list = useListParams()
  return {
    value: {
      date_from: list.get('date_from'),
      date_to: list.get('date_to'),
      amount_from: list.get('amount_from'),
      amount_to: list.get('amount_to'),
      counterparty: list.get('counterparty'),
      doc_type: list.get('doc_type'),
      direction: list.get('direction'),
      doc_no: list.get('doc_no'),
      title: list.get('title'),
      include_deleted: list.get('include_deleted') === '1',
    },
    set: list.set,
  }
}

/** 税務調査用の一括出力の窓。 */
function ExportDialog({ search, onClose }: { search: EtransSearch; onClose: () => void }) {
  const [allVersions, setAllVersions] = useState(false)
  const [withFiles, setWithFiles] = useState(true)
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>税務調査用に出力する</h2>
        <p>
          いま絞り込んでいる条件の電子取引データを、ZIP ファイルにまとめて取り出します。
          中身は、索引の CSV（保存している項目を 1 件 1 行）・訂正／削除の履歴の CSV・元ファイル・読み方の説明です。
        </p>
        <p className="hint">出せるのは、あなたが見られる範囲の記録だけです。出した条件と件数は操作履歴に残ります。</p>
        <div className="field">
          <label>
            <input type="checkbox" checked={withFiles} onChange={(e) => setWithFiles(e.target.checked)} />
            {' '}元ファイルも入れる
          </label>
        </div>
        <div className="field">
          <label>
            <input type="checkbox" checked={allVersions} disabled={!withFiles} onChange={(e) => setAllVersions(e.target.checked)} />
            {' '}差し替える前の版も入れる（既定は、いまの版だけ）
          </label>
        </div>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>キャンセル</button>
          <button
            type="button" className="btn btn-save"
            onClick={() => {
              downloadFile(etransExportUrl(search, { allVersions, withFiles }))
              onClose()
            }}
          >
            この条件で出力する
          </button>
        </div>
      </div>
    </div>
  )
}

export function EtransPage() {
  const saved = useSaveFeedback()
  const list = useListParams()
  const search = useSearch()
  const s = search.value
  const [registering, setRegistering] = useState(false)
  const [exporting, setExporting] = useState(false)

  const metaQuery = useQuery({
    queryKey: ['etrans-meta'],
    queryFn: () => api.get<EtransMeta>('/api/etrans/meta'),
  })
  const meta = metaQuery.data
  const problem = searchProblem(s)

  const { data, isLoading, error } = useQuery({
    queryKey: ['etrans', s, list.page],
    enabled: problem === '',
    queryFn: () => api.get<{ items: EtransRecord[]; total: number }>(
      `/api/etrans${searchQuery(s, { page: list.page, per_page: PER_PAGE })}`,
    ),
  })

  const clearable = hasSearch(s)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>電子取引データ</h1>
          <p className="page-description">
            メール・EDI・Web でやり取りした見積書・注文書・請求書・領収書などを、取引年月日・取引金額・取引先とともに保存します。
          </p>
        </div>
        <div className="spacer" />
        <Link className="btn" to="/etrans/documents">備え付ける書類・設定</Link>
        {meta?.can.export && (
          <button type="button" className="btn" onClick={() => setExporting(true)}>税務調査用に出力する</button>
        )}
        {meta?.can.create && (
          <button type="button" className="btn btn-save" onClick={() => setRegistering(true)}>＋ 電子取引データを登録する</button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={metaQuery.error} />

      {meta && (
        <Notice tone="info" title="この機能で扱うこと・扱わないこと">
          <p className="mb-0">{meta.scope_notice}</p>
        </Notice>
      )}

      <div className="card">
        <div className="toolbar toolbar-wrap">
          <label>
            取引年月日{' '}
            <input type="date" aria-label="取引年月日（から）" value={s.date_from} onChange={(e) => search.set({ date_from: e.target.value })} />
            {' 〜 '}
            <input type="date" aria-label="取引年月日（まで）" value={s.date_to} onChange={(e) => search.set({ date_to: e.target.value })} />
          </label>
          <label>
            取引金額{' '}
            <input
              type="number" aria-label="取引金額（から）" style={{ width: 120 }} value={s.amount_from}
              onChange={(e) => search.set({ amount_from: e.target.value })}
            />
            {' 〜 '}
            <input
              type="number" aria-label="取引金額（まで）" style={{ width: 120 }} value={s.amount_to}
              onChange={(e) => search.set({ amount_to: e.target.value })}
            />
          </label>
          <label>
            取引先{' '}
            <input
              type="text" aria-label="取引先" style={{ width: 180 }} value={s.counterparty}
              onChange={(e) => search.set({ counterparty: e.target.value })}
            />
          </label>
          <label>
            書類の種類{' '}
            <select value={s.doc_type} onChange={(e) => search.set({ doc_type: e.target.value })}>
              <option value="">すべて</option>
              {(meta?.doc_types ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <label>
            受領・発行{' '}
            <select value={s.direction} onChange={(e) => search.set({ direction: e.target.value })}>
              <option value="">すべて</option>
              {(meta?.directions ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <label>
            関連帳票番号{' '}
            <input
              type="text" aria-label="関連帳票番号" style={{ width: 160 }} value={s.doc_no}
              onChange={(e) => search.set({ doc_no: e.target.value })}
            />
          </label>
          <label>
            <input
              type="checkbox" checked={s.include_deleted}
              onChange={(e) => search.set({ include_deleted: e.target.checked ? '1' : undefined })}
            />
            {' '}削除したものも出す
          </label>
          {clearable && (
            <button type="button" className="btn btn-sm" onClick={() => search.set({
              date_from: undefined, date_to: undefined, amount_from: undefined, amount_to: undefined,
              counterparty: undefined, doc_type: undefined, direction: undefined, doc_no: undefined,
              title: undefined, include_deleted: undefined,
            })}>
              条件を消す
            </button>
          )}
        </div>

        {problem !== '' && <Notice tone="danger" title="条件を確かめてください"><p className="mb-0">{problem}</p></Notice>}
        <ErrorBox error={error} />

        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState
            icon="🧾"
            title={clearable ? '条件に合う電子取引データが見つかりません' : 'まだ電子取引データが登録されていません'}
            hint={
              clearable
                ? '期間や取引先を変えるか、「条件を消す」を押してみてください。'
                : 'メールや Web で受け取った請求書・領収書などを登録すると、取引年月日・取引金額・取引先で探せるようになります。'
            }
            action={
              !clearable && meta?.can.create ? (
                <button type="button" className="btn btn-save" onClick={() => setRegistering(true)}>最初の電子取引データを登録する</button>
              ) : undefined
            }
          />
        ) : (
          /* スマートフォンの幅では 1 件ずつのカードになる（取引先を大きく） */
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr>
                  <th>取引年月日</th><th>取引先</th><th>書類の種類</th><th>受領・発行</th>
                  <th className="num">取引金額</th><th>件名</th><th>書類番号</th><th>版</th>
                  <th>保存期間</th><th>登録者</th><th>登録日時</th><th></th>
                </tr>
              </thead>
              <tbody>
                {data.items.map((r) => (
                  <tr key={r.id}>
                    <td className="nowrap" data-label="取引年月日">{r.transacted_on}</td>
                    <td className="cell-main" data-label="取引先">
                      <Link to={`/etrans/${r.id}`}>{r.counterparty}</Link>
                      {r.deleted && <> <Badge tone="gray">削除済み</Badge></>}
                    </td>
                    <td data-label="書類の種類">{r.doc_type_label}</td>
                    <td data-label="受領・発行">{r.direction_label}</td>
                    <td className="num" data-label="取引金額">{formatYen(r.amount)}</td>
                    <td data-label="件名">{r.title || '－'}</td>
                    <td className="cell-more" data-label="書類番号">{r.doc_no || '－'}</td>
                    <td className="nowrap cell-more" data-label="版">{versionText(r.current_version)}</td>
                    <td className="nowrap cell-more" data-label="保存期間">{retentionText(r.retention_until, r.retention_expired)}</td>
                    <td className="cell-more" data-label="登録者">{r.registered_by || '－'}</td>
                    <td className="nowrap cell-more" data-label="登録日時">{formatDateTime(r.registered_at)}</td>
                    <td className="actions">
                      <Link className="btn btn-sm" to={`/etrans/${r.id}`}>開く</Link>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
        <Pager page={list.page} perPage={PER_PAGE} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>

      {registering && meta && (
        <EtransUploadDialog meta={meta} onClose={() => setRegistering(false)} onSaved={saved.succeed} />
      )}
      {exporting && <ExportDialog search={s} onClose={() => setExporting(false)} />}
    </>
  )
}
