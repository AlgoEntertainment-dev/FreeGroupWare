import { describe, expect, it } from 'vitest'
import {
  CERT_WARNING_NOTICE, excludedNamesNotice, formatFingerprint, installSteps, REGENERATE_CONFIRM_MESSAGE,
  statusText,
} from './lanHttps'
import type { LanHttpsView } from './lanHttps'

const view = (over: Partial<LanHttpsView> = {}): LanHttpsView => ({
  available: true,
  enabled: false,
  saved: '',
  expose_lan: false,
  active: false,
  restart_required: false,
  port: 8765,
  local_url: 'http://localhost:8765',
  hsts: false,
  https_urls: [],
  ...over,
})

describe('statusText', () => {
  it('いま社内 LAN の待ち受けが HTTPS のとき', () => {
    expect(statusText(view({ active: true, enabled: true, expose_lan: true })))
      .toBe('社内 LAN からの通信を HTTPS で暗号化しています。')
  })

  it('使うと決めているが、社内 LAN へまだ公開していないとき', () => {
    const t = statusText(view({ enabled: true, expose_lan: false }))
    expect(t).toContain('使うと決めています')
    expect(t).toContain('社内 LAN へ公開したときに効きます')
  })

  it('保存したが、起動し直すまでは効かないとき', () => {
    const t = statusText(view({ enabled: false, restart_required: true }))
    expect(t).toContain('保存しました')
    expect(t).toContain('起動し直すと効きます')
  })

  it('使っていないとき（既定）', () => {
    const t = statusText(view({}))
    expect(t).toContain('使っていません')
    expect(t).toContain('HTTP')
  })

  it('restart_required より active・enabled+!expose_lan を優先する', () => {
    // active のときは restart_required が立っていても、暗号化している文を出す
    expect(statusText(view({ active: true, enabled: true, expose_lan: true, restart_required: true })))
      .toBe('社内 LAN からの通信を HTTPS で暗号化しています。')
    // 使うと決めているだけのときも、restart_required より優先する
    expect(statusText(view({ enabled: true, expose_lan: false, restart_required: true })))
      .toContain('使うと決めています')
  })
})

describe('formatFingerprint', () => {
  it('SHA-256（32 バイト）を 4 組ずつ空白で区切る', () => {
    const bytes = Array.from({ length: 32 }, (_, i) => i.toString(16).padStart(2, '0').toUpperCase())
    const fp = bytes.join(':')
    const out = formatFingerprint(fp)
    const groups = out.split(' ')
    expect(groups).toHaveLength(8)
    expect(groups[0]).toBe('00:01:02:03')
    expect(groups[1]).toBe('04:05:06:07')
    expect(groups[7]).toBe('1C:1D:1E:1F')
    // 元の文字が失われていない（区切り方を変えただけ）
    expect(out.replace(/ /g, ':')).toBe(fp)
  })

  it('4 の倍数でない個数でも崩れない', () => {
    expect(formatFingerprint('AB:CD:EF')).toBe('AB:CD:EF')
    expect(formatFingerprint('')).toBe('')
  })
})

describe('excludedNamesNotice', () => {
  it('除外した名前を挙げ、作り直せば入れられると添える', () => {
    const text = excludedNamesNotice(['foo.example.com', '10.0.0.5'])
    expect(text).toContain('foo.example.com')
    expect(text).toContain('10.0.0.5')
    expect(text).toContain('作り直す')
    expect(text).toContain('入れ直し')
  })
})

/**
 * 「安全な操作である」と利用者に誤解させ、警告を無視させてしまう語。
 * feedback-autonomy-and-limits の決まり：警告が出たら「先へ進まずに、指紋を確かめる・管理者に連絡する」とだけ書く。
 */
const DOWNPLAYING_WORDS = ['無視', '続行', '安全ではない接続を許可']

function assertNoDownplaying(text: string) {
  for (const word of DOWNPLAYING_WORDS) {
    expect(text).not.toContain(word)
  }
  // 「進む」は許可された言い回し「先へ進まずに」の一部としてだけ使ってよい。
  // 「進まずに」以外の場所に「進む」（む・め・んだ 等の活用を含む「すすむ」語幹）が出てこないことを確かめる。
  const withoutSafePhrase = text.replaceAll('進まず', '')
  expect(withoutSafePhrase).not.toMatch(/進(む|め|んで|んだ)/)
}

describe('手順・注意の文に、警告を軽くみせる語を入れない', () => {
  it('installSteps の各行', () => {
    for (const step of installSteps) {
      assertNoDownplaying(step)
    }
  })

  it('CERT_WARNING_NOTICE', () => {
    assertNoDownplaying(CERT_WARNING_NOTICE)
  })

  it('REGENERATE_CONFIRM_MESSAGE', () => {
    assertNoDownplaying(REGENERATE_CONFIRM_MESSAGE)
  })

  it('installSteps に、指紋を見比べる手順と、開き直す手順が含まれる', () => {
    expect(installSteps.some((s) => s.includes('拇印') && s.includes('見比べる'))).toBe(true)
    expect(installSteps.some((s) => s.includes('管理者'))).toBe(true)
    expect(installSteps.some((s) => s.includes('開き直'))).toBe(true)
  })
})
