/**
 * 電子取引データの詳細。保存している項目・元ファイルの版・関連する帳票・訂正／削除の履歴を出す。
 * 訂正と差し替えは理由が要り、前の版は残る（電子帳簿保存法 7 条・電帳規 4 条 1 項三）。
 */
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { UPLOAD_TIMEOUT_MS, api } from '../../api/client'
import type {
  EtransDirection, EtransDocType, EtransLinkType, EtransMeta, EtransMetaInput, EtransRecord,
} from '../../api/etrans'
import {
  canPreview, etransFileUrl, inputFromRecord, retentionText, toRequest, versionText,
} from '../../api/etrans'
import {
  Badge, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatBytes, formatDateTime, formatYen,
} from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { ReasonDialog, downloadFile, openDocument } from '../../components/sales'
import { printCurrentPage } from '../../components/PrintMeta'

/** 項目を訂正する窓（理由が要る）。 */
function CorrectDialog({ rec, meta, onClose, onSaved }: {
  rec: EtransRecord
  meta: EtransMeta
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const [v, setV] = useState<EtransMetaInput>(inputFromRecord(rec))
  const [reason, setReason] = useState('')
  const set = (patch: Partial<EtransMetaInput>) => setV((prev) => ({ ...prev, ...patch }))
  const depts = meta.departments.filter((d) => meta.selectable_department_ids.includes(d.id))

  const save = useMutation({
    mutationFn: () => api.patch(`/api/etrans/${rec.id}`, { ...toRequest(v), reason: reason.trim() }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['etrans', rec.id] })
      await queryClient.invalidateQueries({ queryKey: ['etrans'] })
      onSaved('電子取引データを訂正しました。直す前の内容は履歴に残っています。')
      onClose()
    },
  })
  const error = save.error

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!save.isPending) onClose() }}>
      <div className="dialog dialog-wide" onClick={(e) => e.stopPropagation()}>
        <h2>訂正する</h2>
        <p className="hint">
          直す前と直したあとの内容は、「訂正・削除の履歴」に残ります。元ファイルを直すときは、この窓ではなく
          「元ファイルを差し替える」を使ってください。
        </p>
        <div className="form-grid">
          <SelectField
            label="書類の種類" required value={v.doc_type} onChange={(x) => set({ doc_type: x as EtransDocType })}
            error={fieldError(error, 'doc_type')}
            options={meta.doc_types.map((o) => ({ value: o.value, label: o.label }))}
          />
          <SelectField
            label="受領・発行の区分" required value={v.direction} onChange={(x) => set({ direction: x as EtransDirection })}
            error={fieldError(error, 'direction')}
            options={meta.directions.map((o) => ({ value: o.value, label: o.label }))}
          />
          <TextField label="取引年月日" required type="date" value={v.transacted_on}
            onChange={(x) => set({ transacted_on: x })} error={fieldError(error, 'transacted_on')} />
          <TextField label="取引金額（円・税込）" required type="number" value={v.amount}
            onChange={(x) => set({ amount: x })} error={fieldError(error, 'amount')} />
          <TextField label="取引先" required value={v.counterparty}
            onChange={(x) => set({ counterparty: x })} error={fieldError(error, 'counterparty')} />
          <TextField label="取引先の書類番号" value={v.doc_no}
            onChange={(x) => set({ doc_no: x })} error={fieldError(error, 'doc_no')} />
          <TextField label="件名" value={v.title}
            onChange={(x) => set({ title: x })} error={fieldError(error, 'title')} />
          <SelectField
            label="担当部署" value={v.department_id} onChange={(x) => set({ department_id: x })}
            error={fieldError(error, 'department_id')}
            options={[{ value: '', label: '（全社）' }, ...depts.map((d) => ({ value: String(d.id), label: d.name }))]}
          />
        </div>
        <TextAreaField label="備考" rows={2} value={v.note}
          onChange={(x) => set({ note: x })} error={fieldError(error, 'note')} />
        <TextAreaField
          label="訂正の理由（必須）" rows={2} value={reason} onChange={setReason}
          error={fieldError(error, 'reason')}
          hint="なぜ直したかを書きます。あとから、だれが・いつ・なぜ直したかを確かめられるようにするためです。"
        />
        <ErrorBox error={error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={save.isPending || !reason.trim()}
            onClick={() => save.mutate()}
          >
            {save.isPending ? '保存しています…' : 'この内容で訂正する'}
          </button>
        </div>
      </div>
    </div>
  )
}

/** 元ファイルを差し替える窓（理由が要る。前の版は残る）。 */
function ReplaceDialog({ rec, meta, onClose, onSaved }: {
  rec: EtransRecord
  meta: EtransMeta
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const [file, setFile] = useState<File | null>(null)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const submit = async () => {
    if (!file) return
    setBusy(true)
    setError(null)
    try {
      const form = new FormData()
      form.append('meta', JSON.stringify({ reason: reason.trim() }))
      form.append('file', file)
      await api.upload(`/api/etrans/${rec.id}/file`, form, { timeoutMs: UPLOAD_TIMEOUT_MS })
      await queryClient.invalidateQueries({ queryKey: ['etrans', rec.id] })
      await queryClient.invalidateQueries({ queryKey: ['etrans'] })
      onSaved(`元ファイルを${versionText(rec.current_version + 1)}に差し替えました。前の版は残っています。`)
      onClose()
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!busy) onClose() }}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>元ファイルを差し替える</h2>
        <p className="hint">
          前の版（{versionText(rec.current_version)}）は消えません。新しい版として {versionText(rec.current_version + 1)} を足します。
          登録できる形式は {meta.allowed_text} です。
        </p>
        <div className="field">
          <label htmlFor="etrans-replace-file">新しい元ファイル<span className="required">必須</span></label>
          <input id="etrans-replace-file" type="file" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          {fieldError(error, 'file') && <div className="field-error">{fieldError(error, 'file')}</div>}
        </div>
        <TextAreaField
          label="差し替えの理由（必須）" rows={2} value={reason} onChange={setReason}
          error={fieldError(error, 'reason')}
          hint="取引先から訂正版を受け取った、誤ったファイルを登録した、など。"
        />
        <ErrorBox error={error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={busy || !file || !reason.trim()}
            onClick={() => void submit()}
          >
            {busy ? '差し替えています…' : 'この内容で差し替える'}
          </button>
        </div>
      </div>
    </div>
  )
}

/** 帳票を結び付ける窓（種類と番号を入れる。見られない帳票は「見つかりません」と答える）。 */
function LinkDialog({ rec, meta, onClose, onSaved }: {
  rec: EtransRecord
  meta: EtransMeta
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const [docType, setDocType] = useState<EtransLinkType>('invoice')
  const [docNo, setDocNo] = useState('')

  const add = useMutation({
    mutationFn: () => api.post(`/api/etrans/${rec.id}/links`, { doc_type: docType, doc_id: 0, doc_no: docNo.trim() }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['etrans', rec.id] })
      onSaved('関連する帳票を結び付けました。')
      onClose()
    },
  })

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!add.isPending) onClose() }}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>関連する帳票を結び付ける</h2>
        <p className="hint">
          この電子取引データに関係する、社内の見積・受注・納品・請求書・返還請求書・お客様を、番号で結び付けます。
          結び付けた番号は「関連帳票番号」で探せます。
        </p>
        <SelectField
          label="帳票の種類" required value={docType} onChange={(x) => setDocType(x as EtransLinkType)}
          options={meta.link_types
            .filter((o) => o.value !== 'payment')
            .map((o) => ({ value: o.value, label: o.label }))}
        />
        <TextField
          label="番号" required value={docNo} onChange={setDocNo}
          error={fieldError(add.error, 'doc_no')}
          hint="見積番号・受注番号・納品番号・請求番号・返還請求番号、お客様はお客様コードを入れます。"
        />
        <ErrorBox error={add.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={add.isPending}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={add.isPending || !docNo.trim()}
            onClick={() => add.mutate()}
          >
            {add.isPending ? '結び付けています…' : '結び付ける'}
          </button>
        </div>
      </div>
    </div>
  )
}

export function EtransDetailPage() {
  const { id } = useParams()
  const recordID = Number(id)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [correcting, setCorrecting] = useState(false)
  const [replacing, setReplacing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [linking, setLinking] = useState(false)

  const metaQuery = useQuery({ queryKey: ['etrans-meta'], queryFn: () => api.get<EtransMeta>('/api/etrans/meta') })
  const { data: rec, isLoading, error } = useQuery({
    queryKey: ['etrans', recordID],
    queryFn: () => api.get<EtransRecord>(`/api/etrans/${recordID}`),
  })

  const unlink = useMutation({
    mutationFn: (linkID: number) => api.del(`/api/etrans/${recordID}/links/${linkID}`),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['etrans', recordID] })
      saved.succeed('関連する帳票の結び付きを外しました。')
    },
  })

  const remove = useMutation({
    mutationFn: (reason: string) => api.del(`/api/etrans/${recordID}`, undefined, { reason }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['etrans'] })
      navigate('/etrans')
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!rec) return null
  const meta = metaQuery.data
  const current = (rec.files ?? []).find((f) => f.current)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{rec.counterparty}　{rec.transacted_on}</h1>
          <p className="page-description">
            {rec.doc_type_label}・{rec.direction_label}・{formatYen(rec.amount)}
            {rec.title && <>　{rec.title}</>}
            {rec.deleted && <> <Badge tone="gray">削除済み（ごみ箱）</Badge></>}
          </p>
        </div>
        <div className="spacer" />
        <Link className="btn" to="/etrans">一覧へ戻る</Link>
        <button type="button" className="btn" onClick={printCurrentPage}>印刷する</button>
        {meta?.can.correct && !rec.deleted && (
          <>
            <button type="button" className="btn" onClick={() => setCorrecting(true)}>訂正する</button>
            <button type="button" className="btn" onClick={() => setReplacing(true)}>元ファイルを差し替える</button>
          </>
        )}
        {meta?.can.delete && !rec.deleted && (
          <button type="button" className="btn btn-danger" onClick={() => setDeleting(true)}>削除する</button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />

      {rec.deleted && (
        <Notice tone="warn" title="この記録はごみ箱に入っています">
          <p className="mb-0">
            戻すときは「ごみ箱」の画面から戻してください。保存期間（{rec.retention_until} まで）が過ぎるまで、完全には削除できません。
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>保存している項目</h2>
        <dl className="detail-grid">
          <dt>取引年月日</dt><dd>{rec.transacted_on}</dd>
          <dt>取引金額</dt><dd>{formatYen(rec.amount)}</dd>
          <dt>取引先</dt><dd>{rec.counterparty}{rec.customer_name && <>（お客様: {rec.customer_name}）</>}</dd>
          <dt>書類の種類</dt><dd>{rec.doc_type_label}</dd>
          <dt>受領・発行の区分</dt><dd>{rec.direction_label}</dd>
          <dt>取引先の書類番号</dt><dd>{rec.doc_no || '－'}</dd>
          <dt>件名</dt><dd>{rec.title || '－'}</dd>
          <dt>備考</dt><dd>{rec.note || '－'}</dd>
          <dt>担当部署</dt><dd>{rec.department_name || '（全社）'}</dd>
          <dt>登録者・登録日時</dt><dd>{rec.registered_by || '－'}　{formatDateTime(rec.registered_at)}</dd>
          <dt>保存期間の満了日</dt><dd>{retentionText(rec.retention_until, rec.retention_expired)}</dd>
        </dl>
      </div>

      <div className="card">
        <h2>元ファイル</h2>
        {current && (
          <p>
            いまの版: {versionText(current.version_no)}　{current.original_name}　{formatBytes(current.size_bytes)}
            {' '}
            <button type="button" className="btn btn-sm" onClick={() => downloadFile(etransFileUrl(rec.id, current.version_no))}>
              元ファイルを取り出す
            </button>
            {canPreview(current.content_type) && (
              <>
                {' '}
                <button type="button" className="btn btn-sm" onClick={() => openDocument(etransFileUrl(rec.id, current.version_no, true))}>
                  画面で見る
                </button>
              </>
            )}
          </p>
        )}
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>版</th><th>ファイル名</th><th className="num">大きさ</th><th>SHA-256</th>
                <th>ウイルス検査</th><th>差し替えの理由</th><th>登録者</th><th>登録日時</th><th></th>
              </tr>
            </thead>
            <tbody>
              {(rec.files ?? []).map((f) => (
                <tr key={f.id}>
                  <td className="nowrap">{versionText(f.version_no)}{f.current && <> <Badge tone="green">いまの版</Badge></>}</td>
                  <td>{f.original_name}</td>
                  <td className="num">{formatBytes(f.size_bytes)}</td>
                  <td className="mono small">{f.sha256}</td>
                  <td>{f.scan_result === 'clean' ? '異常なし' : (f.scan_result || '－')}</td>
                  <td>{f.reason || '－'}</td>
                  <td>{f.created_by || '－'}</td>
                  <td className="nowrap">{formatDateTime(f.created_at)}</td>
                  <td className="actions">
                    <button type="button" className="btn btn-sm" onClick={() => downloadFile(etransFileUrl(rec.id, f.version_no))}>
                      取り出す
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <p className="hint">
          登録した版は書き換えられません。差し替えても前の版は残り、だれが・いつ・なぜ差し替えたかが記録されます。
        </p>
      </div>

      <div className="card">
        <h2>関連する帳票</h2>
        <ErrorBox error={unlink.error} />
        {(rec.links ?? []).length === 0 ? (
          <p className="hint">関連づけた帳票はありません。</p>
        ) : (
          <ul className="plain-list">
            {(rec.links ?? []).map((l) => (
              <li key={l.id}>
                {l.doc_type_label}{' '}
                {l.visible && l.path
                  ? <Link to={l.path}>{l.doc_no || `#${l.doc_id}`}</Link>
                  : <>{l.doc_no || `#${l.doc_id}`}（見られる範囲の外です）</>}
                {meta?.can.correct && !rec.deleted && (
                  <>
                    {' '}
                    <button
                      type="button" className="linklike" disabled={unlink.isPending}
                      onClick={() => unlink.mutate(l.id)}
                    >
                      結び付きを外す
                    </button>
                  </>
                )}
              </li>
            ))}
          </ul>
        )}
        {meta?.can.correct && !rec.deleted && (
          <p>
            <button type="button" className="btn btn-sm" onClick={() => setLinking(true)}>＋ 関連する帳票を結び付ける</button>
          </p>
        )}
      </div>

      <div className="card">
        <h2>訂正・削除の履歴</h2>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>日時</th><th>操作</th><th>理由</th><th>変えた内容</th><th>行った人</th></tr>
            </thead>
            <tbody>
              {(rec.history ?? []).map((h) => (
                <tr key={h.id}>
                  <td className="nowrap">{formatDateTime(h.created_at)}</td>
                  <td>{h.action_label}</td>
                  <td>{h.reason || '－'}</td>
                  <td className="small">{h.changes || '－'}</td>
                  <td>{h.created_by || '－'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <p className="hint">この履歴は、あとから書き換えたり消したりできません（追記だけ）。</p>
      </div>

      {correcting && meta && (
        <CorrectDialog rec={rec} meta={meta} onClose={() => setCorrecting(false)} onSaved={saved.succeed} />
      )}
      {replacing && meta && (
        <ReplaceDialog rec={rec} meta={meta} onClose={() => setReplacing(false)} onSaved={saved.succeed} />
      )}
      {linking && meta && (
        <LinkDialog rec={rec} meta={meta} onClose={() => setLinking(false)} onSaved={saved.succeed} />
      )}
      {deleting && (
        <ReasonDialog
          title="電子取引データを削除する"
          message={
            <>
              <p>
                この記録をごみ箱へ入れます。一覧からは見えなくなりますが、記録と元ファイルは残り、
                ごみ箱から戻せます。
              </p>
              <p className="mb-0">
                保存期間（{rec.retention_until} まで）が過ぎるまでは、ごみ箱からの完全削除もできません
                （電子帳簿保存法で保存が求められるためです）。
              </p>
            </>
          }
          label="削除の理由"
          placeholder="例: 同じ請求書を二重に登録したため"
          confirmLabel="ごみ箱に入れる"
          busy={remove.isPending}
          error={remove.error}
          onCancel={() => setDeleting(false)}
          onConfirm={(reason) => remove.mutate(reason)}
        />
      )}
    </>
  )
}
