/**
 * 「資料」（共有資料）と「リンク」の型と、画面の言葉・判定の関数。
 * リンクは 2026-09-17 から、資料とは別の独立した項目（上のメニューのヘルプの左）。
 *
 * - 業務の判定（見られるか・変えられるか）はサーバーが行う。ここにあるのは、画面の表示を作るための
 *   純粋な関数（同じ入力なら同じ結果になる。API を呼ばない）だけ
 * - リンクの URL は、サーバーでも確かめているが、画面の側でも押せる形に出す前にもう一度確かめる（二重の守り）
 */

/* ------------------------------------------------------------------ 共通 */

/** 部署の名前（部署名はだれでも見られる）。GET .../meta の departments。 */
export interface DepartmentRef {
  id: number
  name: string
  parent_id: number | null
}

/* ------------------------------------------------------------------ 共有資料 */

/** 登録できるファイルの形式。 */
export interface DocumentFormat {
  key: string
  label: string
  exts: string[]
  /** ブラウザの中で見られる形式（PDF・画像）。 */
  preview: boolean
}

export interface DocumentCategory {
  id: number
  name: string
  sort_order: number
  version: number
}

/** フォルダ 1 つ（サーバーは、見られるフォルダだけをこの形の一覧で返す）。 */
export interface DocumentFolder {
  id: number
  parent_id: number | null
  name: string
  department_id: number | null
  department_name: string
  sort_order: number
  version: number
  document_count: number
}

/** フォルダを親子の木にした形（DocumentFolder に children を足したもの）。 */
export interface FolderTreeNode extends DocumentFolder {
  children: FolderTreeNode[]
}

export interface DocumentsCan {
  create: boolean
  update: boolean
  replace: boolean
  folder: boolean
  delete: boolean
  restore: boolean
  manage_all: boolean
  target_all: boolean
  categories: boolean
}

/** GET /api/documents/meta の応答。 */
export interface DocumentsMeta {
  formats: DocumentFormat[]
  allowed_text: string
  max_bytes: number
  categories: DocumentCategory[]
  folders: DocumentFolder[]
  root_count: number
  departments: DepartmentRef[]
  selectable_department_ids: number[]
  can: DocumentsCan
}

export interface DocumentVersion {
  no: number
  original_name: string
  ext: string
  format: string
  format_label: string
  preview: boolean
  size_bytes: number
  sha256: string
  note: string
  restored_from: number | null
  created_at: string
  created_by_name: string
  /** いまの版か。 */
  current: boolean
}

export type DocumentStatus = 'published' | 'ai_draft'
export type DocumentOrigin = 'human' | 'ai'

/** 資料 1 件（一覧は versions を含まない。詳細（GET /api/documents/{id}）は versions つき）。 */
export interface DocumentItem {
  id: number
  folder_id: number | null
  folder_name: string
  category_id: number | null
  category_name: string
  title: string
  description: string
  target_all: boolean
  department_ids: number[]
  department_names: string[]
  tags: string[]
  current_version: number
  status: DocumentStatus
  origin: DocumentOrigin
  file_name: string
  ext: string
  format: string
  format_label: string
  preview: boolean
  size_bytes: number
  sha256: string
  created_at: string
  created_by_name: string
  updated_at: string
  updated_by_name: string
  version: number
  versions?: DocumentVersion[]
}

/* ---- 表示用の言葉・判定 ---- */

/** AI が作った下書きの資料か（「AI作成の下書き」の印を付ける）。 */
export function isAiDraft(status: string): boolean {
  return status === 'ai_draft'
}

/** 版の番号を「第 N 版」の形にする。 */
export function versionLabel(no: number): string {
  return `第 ${no} 版`
}

/** 対象部署の表示（全社か、部署名を「、」でつなげたもの）。リンクの対象部署にも使う。 */
export function departmentTargetText(targetAll: boolean, departmentNames: string[]): string {
  if (targetAll) return '全社'
  return departmentNames.length > 0 ? departmentNames.join('、') : '（対象部署なし）'
}

/**
 * 大きさを「1.2 MB」のように表示する（バイト → KB・MB。大きなファイルは GB も使う）。
 * 一覧・詳細・アップロードの案内で使う（既存の formatBytes と同じ考え方）。
 */
export function formatDocBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} バイト`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`
  return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} GB`
}

/** 登録できる形式・大きさの上限の案内文。追加のダイアログに出す。 */
export function uploadRulesText(allowedText: string, maxBytes: number): string {
  return `登録できる形式：${allowedText}／1 ファイルあたり ${formatDocBytes(maxBytes)} まで。実行ファイル・スクリプト・HTML・マクロ付き・古い Office の形式は登録できません。`
}

/** ダウンロードの URL（<a href download> か window.open で使う）。 */
export function documentDownloadUrl(id: number, versionNo: number): string {
  return `/api/documents/${id}/versions/${versionNo}/download`
}

/** プレビューの URL（PDF・画像だけ。preview が false の版には出さない）。 */
export function documentPreviewUrl(id: number, versionNo: number): string {
  return `/api/documents/${id}/versions/${versionNo}/preview`
}

/* ---- フォルダの木 ---- */

/** フォルダの一覧（parent_id を持つ平らな配列）から、親子の木を作る。 */
export function buildFolderTree(folders: DocumentFolder[]): FolderTreeNode[] {
  const nodes = new Map<number, FolderTreeNode>()
  for (const f of folders) nodes.set(f.id, { ...f, children: [] })
  const roots: FolderTreeNode[] = []
  for (const f of folders) {
    const node = nodes.get(f.id)
    if (!node) continue
    const parent = f.parent_id !== null ? nodes.get(f.parent_id) : undefined
    if (parent) {
      parent.children.push(node)
    } else {
      roots.push(node)
    }
  }
  return roots
}

/** 木を、選択肢（<select> など）に使う「深さつきの平らな並び」に戻す（先に親、その直後に子）。 */
export function flattenFolderTree(nodes: FolderTreeNode[], depth = 0): { folder: DocumentFolder; depth: number }[] {
  const out: { folder: DocumentFolder; depth: number }[] = []
  for (const n of nodes) {
    const { children, ...folder } = n
    out.push({ folder, depth })
    out.push(...flattenFolderTree(children, depth + 1))
  }
  return out
}

/**
 * 資料を読む範囲。
 *
 *   'root'   いちばん上のフォルダの中（**ふだんの出発点**）
 *   number   そのフォルダの中
 *   'all'    フォルダを問わず横断（**検索・部署・種類・タグで絞り込んでいるときだけ**使う。
 *            2026-09-17 に、いちばん最初の画面を平坦な一覧にしない決めになった）
 */
export type FolderSelection = 'all' | 'root' | number

/**
 * 選んでいる場所から、GET /api/documents に渡す絞り込み（folder_id・root）を作る。
 * root は、サーバーが文字列 "1" だけを見るため、真偽値ではなく '1' で返す（query() にそのまま渡せる）。
 */
export function folderListParams(selection: FolderSelection): { folder_id?: number; root?: '1' } {
  if (selection === 'root') return { root: '1' }
  if (selection === 'all') return {}
  return { folder_id: selection }
}

/**
 * フォルダの移動先を選ぶとき、そのフォルダ自身と、その配下のフォルダを候補から除く
 * （自分自身や中のフォルダへは移せない。サーバーでも確かめるが、選べなくしておく）。
 */
export function excludeSubtree(folders: DocumentFolder[], id: number): DocumentFolder[] {
  const excluded = new Set<number>([id])
  let changed = true
  while (changed) {
    changed = false
    for (const f of folders) {
      if (f.parent_id !== null && excluded.has(f.parent_id) && !excluded.has(f.id)) {
        excluded.add(f.id)
        changed = true
      }
    }
  }
  return folders.filter((f) => !excluded.has(f.id))
}

/** ブラウザの中で PDF として開ける形式か（画像はそのまま <img>、それ以外は新しいタブで開く）。 */
export function isPdfFormat(format: string): boolean {
  return format === 'pdf'
}

/** フォルダの選択肢の表示名（深さに応じて字下げし、部署のフォルダには部署名を添える）。 */
export function folderOptionLabel(folder: DocumentFolder, depth: number): string {
  const indent = '　'.repeat(depth)
  const dept = folder.department_name ? `（${folder.department_name}のフォルダ）` : ''
  return `${indent}${folder.name}${dept}`
}

/** <select> の選択肢（value はフォルダの id を文字にしたもの）。フォルダを選ばない選択肢は呼び出し側で足す。 */
export function folderSelectOptions(folders: DocumentFolder[]): { value: string; label: string }[] {
  return flattenFolderTree(buildFolderTree(folders)).map(({ folder, depth }) => ({
    value: String(folder.id),
    label: folderOptionLabel(folder, depth),
  }))
}

/** いま選んでいるフォルダから、いちばん上までの名前の並び（パンくず。例: ["営業部", "契約書"]）。 */
export function folderBreadcrumb(folders: DocumentFolder[], folderId: number): string[] {
  const byId = new Map(folders.map((f) => [f.id, f]))
  const out: string[] = []
  let cur = byId.get(folderId)
  let guard = 0
  while (cur && guard < 64) {
    out.unshift(cur.name)
    cur = cur.parent_id !== null ? byId.get(cur.parent_id) : undefined
    guard += 1
  }
  return out
}

/* ---- タグの入力 ---- */

/** カンマ区切りの入力を、前後の空白を除いたタグの配列にする。 */
export function parseTagInput(raw: string): string[] {
  return raw.split(/[,、]/).map((s) => s.trim()).filter((s) => s !== '')
}

/** いま選んでいるタグに、入力欄の内容を重ならないように足す。 */
export function addTags(existing: string[], raw: string): string[] {
  const next = [...existing]
  for (const t of parseTagInput(raw)) {
    if (!next.includes(t)) next.push(t)
  }
  return next
}

/* ------------------------------------------------------------------ リンク */

export interface LinkCategory {
  id: number
  name: string
  sort_order: number
  version: number
}

export interface LinksCan {
  manage: boolean
  manage_all: boolean
  target_all: boolean
}

/** GET /api/links/meta の応答。 */
export interface LinksMeta {
  categories: LinkCategory[]
  departments: DepartmentRef[]
  selectable_department_ids: number[]
  can: LinksCan
}

/** リンク 1 件。 */
export interface LinkItem {
  id: number
  category_id: number | null
  category_name: string
  title: string
  url: string
  description: string
  target_all: boolean
  department_ids: number[]
  department_names: string[]
  sort_order: number
  open_new_tab: boolean
  enabled: boolean
  /** 暗号化されない接続（http）。 */
  insecure: boolean
  version: number
  updated_at: string
}

export interface LinkInput {
  title: string
  url: string
  description: string
  category_id: number | null
  target_all: boolean
  department_ids: number[]
  sort_order: number
  open_new_tab: boolean
  enabled: boolean
  /** URL について確かめてほしいこと（http・秘密の情報らしい値）を確かめたうえで保存すること。 */
  acknowledge_warnings: boolean
  /** 変更のとき、画面が読んだときの版（新しく登録するときは 0 でよい）。 */
  version: number
}

/**
 * URL が https: か http: で始まる、押してよい形かを確かめる（サーバーでも確かめているが、画面の側でも
 * 二重に確かめてから押せる形（<a href>）で出す。それ以外は押せない文字のまま出す）。
 */
export function isSafeHttpUrl(url: string): boolean {
  const trimmed = url.trim()
  if (!/^https?:\/\//i.test(trimmed)) return false
  try {
    const u = new URL(trimmed)
    return u.protocol === 'https:' || u.protocol === 'http:'
  } catch {
    return false
  }
}

/** 押してよい URL ならそのまま、そうでなければ undefined（href を付けない＝押せない文字にする）。 */
export function safeLinkHref(url: string): string | undefined {
  return isSafeHttpUrl(url) ? url : undefined
}

/** 新しいタブで開くリンクの target（そうでなければ undefined）。rel="noopener noreferrer" はどちらでも必ず付ける。 */
export function linkTargetAttr(openNewTab: boolean): '_blank' | undefined {
  return openNewTab ? '_blank' : undefined
}

/** どのリンクを押しても付ける rel（新しいタブでなくても、必ず付ける）。 */
export const SAFE_LINK_REL = 'noopener noreferrer'

export interface LinkGroup {
  category_id: number | null
  category_name: string
  items: LinkItem[]
}

/**
 * リンクを分類ごとにまとめる（サーバーがすでに分類・表示順で並べて返すので、その順のまま最初に出てきた
 * 分類の順にグループを作る）。
 */
export function groupLinksByCategory(links: LinkItem[]): LinkGroup[] {
  const groups: LinkGroup[] = []
  const index = new Map<string, number>()
  for (const l of links) {
    const key = l.category_id === null ? '' : String(l.category_id)
    let i = index.get(key)
    if (i === undefined) {
      i = groups.length
      index.set(key, i)
      groups.push({ category_id: l.category_id, category_name: l.category_name || '分類なし', items: [] })
    }
    groups[i]?.items.push(l)
  }
  return groups
}
