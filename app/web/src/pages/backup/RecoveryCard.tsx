/**
 * 「新しい PC への復旧」（保存・バックアップ設定の中）。
 *
 *   - 最後に戻したあとに行ったこと: この PC 用に作り直したもの・この PC のままにしたもの・片付けた一時的なもの・バックアップに入らないもの
 */
import { useQuery } from '@tanstack/react-query'
import type { RecoveryItem, RecoveryReport } from '../../api/recovery'
import { recoveryApi, showRecoveryCard } from '../../api/recovery'
import { formatDateTime } from '../../components/ui'

export function RecoveryCard() {
  const view = useQuery({ queryKey: ['recovery'], queryFn: recoveryApi.status, retry: false })
  const v = view.data
  if (!v || !showRecoveryCard(v) || !v.report) return null
  return (
    <div className="card">
      <h2>新しい PC への復旧</h2>
      <RecoveryReportView report={v.report} />
    </div>
  )
}

/** 最後に戻したあとに行ったこと（作り直した・この PC のまま・片付けた・バックアップに入らないもの）。 */
export function RecoveryReportView({ report }: { report: RecoveryReport }) {
  const groups: [string, RecoveryItem[]][] = [
    ['この PC 用に作り直した・引き継がなかったもの', report.reissued],
    ['この PC のままにしたもの', report.kept],
    ['片付けた一時的なもの', report.cleared],
    ['バックアップに入らないもの（この PC で作ります）', report.not_in_backup],
  ]
  return (
    <>
      <p>
        {formatDateTime(report.at)}・バックアップ「<span className="mono">{report.archive}</span>」から
        {report.new_pc ? '新しい PC へ復旧しました。' : 'この PC に戻しました。'}
      </p>
      {groups.filter(([, items]) => items.length > 0).map(([title, items]) => (
        <div key={title}>
          <h3>{title}</h3>
          <ul>{items.map((it) => <li key={it.key}><strong>{it.label}</strong>: {it.detail}</li>)}</ul>
        </div>
      ))}
    </>
  )
}
