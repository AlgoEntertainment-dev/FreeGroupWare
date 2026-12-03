/** 原価: 案件ごとの売上・原価・粗利の一覧と、原価の入れ方の案内、労務費の単価・経費の消費税の扱いの設定。 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { ATTENDANCE_COST, useBizLink } from '../../api/bizlink'
import type { CostReport, CostSettings, LaborRate } from '../../api/ops'
import { marginText, parseYen, projectTone } from '../../api/ops'
import { todayISO } from '../../api/sales'
import { useSession } from '../../app/SessionContext'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import { Badge, EmptyState, ErrorBox, Loading, SelectField, TextField, fieldError, formatDate, formatYen } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useListParams } from '../../components/sales'
import { PersonSelect } from './common'
import { CostEntryAddFlow } from './ProjectPages'

interface Summary {
  items: CostReport[]
  totals: { revenue: number; total_cost: number; gross_profit: number }
}

export function CostPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const list = useListParams()
  const saved = useSaveFeedback()
  const open = list.get('status', 'open')
  const params = query({ open: open === 'open' ? 1 : undefined, status: open !== 'open' && open !== 'all' ? open : undefined })
  const summary = useQuery({ queryKey: ['cost-summary', params], queryFn: () => api.get<Summary>(`/api/cost/summary${params}`) })
  const settings = useQuery({ queryKey: ['cost-settings'], queryFn: () => api.get<{ settings: CostSettings; can_manage: boolean }>('/api/cost/settings') })
  const items = summary.data?.items ?? []
  const t = summary.data?.totals
  const totalMargin = t && t.revenue > 0 ? Math.trunc((t.gross_profit * 1000) / t.revenue) : null
  const [adding, setAdding] = useState(false)
  // 外注費などを入れられる人（入れる案件を選ぶため、案件を見る権限も要る）
  const canEntry = session.can('cost.entry:create') && session.can('project.project:read')
  const added = async (message: string) => {
    setAdding(false)
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['cost-summary'] }),
      queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
    ])
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>原価・粗利</h1>
          <p className="page-description">
            案件ごとに、材料（在庫から使った分）・労務費（作業時間 × 単価）・経費・外注費を集めて、粗利を出します。案件名を押すと、その案件の内訳を見られます。
          </p>
        </div>
        <div className="spacer" />
        {/* 勤怠との突き合わせ（連携。使わない会社には出ません） */}
        {useBizLink(ATTENDANCE_COST) && (
          <Link className="btn" to="/cost/attendance">勤怠と作業時間の突き合わせ</Link>
        )}
        {canEntry && <button type="button" className="btn btn-save" onClick={() => setAdding(true)}>＋ 外注費などを追加する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="toolbar">
          <select aria-label="案件の絞り込み" value={open} onChange={(e) => list.set({ status: e.target.value === 'open' ? undefined : e.target.value })}>
            <option value="open">終わっていない案件</option>
            <option value="done">完了した案件</option>
            <option value="all">すべての案件</option>
          </select>
        </div>
        <ErrorBox error={summary.error} />
        {summary.isLoading ? <Loading /> : summary.error ? null : items.length === 0 ? (
          <EmptyState icon="💹" title="案件がありません" hint="案件を作ると、ここに案件ごとの原価と粗利が並びます。" />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>案件</th><th>状態</th><th className="num">売上（税抜）</th><th className="num">原価</th><th className="num">粗利</th><th className="num">粗利率</th><th className="num">予定の原価</th></tr>
              </thead>
              <tbody>
                {items.map((r) => (
                  <tr key={r.project_id}>
                    <td><GuardedLink to={`/projects/${r.project_id}?tab=cost`}>{r.project_no} {r.project_name}</GuardedLink>{r.customer_name && <div className="text-sm text-weak">{r.customer_name}</div>}</td>
                    <td><Badge tone={projectTone(r.status)}>{r.status_label}</Badge></td>
                    <td className="num">{formatYen(r.revenue)}</td>
                    <td className="num">{formatYen(r.total_cost)}{r.budget_total > 0 && r.total_cost > r.budget_total && <div><Badge tone="red">予定超過</Badge></div>}</td>
                    <td className="num" style={r.gross_profit < 0 ? { color: 'var(--danger)', fontWeight: 700 } : undefined}>{formatYen(r.gross_profit)}</td>
                    <td className="num">{marginText(r.margin_permille)}</td>
                    <td className="num">{r.budget_total ? formatYen(r.budget_total) : <span className="text-weak">—</span>}</td>
                  </tr>
                ))}
              </tbody>
              {t && (
                <tfoot>
                  <tr className="row-total"><th colSpan={2}>合計</th><td className="num">{formatYen(t.revenue)}</td><td className="num">{formatYen(t.total_cost)}</td><td className="num">{formatYen(t.gross_profit)}</td><td className="num">{marginText(totalMargin)}</td><td /></tr>
                </tfoot>
              )}
            </table>
          </div>
        )}
      </div>
      <CostInputsCard canEntry={canEntry} canManage={Boolean(settings.data?.can_manage)} />
      {settings.data?.can_manage && <SettingsCard settings={settings.data.settings} onSaved={(m) => saved.succeed(m)} />}
      {settings.data?.can_manage && <RatesCard onSaved={(m) => saved.succeed(m)} />}
      {adding && <CostEntryAddFlow onClose={() => setAdding(false)} onDone={added} />}
    </>
  )
}

/**
 * 原価の入れ方。この画面は集計で、材料・作業時間・経費はそれぞれの画面で入れると、ここに案件ごとに集まる。
 * 会社で使っていない機能の行は出さない。開けない画面はリンクにしない。
 */
function CostInputsCard({ canEntry, canManage }: { canEntry: boolean; canManage: boolean }) {
  const session = useSession()
  return (
    <div className="card cost-inputs">
      <h2>原価の入れ方</h2>
      <p className="text-sm text-weak">この画面は集計です。次のところで入れた分が、案件ごとに自動で集まります。</p>
      <ul>
        {session.hasModule('inventory') && (
          <li>
            材料費：<GuardedLink to="/projects">案件</GuardedLink>の画面の「材料（在庫）」で「＋ 在庫を引当てる」か「引当てずに使う」を押し、実際に使った分を記録すると入ります。
          </li>
        )}
        <li>
          労務費：<GuardedLink to="/work-logs">作業時間の記録</GuardedLink>で案件ごとの作業時間を記録すると、時間 × 単価で入ります。
          {canManage ? '単価は下の「原価の設定」「社員ごとの単価」で決めます。' : '単価は、原価を管理する人が決めます。'}
        </li>
        {session.hasModule('expense') && (
          <li>経費：<GuardedLink to="/expenses">経費</GuardedLink>の明細で案件を選んで申請し、承認されると入ります。</li>
        )}
        <li>
          外注費など：{canEntry
            ? '上の「＋ 外注費などを追加する」か、案件の画面の「原価・粗利」の「＋ 追加する」で入れます。'
            : '原価を入れる権限のある人が、案件の画面の「原価・粗利」で入れます。'}
        </li>
      </ul>
    </div>
  )
}

function SettingsCard({ settings, onSaved }: { settings: CostSettings; onSaved: (message: string) => void }) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [rate, setRate] = useState(String(settings.standard_labor_rate))
  const [mode, setMode] = useState<string>(settings.expense_tax_mode)
  const yen = parseYen(rate)
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>('/api/cost/settings', {
      standard_labor_rate: yen ?? 0, expense_tax_mode: mode, version: settings.version,
    }),
    onSuccess: async (res) => {
      onSaved(res.message)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['cost-settings'] }),
        queryClient.invalidateQueries({ queryKey: ['cost-summary'] }),
        queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
      ])
    },
  })
  return (
    <div className="card">
      <h2>原価の設定</h2>
      <div className="form-grid">
        <TextField label="標準の単価（1 時間あたり・円）" value={rate} onChange={setRate}
          hint="社員ごとの単価が無い人の作業は、この単価で計算します。"
          error={yen === null ? '金額は数字で入力してください。' : fieldError(save.error, 'standard_labor_rate')} />
        <SelectField label="経費の消費税" value={mode} onChange={setMode} error={fieldError(save.error, 'expense_tax_mode')}
          options={[
            { value: 'exclude', label: '除いて原価に入れる（課税事業者）' },
            { value: 'include', label: '税込のまま原価に入れる（免税事業者など）' },
          ]}
          hint="売上は税抜で比べるため、消費税を納めている会社は「除く」を選びます。" />
      </div>
      <ErrorBox error={save.error} />
      <button
        type="button" className="btn btn-save" disabled={save.isPending || yen === null}
        onClick={async () => {
          const ok = await confirm({
            title: 'この内容で原価の設定を保存しますか？',
            message: <p>標準の単価・経費の消費税の扱いを変えると、すべての案件の原価と粗利を計算し直します。</p>,
            confirmLabel: '保存する', variant: 'save',
          })
          if (ok) save.mutate()
        }}
      >
        {save.isPending ? '保存しています…' : '設定を保存する'}
      </button>
    </div>
  )
}

function RatesCard({ onSaved }: { onSaved: (message: string) => void }) {
  const queryClient = useQueryClient()
  const rates = useQuery({ queryKey: ['labor-rates'], queryFn: () => api.get<{ items: LaborRate[] }>('/api/cost/rates') })
  const [employeeId, setEmployeeId] = useState<number | null>(null)
  const [from, setFrom] = useState(todayISO())
  const [rate, setRate] = useState('')
  const [deleting, setDeleting] = useState<LaborRate | null>(null)
  const yen = parseYen(rate)
  const refresh = async (message: string) => {
    onSaved(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['labor-rates'] }),
      queryClient.invalidateQueries({ queryKey: ['cost-summary'] }),
      queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
    ])
  }
  const save = useMutation({
    mutationFn: () => api.post<{ message: string }>('/api/cost/rates', { employee_id: employeeId, effective_from: from, rate_per_hour: yen ?? 0 }),
    onSuccess: (res) => { setRate(''); void refresh(res.message) },
  })
  const items = rates.data?.items ?? []
  return (
    <div className="card">
      <h2>社員ごとの単価（1 時間あたりの労務費）</h2>
      <p className="text-sm text-weak">
        給与に関わるため、この欄は単価を管理する人にだけ表示します。単価を変えるときは、新しい適用開始日で追加します（過去の作業は、その日の単価で計算します）。
      </p>
      <div className="form-grid">
        <PersonSelect label="社員" value={employeeId} onChange={setEmployeeId} required error={fieldError(save.error, 'employee_id')} />
        <TextField label="適用を始める日" type="date" required value={from} onChange={setFrom} error={fieldError(save.error, 'effective_from')} />
        <TextField label="単価（円）" required value={rate} onChange={setRate} placeholder="例）2800"
          error={rate && yen === null ? '金額は数字で入力してください。' : fieldError(save.error, 'rate_per_hour')} />
      </div>
      <ErrorBox error={save.error} />
      <button type="button" className="btn btn-save" disabled={save.isPending || employeeId === null || !from || yen === null || !rate} onClick={() => save.mutate()}>
        {save.isPending ? '保存しています…' : '単価を追加する'}
      </button>
      {rates.isLoading ? <Loading /> : items.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 16 }}>
          <table className="data">
            <thead><tr><th>社員</th><th>適用を始める日</th><th className="num">単価</th><th></th></tr></thead>
            <tbody>
              {items.map((r) => (
                <tr key={r.id}>
                  <td>{r.employee_name}</td>
                  {/* 単価は年をまたいで続くため、適用を始める日は年まで出す */}
                  <td className="nowrap">{formatDate(r.effective_from)}</td>
                  <td className="num">{formatYen(r.rate_per_hour)}</td>
                  <td className="actions">
                    <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeleting(r)}>
                      削除
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {deleting && (
        <DeleteDialog
          kind="labor_rate" id={deleting.id} label={`${deleting.employee_name}さんの${formatDate(deleting.effective_from)}からの単価`}
          path={`/api/cost/rates/${deleting.id}`}
          note={<p className="text-sm text-weak">{formatDate(deleting.effective_from)} からの単価（{formatYen(deleting.rate_per_hour)}）です。この日からの作業は、前の単価（無ければ標準の単価）で計算し直します。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={(_res, message) => { setDeleting(null); void refresh(message) }}
        />
      )}
    </div>
  )
}
