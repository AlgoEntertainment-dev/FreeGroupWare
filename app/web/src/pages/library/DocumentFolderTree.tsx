/**
 * 共有資料の左側のフォルダの木（場所を選ぶだけの部品。親機への要求はしません）。
 *
 * - いちばん上に「いちばん上」を置き、その下に、見られるフォルダの木を並べます
 * - 押すと、そのフォルダの中へ入ります（一覧の側でも、フォルダの行を押すと中へ入れます）
 * - フォルダの追加・名前の変更・移動・削除は、一覧の側（DocumentFolderBrowser.tsx）で行います
 */
import type { DocumentFolder, FolderTreeNode } from '../../api/library'
import { buildFolderTree } from '../../api/library'
import type { FolderLocation } from './folderNav'

interface Props {
  folders: DocumentFolder[]
  /** フォルダに入れていない（いちばん上の）資料の数。 */
  rootCount: number
  location: FolderLocation
  onOpen: (location: FolderLocation) => void
}

export function DocumentFolderTree({ folders, rootCount, location, onOpen }: Props) {
  const tree = buildFolderTree(folders)
  return (
    <nav className="card" aria-label="フォルダ">
      <h2 className="mt-0">フォルダ</h2>
      <ul className="folder-tree">
        <li>
          <button type="button" className={`folder-tree-row${location === 'root' ? ' active' : ''}`} onClick={() => onOpen('root')}>
            <span aria-hidden="true">🗂️</span>
            <span>いちばん上</span>
            <span className="folder-tree-count">{rootCount}</span>
          </button>
        </li>
        {tree.map((n) => (
          <FolderNodeRow key={n.id} node={n} depth={0} location={location} onOpen={onOpen} />
        ))}
      </ul>
      {tree.length === 0 && (
        <p className="text-sm text-weak">まだフォルダがありません。一覧の「＋ フォルダを作る」から作れます。</p>
      )}
    </nav>
  )
}

function FolderNodeRow({ node, depth, location, onOpen }: {
  node: FolderTreeNode
  depth: number
  location: FolderLocation
  onOpen: (location: FolderLocation) => void
}) {
  return (
    <li>
      <button
        type="button"
        className={`folder-tree-row${location === node.id ? ' active' : ''}`}
        style={{ paddingLeft: 8 + depth * 16 }}
        onClick={() => onOpen(node.id)}
      >
        <span aria-hidden="true">📁</span>
        <span>{node.name}</span>
        {node.department_name && <span className="folder-tree-dept">（{node.department_name}）</span>}
        <span className="folder-tree-count">{node.document_count}</span>
      </button>
      {node.children.length > 0 && (
        <ul>
          {node.children.map((c) => (
            <FolderNodeRow key={c.id} node={c} depth={depth + 1} location={location} onOpen={onOpen} />
          ))}
        </ul>
      )}
    </li>
  )
}
