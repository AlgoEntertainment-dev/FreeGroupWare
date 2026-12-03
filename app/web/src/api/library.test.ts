import { describe, expect, it } from 'vitest'
import type { DocumentFolder, LinkItem } from './library'
import {
  addTags, buildFolderTree, departmentTargetText, documentDownloadUrl, documentPreviewUrl, excludeSubtree,
  flattenFolderTree, folderBreadcrumb, folderListParams, folderOptionLabel, folderSelectOptions, formatDocBytes,
  groupLinksByCategory, isAiDraft, isPdfFormat, isSafeHttpUrl, linkTargetAttr, parseTagInput, safeLinkHref,
  uploadRulesText, versionLabel,
} from './library'

function folder(over: Partial<DocumentFolder>): DocumentFolder {
  return {
    id: 1, parent_id: null, name: 'フォルダ', department_id: null, department_name: '',
    sort_order: 0, version: 1, document_count: 0, ...over,
  }
}

describe('資料の表示の言葉', () => {
  it('AI 作成の下書きの判定', () => {
    expect(isAiDraft('ai_draft')).toBe(true)
    expect(isAiDraft('published')).toBe(false)
  })

  it('版の番号の表示', () => {
    expect(versionLabel(1)).toBe('第 1 版')
    expect(versionLabel(3)).toBe('第 3 版')
  })

  it('対象部署の表示（全社／部署名の一覧／指定なし）', () => {
    expect(departmentTargetText(true, [])).toBe('全社')
    expect(departmentTargetText(false, ['営業部', '製造部'])).toBe('営業部、製造部')
    expect(departmentTargetText(false, [])).toBe('（対象部署なし）')
  })

  it('大きさの表示（バイト → KB・MB・GB）', () => {
    expect(formatDocBytes(500)).toBe('500 バイト')
    expect(formatDocBytes(2048)).toBe('2.0 KB')
    expect(formatDocBytes(5 * 1024 * 1024)).toBe('5.0 MB')
    expect(formatDocBytes(2 * 1024 * 1024 * 1024)).toBe('2.00 GB')
  })

  it('アップロードの案内文に、形式・上限・禁止の形式が入る', () => {
    const text = uploadRulesText('PDF・Excel（.xlsx）', 10 * 1024 * 1024)
    expect(text).toContain('PDF・Excel（.xlsx）')
    expect(text).toContain('10.0 MB')
    expect(text).toContain('マクロ付き')
  })

  it('ダウンロード・プレビューの URL', () => {
    expect(documentDownloadUrl(3, 2)).toBe('/api/documents/3/versions/2/download')
    expect(documentPreviewUrl(3, 2)).toBe('/api/documents/3/versions/2/preview')
  })
})

describe('フォルダの木', () => {
  const folders = [
    folder({ id: 1, name: '営業' }),
    folder({ id: 2, parent_id: 1, name: '契約書', department_id: 5, department_name: '営業部' }),
    folder({ id: 3, parent_id: 1, name: '見積書' }),
    folder({ id: 4, parent_id: 2, name: '2026年度' }),
    folder({ id: 9, name: '総務' }),
  ]

  it('parent_id から親子の並びを作る', () => {
    const tree = buildFolderTree(folders)
    expect(tree.map((n) => n.name)).toEqual(['営業', '総務'])
    const eigyo = tree[0]
    expect(eigyo?.children.map((n) => n.name)).toEqual(['契約書', '見積書'])
    expect(eigyo?.children[0]?.children.map((n) => n.name)).toEqual(['2026年度'])
  })

  it('見つからない親（見られないフォルダなど）は、いちばん上として扱う', () => {
    const tree = buildFolderTree([folder({ id: 7, parent_id: 999, name: '迷子' })])
    expect(tree.map((n) => n.name)).toEqual(['迷子'])
  })

  it('木を、深さつきの平らな並びに戻す（親のすぐあとに子が並ぶ）', () => {
    const flat = flattenFolderTree(buildFolderTree(folders))
    expect(flat.map((x) => `${x.depth}:${x.folder.name}`)).toEqual([
      '0:営業', '1:契約書', '2:2026年度', '1:見積書', '0:総務',
    ])
  })

  it('選択肢の表示名は、深さで字下げし、部署のフォルダには部署名を添える', () => {
    expect(folderOptionLabel(folder({ name: '契約書' }), 0)).toBe('契約書')
    expect(folderOptionLabel(folder({ name: '契約書', department_name: '営業部' }), 1)).toBe('　契約書（営業部のフォルダ）')
  })

  it('<select> の選択肢を、id を文字にした value で作る', () => {
    const options = folderSelectOptions(folders)
    expect(options[0]).toEqual({ value: '1', label: '営業' })
    expect(options.find((o) => o.value === '4')?.label).toBe('　　2026年度')
  })

  it('パンくず（いちばん上から選んだフォルダまで）', () => {
    expect(folderBreadcrumb(folders, 4)).toEqual(['営業', '契約書', '2026年度'])
    expect(folderBreadcrumb(folders, 1)).toEqual(['営業'])
    expect(folderBreadcrumb(folders, 999)).toEqual([])
  })

  it('一覧の絞り込み（すべて・フォルダに入れていない資料・そのフォルダの直下）', () => {
    expect(folderListParams('all')).toEqual({})
    expect(folderListParams('root')).toEqual({ root: '1' })
    expect(folderListParams(2)).toEqual({ folder_id: 2 })
  })

  it('移動先の候補から、自分自身と配下のフォルダを除く', () => {
    const remaining = excludeSubtree(folders, 2)
    expect(remaining.map((f) => f.id).sort()).toEqual([1, 3, 9])
  })
})

describe('形式の判定', () => {
  it('PDF はブラウザの中で開き、それ以外（画像）は <img> で見せる', () => {
    expect(isPdfFormat('pdf')).toBe(true)
    expect(isPdfFormat('png')).toBe(false)
  })
})

describe('タグの入力', () => {
  it('カンマ・読点で区切り、前後の空白を除く', () => {
    expect(parseTagInput(' 重要 , 見積, 、 契約 ')).toEqual(['重要', '見積', '契約'])
    expect(parseTagInput('')).toEqual([])
  })

  it('重ならないように足す', () => {
    expect(addTags(['重要'], '重要, 至急')).toEqual(['重要', '至急'])
    expect(addTags([], '  ')).toEqual([])
  })
})

describe('リンクの URL の二重の守り', () => {
  it('https・http だけを押せる形にする', () => {
    expect(isSafeHttpUrl('https://example.jp/')).toBe(true)
    expect(isSafeHttpUrl('http://example.jp/')).toBe(true)
    expect(isSafeHttpUrl('  https://example.jp/path?q=1  ')).toBe(true)
  })

  it('javascript:・data: など、それ以外は押せない形にする', () => {
    for (const url of ['javascript:alert(1)', 'data:text/html,x', 'file:///etc/passwd', '', '   ', 'ftp://example.jp/', 'example.jp']) {
      expect(isSafeHttpUrl(url)).toBe(false)
    }
  })

  it('安全でない URL には href を付けない（押せない文字のまま出す）', () => {
    expect(safeLinkHref('https://example.jp/')).toBe('https://example.jp/')
    expect(safeLinkHref('javascript:alert(1)')).toBeUndefined()
  })

  it('新しいタブで開くリンクだけ target="_blank" にする', () => {
    expect(linkTargetAttr(true)).toBe('_blank')
    expect(linkTargetAttr(false)).toBeUndefined()
  })
})

describe('リンクの分類ごとのまとめ', () => {
  function link(over: Partial<LinkItem>): LinkItem {
    return {
      id: 1, category_id: null, category_name: '', title: 'リンク', url: 'https://example.jp/', description: '',
      target_all: true, department_ids: [], department_names: [], sort_order: 0, open_new_tab: true, enabled: true,
      insecure: false, version: 1, updated_at: '', ...over,
    }
  }

  it('最初に出てきた分類の順にグループを作る', () => {
    const groups = groupLinksByCategory([
      link({ id: 1, category_id: 2, category_name: '社内システム' }),
      link({ id: 2, category_id: null, category_name: '' }),
      link({ id: 3, category_id: 1, category_name: '取引先' }),
      link({ id: 4, category_id: 2, category_name: '社内システム' }),
    ])
    expect(groups.map((g) => g.category_name)).toEqual(['社内システム', '分類なし', '取引先'])
    expect(groups[0]?.items.map((l) => l.id)).toEqual([1, 4])
    expect(groups[1]?.items.map((l) => l.id)).toEqual([2])
  })
})
