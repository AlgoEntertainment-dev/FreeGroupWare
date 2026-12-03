/** 保存場所に使えるかを確かめた結果の一覧（はじめての起動と、「設定」の「保存・バックアップ設定」で使う）。 */
import type { StorageCheckResult } from '../../api/storage'
import { humanBytes } from '../../api/storage'

export function StorageCheckList({ result }: { result: StorageCheckResult }) {
  return (
    <div className="card storage-check" role="status">
      <h3 className="mt-0">{result.ok ? 'この場所に置けます' : 'この場所には置けません'}</h3>
      {result.path && <p className="mono text-sm">{result.path}</p>}
      <ul className="storage-check-list">
        {result.items.map((it) => (
          <li key={it.key}>
            <span className={`badge ${it.ok ? 'badge-green' : 'badge-red'}`}>{it.label}</span>{' '}
            <span>{it.message}</span>
          </li>
        ))}
      </ul>
      {result.need_bytes > 0 && (
        <p className="text-sm text-weak mb-0">必要な空き容量: {humanBytes(result.need_bytes)}</p>
      )}
    </div>
  )
}
