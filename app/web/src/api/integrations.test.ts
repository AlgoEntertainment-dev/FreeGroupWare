import { describe, expect, it } from 'vitest'
import {
  daysText, journalTodoText, minutesText, periodText, sendItemText, templateOriginText,
} from './integrations'
import type { JournalEntry, SendItem } from './integrations'

describe('画面の言葉', () => {
  it('分を「8時間30分」の形にする', () => {
    expect(minutesText(510)).toBe('8時間30分')
    expect(minutesText(480)).toBe('8時間')
    expect(minutesText(45)).toBe('45分')
    expect(minutesText(0)).toBe('0分')
    expect(minutesText(-90)).toBe('-1時間30分')
  })

  it('1000 = 1 日の日数を「1.5 日」にする', () => {
    expect(daysText(1500)).toBe('1.5 日')
    expect(daysText(0)).toBe('0.0 日')
  })

  it('対象年月を「2026年8月」にする', () => {
    expect(periodText('2026-08')).toBe('2026年8月')
    expect(periodText('')).toBe('')
  })

  it('ひな型の出どころを、正式かどうかが分かる言葉にする', () => {
    expect(templateOriginText({ official: true, preset_name: 'freee人事労務 勤怠サマリー', origin: 'preset' }))
      .toBe('freee人事労務 勤怠サマリー（公開されている仕様を確かめたひな型）')
    expect(templateOriginText({ official: false, preset_name: '', origin: 'header_import' }))
      .toBe('サンプル CSV の見出しから作ったひな型（会社独自）')
    expect(templateOriginText({ official: false, preset_name: '', origin: 'manual' }))
      .toBe('会社独自のひな型')
  })
})

describe('送信の 1 件の状態', () => {
  const base: SendItem = {
    id: 1, target_kind: 'employee', target_id: 1, label: '山田 太郎', status: 'pending',
    remote_id: '', http_status: 0, error_code: '', error_text: '', attempt: 0, sent_at: '',
    retryable: false, retry_after_seconds: 0,
  }

  it('受け付けられたら相手側の番号を出す', () => {
    expect(sendItemText({ ...base, status: 'ok', remote_id: '9001' }))
      .toBe('受け付けられました（相手側の番号 9001）')
  })

  it('送り直せる失敗は、置く時間を添える', () => {
    expect(sendItemText({
      ...base, status: 'failed', retryable: true, retry_after_seconds: 10, error_text: '混み合っています',
    })).toBe('失敗しました（混み合っています）。10 秒ほど置いてから送り直せます')
  })

  it('送り直せない失敗は、理由だけを出す', () => {
    expect(sendItemText({ ...base, status: 'failed', error_text: '項目が足りません' }))
      .toBe('失敗しました（項目が足りません）')
  })

  it('送らなかったものは理由を出す', () => {
    expect(sendItemText({ ...base, status: 'skipped', error_text: '締めていません' })).toBe('締めていません')
  })
})

describe('仕訳の候補が待っていること', () => {
  const base: JournalEntry = {
    id: 1, source_type: 'invoice', source_id: 1, source_no: 'INV-001', source_label: '請求書',
    link_key: 'invoice:1:main', kind: 'main', entry_date: '2026-09-10', customer_name: 'ABC商事',
    status: 'draft', status_label: '候補', total: 110000, memo: '', unmapped: false,
    remote_system: '', remote_id: '', remote_changed: false, remote_note: '',
    approved_at: '', approved_by: '', exported_at: '', cancelled_at: '', cancel_reason: '',
    version: 1, lines: [], balanced: true,
  }

  it('対応表が無いときは、まず対応表を促す', () => {
    expect(journalTodoText({ ...base, unmapped: true })).toBe('対応表で勘定科目と税区分を決めてください')
  })

  it('貸借が合わないときは、それを先に知らせる', () => {
    expect(journalTodoText({ ...base, balanced: false })).toBe('借方と貸方の合計が合いません')
  })

  it('相手側で変わっていたら、上書きせずに確かめてもらう', () => {
    expect(journalTodoText({ ...base, status: 'approved', remote_changed: true }))
      .toBe('相手側で変わっています。内容を確かめてください')
  })

  it('候補は承認を、承認済みは書き出しを促す', () => {
    expect(journalTodoText(base)).toBe('内容を確かめて承認してください')
    expect(journalTodoText({ ...base, status: 'approved' })).toBe('書き出し、または送信できます')
  })

  it('取り消した候補は、待っていることが無い', () => {
    expect(journalTodoText({ ...base, status: 'cancelled' })).toBe('取り消し済み')
  })
})
