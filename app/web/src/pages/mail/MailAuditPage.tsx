/**
 * 社内メールの監査（mail.admin:audit）。
 *
 * - 見る前に理由を入れる。一覧・詳細・添付を開くたびに、理由つきで操作履歴に残る（親機が記録してから見せる）
 * - 一覧は差出人・宛先の数・日時だけ。件名・本文は、詳細を開いたときだけ出す
 * - 監査で開いても、宛先の人の既読にはしない
 * - 会社全体から完全に消す（mail.admin:purge）は、理由と直前の再認証が要る（再認証が無ければ親機が断る）
 */
import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { auditDownload, mailApi } from '../../api/mail'
import type { MailAttachment } from '../../api/mail'
import { useSession } from '../../app/SessionContext'
import { SaveButton } from '../../components/form'
import { Badge, EmptyState, ErrorBox, Notice, TextAreaField, TextField, fieldError, formatBytes, formatDateTime } from '../../components/ui'
import { mailKindLabel } from './kind'
import { Pager } from './shared'

const AUDIT_PER_PAGE = 30

export function MailAuditPage() {
  const session = useSession()
  const canPurge = session.can('mail.admin:purge')
  const [reason, setReason] = useState('')
  const [q, setQ] = useState('')
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [page, setPage] = useState(1)
  const [openId, setOpenId] = useState(0)
  const [fileError, setFileError] = useState<unknown>(null)
  const [purging, setPurging] = useState(false)
  const [purgeReason, setPurgeReason] = useState('')
  const [purgedMessage, setPurgedMessage] = useState('')

  const search = useMutation({ mutationFn: (p: number) => mailApi.auditSearch({ reason, q, from, to, page: p }) })
  const detail = useMutation({ mutationFn: (id: number) => mailApi.auditMessage(id, reason) })
  const purge = useMutation({
    mutationFn: () => mailApi.purge(openId, purgeReason),
    onSuccess: (r) => {
      setPurging(false)
      setPurgeReason('')
      setOpenId(0)
      detail.reset()
      setPurgedMessage(`メール ${r.message_id} を会社全体から完全に消しました（添付 ${r.attachments} 件）。`)
      search.mutate(page)
    },
  })

  const hasReason = reason.trim() !== ''
  const runSearch = (p: number) => {
    setPage(p)
    search.mutate(p)
  }
  const open = (id: number) => {
    setOpenId(id)
    setFileError(null)
    detail.mutate(id)
  }
  const download = async (a: MailAttachment) => {
    setFileError(null)
    try {
      await auditDownload(a, reason)
    } catch (e) {
      setFileError(e)
    }
  }

  const items = search.data?.items ?? []
  const m = detail.data

  return (
    <>
      <div className="page-header">
        <div>
          <h1>社内メールの監査</h1>
          <p className="page-description">会社として必要なときに、ほかの人の社内メールを確かめます。</p>
        </div>
      </div>
      <Notice tone="warn" title="見るたびに記録されます">
        <p>一覧・メール・添付を開くたびに、あなたの名前と理由が操作履歴に残ります。必要なものだけを見てください。</p>
        <p className="mb-0">監査で開いても、宛先の人の既読にはなりません。</p>
      </Notice>
      {purgedMessage && <Notice tone="ok"><p className="mb-0">{purgedMessage}</p></Notice>}

      <section className="card" aria-labelledby="mail-audit-search-title">
        <h2 id="mail-audit-search-title">理由と、探す条件</h2>
        <form onSubmit={(e) => { e.preventDefault(); if (hasReason) runSearch(1) }}>
          <TextAreaField
            label="理由（必須。操作履歴に残ります）" value={reason} onChange={setReason} rows={2}
            error={fieldError(search.error, 'reason') ?? fieldError(detail.error, 'reason')}
            hint="例: 取引先からの苦情の調査のため（〇〇部長の指示）"
          />
          <div className="form-grid">
            <TextField label="差出人（名前・ログイン ID）" value={q} onChange={setQ} />
            <TextField label="送った日（から）" type="date" value={from} onChange={setFrom} />
            <TextField label="送った日（まで）" type="date" value={to} onChange={setTo} />
          </div>
          <SaveButton busy={search.isPending} disabled={!hasReason} variant="submit" busyLabel="探しています…">
            理由を記録して一覧を見る
          </SaveButton>
        </form>
        <ErrorBox error={search.error} />
      </section>

      {search.data && (
        <section className="card" aria-labelledby="mail-audit-list-title">
          <h2 id="mail-audit-list-title">送られたメール（{search.data.total} 通）</h2>
          {items.length === 0 ? (
            <EmptyState title="当てはまるメールはありません。" />
          ) : (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr><th>送った日時</th><th>差出人</th><th className="num">宛先</th><th className="num">添付</th><th>種類</th><th></th></tr>
                </thead>
                <tbody>
                  {items.map((it) => (
                    <tr key={it.id} className={openId === it.id ? 'row-focus' : undefined}>
                      <td className="mail-when">{formatDateTime(it.sent_at)}</td>
                      <td className="mail-who">{it.sender_name}<span className="text-sm text-weak">（{it.sender_login_id}）</span></td>
                      <td className="num">{it.to_all ? `全員 ${it.recipient_count} 人` : `${it.recipient_count} 人`}</td>
                      <td className="num">{it.attachment_count > 0 ? it.attachment_count : ''}</td>
                      <td>{mailKindLabel(it.kind)}</td>
                      <td className="actions">
                        <button type="button" className="btn btn-sm" disabled={!hasReason || detail.isPending} onClick={() => open(it.id)}>
                          理由を記録して開く
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <Pager page={page} total={search.data.total} perPage={AUDIT_PER_PAGE} onPage={runSearch} />
        </section>
      )}

      {openId > 0 && (
        <section className="card" aria-labelledby="mail-audit-detail-title">
          <div className="card-head">
            <h2 id="mail-audit-detail-title">メール {openId}</h2>
            <button type="button" className="btn btn-sm" onClick={() => { setOpenId(0); detail.reset() }}>閉じる</button>
          </div>
          <ErrorBox error={detail.error} />
          <ErrorBox error={fileError} />
          {detail.isPending && <p className="text-weak">記録して開いています…</p>}
          {m && (
            <>
              <table className="kv mail-meta">
                <tbody>
                  <tr><th>件名</th><td><strong>{m.subject || '（件名なし）'}</strong></td></tr>
                  <tr><th>差出人</th><td>{m.sender.name}{m.sender.department && `（${m.sender.department}）`}</td></tr>
                  <tr><th>宛先</th><td>{m.to_all ? `全員（${m.recipient_count} 人）: ` : ''}{m.recipients.map((p) => p.name).join('、')}</td></tr>
                  <tr><th>送った日時</th><td>{formatDateTime(m.sent_at)}</td></tr>
                </tbody>
              </table>
              <div className="mail-body">{m.body || '（本文なし）'}</div>
              {m.attachments.length > 0 && (
                <>
                  <h3 className="mail-section-title">添付（{m.attachments.length} 件）</h3>
                  <ul className="attach-list">
                    {m.attachments.map((a) => (
                      <li className="attach-item" key={a.id}>
                        <span aria-hidden="true">📎</span>
                        <span className="attach-name">{a.name}</span>
                        <span className="text-sm text-weak">{formatBytes(a.size_bytes)}</span>
                        <span style={{ flex: 1 }} />
                        <button type="button" className="btn btn-sm" disabled={!hasReason} onClick={() => void download(a)}>理由を記録して保存する</button>
                      </li>
                    ))}
                  </ul>
                </>
              )}
              <h3 className="mail-section-title">既読の状況（既読 {m.receipts.read} 人・未読 {m.receipts.unread} 人）</h3>
              <div className="table-wrap">
                <table className="data">
                  <thead><tr><th>宛先</th><th>部署</th><th>状態</th><th>初めて開いた日時</th></tr></thead>
                  <tbody>
                    {m.receipts.items.map((r) => (
                      <tr key={r.user_id}>
                        <td>{r.name}</td>
                        <td>{r.department}</td>
                        <td>{r.read ? <Badge tone="green">既読</Badge> : <Badge tone="gray">未読</Badge>}</td>
                        <td className="mail-when">{r.first_read_at ? formatDateTime(r.first_read_at) : '—'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {canPurge && (
                <div className="btn-row mail-actions">
                  <button type="button" className="btn btn-outline-danger" onClick={() => { purge.reset(); setPurging(true) }}>
                    会社全体から完全に消す
                  </button>
                </div>
              )}
            </>
          )}
        </section>
      )}

      {purging && (
        <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => setPurging(false)}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>メール {openId} を会社全体から完全に消しますか？</h2>
            <p>差出人と宛先の全員の箱から消し、本文と添付を親機からすぐ消します（保持の日数より優先します）。<strong>元に戻せません。</strong></p>
            <p>バックアップの世代の中には、消す前のデータが残ります。直前（5 分以内）のパスワードの入れ直しが要ります。</p>
            <TextAreaField label="消す理由（必須。操作履歴に残ります）" value={purgeReason} onChange={setPurgeReason} rows={2} error={fieldError(purge.error, 'reason')} />
            <ErrorBox error={purge.error} />
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setPurging(false)} disabled={purge.isPending}>キャンセル</button>
              <button type="button" className="btn btn-danger" disabled={purge.isPending || purgeReason.trim() === ''} onClick={() => purge.mutate()}>
                {purge.isPending ? '処理中…' : '完全に消す'}
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  )
}
