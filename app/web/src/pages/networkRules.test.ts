import { describe, expect, it } from 'vitest'
import {
  HOST_MESSAGES, MAX_LABEL, SOURCE_MESSAGES, checkHostName, checkLabel, checkVpnSource, exposeSourceLabel,
  hostFromInput, isMachineName, normalizeInput, rangeKindLabel, rejectionReasonLabel, summarizeChanges,
} from './networkRules'

// サーバー（app/internal/netguard の netguard_test.go・hosts_test.go）と同じ例で、同じ結果・同じ文になること。

describe('VPN の接続元の範囲', () => {
  it('よく使う VPN の範囲を登録でき、そろえた形にする', () => {
    const cases: Record<string, string> = {
      '100.64.0.0/10': '100.64.0.0/10',
      '192.168.100.192/27': '192.168.100.192/27',
      '192.168.100.200': '192.168.100.200/32',
      '192.168.100.5/24': '192.168.100.0/24',
      ' 172.27.224.0/20 ': '172.27.224.0/20',
      '192.168.30.0/24': '192.168.30.0/24',
      '１９２．１６８．１００．０／２４': '192.168.100.0/24',
      'fd7a:115c:a1e0::/48': 'fd7a:115c:a1e0::/48',
      'FD00:1234:5678::/48': 'fd00:1234:5678::/48',
      '::ffff:192.168.100.0/120': '192.168.100.0/24',
      '::ffff:100.101.1.2': '100.101.1.2/32',
    }
    for (const [input, want] of Object.entries(cases)) {
      expect(checkVpnSource(input), input).toEqual({ cidr: want })
    }
  })

  it('危ない範囲・広すぎる範囲・書き方の誤りを、理由とともに断る', () => {
    const cases: Record<string, string> = {
      '': SOURCE_MESSAGES.empty,
      '0.0.0.0/0': SOURCE_MESSAGES.all,
      '::/0': SOURCE_MESSAGES.all,
      '10.0.0.0/8': SOURCE_MESSAGES.tooBroad4,
      '10.0.0.0/7': SOURCE_MESSAGES.tooBroad4,
      '100.0.0.0/8': SOURCE_MESSAGES.tooBroad4,
      '100.64.0.0/9': SOURCE_MESSAGES.tooBroad4,
      'fd00::/40': SOURCE_MESSAGES.tooBroad6,
      '::ffff:192.168.0.0/95': SOURCE_MESSAGES.tooBroad4,
      '8.8.8.8': SOURCE_MESSAGES.public4,
      '203.0.113.0/24': SOURCE_MESSAGES.public4,
      '2001:db8::/48': SOURCE_MESSAGES.public6,
      '192.168.1.0/33': SOURCE_MESSAGES.syntax,
      'abc': SOURCE_MESSAGES.syntax,
      'fe80::1%eth0': SOURCE_MESSAGES.syntax,
      '192.168.01.1': SOURCE_MESSAGES.syntax,
      '100.64.0.0/10 remoteip=any': SOURCE_MESSAGES.syntax,
    }
    for (const [input, want] of Object.entries(cases)) {
      expect(checkVpnSource(input).error, input).toBe(want)
    }
    const special: Record<string, string> = {
      '127.0.0.1': 'この親機自身',
      '::1': 'この親機自身',
      '169.254.10.0/24': '169.254.',
      'fe80::/64': 'fe80',
      '224.0.0.1': 'マルチキャスト',
      'ff02::1': 'マルチキャスト',
      '::': ':: は',
      '0.1.2.3': '0. で始まる',
    }
    for (const [input, part] of Object.entries(special)) {
      expect(checkVpnSource(input).error, input).toContain(part)
    }
  })
})

describe('使ってよい名前', () => {
  it('貼り付けたアドレスから名前だけを取り出す', () => {
    expect(hostFromInput('http://Office-PC.Tail1234.ts.net:8765/login?x=1')).toBe('office-pc.tail1234.ts.net')
    expect(checkHostName('ｏｆｆｉｃｅ－ｐｃ．ｅｘａｍｐｌｅ．ｊｐ')).toEqual({ name: 'office-pc.example.jp' })
    expect(checkHostName('vpn_gw.example.jp.')).toEqual({ name: 'vpn_gw.example.jp' })
  })

  it('登録しなくても使える名前・使えない名前を断る', () => {
    expect(checkHostName('').error).toBe(HOST_MESSAGES.empty)
    expect(checkHostName('localhost').error).toBe(HOST_MESSAGES.localhost)
    expect(checkHostName('192.168.1.20').error).toBe(HOST_MESSAGES.ip)
    expect(checkHostName('http://[::1]:8765/').error).toBe(HOST_MESSAGES.ip)
    expect(checkHostName('*.ts.net').error).toBe(HOST_MESSAGES.wildcard)
    expect(checkHostName('-bad.example.jp').error).toBe(HOST_MESSAGES.syntax)
    expect(checkHostName('a..b').error).toBe(HOST_MESSAGES.syntax)
    expect(checkHostName('bad!name.jp').error).toBe(HOST_MESSAGES.syntax)
    expect(checkHostName('abcdefghij.'.repeat(24) + 'jp').error).toBe(HOST_MESSAGES.long)
  })

  it('親機の名前（と、.local などが付いた名前）は登録しなくても使える（サーバーの hosts_test.go と同じ例）', () => {
    const machine = ['office-pc', 'office-pc.example.local']
    for (const name of ['office-pc', 'OFFICE-PC', 'office-pc.local', 'office-pc.home.arpa', 'office-pc.lan', 'office-pc.example.local']) {
      expect(isMachineName(name, machine), name).toBe(true)
    }
    for (const name of ['office-pc.evil.com', 'office-pc.local.evil.com', 'office-pc-evil.local', 'xoffice-pc', 'office-pc.tail1234.ts.net']) {
      expect(isMachineName(name, machine), name).toBe(false)
    }
  })
})

describe('公開範囲をどこで決めたか', () => {
  it('優先順位のそれぞれを日本語で出す', () => {
    expect(exposeSourceLabel('env')).toContain('GYOMU_EXPOSE')
    expect(exposeSourceLabel('admin')).toBe('この画面で保存した値')
    expect(exposeSourceLabel('config')).toContain('config.yaml')
    expect(exposeSourceLabel('default')).toBe('既定の設定')
  })
})

describe('名前（説明）と表示の言葉', () => {
  it('空・長すぎる名前は誤り。制御文字は除く', () => {
    expect(checkLabel('  ', '空です')).toBe('空です')
    expect(checkLabel('あ'.repeat(MAX_LABEL + 1), '空です')).toContain(`${MAX_LABEL} 文字まで`)
    expect(checkLabel(' Tail\u0000scale\n ', '空です')).toBeNull()
    expect(normalizeInput('１００．６４．０．０／１０')).toBe('100.64.0.0/10')
  })

  it('保存の前の確認に、増えたもの・外したものを出す', () => {
    expect(summarizeChanges(['100.64.0.0/10', '192.168.30.0/24'], ['100.64.0.0/10', '172.27.224.0/20']))
      .toEqual({ added: ['172.27.224.0/20'], removed: ['192.168.30.0/24'] })
  })

  it('範囲の種類・断った理由を日本語で出す', () => {
    expect(rangeKindLabel('vpn')).toBe('VPN（許可した範囲）')
    expect(rangeKindLabel('local')).toBe('社内 LAN')
    expect(rejectionReasonLabel('unknown_host')).toBe('登録していない名前で開いた')
    expect(rejectionReasonLabel('lan_off')).toContain('公開を止めている間')
  })
})
