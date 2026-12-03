/**
 * 通信が切れた・時間切れ・断られたときに、利用者へ見せる言葉を決める（画面の部品に依らない、ただの関数）。
 *
 * 決まり
 *   - 読むだけの要求が届かなかった → 「親機に接続できませんでした」。もう一度で直る
 *   - 保存・削除などの要求で返事が届かなかった → 「保存できたかどうか分かりません」。
 *     親機に届いていない場合と、保存は済んだのに返事だけが届かなかった場合がある、とはっきり伝える
 *   - 「同じボタンをもう一度押しても大丈夫」と言うのは、本当に大丈夫なときだけ
 *     （送信の識別子つき＝同じ操作は 1 回だけ登録される／版つきの変更・削除＝2 回目は断られるだけ）
 *   - 返事が届かなかったあとの 409 は、「前の保存が届いていた可能性があります」と伝える
 */

export type Method = 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'

/** 返事が届かなかった理由。network: つながらない・切れた／timeout: 時間切れ／gateway: 途中の機器（VPN など）で止まった */
export type TransportFailure = 'network' | 'timeout' | 'gateway'

/** 送信の中身のうち、押し直しても大丈夫かを決めるもの。 */
export interface RequestShape {
  /** 送信の識別子（request_key）が付いている（同じ操作は 1 回だけ登録される） */
  keyed: boolean
  /** 読み込んだときの版（version）が付いている（2 回目は「ほかの方が先に更新しました」で断られる） */
  versioned: boolean
}

export interface FailureText {
  code: string
  message: string
  remedy: string
}

/** 押し直しで前の結果を返したときの知らせ。 */
export const REPLAY_MESSAGE = '前の操作で保存されていました（二重には登録していません）'

/** 送信の本文から、識別子・版が付いているかを読む。 */
export function requestShape(body: unknown): RequestShape {
  if (typeof FormData !== 'undefined' && body instanceof FormData) {
    const key = body.get('request_key')
    return { keyed: typeof key === 'string' && key !== '', versioned: false }
  }
  if (body && typeof body === 'object' && !Array.isArray(body)) {
    const b = body as Record<string, unknown>
    return {
      keyed: typeof b.request_key === 'string' && b.request_key !== '',
      versioned: typeof b.version === 'number' && b.version > 0,
    }
  }
  return { keyed: false, versioned: false }
}

function verbOf(method: Method): string {
  return method === 'DELETE' ? '削除' : '保存'
}

/** 返事が届かなかったときの言葉。 */
export function transportFailureText(kind: TransportFailure, method: Method, shape: RequestShape): FailureText {
  const code = kind === 'timeout' ? 'timeout' : 'network_error'
  if (method === 'GET') {
    if (kind === 'timeout') {
      return {
        code,
        message: '親機からの返事が時間内に届きませんでした。',
        remedy: '通信が混み合っているか、つながりが不安定です。少し待ってから、もう一度お試しください。',
      }
    }
    return {
      code,
      message: '親機に接続できませんでした。',
      remedy: '親機の電源が入っているか、ネットワーク（社外からは VPN）につながっているかを確かめてから、もう一度お試しください。',
    }
  }

  const verb = verbOf(method)
  const both = `親機に届いていないことも、${verb}は済んだのに返事だけが届かなかったこともあります。`
  let message: string
  switch (kind) {
    case 'timeout':
      message = `親機からの返事が時間内に届かなかったため、${verb}できたかどうか分かりません（${both}）`
      break
    case 'gateway':
      message = `親機までの途中の機器（VPN など）で通信が止まったため、${verb}できたかどうか分かりません（${both}）`
      break
    default:
      message = `通信が途中で切れたため、${verb}できたかどうか分かりません（${both}）`
  }

  let remedy: string
  if (shape.keyed) {
    remedy = `一覧や詳しい画面を開いて、${verb}されているかを確かめてください。同じボタンをもう一度押しても大丈夫です（同じ操作は 1 回だけ登録されます）。`
  } else if (shape.versioned || method === 'DELETE') {
    remedy = `一覧や詳しい画面を開いて、${verb}されているかを確かめてください。もう一度押しても二重にはなりません。` +
      `「ほかの方が先に更新しました」などと出たときは、前の${verb}が届いています。画面を開き直して内容を確かめてください。`
  } else {
    remedy = `もう一度押す前に、一覧や詳しい画面で${verb}されているかを確かめてください。`
  }
  return { code, message, remedy }
}

/** 返事が届かなかった送信のあと、同じ操作が 409（競合・状態が違う）で断られたときの言葉。 */
export function conflictAfterUncertainText(method: Method): { message: string; remedy: string } {
  const verb = verbOf(method)
  return {
    message: `前の${verb}が親機に届いていた可能性があります（そのため、今回の操作は断られました）。`,
    remedy: `画面を開き直して（再読み込み）、${verb}されているかを確かめてください。`,
  }
}

/** 返事が届かなかった送信を覚えておく長さ。この間に同じ操作が 409 になったら、前の送信が届いていたと考える。 */
export const UNCERTAIN_WINDOW_MS = 10 * 60_000

/**
 * 返事が届かなかった送信（方法とパス）を覚える。
 * 同じ操作のあとの 409 を「前の保存が届いていた可能性があります」と言い換えるために使う。
 */
export class UncertainSends {
  private readonly sends = new Map<string, number>()

  constructor(private readonly windowMs = UNCERTAIN_WINDOW_MS) {}

  remember(method: Method, path: string, now = Date.now()): void {
    if (method === 'GET') return
    this.sends.set(`${method} ${path}`, now)
  }

  /** 覚えている間に同じ操作があれば true（1 回だけ答えて忘れる）。 */
  take(method: Method, path: string, now = Date.now()): boolean {
    const k = `${method} ${path}`
    const at = this.sends.get(k)
    if (at === undefined) return false
    this.sends.delete(k)
    return now - at <= this.windowMs
  }

  forget(method: Method, path: string): void {
    this.sends.delete(`${method} ${path}`)
  }
}
