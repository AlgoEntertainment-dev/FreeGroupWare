/**
 * 営業の記録（訪問・連絡）に、見積・受注を結ぶ欄（2026-09-25 の持ち主の指示 §4-④）。
 *
 * **結ぶだけです。**金額や日付は、どちらへも写りません。
 * 見積を直しても、この欄にはいまの見積の内容がそのまま出ます（写しを持っていないため）。
 *
 * **連携を使わない会社では、この欄ごと出ません。**
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { docLinkApi } from '../api/bizlink'
import { Badge, ErrorBox, Loading, formatDate, formatYen } from './ui'

/** 営業の記録 1 件に結んだ見積・受注（日報の明細の下に出します） */
export function ActivityDocs({ activityID, canEdit }: { activityID: number; canEdit: boolean }) {
  const qc = useQueryClient()
  const [picking, setPicking] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const docs = useQuery({
    queryKey: ['activity-docs', activityID],
    queryFn: () => docLinkApi.docsOfActivity(activityID),
    staleTime: 30_000,
  })
  const candidates = useQuery({
    queryKey: ['activity-doc-candidates', activityID],
    queryFn: () => docLinkApi.candidates(activityID),
    enabled: picking,
  })
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['activity-docs', activityID] })
    void qc.invalidateQueries({ queryKey: ['activity-doc-candidates', activityID] })
  }
  const link = useMutation({
    mutationFn: (body: { doc_type: string; doc_id: number }) => docLinkApi.link(activityID, body),
    onSuccess: () => { setError(null); refresh() },
    onError: setError,
  })
  const unlink = useMutation({
    mutationFn: (linkID: number) => docLinkApi.unlink(linkID),
    onSuccess: () => { setError(null); refresh() },
    onError: setError,
  })

  if (!docs.data?.available) return null
  const items = docs.data.items ?? []

  return (
    <div className="activity-docs">
      {items.length > 0 && (
        <ul className="plain-list">
          {items.map((d) => (
            <li key={d.id}>
              <Badge>{d.doc_label}</Badge>{' '}
              <Link to={d.path}>{d.doc_no}</Link>
              {d.subject && <>　{d.subject}</>}
              　{formatYen(d.total)}　<span className="text-weak">{d.status_label}</span>
              {canEdit && (
                <>
                  {' '}
                  <button type="button" className="btn btn-sm" disabled={unlink.isPending}
                    onClick={() => unlink.mutate(d.id)}>結びを外す</button>
                </>
              )}
            </li>
          ))}
        </ul>
      )}

      {canEdit && docs.data.can_link && !picking && (
        <>
          <button type="button" className="btn btn-sm" onClick={() => setPicking(true)}>
            すでにある見積・受注を結ぶ
          </button>{' '}
          <Link className="btn btn-sm" to={`/quotes/new?activity=${activityID}`}>
            この訪問から見積を作る
          </Link>
        </>
      )}
      {canEdit && docs.data.integration_on === false && items.length > 0 && (
        <p className="text-sm text-weak">
          「営業日報と見積・受注を結ぶ」の連携は、いま使わない設定です。
          すでに結んだものはそのまま見られ、「結びを外す」もできます。新しく結ぶことだけを止めています。
        </p>
      )}

      {picking && (
        <div className="card">
          <p className="text-sm text-weak">
            この訪問・連絡から出た見積や受注を選びます。金額は写りません（結ぶだけです）。
          </p>
          {candidates.isLoading && <Loading />}
          <ErrorBox error={candidates.error} />
          {(candidates.data?.items ?? []).length === 0 && !candidates.isLoading && (
            <p className="text-weak">このお客様の見積・受注がまだありません。</p>
          )}
          <ul className="plain-list">
            {(candidates.data?.items ?? []).map((c) => (
              <li key={`${c.doc_type}-${c.doc_id}`}>
                <Badge>{c.doc_label}</Badge>{' '}
                {c.doc_no}　{c.subject}　{formatDate(c.doc_date)}　{formatYen(c.total)}
                　<span className="text-weak">{c.status_label}</span>{' '}
                {c.linked ? (
                  <Badge tone="gray">結び済み</Badge>
                ) : (
                  <button type="button" className="btn btn-sm" disabled={link.isPending}
                    onClick={() => link.mutate({ doc_type: c.doc_type, doc_id: c.doc_id })}>結ぶ</button>
                )}
              </li>
            ))}
          </ul>
          <button type="button" className="btn btn-sm" onClick={() => setPicking(false)}>閉じる</button>
        </div>
      )}
      <ErrorBox error={error} />
    </div>
  )
}

/** 見積・受注の側に出す「元になった営業の記録」 */
export function DocActivities({ docType, docID }: { docType: 'quote' | 'order'; docID: number }) {
  const { data } = useQuery({
    queryKey: ['doc-activities', docType, docID],
    queryFn: () => (docType === 'quote'
      ? docLinkApi.quoteActivities(docID)
      : docLinkApi.orderActivities(docID)),
    staleTime: 30_000,
  })
  if (!data?.available || (data.items ?? []).length === 0) return null
  return (
    <div className="card">
      <h2>元になった営業の記録</h2>
      <ul className="plain-list">
        {(data.items ?? []).map((a) => (
          <li key={a.activity_id}>
            {formatDate(a.occurred_on)}　{a.summary}
            {a.employee_name && <>　（{a.employee_name}）</>}
            {a.report_id > 0 && (
              <> 　<Link to={`/sales-reports/${a.report_id}`}>その日の営業日報</Link></>
            )}
          </li>
        ))}
      </ul>
      <p className="text-sm text-weak">
        結んであるだけです。この書類の中身は、営業の記録では変わりません。
      </p>
    </div>
  )
}
