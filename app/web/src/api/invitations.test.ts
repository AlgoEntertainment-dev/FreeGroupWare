import { describe, expect, it } from 'vitest'
import { inviteLink, inviteLinkBase, isLoopbackHost, wellFormedJoinCode } from './invitations'

describe('招待のリンクの頭', () => {
  it('社内のほかのパソコンで開いているときは、いま開いている画面と同じ頭', () => {
    expect(inviteLinkBase('https://gyomu.example.jp', 'gyomu.example.jp', [])).toEqual({ base: 'https://gyomu.example.jp', note: null })
    expect(inviteLinkBase('http://192.168.1.10:8765', '192.168.1.10', ['http://192.168.1.10:8765'])).toEqual({
      base: 'http://192.168.1.10:8765', note: null,
    })
  })
  it('親機のこのパソコンで開いているときは、社内 LAN のアドレスで作る', () => {
    expect(inviteLinkBase('http://localhost:8765', 'localhost', ['http://192.168.1.10:8765/'])).toEqual({
      base: 'http://192.168.1.10:8765', note: 'lan',
    })
    expect(inviteLinkBase('http://127.0.0.1:8765', '127.0.0.1', ['https://192.168.1.10:8765'])).toEqual({
      base: 'https://192.168.1.10:8765', note: 'lan',
    })
  })
  it('社内 LAN へ公開していなければ、このパソコンでしか開けないと知らせる', () => {
    expect(inviteLinkBase('http://localhost:8765', 'localhost', [])).toEqual({ base: 'http://localhost:8765', note: 'local-only' })
    expect(inviteLinkBase('http://[::1]:8765', '[::1]', undefined)).toEqual({ base: 'http://[::1]:8765', note: 'local-only' })
  })
  it('このパソコンの中だけの名前を見分ける', () => {
    for (const h of ['localhost', 'LOCALHOST', 'app.localhost', '127.0.0.1', '127.1.2.3', '::1', '[::1]']) expect(isLoopbackHost(h), h).toBe(true)
    for (const h of ['192.168.1.10', 'gyomu.example.jp', '10.0.0.1', 'localhost.example.jp']) expect(isLoopbackHost(h), h).toBe(false)
  })
  it('リンクは頭 + /join?code=…（合言葉は問い合わせの部分に入れる。アクセスの記録に残らないように）', () => {
    expect(inviteLink('https://gyomu.example.jp/', '/join?code=abc')).toBe('https://gyomu.example.jp/join?code=abc')
  })
})

describe('リンクの合言葉の形', () => {
  it('43 文字の英数字・「-」「_」だけを受け付ける', () => {
    expect(wellFormedJoinCode('A'.repeat(43))).toBe(true)
    expect(wellFormedJoinCode('aZ09-_'.padEnd(43, 'x'))).toBe(true)
    for (const bad of ['', 'A'.repeat(42), 'A'.repeat(44), 'あ'.repeat(43), `${'A'.repeat(42)}/`]) expect(wellFormedJoinCode(bad), bad).toBe(false)
  })
})
