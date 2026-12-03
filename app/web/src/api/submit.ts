/**
 * 送信の識別子（request_key）の決まり。登録・申請・承認・入金・在庫・打刻・休暇・経費など、
 * 状態を変える送信は、どの画面もこの 1 つの決まりで識別子を付ける。
 *
 *   - 保存できた（押し直しで前の結果が返ったときも含む）→ 次の送信のために新しい識別子にする
 *   - 返事が届かなかった（通信が切れた・時間切れ・親機や途中の機器の 5xx）→ 同じ識別子のまま。
 *     もう一度押しても、親機は同じ操作を 1 回だけ登録する（届いていた場合は前の結果を返す）
 *   - はっきり断られた（400・403・404・409・422 など）→ 新しい識別子にする。
 *     ただし、その前に返事が届かなかった送信があるときは同じ識別子のまま（前の送信が保存されていたかもしれないため。
 *     入力を直して送り直しても、保存されていた場合は二重に作らず、前の結果を返す）
 */
import { useRef } from 'react'
import { ApiError } from './client'

/**
 * 送信ごとの識別子を作る。二重クリックや通信の再試行で同じ登録が 2 回届いても、
 * サーバーが 1 件として扱うために使う。
 *
 * 社内 LAN の http 接続では crypto.randomUUID が使えないため、getRandomValues で作る。
 */
export function newRequestKey(): string {
  const bytes = new Uint8Array(16)
  crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

/** 送信の結果。saved: 保存できた／unknown: 保存できたか分からない／rejected: はっきり断られた */
export type SubmitOutcome = 'saved' | 'unknown' | 'rejected'

/** 送信の失敗を、決まりのための 3 つに分ける（null は保存できた）。 */
export function submitOutcome(err: unknown): SubmitOutcome {
  if (err == null) return 'saved'
  if (err instanceof ApiError) {
    // 0 は通信が切れた・時間切れ。5xx は親機や途中の機器（VPN など）の不調で、保存できたか分からない
    if (err.status === 0 || err.status >= 500) return 'unknown'
    return 'rejected'
  }
  // 画面の中の思わぬ失敗（応答を読めないなど）も、保存できたか分からないものとして扱う（安全な方）
  return 'unknown'
}

export interface KeyState {
  key: string
  /** この識別子で、返事の届かなかった送信があった */
  uncertain: boolean
}

/** 決まりそのもの: いまの識別子と送信の結果から、次の送信の識別子を決める。 */
export function nextKeyState(state: KeyState, outcome: SubmitOutcome, makeKey: () => string = newRequestKey): KeyState {
  switch (outcome) {
    case 'saved':
      return { key: makeKey(), uncertain: false }
    case 'unknown':
      return { key: state.key, uncertain: true }
    case 'rejected':
      return state.uncertain ? state : { key: makeKey(), uncertain: false }
  }
}

export interface SubmitKey {
  /** いまの識別子（送信の本文の request_key に入れる） */
  readonly key: string
  /**
   * 送信を包む。send に識別子を渡し、結果で次の識別子を決める（失敗はそのまま投げ直す）。
   * target は送る対象（別のファイル・打刻の種類・行の ID など）。前の送信と target が違えば、
   * 別の操作なので新しい識別子にしてから送る（同じ target の押し直しだけが 1 回にまとまる）
   */
  run<T>(send: (key: string) => Promise<T>, target?: string | number): Promise<T>
  /** 新しい入力を始めるとき（ダイアログを開き直した・続けて別のものを登録する）に呼ぶ */
  renew(): void
}

/** 識別子を決まりどおりに持つ入れ物（画面の外でも使える）。 */
export function createSubmitKey(makeKey: () => string = newRequestKey): SubmitKey {
  let state: KeyState = { key: makeKey(), uncertain: false }
  let lastTarget: string | undefined
  return {
    get key() {
      return state.key
    },
    async run<T>(send: (key: string) => Promise<T>, target?: string | number): Promise<T> {
      if (target !== undefined) {
        const t = String(target)
        if (lastTarget !== undefined && lastTarget !== t) state = { key: makeKey(), uncertain: false }
        lastTarget = t
      }
      try {
        const res = await send(state.key)
        state = nextKeyState(state, 'saved', makeKey)
        return res
      } catch (err) {
        state = nextKeyState(state, submitOutcome(err), makeKey)
        throw err
      }
    },
    renew() {
      state = { key: makeKey(), uncertain: false }
    },
  }
}

/**
 * 画面の 1 つの送信ボタン（登録・申請・承認など）ごとに 1 つ使う。
 *
 *   const submitKey = useSubmitKey()
 *   const save = useMutation({ mutationFn: () => submitKey.run((key) => api.post('/api/x', { ...form, request_key: key })) })
 *
 * 別の種類の操作（発行と取消など）には、それぞれ別の useSubmitKey() を使う。
 */
export function useSubmitKey(): SubmitKey {
  const ref = useRef<SubmitKey | null>(null)
  if (ref.current === null) ref.current = createSubmitKey()
  return ref.current
}
