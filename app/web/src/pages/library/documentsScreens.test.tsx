import { describe, expect, it } from 'vitest'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import type { DocumentFolder, DocumentItem, DocumentsCan } from '../../api/library'
import { DocumentFolderTree } from './DocumentFolderTree'
import { FolderBreadcrumb, FolderContentsTable, FolderFormDialog } from './DocumentFolderBrowser'
import { folderMoveOptions, folderPath, folderRows } from './folderNav'

// 共有資料の「フォルダを開いていく」画面の見え方（部品を HTML にして確かめる。親機への要求はしない）。

const html = (el: ReactElement) => renderToStaticMarkup(el)
const noop = () => {}

function folder(over: Partial<DocumentFolder>): DocumentFolder {
  return {
    id: 1, parent_id: null, name: 'フォルダ', department_id: null, department_name: '',
    sort_order: 10, version: 1, document_count: 0, ...over,
  }
}

// 製品写真 → 2026年 → 春（3 階層）と、会社紹介資料（営業部のフォルダ）
const folders = [
  folder({ id: 1, name: '製品写真', sort_order: 10, document_count: 1 }),
  folder({ id: 2, parent_id: 1, name: '2026年', sort_order: 20, document_count: 2 }),
  folder({ id: 3, parent_id: 2, name: '春', sort_order: 30, document_count: 3 }),
  folder({ id: 4, name: '会社紹介資料', sort_order: 40, department_id: 7, department_name: '営業部' }),
]

function doc(over: Partial<DocumentItem>): DocumentItem {
  return {
    id: 100, folder_id: null, folder_name: '', category_id: null, category_name: '', title: '資料', description: '',
    target_all: true, department_ids: [], department_names: [], tags: [], current_version: 1, status: 'published',
    origin: 'human', file_name: '資料.pdf', ext: '.pdf', format: 'pdf', format_label: 'PDF', preview: true,
    size_bytes: 2048, sha256: 'x', created_at: '2026-09-01T00:00:00Z', created_by_name: '管理者',
    updated_at: '2026-09-10T01:00:00Z', updated_by_name: '管理者', version: 1, ...over,
  }
}

const can = (over: Partial<DocumentsCan> = {}): DocumentsCan => ({
  create: true, update: true, replace: true, folder: true, delete: true, restore: true,
  manage_all: true, target_all: true, categories: true, ...over,
})

const table = (rows: ReturnType<typeof folderRows>, documents: DocumentItem[], over: Partial<{ can: DocumentsCan; showLocation: boolean }> = {}) =>
  html(
    <FolderContentsTable
      rows={rows} documents={documents} can={over.can ?? can()} showLocation={over.showLocation}
      onOpenFolder={noop} onOpenDocument={noop} onRenameFolder={noop} onMoveFolder={noop} onDeleteFolder={noop}
    />,
  )

describe('フォルダの中の一覧', () => {
  it('いちばん上では、子フォルダを先に出し、その下にフォルダに入れていない資料を出す', () => {
    const out = table(folderRows(folders, 'root'), [doc({ id: 101, title: '会社案内' })])
    expect(out.indexOf('製品写真')).toBeGreaterThan(-1)
    expect(out.indexOf('製品写真')).toBeLessThan(out.indexOf('会社紹介資料'))
    expect(out.indexOf('会社紹介資料')).toBeLessThan(out.indexOf('会社案内'))
    // 孫（春）は、この階層には出さない
    expect(out).not.toContain('春')
    // フォルダの行には、中のフォルダと資料の数、部署のフォルダには部署名が付く
    expect(out).toContain('フォルダ 1 個・資料 1 件')
    expect(out).toContain('（営業部）')
  })

  it('フォルダの中では、その階層の子フォルダとその階層の資料だけを出す', () => {
    const out = table(folderRows(folders, 2), [doc({ id: 102, title: '春の新製品', folder_id: 2, folder_name: '2026年' })])
    expect(out).toContain('春')
    expect(out).toContain('春の新製品')
    expect(out).not.toContain('製品写真')
    expect(out).not.toContain('会社紹介資料')
  })

  it('フォルダを管理できる人には、名前の変更・移動・削除を出す', () => {
    const out = table(folderRows(folders, 'root'), [])
    for (const label of ['開く', '名前を変える', '移動する', '削除']) expect(out).toContain(label)
  })

  it('フォルダを管理できない人には、開くだけを出す', () => {
    const out = table(folderRows(folders, 'root'), [], { can: can({ folder: false }) })
    expect(out).toContain('開く')
    for (const label of ['名前を変える', '移動する']) expect(out).not.toContain(label)
  })

  it('資料の行には、版・形式・大きさ・ダウンロードを出す', () => {
    const out = table([], [doc({ id: 103, title: '就業規則', tags: ['規程'], category_name: '規程' })])
    expect(out).toContain('第 1 版')
    expect(out).toContain('2.0 KB')
    expect(out).toContain('/api/documents/103/versions/1/download')
    expect(out).toContain('規程')
  })

  it('横断して探しているときは、その資料がどのフォルダにあるかを添える', () => {
    const out = table([], [doc({ id: 104, title: '春の新製品', folder_id: 2, folder_name: '2026年' }),
      doc({ id: 105, title: '会社案内' })], { showLocation: true })
    expect(out).toContain('場所：2026年')
    expect(out).toContain('場所：いちばん上')
  })

  it('AI が作った下書きには印を付ける', () => {
    const out = table([], [doc({ id: 106, title: '下書き', status: 'ai_draft', origin: 'ai' })])
    expect(out).toContain('AI作成の下書き')
  })
})

describe('パンくずと戻る', () => {
  it('いちばん上では、戻るを出さない', () => {
    const out = html(<FolderBreadcrumb path={folderPath(folders, 'root')} onOpen={noop} />)
    expect(out).toContain('いちばん上')
    expect(out).not.toContain('← 戻る')
  })

  it('階層の中では、いちばん上からの道と戻るを出す（いまいる階層は押せない）', () => {
    const out = html(<FolderBreadcrumb path={folderPath(folders, 3)} onOpen={noop} />)
    expect(out).toContain('← 戻る')
    expect(out).toContain('いちばん上')
    expect(out.indexOf('製品写真')).toBeLessThan(out.indexOf('2026年'))
    expect(out.indexOf('2026年')).toBeLessThan(out.indexOf('春'))
    // 上の階層は押せる形（linklike）、いまいる階層は太字
    expect(out).toContain('>製品写真</button>')
    expect(out).toContain('<strong>春</strong>')
  })
})

describe('左のフォルダの木', () => {
  it('いちばん上と、見られるフォルダの木を出す（平坦な「すべての資料」は出さない）', () => {
    const out = html(<DocumentFolderTree folders={folders} rootCount={2} location={2} onOpen={noop} />)
    expect(out).toContain('いちばん上')
    expect(out).not.toContain('すべての資料')
    expect(out).not.toContain('フォルダに入れていない資料')
    for (const name of ['製品写真', '2026年', '春', '会社紹介資料']) expect(out).toContain(name)
    // いま開いている階層に印を付ける
    expect(out).toContain('folder-tree-row active')
  })

  it('フォルダが 1 つも無いときは、作り方を案内する', () => {
    const out = html(<DocumentFolderTree folders={[]} rootCount={0} location="root" onOpen={noop} />)
    expect(out).toContain('＋ フォルダを作る')
  })
})

describe('フォルダのダイアログ', () => {
  const departmentOptions = [{ value: '', label: '（全社共通のフォルダ）' }, { value: '7', label: '営業部' }]

  it('作るときは、いまの場所の中に作ることを示す', () => {
    const out = html(
      <FolderFormDialog
        mode="create" initial={{ name: '', parent_id: 1, department_id: null }}
        parentOptions={folderMoveOptions(folders, 0)} departmentOptions={departmentOptions}
        placeName="製品写真" busy={false} error={null} onSubmit={noop} onClose={noop}
      />,
    )
    expect(out).toContain('フォルダを作る')
    expect(out).toContain('「製品写真」の中に作ります。')
    expect(out).toContain('このフォルダを作る')
  })

  it('移動するときは、自分自身と自分の中のフォルダを選べない', () => {
    const out = html(
      <FolderFormDialog
        mode="move" initial={{ name: '製品写真', parent_id: null, department_id: null }}
        parentOptions={folderMoveOptions(folders, 1)} departmentOptions={departmentOptions}
        placeName="いちばん上" busy={false} error={null} onSubmit={noop} onClose={noop}
      />,
    )
    expect(out).toContain('フォルダを移動する')
    expect(out).toContain('自分自身と、自分の中のフォルダへは移せません。')
    expect(out).toContain('（いちばん上）')
    expect(out).toContain('会社紹介資料')
    expect(out).not.toContain('>2026年<')
    expect(out).not.toContain('>春<')
  })

  it('名前を変えるときの見出しとボタン', () => {
    const out = html(
      <FolderFormDialog
        mode="rename" initial={{ name: '製品写真', parent_id: null, department_id: null }}
        parentOptions={folderMoveOptions(folders, 1)} departmentOptions={departmentOptions}
        placeName="いちばん上" busy={false} error={null} onSubmit={noop} onClose={noop}
      />,
    )
    expect(out).toContain('フォルダの名前を変える')
    expect(out).toContain('この名前に変える')
    expect(out).toContain('value="製品写真"')
  })
})
