import { describe, expect, it } from 'vitest'
import type { DepartmentOptions } from '../api/sales'
import {
  departmentChoiceValue, departmentChoices, departmentFilterChoices, deptText, parseDepartmentChoice, withDepartment,
} from './sales'

const opts: DepartmentOptions = {
  items: [{ id: 3, name: '営業部' }, { id: 5, name: '工事部' }],
  allow_shared: true, default_id: 3, scope: 'department', scope_label: '自部署',
}

describe('担当部署（自社）', () => {
  it('部署の名前が空なら「全社共通」と表示する', () => {
    expect(deptText('営業部')).toBe('営業部')
    expect(deptText('')).toBe('全社共通')
  })

  it('選択肢の値と担当部署の値を対応づける（shared は全社共通＝null、auto と空は選んでいない）', () => {
    expect(parseDepartmentChoice('shared')).toBeNull()
    expect(parseDepartmentChoice('5')).toBe(5)
    expect(parseDepartmentChoice('auto')).toBeUndefined()
    expect(parseDepartmentChoice('')).toBeUndefined()
    expect(departmentChoiceValue(null, false)).toBe('shared')
    expect(departmentChoiceValue(5, false)).toBe('5')
    expect(departmentChoiceValue(undefined, true)).toBe('auto')
    expect(departmentChoiceValue(undefined, false)).toBe('')
  })

  it('「自動」→ 全社共通 → 部署の順に並べ、選べない部署でもいまの値なら残す', () => {
    expect(departmentChoices(opts, undefined, { autoLabel: '自動' }).map((o) => o.value)).toEqual(['auto', 'shared', '3', '5'])
    expect(departmentChoices(opts, undefined).map((o) => o.value)).toEqual(['', 'shared', '3', '5'])
    expect(departmentChoices(opts, 9, { currentName: '経理部' }).map((o) => o.label)).toEqual([
      '全社共通（どの部署の人も見られます）', '営業部', '工事部', '経理部（いまの担当部署）',
    ])
    expect(departmentChoices({ ...opts, allow_shared: false }, null).map((o) => o.value)).toEqual(['shared', '3', '5'])
  })

  it('担当部署を送るのは、選んだとき・直す前から変えたときだけ', () => {
    expect(withDepartment({ name: 'A' }, undefined)).toEqual({ name: 'A' })
    expect(withDepartment({ name: 'A' }, null)).toEqual({ name: 'A', department_id: null })
    expect(withDepartment({ name: 'A' }, 3, 3)).toEqual({ name: 'A' })
    expect(withDepartment({ name: 'A' }, 5, 3)).toEqual({ name: 'A', department_id: 5 })
    expect(withDepartment({ name: 'A' }, null, 3)).toEqual({ name: 'A', department_id: null })
  })

  it('一覧の絞り込みは「すべて」「全社共通だけ」「各部署」の順（選べない部署で絞り込み中でも残す）', () => {
    expect(departmentFilterChoices(opts, '').map((o) => o.value)).toEqual(['', 'shared', '3', '5'])
    expect(departmentFilterChoices(opts, '9').map((o) => o.value)).toEqual(['', 'shared', '3', '5', '9'])
  })
})
