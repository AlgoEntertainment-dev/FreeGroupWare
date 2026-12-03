import { describe, expect, it } from 'vitest'
import { conflictAfterUncertainText, REPLAY_MESSAGE, requestShape, transportFailureText, UncertainSends } from './failure'

describe('requestShape（押し直しても大丈夫な送信か）', () => {
  it('識別子・版が付いているかを読む', () => {
    expect(requestShape({ name: 'x', request_key: 'abc12345' })).toEqual({ keyed: true, versioned: false })
    expect(requestShape({ name: 'x', request_key: '' })).toEqual({ keyed: false, versioned: false })
    expect(requestShape({ reason: 'x', version: 3 })).toEqual({ keyed: false, versioned: true })
    expect(requestShape({ version: 0 })).toEqual({ keyed: false, versioned: false })
    expect(requestShape(undefined)).toEqual({ keyed: false, versioned: false })
    expect(requestShape([1, 2])).toEqual({ keyed: false, versioned: false })
  })
  it('添付ファイル（FormData）の識別子も読む', () => {
    const f = new FormData()
    f.append('request_key', 'abc12345')
    expect(requestShape(f).keyed).toBe(true)
    expect(requestShape(new FormData()).keyed).toBe(false)
  })
})

describe('transportFailureText（返事が届かなかったときの言葉）', () => {
  it('読むだけのときは「接続できませんでした」', () => {
    const t = transportFailureText('network', 'GET', { keyed: false, versioned: false })
    expect(t.code).toBe('network_error')
    expect(t.message).toBe('親機に接続できませんでした。')
    expect(t.remedy).toContain('VPN')
  })

  it('保存の時間切れは「保存できたかどうか分かりません」。届いていない場合と、返事だけが届かなかった場合を伝える', () => {
    const t = transportFailureText('timeout', 'POST', { keyed: true, versioned: false })
    expect(t.code).toBe('timeout')
    expect(t.message).toContain('保存できたかどうか分かりません')
    expect(t.message).toContain('親機に届いていないことも')
    expect(t.message).toContain('返事だけが届かなかったこともあります')
  })

  it('識別子つきなら「同じボタンをもう一度押しても大丈夫」と言う', () => {
    const t = transportFailureText('network', 'POST', { keyed: true, versioned: false })
    expect(t.remedy).toContain('一覧や詳しい画面を開いて、保存されているかを確かめてください。')
    expect(t.remedy).toContain('同じボタンをもう一度押しても大丈夫です（同じ操作は 1 回だけ登録されます）。')
  })

  it('版つきの変更・削除は「二重にはなりません」。「ほかの方が先に更新しました」なら前の保存が届いている', () => {
    for (const [method, shape] of [['PUT', { keyed: false, versioned: true }], ['DELETE', { keyed: false, versioned: false }]] as const) {
      const t = transportFailureText('network', method, shape)
      expect(t.remedy).toContain('二重にはなりません')
      expect(t.remedy).not.toContain('大丈夫です')
    }
    expect(transportFailureText('network', 'DELETE', { keyed: false, versioned: false }).message).toContain('削除できたかどうか分かりません')
  })

  it('識別子も版も無い保存では、押しても大丈夫とは言わない（先に確かめてもらう）', () => {
    const t = transportFailureText('network', 'POST', { keyed: false, versioned: false })
    expect(t.remedy).toBe('もう一度押す前に、一覧や詳しい画面で保存されているかを確かめてください。')
  })

  it('途中の機器（VPN など）で止まったときも、保存できたか分からないと伝える', () => {
    const t = transportFailureText('gateway', 'POST', { keyed: true, versioned: false })
    expect(t.message).toContain('VPN')
    expect(t.message).toContain('保存できたかどうか分かりません')
  })
})

describe('返事が届かなかったあとの 409', () => {
  it('「前の保存が親機に届いていた可能性があります」と言い、開き直しを案内する', () => {
    const t = conflictAfterUncertainText('PUT')
    expect(t.message).toContain('前の保存が親機に届いていた可能性があります')
    expect(t.remedy).toContain('画面を開き直して')
  })

  it('同じ操作（方法とパス）を 10 分だけ覚え、1 回答えたら忘れる', () => {
    const u = new UncertainSends(10_000)
    u.remember('PUT', '/api/quotes/1', 1_000)
    u.remember('GET', '/api/quotes/1', 1_000)
    expect(u.take('PUT', '/api/quotes/2', 2_000)).toBe(false)
    expect(u.take('PUT', '/api/quotes/1', 2_000)).toBe(true)
    expect(u.take('PUT', '/api/quotes/1', 2_000)).toBe(false)
    expect(u.take('GET', '/api/quotes/1', 2_000)).toBe(false)
    u.remember('POST', '/api/x', 0)
    expect(u.take('POST', '/api/x', 20_000)).toBe(false)
    u.remember('POST', '/api/y', 0)
    u.forget('POST', '/api/y')
    expect(u.take('POST', '/api/y', 1)).toBe(false)
  })
})

it('押し直しの知らせ', () => {
  expect(REPLAY_MESSAGE).toBe('前の操作で保存されていました（二重には登録していません）')
})
