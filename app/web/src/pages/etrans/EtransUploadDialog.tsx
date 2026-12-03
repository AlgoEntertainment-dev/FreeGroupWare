/** 電子取引データを登録する窓（元ファイル 1 つと、法令が求める項目を入れる）。 */
import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError, UPLOAD_TIMEOUT_MS, api } from '../../api/client'
import type { EtransDirection, EtransDocType, EtransMeta, EtransMetaInput } from '../../api/etrans'
import { emptyEtransInput, toRequest } from '../../api/etrans'
import { ErrorBox, Field, SelectField, TextAreaField, TextField, fieldError, formatBytes } from '../../components/ui'

export function EtransUploadDialog({ meta, onClose, onSaved }: {
  meta: EtransMeta
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const [file, setFile] = useState<File | null>(null)
  const [v, setV] = useState<EtransMetaInput>(emptyEtransInput())
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const set = (patch: Partial<EtransMetaInput>) => setV((prev) => ({ ...prev, ...patch }))

  const depts = meta.departments.filter((d) => meta.selectable_department_ids.includes(d.id))

  const submit = async () => {
    if (!file) {
      setError(new ApiError(422, 'validation_error', '元ファイルを選んでください。', '', { file: 'ファイルを選んでください。' }))
      return
    }
    setBusy(true)
    setError(null)
    try {
      const form = new FormData()
      form.append('meta', JSON.stringify(toRequest(v)))
      form.append('file', file)
      await api.upload<{ id: number }>('/api/etrans', form, { timeoutMs: UPLOAD_TIMEOUT_MS })
      await queryClient.invalidateQueries({ queryKey: ['etrans'] })
      onSaved('電子取引データを登録しました。')
      onClose()
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!busy) onClose() }}>
      <div className="dialog dialog-wide" onClick={(e) => e.stopPropagation()}>
        <h2>電子取引データを登録する</h2>
        <p className="hint">
          メール・EDI・Web で受け取った（または出した）元ファイルを、そのまま登録します。1 件につきファイルは 1 つです。
          登録できる形式は {meta.allowed_text} で、1 ファイル {formatBytes(meta.max_bytes)} までです。
        </p>

        <Field label="元ファイル" required error={fieldError(error, 'file')}>
          {(id) => (
            <input
              id={id} type="file" onChange={(e) => {
                const f = e.target.files?.[0] ?? null
                setFile(f)
                if (f && !v.title) set({ title: f.name.replace(/\.[^.]+$/, '') })
              }}
            />
          )}
        </Field>

        <div className="form-grid">
          <SelectField
            label="書類の種類" required value={v.doc_type}
            onChange={(x) => set({ doc_type: x as EtransDocType })}
            error={fieldError(error, 'doc_type')}
            options={[{ value: '', label: '選んでください' }, ...meta.doc_types.map((o) => ({ value: o.value, label: o.label }))]}
          />
          <SelectField
            label="受領・発行の区分" required value={v.direction}
            onChange={(x) => set({ direction: x as EtransDirection })}
            error={fieldError(error, 'direction')}
            options={meta.directions.map((o) => ({ value: o.value, label: o.label }))}
          />
          <TextField
            label="取引年月日" required type="date" value={v.transacted_on}
            onChange={(x) => set({ transacted_on: x })} error={fieldError(error, 'transacted_on')}
            hint="保存期間は、この日から数えます。"
          />
          <TextField
            label="取引金額（円・税込）" required type="number" value={v.amount}
            onChange={(x) => set({ amount: x })} error={fieldError(error, 'amount')}
            hint="返品・値引きなど、マイナスの金額も入れられます。"
          />
          <TextField
            label="取引先" required value={v.counterparty}
            onChange={(x) => set({ counterparty: x })} error={fieldError(error, 'counterparty')}
            hint="相手の会社名。検索の条件になります。"
          />
          <TextField
            label="取引先の書類番号" value={v.doc_no}
            onChange={(x) => set({ doc_no: x })} error={fieldError(error, 'doc_no')}
            hint="相手が付けた請求書番号など（任意）。関連帳票番号で探せます。"
          />
          <TextField
            label="件名" value={v.title}
            onChange={(x) => set({ title: x })} error={fieldError(error, 'title')}
          />
          <SelectField
            label="担当部署" value={v.department_id}
            onChange={(x) => set({ department_id: x })} error={fieldError(error, 'department_id')}
            hint="選ばないと、全社で見られる記録になります。"
            options={[{ value: '', label: '（全社）' }, ...depts.map((d) => ({ value: String(d.id), label: d.name }))]}
          />
        </div>
        <TextAreaField
          label="備考" rows={2} value={v.note}
          onChange={(x) => set({ note: x })} error={fieldError(error, 'note')}
        />

        <ErrorBox error={error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>キャンセル</button>
          <button type="button" className="btn btn-save" onClick={() => void submit()} disabled={busy}>
            {busy ? '登録しています…' : 'この内容で登録する'}
          </button>
        </div>
      </div>
    </div>
  )
}
