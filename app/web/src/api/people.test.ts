import { describe, expect, it } from 'vitest'
import { leaveAdminAccess } from './people'

/** 役割の権限（migrations/0007 の既定の役割）から、session.can と同じ判定を作る。 */
const canOf = (...permissions: string[]) => (permission: string) => permissions.includes(permission)

describe('leaveAdminAccess（休暇の管理の画面で使える欄）', () => {
  it('管理者（付与の権限あり）は、付与の予定・付与・種類の変更・管理簿も使える', () => {
    expect(leaveAdminAccess(canOf('leave.request:create', 'leave.request:read', 'leave.grant:manage'))).toEqual({ view: true, manage: true })
  })

  it('承認者（部門長）は見る欄だけ。付与の予定は読まない（読むと 403 で「権限がありません」が出る）', () => {
    expect(leaveAdminAccess(canOf('leave.request:create', 'leave.request:read'))).toEqual({ view: true, manage: false })
  })

  it('休暇の権限が無い人は、どの欄も読まない', () => {
    expect(leaveAdminAccess(canOf('schedule.event:read', 'board.post:read'))).toEqual({ view: false, manage: false })
  })
})
