/**
 * 「保存・バックアップ設定」の「外付けの媒体（2 台を交互に）」。
 *
 * つないだままの外付けの媒体は、親機と一緒にランサムウェアで暗号化されることがある。2 台の媒体を交互につないで取り、
 * 取ったら外して保管する（親機から常に書き込める場所に置かない世代を作る）ため、媒体ごとの最後の書き込みを見せる。
 */
import type { BackupMediumUse } from '../../api/types'
import { mediumKindText, mediumName } from '../../api/backup'
import { Badge, formatDateTime } from '../../components/ui'

export function BackupMediaCard({ lastOffline, media }: { lastOffline: BackupMediumUse | null; media: BackupMediumUse[] }) {
  return (
    <div className="card">
      <h2>外付けの媒体（2 台を交互に）</h2>
      <ul className="text-sm">
        <li>つないだままの外付けの媒体だけでは、ランサムウェアで業務データと一緒に暗号化されることがあります。</li>
        <li>2 台の媒体を交互につないで取り、取ったら外して、親機から離れた場所に保管してください。</li>
        <li>下の一覧の「別の媒体へ写す」で、保存したバックアップを外付けの媒体へ写せます。</li>
      </ul>
      <p>
        業務データと別の媒体へ最後に書いた日時：
        {lastOffline ? (
          <>
            <strong>{formatDateTime(lastOffline.last_at)}</strong>
            <span className="text-sm">（媒体: {mediumName(lastOffline)}）</span>
          </>
        ) : (
          <strong>まだありません</strong>
        )}
      </p>
      {media.length === 0 ? (
        <p className="text-sm text-weak mb-0">まだ、媒体へ書いた記録がありません。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>媒体</th>
                <th>種類</th>
                <th>最後に書いた日時</th>
                <th className="num">回数</th>
                <th>業務データと同じディスクか</th>
              </tr>
            </thead>
            <tbody>
              {media.map((m) => (
                <tr key={m.serial}>
                  <td>
                    {m.label || '名前なし'}
                    <span className="text-sm text-weak" style={{ display: 'block' }}>シリアル {m.serial}</span>
                  </td>
                  <td>{mediumKindText(m.kind, m.external)}</td>
                  <td>
                    <span className="nowrap">{formatDateTime(m.last_at)}</span>
                    {m.last_dir && <span className="text-sm text-weak mono" style={{ display: 'block' }}>{m.last_dir}</span>}
                  </td>
                  <td className="num">{m.writes}</td>
                  <td>{m.same_disk ? <Badge tone="orange">同じディスク</Badge> : <Badge tone="green">別のディスク</Badge>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
