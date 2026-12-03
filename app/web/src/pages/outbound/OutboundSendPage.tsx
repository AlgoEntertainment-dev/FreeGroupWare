/**
 * 確定した帳票を取引先へ送る画面（利用者の依頼 §16）。
 *
 * - 送るのは、発行した時点で固定した内容（写し）から作った PDF。あとで登録内容が変わっても、送ったものは変わらない
 * - 1 通の宛先は 1 件だけ（CC・BCC は使わない）。宛先は送るたびに確かめる（もう一度入力する）
 * - 送信の前にプレビューを出し、そのプレビューと同じ帳票・宛先でしか送れない
 * - 送った記録（だれが・いつ・どの宛先へ・どの版を・結果）は残る。再送もできる
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  outboundApi, outboundSizeText, outboundVersionText,
} from '../../api/outbound'
import type { OutboundDocument, OutboundHistoryItem, OutboundPreview } from '../../api/outbound'
import { newClientRequestId } from '../../api/client'
import { SaveButton } from '../../components/form'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'

export function OutboundSendPage() {
  const [docType, setDocType] = useState('invoice')
  const [picked, setPicked] = useState<OutboundDocument | null>(null)
  const meta = useQuery({ queryKey: ['outbound', 'meta'], queryFn: outboundApi.meta })
  const docs = useQuery({
    queryKey: ['outbound', 'documents', docType],
    queryFn: () => outboundApi.documents(docType),
  })

  const settings = meta.data?.settings
  return (
    <>
      <div className="page-header">
        <div>
          <h1>帳票の社外送信</h1>
          <p className="page-description">
            発行した見積書・納品書・請求書・返還請求書を、取引先へメールで送ります（社内メールとは別の仕組みです）。
          </p>
        </div>
      </div>

      <ErrorBox error={meta.error} />
      {settings && !settings.can_send && (
        <Notice tone="warn" title="いまは社外へ送れません">
          <p className="mb-0">
            {settings.mode === 'none'
              ? '社外へのメール送信を、まだ設定していません。管理者が「社外送信の設定」で、会社のメールサーバー（SMTP）を設定するまで、外へは送りません。'
              : `社外へのメール送信を止めています。${settings.stopped_reason ? `（${settings.stopped_reason}）` : ''}`}
          </p>
        </Notice>
      )}
      {settings?.can_send && !settings.verified && (
        <Notice tone="info">
          <p className="mb-0">
            設定した送り方で、まだ本物の送信を確かめていません。管理者が「社外送信の設定」の「送信を確かめる」で、
            自社あてに 1 通送って確かめてください。
          </p>
        </Notice>
      )}

      <section className="card" aria-labelledby="outbound-docs-title">
        <h2 id="outbound-docs-title">送れる帳票</h2>
        <p className="hint">
          発行した時点の内容を保存している帳票だけを出します（取り消した帳票は送れません）。
        </p>
        <div className="form-grid">
          <SelectField
            label="帳票の種類"
            value={docType}
            onChange={(v) => {
              setDocType(v)
              setPicked(null)
            }}
            options={(meta.data?.doc_types ?? [{ code: 'invoice', label: '請求書' }]).map((t) => ({
              value: t.code, label: t.label,
            }))}
          />
        </div>
        <ErrorBox error={docs.error} />
        {docs.isLoading && <Loading />}
        {docs.data && docs.data.items.length === 0 && (
          <EmptyState title="送れる帳票がありません" hint="発行（確定）した帳票が、ここに出ます。" />
        )}
        {docs.data && docs.data.items.length > 0 && (
          <div className="table-wrap">
            <table className="data cards">
              <thead>
                <tr>
                  <th>番号</th>
                  <th>日付</th>
                  <th>お客様</th>
                  <th className="num">金額（税込）</th>
                  <th>これまでの送信</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {docs.data.items.map((d) => (
                  <tr key={`${d.doc_type}-${d.doc_id}`}>
                    <td>{d.doc_no}</td>
                    <td>{formatDate(d.date)}</td>
                    <td>{d.customer_name}</td>
                    <td className="num">{formatYen(d.total)}</td>
                    <td>
                      {d.sent_count > 0
                        ? <Badge tone="green">{`${d.sent_count} 回（最後は ${formatDateTime(d.last_sent_at)}）`}</Badge>
                        : <span className="hint">まだ送っていません</span>}
                    </td>
                    <td>
                      <button type="button" className="btn" onClick={() => setPicked(d)}>
                        送る準備をする
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {picked && <SendPanel doc={picked} onClose={() => setPicked(null)} />}
      <HistoryCard />
    </>
  )
}

/** 送信前のプレビューと送信。 */
function SendPanel({ doc, onClose }: { doc: OutboundDocument; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [to, setTo] = useState('')
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [confirmAddress, setConfirmAddress] = useState('')
  const [reason, setReason] = useState('')
  const [sent, setSent] = useState<OutboundHistoryItem | null>(null)

  const preview = useQuery({
    queryKey: ['outbound', 'preview', doc.doc_type, doc.doc_id, to],
    queryFn: () => outboundApi.preview({ doc_type: doc.doc_type, doc_id: doc.doc_id, to: to || undefined }),
  })
  const p: OutboundPreview | undefined = preview.data

  const send = useMutation({
    mutationFn: () =>
      outboundApi.send({
        doc_type: doc.doc_type, doc_id: doc.doc_id, to: p?.to ?? '',
        confirm_token: p?.confirm_token ?? '', confirm_address: confirmAddress,
        subject: subject || p?.subject || '', body: body || p?.body || '',
        address_reason: reason, request_key: newClientRequestId(),
      }),
    onSuccess: async (item) => {
      setSent(item)
      setConfirmAddress('')
      await queryClient.invalidateQueries({ queryKey: ['outbound'] })
    },
  })

  return (
    <section className="card" aria-labelledby="outbound-send-title">
      <h2 id="outbound-send-title">{`${doc.label} ${doc.doc_no} を送る`}</h2>
      <ErrorBox error={preview.error} />
      {preview.isLoading && <Loading />}
      {sent && (
        <Notice tone="ok" title="送りました">
          <p className="mb-0">
            {`${sent.to} へ ${formatDateTime(sent.sent_at)} に送りました（添付した版 ${outboundVersionText(sent.snapshot_sha256)}）。`}
          </p>
        </Notice>
      )}
      {p && (
        <>
          {p.warnings.length > 0 && (
            <Notice tone="warn" title="送る前に確かめてください">
              <ul className="mb-0">
                {p.warnings.map((wmsg) => <li key={wmsg}>{wmsg}</li>)}
              </ul>
            </Notice>
          )}
          <dl className="detail">
            <div>
              <dt>添付する帳票</dt>
              <dd>
                {p.attachment_name}（{outboundSizeText(p.attachment_bytes)}）
              </dd>
            </div>
            <div>
              <dt>添付する版</dt>
              <dd>
                発行した時点の内容（写しの確かめの値 {outboundVersionText(p.document.snapshot_sha256)}）
              </dd>
            </div>
            <div>
              <dt>この 1 時間に送れる数</dt>
              <dd>あなた あと {p.remaining_user} 通 / 会社全体 あと {p.remaining_company} 通</dd>
            </div>
          </dl>

          <form
            onSubmit={(e) => {
              e.preventDefault()
              send.mutate()
            }}
          >
            <div className="form-grid">
              <SelectField
                label="宛先（お客様に登録してある宛先）"
                value={p.candidates.some((c) => c.address === p.to) ? p.to : ''}
                onChange={(v) => {
                  setTo(v)
                  setConfirmAddress('')
                }}
                options={[
                  { value: '', label: '（下の欄に直接入れる）' },
                  ...p.candidates.map((c) => ({
                    value: c.address,
                    label: `${c.name || c.address}（${c.address}）${c.suppressed ? '【送らない宛先】' : ''}`,
                  })),
                ]}
                hint="1 通につき 1 件だけ送ります（CC・BCC は使いません）。"
              />
              <TextField
                label="宛先"
                value={to || p.to}
                onChange={(v) => {
                  setTo(v)
                  setConfirmAddress('')
                }}
                error={fieldError(send.error, 'to')}
                hint={p.address_changed ? 'お客様に登録してある宛先と違います（宛先を変えたことは履歴に残ります）。' : undefined}
              />
              {p.address_changed && (
                <TextField
                  label="宛先を変える理由（履歴に残ります）"
                  value={reason}
                  onChange={setReason}
                />
              )}
              <TextField
                label="件名"
                value={subject || p.subject}
                onChange={setSubject}
                error={fieldError(send.error, 'subject')}
              />
            </div>
            <TextAreaField
              label="本文"
              value={body || p.body}
              onChange={setBody}
              rows={10}
              error={fieldError(send.error, 'body')}
            />
            <div className="form-grid">
              <TextField
                label="確かめのため、宛先をもう一度入れてください"
                value={confirmAddress}
                onChange={setConfirmAddress}
                error={fieldError(send.error, 'confirm_address')}
                hint="ここに入れた宛先と、上の宛先が同じときだけ送ります（誤送信の防止）。"
              />
            </div>
            <ErrorBox error={send.error} />
            <div className="dialog-actions">
              <SaveButton
                busy={send.isPending}
                busyLabel="送っています…"
                disabled={!p.can_send || confirmAddress.trim() === ''}
              >
                この内容で送る
              </SaveButton>
              <button type="button" className="btn" onClick={onClose}>
                閉じる
              </button>
            </div>
            {!p.can_send && p.blocked && <p className="hint">{p.blocked}</p>}
          </form>

          {p.sent.length > 0 && (
            <>
              <h3>この帳票の送信履歴</h3>
              <HistoryTable items={p.sent} />
            </>
          )}
        </>
      )}
    </section>
  )
}

/** 送信履歴（見られる帳票の分だけ）。 */
function HistoryCard() {
  const [page, setPage] = useState(1)
  const history = useQuery({
    queryKey: ['outbound', 'history', page],
    queryFn: () => outboundApi.history({ page }),
  })
  return (
    <section className="card" aria-labelledby="outbound-history-title">
      <h2 id="outbound-history-title">送信履歴</h2>
      <p className="hint">送った人・日時・宛先・送った版・結果が残ります（記録は消せません）。</p>
      <ErrorBox error={history.error} />
      {history.isLoading && <Loading />}
      {history.data && history.data.items.length === 0 && (
        <EmptyState title="送信の記録がありません" hint="帳票を送ると、ここに残ります。" />
      )}
      {history.data && history.data.items.length > 0 && <HistoryTable items={history.data.items} resend />}
      {history.data && (page > 1 || history.data.has_more) && (
        <div className="dialog-actions">
          <button type="button" className="btn" disabled={page <= 1} onClick={() => setPage(page - 1)}>前へ</button>
          <button type="button" className="btn" disabled={!history.data.has_more} onClick={() => setPage(page + 1)}>次へ</button>
        </div>
      )}
    </section>
  )
}

function HistoryTable({ items, resend }: { items: OutboundHistoryItem[]; resend?: boolean }) {
  const [target, setTarget] = useState<OutboundHistoryItem | null>(null)
  return (
    <>
      <div className="table-wrap">
        <table className="data cards">
          <thead>
            <tr>
              <th>日時</th>
              <th>種類</th>
              <th>宛先</th>
              <th>送った版</th>
              <th>結果</th>
              <th>送った人</th>
              {resend && <th></th>}
            </tr>
          </thead>
          <tbody>
            {items.map((h) => (
              <tr key={h.id}>
                <td>{formatDateTime(h.sent_at || h.created_at)}</td>
                <td>{h.doc_no || (h.purpose === 'notice' ? '社外通知' : '確かめの送信')}</td>
                <td>{h.to}</td>
                <td>{outboundVersionText(h.snapshot_sha256)}</td>
                <td>
                  <Badge tone={h.status === 'sent' ? 'green' : h.status === 'failed' ? 'red' : 'gray'}>
                    {h.status_label}
                  </Badge>
                  {h.error_text && <div className="hint">{h.error_text}</div>}
                </td>
                <td>{h.created_by}</td>
                {resend && (
                  <td>
                    {h.doc_id > 0 && (
                      <button type="button" className="btn" onClick={() => setTarget(h)}>
                        再送する
                      </button>
                    )}
                  </td>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {target && <ResendPanel item={target} onClose={() => setTarget(null)} />}
    </>
  )
}

function ResendPanel({ item, onClose }: { item: OutboundHistoryItem; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [to, setTo] = useState(item.to)
  const [confirmAddress, setConfirmAddress] = useState('')
  const [reason, setReason] = useState('')
  const resend = useMutation({
    mutationFn: () =>
      outboundApi.resend(item.id, { to, confirm_address: confirmAddress, reason, request_key: newClientRequestId() }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['outbound'] })
      onClose()
    },
  })
  return (
    <div className="card" role="group" aria-label="再送">
      <h3>{`${item.doc_no} を再送する`}</h3>
      <p className="hint">
        同じ帳票（発行した時点の内容）を、もう一度送ります。宛先を変えるときは、変えたことが履歴に残ります。
      </p>
      <div className="form-grid">
        <TextField label="宛先" value={to} onChange={setTo} error={fieldError(resend.error, 'to')} />
        <TextField
          label="確かめのため、宛先をもう一度入れてください"
          value={confirmAddress}
          onChange={setConfirmAddress}
          error={fieldError(resend.error, 'confirm_address')}
        />
        <TextField label="理由（宛先を変えるとき。履歴に残ります）" value={reason} onChange={setReason} />
      </div>
      <ErrorBox error={resend.error} />
      <div className="dialog-actions">
        <SaveButton
          type="button"
          busy={resend.isPending}
          busyLabel="送っています…"
          disabled={confirmAddress.trim() === ''}
          onClick={() => resend.mutate()}
        >
          再送する
        </SaveButton>
        <button type="button" className="btn" onClick={onClose}>やめる</button>
      </div>
    </div>
  )
}
