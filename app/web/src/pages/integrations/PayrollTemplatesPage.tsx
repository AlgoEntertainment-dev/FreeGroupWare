/**
 * 給与ソフト向け CSV のひな型（利用者の依頼 §12）。
 *
 * - 名前つきのひな型は、公開されている仕様を確かめたものだけ（いまは freee 人事労務の勤怠サマリー）
 * - ほかのソフトは、給与ソフトから取り出したサンプル CSV の見出しを読み込んで、会社ごとに作る
 */
import { useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { PayrollColumn, PayrollMeta, PayrollTemplate, PresetDef } from '../../api/integrations'
import { templateOriginText } from '../../api/integrations'
import { ErrorBox, Loading, Notice } from '../../components/ui'

interface Draft {
  id: number
  name: string
  preset: string
  origin: string
  encoding: string
  delimiter: string
  newline: string
  header_row: boolean
  time_format: string
  decimal_places: number
  date_format: string
  month_format: string
  zero_for_blank: boolean
  day_decimals: number
  note: string
  is_default: boolean
  version: number
  columns: PayrollColumn[]
}

function toDraft(t: PayrollTemplate): Draft {
  return {
    id: t.id, name: t.name, preset: t.preset, origin: t.origin, encoding: t.encoding,
    delimiter: t.delimiter, newline: t.newline, header_row: t.header_row, time_format: t.time_format,
    decimal_places: t.decimal_places, date_format: t.date_format, month_format: t.month_format,
    zero_for_blank: t.zero_for_blank, day_decimals: t.day_decimals, note: t.note,
    is_default: t.is_default, version: t.version, columns: t.columns.map((c) => ({ ...c })),
  }
}

function fromPreset(p: PresetDef): Draft {
  const f = p.format as Record<string, string | number | boolean>
  return {
    id: 0, name: p.name, preset: p.code, origin: p.code ? 'preset' : 'manual',
    encoding: String(f.encoding), delimiter: String(f.delimiter), newline: String(f.newline),
    header_row: Boolean(f.header_row), time_format: String(f.time_format),
    decimal_places: Number(f.decimal_places ?? 2), date_format: String(f.date_format),
    month_format: String(f.month_format), zero_for_blank: Boolean(f.zero_for_blank),
    day_decimals: Number(f.day_decimals ?? 1), note: '', is_default: false, version: 0,
    columns: p.columns.map((c) => ({
      header: c.header, item: c.item, unit: c.unit ?? '', fixed_value: c.fixed_value ?? '',
      required: c.required, note: c.note ?? '',
    })),
  }
}

export function PayrollTemplatesPage() {
  const queryClient = useQueryClient()
  const fileRef = useRef<HTMLInputElement>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [importNotice, setImportNotice] = useState('')

  const metaQuery = useQuery({
    queryKey: ['integration-payroll-meta'],
    queryFn: () => api.get<PayrollMeta>('/api/integrations/payroll/meta'),
  })
  const meta = metaQuery.data

  const save = useMutation({
    mutationFn: (d: Draft) => (d.id
      ? api.put<PayrollTemplate>(`/api/integrations/payroll/templates/${d.id}`, d)
      : api.post<PayrollTemplate>('/api/integrations/payroll/templates', d)),
    onSuccess: () => {
      setDraft(null)
      setImportNotice('')
      void queryClient.invalidateQueries({ queryKey: ['integration-payroll-meta'] })
    },
  })

  const remove = useMutation({
    mutationFn: (id: number) => api.del(`/api/integrations/payroll/templates/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['integration-payroll-meta'] }),
  })

  const readHeaders = useMutation({
    mutationFn: async (file: File) => {
      const buf = await file.arrayBuffer()
      let binary = ''
      const bytes = new Uint8Array(buf)
      bytes.forEach((b) => { binary += String.fromCharCode(b) })
      return api.post<{ draft: Draft; notice: string }>('/api/integrations/payroll/sample-headers', {
        content_base64: btoa(binary), name: file.name.replace(/\.[^.]+$/, ''),
      })
    },
    onSuccess: (res) => {
      setDraft({ ...res.draft, id: 0, version: 0 })
      setImportNotice(res.notice)
    },
  })

  if (metaQuery.isLoading) return <Loading />
  if (metaQuery.error) return <ErrorBox error={metaQuery.error} />

  const setColumn = (i: number, patch: Partial<PayrollColumn>) => {
    if (!draft) return
    const columns = draft.columns.map((c, n) => (n === i ? { ...c, ...patch } : c))
    setDraft({ ...draft, columns })
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>給与ソフト向けのひな型</h1>
          <p className="page-description">
            給与ソフトが読み込める列の並びと見出しを決めます。見出しは、給与ソフトのサンプル CSV の 1 行目に合わせてください。
          </p>
        </div>
        <div className="spacer" />
        <Link className="btn" to="/integrations/payroll">書き出しの画面へ</Link>
      </div>

      <section className="card">
        <h2>ひな型を作る</h2>
        <div className="form-row">
          {meta?.presets.map((p) => (
            <button key={p.code || 'generic'} type="button" className="btn" onClick={() => setDraft(fromPreset(p))}>
              {p.name} から作る
            </button>
          ))}
          <button type="button" className="btn" onClick={() => fileRef.current?.click()}>
            サンプル CSV の見出しを読み込む
          </button>
          <input
            ref={fileRef}
            type="file"
            accept=".csv,text/csv,text/plain"
            hidden
            onChange={(e) => {
              const f = e.target.files?.[0]
              if (f) readHeaders.mutate(f)
              e.target.value = ''
            }}
          />
        </div>
        <p className="hint">
          読み込んだサンプルは保存しません（1 行目の見出しと、先頭 3 行の見本だけを使います）。
        </p>
        {readHeaders.error && <ErrorBox error={readHeaders.error} />}
      </section>

      {draft && (
        <section className="card">
          <h2>{draft.id ? 'ひな型を直す' : '新しいひな型'}</h2>
          {importNotice && <Notice tone="info" title="見出しを読み込みました"><p>{importNotice}</p></Notice>}
          {draft.preset && (
            <Notice tone="info" title="公開されている仕様を確かめたひな型です">
              <p>{meta?.presets.find((p) => p.code === draft.preset)?.source.caution}</p>
            </Notice>
          )}
          <div className="form-row">
            <label>
              名前
              <input value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
            </label>
            <label>
              文字コード
              <select value={draft.encoding} onChange={(e) => setDraft({ ...draft, encoding: e.target.value })}>
                {meta?.encodings.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
              </select>
            </label>
            <label>
              区切り
              <select value={draft.delimiter} onChange={(e) => setDraft({ ...draft, delimiter: e.target.value })}>
                {meta?.delimiters.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
              </select>
            </label>
            <label>
              時間の書き方
              <select value={draft.time_format} onChange={(e) => setDraft({ ...draft, time_format: e.target.value })}>
                <option value="hhmm">8:30（時:分）</option>
                <option value="decimal">8.50（小数の時間）</option>
                <option value="minutes">510（分）</option>
              </select>
            </label>
            <label>
              日付の書き方
              <select value={draft.date_format} onChange={(e) => setDraft({ ...draft, date_format: e.target.value })}>
                <option value="slash">2026/09/30</option>
                <option value="iso">2026-09-30</option>
                <option value="compact">20260930</option>
              </select>
            </label>
            <label className="checkbox">
              <input
                type="checkbox"
                checked={draft.zero_for_blank}
                onChange={(e) => setDraft({ ...draft, zero_for_blank: e.target.checked })}
              />
              実績が無いときも 0 を出す
            </label>
            <label className="checkbox">
              <input
                type="checkbox"
                checked={draft.is_default}
                onChange={(e) => setDraft({ ...draft, is_default: e.target.checked })}
              />
              ふだん使うひな型にする
            </label>
          </div>

          <h3>列の並び</h3>
          <table className="data-table">
            <thead>
              <tr><th>#</th><th>見出し（相手のソフトの文字）</th><th>出す項目</th><th>単位</th><th>決まった値</th></tr>
            </thead>
            <tbody>
              {draft.columns.map((c, i) => (
                <tr key={`${c.header}-${i}`}>
                  <td>{i + 1}</td>
                  <td>
                    <input value={c.header} onChange={(e) => setColumn(i, { header: e.target.value })} />
                    {c.note && <div className="hint">{c.note}</div>}
                  </td>
                  <td>
                    <select value={c.item} onChange={(e) => setColumn(i, { item: e.target.value })}>
                      <option value="">（空欄で出す）</option>
                      {meta?.items.map((it) => <option key={it.code} value={it.code}>{it.label}</option>)}
                    </select>
                    {meta?.items.find((it) => it.code === c.item)?.note && (
                      <div className="hint">{meta.items.find((it) => it.code === c.item)?.note}</div>
                    )}
                  </td>
                  <td>
                    <select value={c.unit ?? ''} onChange={(e) => setColumn(i, { unit: e.target.value })}>
                      <option value="">（ひな型のとおり）</option>
                      <option value="hhmm">8:30</option>
                      <option value="decimal">8.50</option>
                      <option value="minutes">510（分）</option>
                    </select>
                  </td>
                  <td>
                    <input
                      value={c.fixed_value ?? ''}
                      onChange={(e) => setColumn(i, { fixed_value: e.target.value })}
                      disabled={c.item !== 'fixed'}
                    />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>

          {save.error && <ErrorBox error={save.error} />}
          <div className="form-actions">
            <button type="button" className="btn btn-primary" onClick={() => save.mutate(draft)}>保存する</button>
            <button type="button" className="btn" onClick={() => { setDraft(null); setImportNotice('') }}>やめる</button>
          </div>
        </section>
      )}

      <section className="card">
        <h2>いまのひな型</h2>
        {meta?.templates.length === 0 && <p className="hint">まだありません。</p>}
        <ul className="plain-list">
          {meta?.templates.map((t) => (
            <li key={t.id}>
              <strong>{t.name}</strong>
              {t.is_default && <> （ふだん使う）</>}
              <div className="hint">{templateOriginText(t)}・{t.columns.length} 列・{t.encoding}</div>
              <div className="form-row">
                <button type="button" className="btn" onClick={() => setDraft(toDraft(t))}>直す</button>
                <button type="button" className="btn btn-danger" onClick={() => remove.mutate(t.id)}>削除する</button>
              </div>
            </li>
          ))}
        </ul>
        {remove.error && <ErrorBox error={remove.error} />}
      </section>
    </>
  )
}
