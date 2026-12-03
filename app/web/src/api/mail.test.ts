import { describe, expect, it } from 'vitest'
import { ApiError } from './client'
import {
  bulkActionsFor, changedCount, folderFromPath, invalidRecipientIds, recipientSummary, sendBlockReason, uploadStatusLabel,
} from './mail'
import type { UploadItem } from './mail'

const upload = (status: UploadItem['status']): UploadItem => ({ key: status, name: `${status}.pdf`, size: 10, status })

describe('社内メールの画面の決まり', () => {
  it('添付の検査中は送れない。送れない宛先・宛先なし・件名なしも送れない', () => {
    const base = { uploads: [upload('accepted')], invalidCount: 0, recipientCount: 1, toAll: false, subject: '件名' }
    expect(sendBlockReason(base)).toBe('')
    expect(sendBlockReason({ ...base, uploads: [upload('accepted'), upload('scanning')] })).toContain('検査が終わるまで')
    expect(sendBlockReason({ ...base, invalidCount: 1 })).toContain('送れない宛先')
    expect(sendBlockReason({ ...base, recipientCount: 0 })).toContain('宛先を選んで')
    expect(sendBlockReason({ ...base, recipientCount: 0, toAll: true })).toBe('')
    expect(sendBlockReason({ ...base, subject: '  ' })).toContain('件名')
    // 受け付けなかった添付があっても、送ること自体は止めない（その添付は付かない）
    expect(sendBlockReason({ ...base, uploads: [upload('rejected')] })).toBe('')
  })

  it('添付の送信の状態の言葉', () => {
    expect(uploadStatusLabel('scanning')).toBe('検査中')
    expect(uploadStatusLabel('accepted')).toBe('受け付けた')
    expect(uploadStatusLabel('rejected')).toBe('受け付けませんでした')
  })

  it('宛先の欄: 全員宛ては人数だけ。3 人目からは「ほか N 人」', () => {
    expect(recipientSummary({ to_all: true, recipient_count: 42, recipient_names: [] })).toBe('全員（42 人）')
    expect(recipientSummary({ to_all: false, recipient_count: 2, recipient_names: ['山田', '佐藤'] })).toBe('山田・佐藤')
    expect(recipientSummary({ to_all: false, recipient_count: 5, recipient_names: ['山田', '佐藤'] })).toBe('山田・佐藤 ほか 3 人')
    expect(recipientSummary({ to_all: false, recipient_count: 0, recipient_names: [] })).toBe('（宛先なし）')
  })

  it('フォルダごとに、まとめてできる操作が決まっている', () => {
    expect(bulkActionsFor('inbox').map((a) => a.action)).toEqual(['read', 'unread', 'trash'])
    expect(bulkActionsFor('sent').map((a) => a.action)).toEqual(['trash'])
    expect(bulkActionsFor('trash').map((a) => a.action)).toEqual(['restore', 'purge'])
    expect(bulkActionsFor('trash').find((a) => a.action === 'purge')?.danger).toBe(true)
    expect(bulkActionsFor('drafts')).toEqual([])
  })

  it('全員宛ての人数が変わったときは、新しい人数を読む', () => {
    const err = new ApiError(409, 'recipient_count_changed', '変わりました', '', { count: '12' })
    expect(changedCount(err)).toBe(12)
    expect(changedCount(new ApiError(409, 'conflict', '', '', {}))).toBeNull()
    expect(changedCount(new Error('x'))).toBeNull()
  })

  it('送れない宛先の ID を読む', () => {
    const err = new ApiError(422, 'invalid_recipients', '送れない宛先', '', { recipient_ids: '3,5', recipients: 'A、B' })
    expect(invalidRecipientIds(err)).toEqual([3, 5])
    expect(invalidRecipientIds(new ApiError(422, 'validation_error', '', '', {}))).toEqual([])
  })

  it('画面の行き先からフォルダを決める', () => {
    expect(folderFromPath('/mail')).toBe('inbox')
    expect(folderFromPath('/mail/trash/')).toBe('trash')
    expect(folderFromPath('/mail/attachments')).toBe('attachments')
    expect(folderFromPath('/mail/nothing')).toBe('inbox')
  })
})
