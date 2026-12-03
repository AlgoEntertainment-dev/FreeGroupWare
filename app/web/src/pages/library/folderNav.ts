/**
 * 共有資料の「フォルダを開いていく」画面のための関数。
 *
 * - ここにあるのは、画面の表示を作るための純粋な関数（同じ入力なら同じ結果になる。親機を呼ばない）だけ
 * - 見られるフォルダの一覧はサーバーが決める（GET /api/documents/meta の folders）。ここでは、その平らな一覧から
 *   いまの階層の中身・パンくず・移動先の選択肢を作る
 * - 自分自身や自分の中のフォルダへは移せないことは、サーバーでも確かめる（画面では選べなくしておく。二重の守り）
 */
import type { DocumentFolder } from '../../api/library'
import { excludeSubtree, folderSelectOptions } from '../../api/library'

/** いま開いている場所（'root' はいちばん上、数値はそのフォルダの中）。 */
export type FolderLocation = 'root' | number

/** URL の folder の値を、いま開いている場所にする（空・'root'・数でないものは、いちばん上）。 */
export function parseFolderParam(raw: string): FolderLocation {
  const n = Number(raw)
  if (raw === '' || !Number.isInteger(n) || n <= 0) return 'root'
  return n
}

/** いま開いている場所を、URL の folder の値にする（いちばん上のときは付けない）。 */
export function folderParam(location: FolderLocation): string | undefined {
  return location === 'root' ? undefined : String(location)
}

/**
 * いま開いている場所を、見られるフォルダの一覧に照らして決め直す。
 * 消された・見られなくなったフォルダを開いていたときは、いちばん上に戻す。
 */
export function resolveLocation(folders: DocumentFolder[], location: FolderLocation): FolderLocation {
  if (location === 'root') return 'root'
  return folders.some((f) => f.id === location) ? location : 'root'
}

/** その場所の直下のフォルダ（サーバーが返した並びのまま）。 */
export function childFolders(folders: DocumentFolder[], location: FolderLocation): DocumentFolder[] {
  const parent = location === 'root' ? null : location
  return folders.filter((f) => (f.parent_id ?? null) === parent)
}

/** いちばん上から、いま開いているフォルダまでの道（パンくず。いちばん上では空）。 */
export function folderPath(folders: DocumentFolder[], location: FolderLocation): DocumentFolder[] {
  if (location === 'root') return []
  const byID = new Map(folders.map((f) => [f.id, f]))
  const out: DocumentFolder[] = []
  let cur = byID.get(location)
  let guard = 0
  while (cur && guard < 64) {
    out.unshift(cur)
    cur = cur.parent_id !== null ? byID.get(cur.parent_id) : undefined
    guard += 1
  }
  return out
}

/** 「戻る」で行く場所（1 つ上のフォルダ。いちばん上ではそのまま）。 */
export function parentLocation(folders: DocumentFolder[], location: FolderLocation): FolderLocation {
  const path = folderPath(folders, location)
  if (path.length <= 1) return 'root'
  return path[path.length - 2]?.id ?? 'root'
}

/** 一覧に出すフォルダの行（中に入っているフォルダと資料の数つき）。 */
export interface FolderRow {
  folder: DocumentFolder
  /** 直下のフォルダの数 */
  folders: number
  /** 直下に入っている、見られる資料の数 */
  documents: number
}

/** いまの階層に出すフォルダの行（フォルダを先に出し、その下に資料を出す）。 */
export function folderRows(folders: DocumentFolder[], location: FolderLocation): FolderRow[] {
  return childFolders(folders, location).map((folder) => ({
    folder,
    folders: childFolders(folders, folder.id).length,
    documents: folder.document_count,
  }))
}

/**
 * そのフォルダ自身か、その中のフォルダか（自分自身・自分の中のフォルダへは移せない）。
 * 親をたどれないほど深い・親子が輪になっているときは、移せないものとして扱う（サーバーと同じ）。
 */
export function isSelfOrInside(folders: DocumentFolder[], selfID: number, candidateID: number | null): boolean {
  if (candidateID === null) return false
  const byID = new Map(folders.map((f) => [f.id, f]))
  let id: number = candidateID
  for (let depth = 0; depth < 64; depth += 1) {
    if (id === selfID) return true
    const f = byID.get(id)
    if (!f || f.parent_id === null) return false
    id = f.parent_id
  }
  return true
}

/** 「移動する」で選べる上のフォルダ（自分自身と、自分の中のフォルダは選べない）。 */
export function folderMoveOptions(folders: DocumentFolder[], selfID: number): { value: string; label: string }[] {
  const choices = selfID ? excludeSubtree(folders, selfID) : folders
  return [{ value: '', label: '（いちばん上）' }, ...folderSelectOptions(choices)]
}

/** 一覧の絞り込み（探す言葉・部署・種類・タグ）。 */
export interface DocumentFilters {
  q: string
  departmentID: string
  categoryID: string
  tag: string
}

/** 絞り込みを使っているか。使っているときだけ、フォルダを横断して探す（ふだんはフォルダの中だけを出す）。 */
export function hasFilters(f: DocumentFilters): boolean {
  return f.q !== '' || f.departmentID !== '' || f.categoryID !== '' || f.tag !== ''
}

/** 新しく作るフォルダの並び順（同じ場所のいちばん後ろに置く）。 */
export function nextSortOrder(folders: DocumentFolder[], location: FolderLocation): number {
  return childFolders(folders, location).reduce((max, f) => Math.max(max, f.sort_order), 0) + 10
}

/** いまの場所の名前（いちばん上か、フォルダ名）。案内の文に使う。 */
export function locationName(folders: DocumentFolder[], location: FolderLocation): string {
  const path = folderPath(folders, location)
  return path.length === 0 ? 'いちばん上' : (path[path.length - 1]?.name ?? 'いちばん上')
}
