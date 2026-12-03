/**
 * 共有資料の、フォルダを開いていく一覧の部品（パンくず・フォルダと資料の行・フォルダのダイアログ）。
 *
 * - ここにあるのは見た目だけの部品です（親機への要求はしません）。要求と削除の確かめは DocumentsPage.tsx が持ちます
 * - 一覧は、いまの階層の子フォルダを先に出し、その下に、この階層に入っている資料を出します
 * - フォルダの追加・名前の変更・移動・削除は、documents.folder:manage の権限がある人にだけ出します
 *   （実際に何ができるかは、サーバーが本当の判定をします）
 */
import { useState } from 'react'
import type { DocumentFolder, DocumentItem, DocumentsCan } from '../../api/library'
import {
  departmentTargetText, documentDownloadUrl, formatDocBytes, isAiDraft, versionLabel,
} from '../../api/library'
import { Badge, ErrorBox, SelectField, TextField, fieldError, formatDateTime } from '../../components/ui'
import { SaveButton } from '../../components/form'
import type { FolderLocation, FolderRow } from './folderNav'

/** パンくず（いちばん上 ＞ 製品写真 ＞ 2026年）と「戻る」。各段を押すと、その階層へ移ります。 */
export function FolderBreadcrumb({ path, onOpen }: {
  path: DocumentFolder[]
  onOpen: (location: FolderLocation) => void
}) {
  const parent: FolderLocation = path.length >= 2 ? (path[path.length - 2]?.id ?? 'root') : 'root'
  return (
    <nav className="doclib-crumb" aria-label="いまの場所">
      {path.length > 0 && (
        <button type="button" className="btn btn-sm" onClick={() => onOpen(parent)}>← 戻る</button>
      )}
      <span style={{ marginLeft: path.length > 0 ? 8 : 0 }}>いまの場所：</span>
      {path.length === 0 ? (
        <strong>いちばん上</strong>
      ) : (
        <button type="button" className="linklike" onClick={() => onOpen('root')}>いちばん上</button>
      )}
      {path.map((f, i) => (
        <span key={f.id}>
          {' ＞ '}
          {i === path.length - 1 ? (
            <strong>{f.name}</strong>
          ) : (
            <button type="button" className="linklike" onClick={() => onOpen(f.id)}>{f.name}</button>
          )}
        </span>
      ))}
    </nav>
  )
}

interface ContentsProps {
  /** いまの階層の子フォルダ（先に出す）。横断して探しているときは空にします。 */
  rows: FolderRow[]
  /** いまの階層に入っている資料（横断して探しているときは、見つかった資料）。 */
  documents: DocumentItem[]
  can: DocumentsCan
  /** 横断して探しているときに、その資料がどのフォルダにあるかを添えます。 */
  showLocation?: boolean
  onOpenFolder: (id: number) => void
  onOpenDocument: (id: number) => void
  onRenameFolder: (folder: DocumentFolder) => void
  onMoveFolder: (folder: DocumentFolder) => void
  onDeleteFolder: (folder: DocumentFolder) => void
}

/** フォルダの行（先）と資料の行（あと）を、1 つの表に並べます。 */
export function FolderContentsTable({
  rows, documents, can, showLocation, onOpenFolder, onOpenDocument, onRenameFolder, onMoveFolder, onDeleteFolder,
}: ContentsProps) {
  return (
    <div className="table-wrap">
      <table className="data">
        <thead>
          <tr>
            <th>名前</th><th>種類</th><th>対象部署</th><th>タグ</th><th>版</th>
            <th>形式</th><th className="num">大きさ</th><th>更新者</th><th>更新日時</th><th></th>
          </tr>
        </thead>
        <tbody>
          {rows.map(({ folder, folders, documents: docCount }) => (
            <tr key={`folder-${folder.id}`}>
              <td>
                <button type="button" className="linklike" onClick={() => onOpenFolder(folder.id)}>
                  <span aria-hidden="true">📁</span> {folder.name}
                </button>
                {folder.department_name && <span className="folder-tree-dept">（{folder.department_name}）</span>}
              </td>
              <td colSpan={8} className="text-weak">
                フォルダ {folders} 個・資料 {docCount} 件
              </td>
              <td className="actions">
                <button type="button" className="btn btn-sm" onClick={() => onOpenFolder(folder.id)}>開く</button>
                {can.folder && (
                  <>
                    {' '}
                    <button type="button" className="btn btn-sm" onClick={() => onRenameFolder(folder)}>名前を変える</button>
                    {' '}
                    <button type="button" className="btn btn-sm" onClick={() => onMoveFolder(folder)}>移動する</button>
                    {' '}
                    <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => onDeleteFolder(folder)}>削除</button>
                  </>
                )}
              </td>
            </tr>
          ))}
          {documents.map((d) => (
            <tr key={`document-${d.id}`}>
              <td>
                <span aria-hidden="true">📄</span>{' '}
                <button type="button" className="linklike" onClick={() => onOpenDocument(d.id)}>{d.title}</button>
                {isAiDraft(d.status) && <> <Badge tone="orange">AI作成の下書き</Badge></>}
                {showLocation && (
                  <div className="text-sm text-weak">場所：{d.folder_name || 'いちばん上'}</div>
                )}
              </td>
              <td>{d.category_name || '－'}</td>
              <td>{departmentTargetText(d.target_all, d.department_names)}</td>
              <td>{d.tags.join('、') || '－'}</td>
              <td className="nowrap">{versionLabel(d.current_version)}</td>
              <td>{d.format_label}</td>
              <td className="num">{formatDocBytes(d.size_bytes)}</td>
              <td>{d.updated_by_name}</td>
              <td className="nowrap">{formatDateTime(d.updated_at)}</td>
              <td className="actions">
                <a className="btn btn-sm" href={documentDownloadUrl(d.id, d.current_version)}>ダウンロード</a>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/** フォルダのダイアログで入れる内容。 */
export interface FolderFormValue {
  name: string
  parent_id: number | null
  department_id: number | null
}

/** フォルダを作る・名前を変える・移動するのダイアログ（どれも同じ入れ物で、見出しと説明だけを変えます）。 */
export function FolderFormDialog({ mode, initial, parentOptions, departmentOptions, placeName, busy, error, onSubmit, onClose }: {
  mode: 'create' | 'rename' | 'move'
  initial: FolderFormValue
  parentOptions: { value: string; label: string }[]
  departmentOptions: { value: string; label: string }[]
  /** 作るときの「いまの場所」の名前（案内の文に使います）。 */
  placeName: string
  busy: boolean
  error: unknown
  onSubmit: (value: FolderFormValue) => void
  onClose: () => void
}) {
  const [value, setValue] = useState<FolderFormValue>(initial)
  const title = mode === 'create' ? 'フォルダを作る' : mode === 'rename' ? 'フォルダの名前を変える' : 'フォルダを移動する'
  const submitLabel = mode === 'create' ? 'このフォルダを作る' : mode === 'rename' ? 'この名前に変える' : 'ここへ移動する'
  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {mode === 'create' && <p className="text-sm text-weak">「{placeName}」の中に作ります。</p>}
        <ErrorBox error={error} />
        <form onSubmit={(e) => { e.preventDefault(); onSubmit(value) }}>
          <TextField
            label="フォルダ名" required value={value.name}
            onChange={(v) => setValue({ ...value, name: v })}
            error={fieldError(error, 'name')}
          />
          <SelectField
            label="上のフォルダ"
            value={value.parent_id ? String(value.parent_id) : ''}
            onChange={(v) => setValue({ ...value, parent_id: v ? Number(v) : null })}
            options={parentOptions}
            hint={mode === 'move' ? '自分自身と、自分の中のフォルダへは移せません。' : undefined}
            error={fieldError(error, 'parent_id')}
          />
          <SelectField
            label="見られる部署"
            value={value.department_id ? String(value.department_id) : ''}
            onChange={(v) => setValue({ ...value, department_id: v ? Number(v) : null })}
            options={departmentOptions.length > 0 ? departmentOptions : [{ value: '', label: '（選べる部署がありません）' }]}
            hint="部署を選ぶと、その部署の人だけが見られるフォルダになります。「全社共通」は、だれでも見られます。"
            error={fieldError(error, 'department_id')}
          />
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>キャンセル</button>
            <SaveButton busy={busy}>{submitLabel}</SaveButton>
          </div>
        </form>
      </div>
    </div>
  )
}
