/**
 * 給与ソフト向けの書き出し（利用者の依頼 §12）。
 *
 * 流れ: 対象年月とひな型を選ぶ → 件数と合計を確かめる → CSV を保存する。
 * 締めていない人は「渡せない人」として理由つきで並べ、CSV には入れない。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery, useMutation } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  Encoding, Delimiter, PayrollExportRecord, PayrollMeta, PayrollPreview,
} from '../../api/integrations'
import { daysText, minutesText, periodText, templateOriginText } from '../../api/integrations'
import { EmptyState, ErrorBox, Loading, Notice, StatusBadge } from '../../components/ui'

/** 既定の対象年月（今日を含む月の前の月）。 */
function defaultPeriod(): string {
  const now = new Date()
  const d = new Date(now.getFullYear(), now.getMonth() - 1, 1)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`
}

export function PayrollExportPage() {
  const [period, setPeriod] = useState(defaultPeriod())
  const [templateID, setTemplateID] = useState(0)
  const [encoding, setEncoding] = useState<Encoding | ''>('')
  const [delimiter, setDelimiter] = useState<Delimiter | ''>('')
  const [preview, setPreview] = useState<PayrollPreview | null>(null)

  const metaQuery = useQuery({
    queryKey: ['integration-payroll-meta'],
    queryFn: () => api.get<PayrollMeta>('/api/integrations/payroll/meta'),
  })
  const meta = metaQuery.data

  const historyQuery = useQuery({
    queryKey: ['integration-payroll-exports', period],
    queryFn: () => api.get<{ exports: PayrollExportRecord[] }>(
      `/api/integrations/payroll/exports${query({ period })}`),
  })

  const check = useMutation({
    mutationFn: () => api.post<PayrollPreview>('/api/integrations/payroll/preview', {
      period, template_id: templateID, encoding, delimiter,
    }),
    onSuccess: (data) => setPreview(data),
  })

  const template = preview?.template ?? meta?.templates.find((t) => t.id === templateID) ?? meta?.templates[0]
  const blocked = (preview?.rows ?? []).filter((r) => !r.exportable)
  const downloadable = !!preview && preview.totals.rows > 0 && preview.encode_problems.length === 0
  const href = `/api/integrations/payroll/export${query({
    period, template_id: templateID || undefined, encoding, delimiter,
  })}`

  if (metaQuery.isLoading) return <Loading />
  if (metaQuery.error) return <ErrorBox error={metaQuery.error} />

  return (
    <>
      <div className="page-header">
        <div>
          <h1>給与ソフトへ渡す</h1>
          <p className="page-description">
            締めた月の勤怠を、給与ソフトが読み込める CSV にします。締めていない月は渡せません。
          </p>
        </div>
        <div className="spacer" />
        <Link className="btn" to="/integrations/payroll/templates">ひな型の設定</Link>
      </div>

      {(meta?.templates.length ?? 0) === 0 && (
        <Notice tone="warn" title="書き出しのひな型がありません">
          <p>
            先に「ひな型の設定」で、給与ソフトに合わせた列の並びを作ってください。
            給与ソフトから取り出したサンプル CSV の見出しを読み込めます。
          </p>
        </Notice>
      )}

      <section className="card">
        <div className="form-row">
          <label>
            対象年月
            <input type="month" value={period} onChange={(e) => setPeriod(e.target.value)} />
          </label>
          <label>
            ひな型
            <select value={templateID} onChange={(e) => setTemplateID(Number(e.target.value))}>
              <option value={0}>（既定のひな型）</option>
              {meta?.templates.map((t) => (
                <option key={t.id} value={t.id}>{t.name}</option>
              ))}
            </select>
          </label>
          <label>
            文字コード
            <select value={encoding} onChange={(e) => setEncoding(e.target.value as Encoding | '')}>
              <option value="">（ひな型のとおり）</option>
              {meta?.encodings.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <label>
            区切り
            <select value={delimiter} onChange={(e) => setDelimiter(e.target.value as Delimiter | '')}>
              <option value="">（ひな型のとおり）</option>
              {meta?.delimiters.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <button type="button" className="btn btn-primary" onClick={() => check.mutate()}>
            件数と合計を確かめる
          </button>
        </div>
        {template && (
          <p className="hint">
            {templateOriginText(template)}
            {template.source?.url && (
              <>
                {' '}
                <a href={template.source.url} target="_blank" rel="noreferrer noopener">相手の説明ページ</a>
              </>
            )}
          </p>
        )}
        {template?.source?.caution && <p className="hint">{template.source.caution}</p>}
      </section>

      {check.error && <ErrorBox error={check.error} />}

      {preview && (
        <section className="card">
          <h2>{periodText(preview.period.label)}の内容</h2>
          <dl className="summary-grid">
            <div><dt>渡せる人</dt><dd>{preview.totals.rows} 人</dd></div>
            <div><dt>渡せない人</dt><dd>{preview.totals.blocked} 人</dd></div>
            <div><dt>実労働の合計</dt><dd>{minutesText(preview.totals.work_minutes)}</dd></div>
            <div><dt>時間外の合計</dt><dd>{minutesText(preview.totals.over_minutes)}</dd></div>
            <div><dt>深夜の合計</dt><dd>{minutesText(preview.totals.night_minutes)}</dd></div>
            <div><dt>有給の合計</dt><dd>{daysText(preview.totals.paid_leave_days_milli)}</dd></div>
          </dl>

          {preview.warnings.map((wmsg) => (
            <Notice key={wmsg} tone="warn" title="確かめてください"><p>{wmsg}</p></Notice>
          ))}

          {preview.encode_problems.length > 0 && (
            <Notice tone="danger" title="この文字コードでは書き出せません">
              <p>化けたまま渡さないため、書き出しを止めています。次の文字を直すか、文字コードを UTF-8 に変えてください。</p>
              <ul>
                {preview.encode_problems.slice(0, 10).map((p, i) => (
                  <li key={`${p.code}-${i}`}>
                    {p.row === 0 ? '見出し' : `${p.row} 行目`}・{p.header || `${p.column} 列目`}:
                    「{p.char}」（{p.code}）— {p.text}
                  </li>
                ))}
              </ul>
            </Notice>
          )}

          {blocked.length > 0 && (
            <div className="card-section">
              <h3>渡せない人（{blocked.length} 人）</h3>
              <table className="data-table">
                <thead>
                  <tr><th>社員コード</th><th>氏名</th><th>部署</th><th>理由</th></tr>
                </thead>
                <tbody>
                  {blocked.map((r) => (
                    <tr key={r.employee_id}>
                      <td>{r.employee_no}</td><td>{r.name}</td><td>{r.department}</td><td>{r.reason}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          <div className="card-section">
            <h3>書き出す内容（先頭の数行）</h3>
            <div style={{ overflowX: 'auto' }}>
              <table className="data-table">
                <thead>
                  <tr>{preview.headers.map((h) => <th key={h}>{h}</th>)}</tr>
                </thead>
                <tbody>
                  {preview.rows.filter((r) => r.exportable).slice(0, 10).map((r) => (
                    <tr key={r.employee_id}>
                      {r.cells.map((c, i) => <td key={`${r.employee_id}-${i}`}>{c}</td>)}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>

          {preview.rows.some((r) => r.changed) && (
            <Notice tone="warn" title="前に渡した内容と変わっています">
              <p>
                締め直しがあった人がいます。給与ソフト側で取り込み直すか、差だけを直してください。
              </p>
            </Notice>
          )}

          <p className="hint">{preview.disclaimer}</p>

          <div className="form-actions">
            {downloadable ? (
              <a className="btn btn-primary" href={href}>CSV で保存する</a>
            ) : (
              <button type="button" className="btn" disabled>CSV で保存する</button>
            )}
          </div>
        </section>
      )}

      <section className="card">
        <h2>書き出しの履歴</h2>
        {historyQuery.data && historyQuery.data.exports.length === 0 && (
          <EmptyState title="まだ書き出していません" hint="確かめてから「CSV で保存する」を押すと、ここに残ります。" />
        )}
        {historyQuery.data && historyQuery.data.exports.length > 0 && (
          <table className="data-table">
            <thead>
              <tr>
                <th>日時</th><th>対象年月</th><th>ひな型</th><th>件数</th><th>文字コード</th>
                <th>再出力</th><th>操作した人</th>
              </tr>
            </thead>
            <tbody>
              {historyQuery.data.exports.map((x) => (
                <tr key={x.id}>
                  <td>{x.created_at}</td>
                  <td>{periodText(x.period)}</td>
                  <td>{x.template_name}</td>
                  <td>{x.row_count} 件</td>
                  <td>{x.encoding}</td>
                  <td>
                    {x.reexport_of
                      ? <StatusBadge status={x.changed ? 'warning' : 'ok'} label={x.changed ? '内容が変わった' : '同じ内容'} />
                      : '—'}
                  </td>
                  <td>{x.created_by}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      {(meta?.unsupported.length ?? 0) > 0 && (
        <section className="card">
          <h2>正式なひな型を用意していないソフト</h2>
          <p className="hint">
            公開されている仕様を確かめられなかったため、推測のひな型は入れていません。
            サンプル CSV の見出しを読み込んで、会社ごとのひな型を作ってください。
          </p>
          <ul>
            {meta?.unsupported.map((u) => (
              <li key={u.product}>
                <strong>{u.product}</strong>: {u.reason} {u.how}
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  )
}
