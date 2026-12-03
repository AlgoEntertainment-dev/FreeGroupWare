import { describe, expect, it } from 'vitest'
import type { DocumentFolder } from '../../api/library'
import {
  childFolders, folderMoveOptions, folderParam, folderPath, folderRows, hasFilters, isSelfOrInside,
  locationName, nextSortOrder, parentLocation, parseFolderParam, resolveLocation,
} from './folderNav'

function folder(over: Partial<DocumentFolder>): DocumentFolder {
  return {
    id: 1, parent_id: null, name: 'フォルダ', department_id: null, department_name: '',
    sort_order: 10, version: 1, document_count: 0, ...over,
  }
}

// 製品写真 → 2026年 → 春（3 階層）と、会社紹介資料（いちばん上）
const folders = [
  folder({ id: 1, name: '製品写真', sort_order: 10, document_count: 1 }),
  folder({ id: 2, parent_id: 1, name: '2026年', sort_order: 20, document_count: 2 }),
  folder({ id: 3, parent_id: 2, name: '春', sort_order: 30, document_count: 3 }),
  folder({ id: 4, name: '会社紹介資料', sort_order: 40, department_id: 7, department_name: '営業部' }),
]

describe('いま開いている場所', () => {
  it('URL の folder の値（空・root・数でないもの・0 以下は、いちばん上）', () => {
    expect(parseFolderParam('')).toBe('root')
    expect(parseFolderParam('root')).toBe('root')
    expect(parseFolderParam('all')).toBe('root')
    expect(parseFolderParam('0')).toBe('root')
    expect(parseFolderParam('-3')).toBe('root')
    expect(parseFolderParam('1.5')).toBe('root')
    expect(parseFolderParam('2')).toBe(2)
  })

  it('場所を URL の値にする（いちばん上は付けない）', () => {
    expect(folderParam('root')).toBeUndefined()
    expect(folderParam(3)).toBe('3')
  })

  it('消された・見られなくなったフォルダを開いていたら、いちばん上に戻す', () => {
    expect(resolveLocation(folders, 3)).toBe(3)
    expect(resolveLocation(folders, 99)).toBe('root')
    expect(resolveLocation([], 1)).toBe('root')
    expect(resolveLocation(folders, 'root')).toBe('root')
  })

  it('いまの場所の名前', () => {
    expect(locationName(folders, 'root')).toBe('いちばん上')
    expect(locationName(folders, 2)).toBe('2026年')
  })
})

describe('階層の中身', () => {
  it('いちばん上の直下は、親のないフォルダだけ', () => {
    expect(childFolders(folders, 'root').map((f) => f.name)).toEqual(['製品写真', '会社紹介資料'])
  })

  it('フォルダの直下は、その子だけ（孫は出さない）', () => {
    expect(childFolders(folders, 1).map((f) => f.name)).toEqual(['2026年'])
    expect(childFolders(folders, 2).map((f) => f.name)).toEqual(['春'])
    expect(childFolders(folders, 3)).toEqual([])
  })

  it('フォルダの行には、中のフォルダの数と資料の数が付く', () => {
    expect(folderRows(folders, 'root')).toEqual([
      { folder: folders[0], folders: 1, documents: 1 },
      { folder: folders[3], folders: 0, documents: 0 },
    ])
    expect(folderRows(folders, 1)).toEqual([{ folder: folders[1], folders: 1, documents: 2 }])
  })

  it('横断して探していないときは、フォルダの行を出す（絞り込みの判定）', () => {
    expect(hasFilters({ q: '', departmentID: '', categoryID: '', tag: '' })).toBe(false)
    expect(hasFilters({ q: '規程', departmentID: '', categoryID: '', tag: '' })).toBe(true)
    expect(hasFilters({ q: '', departmentID: '7', categoryID: '', tag: '' })).toBe(true)
    expect(hasFilters({ q: '', departmentID: '', categoryID: '2', tag: '' })).toBe(true)
    expect(hasFilters({ q: '', departmentID: '', categoryID: '', tag: '見積' })).toBe(true)
  })

  it('新しいフォルダは、同じ場所のいちばん後ろに置く', () => {
    expect(nextSortOrder(folders, 'root')).toBe(50)
    expect(nextSortOrder(folders, 1)).toBe(30)
    expect(nextSortOrder(folders, 3)).toBe(10)
  })
})

describe('パンくずと戻る', () => {
  it('いちばん上からその階層までの道', () => {
    expect(folderPath(folders, 'root')).toEqual([])
    expect(folderPath(folders, 3).map((f) => f.name)).toEqual(['製品写真', '2026年', '春'])
    expect(folderPath(folders, 1).map((f) => f.name)).toEqual(['製品写真'])
  })

  it('親子が輪になっていても止まる', () => {
    const looped = [folder({ id: 1, parent_id: 2 }), folder({ id: 2, parent_id: 1 })]
    expect(folderPath(looped, 1).length).toBe(64)
  })

  it('戻るは 1 つ上（いちばん上の直下からは、いちばん上）', () => {
    expect(parentLocation(folders, 3)).toBe(2)
    expect(parentLocation(folders, 2)).toBe(1)
    expect(parentLocation(folders, 1)).toBe('root')
    expect(parentLocation(folders, 'root')).toBe('root')
  })
})

describe('移動の決まり', () => {
  it('自分自身と自分の中のフォルダは、上のフォルダにできない', () => {
    expect(isSelfOrInside(folders, 1, 1)).toBe(true)
    expect(isSelfOrInside(folders, 1, 2)).toBe(true)
    expect(isSelfOrInside(folders, 1, 3)).toBe(true)
    expect(isSelfOrInside(folders, 1, 4)).toBe(false)
    expect(isSelfOrInside(folders, 3, 1)).toBe(false)
    expect(isSelfOrInside(folders, 1, null)).toBe(false)
  })

  it('親子が輪になっているときは、移せないものとして扱う', () => {
    const looped = [folder({ id: 1, parent_id: 2 }), folder({ id: 2, parent_id: 1 })]
    expect(isSelfOrInside(looped, 9, 1)).toBe(true)
  })

  it('移動先の選択肢から、自分自身と自分の中のフォルダを除く', () => {
    const labels = folderMoveOptions(folders, 1).map((o) => o.label.trim())
    expect(labels[0]).toBe('（いちばん上）')
    expect(labels).not.toContain('製品写真')
    expect(labels).not.toContain('2026年')
    expect(labels).not.toContain('春')
    expect(labels).toContain('会社紹介資料（営業部のフォルダ）')
  })

  it('作るときは、どのフォルダでも上に選べる', () => {
    const labels = folderMoveOptions(folders, 0).map((o) => o.label.trim())
    expect(labels).toEqual(['（いちばん上）', '製品写真', '2026年', '春', '会社紹介資料（営業部のフォルダ）'])
  })
})
