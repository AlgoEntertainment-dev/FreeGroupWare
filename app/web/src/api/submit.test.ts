import { describe, expect, it } from 'vitest'
import { ApiError } from './client'
import { createSubmitKey, nextKeyState, submitOutcome } from './submit'

const network = () => new ApiError(0, 'network_error', '通信が途中で切れたため…', '', {})
const timeout = () => new ApiError(0, 'timeout', '親機からの返事が時間内に…', '', {})
const status = (s: number, code = 'x') => new ApiError(s, code, 'エラー', '', {})

/** 1, 2, 3… と順に識別子を作る（テストで次の識別子を見分けるため）。 */
function counter() {
  let n = 0
  return () => `key-${++n}`
}

describe('submitOutcome（送信の結果の分け方）', () => {
  it('保存できた・保存できたか分からない・はっきり断られたの 3 つに分ける', () => {
    expect(submitOutcome(null)).toBe('saved')
    expect(submitOutcome(network())).toBe('unknown')
    expect(submitOutcome(timeout())).toBe('unknown')
    expect(submitOutcome(status(500))).toBe('unknown')
    expect(submitOutcome(status(502))).toBe('unknown')
    expect(submitOutcome(status(504))).toBe('unknown')
    for (const s of [400, 401, 403, 404, 409, 422]) {
      expect(submitOutcome(status(s))).toBe('rejected')
    }
    // 画面の中の思わぬ失敗は、保存できたか分からないもの（安全な方）として扱う
    expect(submitOutcome(new Error('x'))).toBe('unknown')
  })
})

describe('nextKeyState（識別子の決まり）', () => {
  it('保存できたら新しい識別子にする', () => {
    expect(nextKeyState({ key: 'a', uncertain: false }, 'saved', () => 'b')).toEqual({ key: 'b', uncertain: false })
    expect(nextKeyState({ key: 'a', uncertain: true }, 'saved', () => 'b')).toEqual({ key: 'b', uncertain: false })
  })
  it('返事が届かなかったら同じ識別子のまま（押し直しは 1 回だけ登録される）', () => {
    expect(nextKeyState({ key: 'a', uncertain: false }, 'unknown', () => 'b')).toEqual({ key: 'a', uncertain: true })
  })
  it('はっきり断られたら新しい識別子にする', () => {
    expect(nextKeyState({ key: 'a', uncertain: false }, 'rejected', () => 'b')).toEqual({ key: 'b', uncertain: false })
  })
  it('返事が届かなかったあとに断られても、同じ識別子のまま（前の送信が保存されていたかもしれない）', () => {
    expect(nextKeyState({ key: 'a', uncertain: true }, 'rejected', () => 'b')).toEqual({ key: 'a', uncertain: true })
  })
})

describe('createSubmitKey（画面の送信ボタン 1 つ分）', () => {
  it('通信が切れて押し直すあいだは同じ識別子、保存できたら次の識別子', async () => {
    const k = createSubmitKey(counter())
    const sent: string[] = []
    await expect(k.run(async (key) => { sent.push(key); throw network() })).rejects.toBeInstanceOf(ApiError)
    await expect(k.run(async (key) => { sent.push(key); throw timeout() })).rejects.toBeInstanceOf(ApiError)
    await expect(k.run(async (key) => { sent.push(key); return 'ok' })).resolves.toBe('ok')
    await k.run(async (key) => { sent.push(key) })
    expect(sent).toEqual(['key-1', 'key-1', 'key-1', 'key-2'])
  })

  it('入力の誤り（422）で断られたら、直して送るときは新しい識別子', async () => {
    const k = createSubmitKey(counter())
    await expect(k.run(async () => { throw status(422) })).rejects.toBeInstanceOf(ApiError)
    expect(k.key).toBe('key-2')
  })

  it('時間切れのあとに入力の誤り（422）で断られたら、同じ識別子のまま（二重に作らない）', async () => {
    const k = createSubmitKey(counter())
    await expect(k.run(async () => { throw timeout() })).rejects.toBeInstanceOf(ApiError)
    await expect(k.run(async () => { throw status(422) })).rejects.toBeInstanceOf(ApiError)
    expect(k.key).toBe('key-1')
    await k.run(async () => 'saved')
    expect(k.key).toBe('key-2')
  })

  it('親機の不調（5xx）のあとも同じ識別子。409（競合）で断られたら新しい識別子', async () => {
    const k = createSubmitKey(counter())
    await expect(k.run(async () => { throw status(503) })).rejects.toBeInstanceOf(ApiError)
    expect(k.key).toBe('key-1')
    const fresh = createSubmitKey(counter())
    await expect(fresh.run(async () => { throw status(409, 'conflict') })).rejects.toBeInstanceOf(ApiError)
    expect(fresh.key).toBe('key-2')
  })

  it('押し直しで前の結果が返ったとき（replay）も保存できたものとして、次は新しい識別子', async () => {
    const k = createSubmitKey(counter())
    const res = await k.run(async () => ({ id: 7, replay: true }))
    expect(res).toEqual({ id: 7, replay: true })
    expect(k.key).toBe('key-2')
  })

  it('二度押し（送信中にもう一度）は同じ識別子で送る（親機が 1 件にまとめる）', async () => {
    const k = createSubmitKey(counter())
    const sent: string[] = []
    let release: () => void = () => {}
    const first = k.run((key) => { sent.push(key); return new Promise<void>((r) => { release = r }) })
    const second = k.run(async (key) => { sent.push(key) })
    release()
    await Promise.all([first, second])
    expect(sent).toEqual(['key-1', 'key-1'])
  })

  it('送る対象（target）が変われば、返事が届かなかったあとでも新しい識別子（別の操作として送る）', async () => {
    const k = createSubmitKey(counter())
    const sent: string[] = []
    await expect(k.run(async (key) => { sent.push(key); throw network() }, 'clock_in')).rejects.toBeInstanceOf(ApiError)
    await expect(k.run(async (key) => { sent.push(key); throw network() }, 'clock_in')).rejects.toBeInstanceOf(ApiError)
    await k.run(async (key) => { sent.push(key) }, 'clock_out')
    await k.run(async (key) => { sent.push(key) }, 'clock_out')
    expect(sent).toEqual(['key-1', 'key-1', 'key-2', 'key-3'])
  })

  it('renew で新しい入力を始める', () => {
    const k = createSubmitKey(counter())
    k.renew()
    expect(k.key).toBe('key-2')
  })
})
