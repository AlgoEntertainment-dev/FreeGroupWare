/**
 * サーバーとの通信をまとめる。
 *
 * 方針
 *   - 状態を変える要求には必ず CSRF トークンを載せる
 *   - サーバーが返す「原因」と「対処」をそのまま画面へ渡す
 *   - 画面側で業務ロジックを二重に実装しない（サーバーを正とする）
 *   - どの要求にも時間切れ（既定 30 秒）と問い合わせ番号（X-Client-Request-Id）を付ける。
 *     返事が届かなかった保存は「保存できたか分からない」と伝える
 */
import { conflictAfterUncertainText, requestShape, transportFailureText, UncertainSends } from './failure'
import type { Method, TransportFailure } from './failure'

/** サーバーから返るエラー。原因と対処を持つ。 */
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  /** 何が起きたか */
  readonly cause_: string
  /** どうすればよいか */
  readonly remedy: string
  /** 入力項目ごとのエラー（項目名 → 説明） */
  readonly fields: Record<string, string>
  /** 問い合わせ番号（この要求に画面が付けた番号。管理者が、親機に届いたかを確かめるときに使う） */
  readonly requestId: string

  constructor(
    status: number,
    code: string,
    message: string,
    remedy: string,
    fields: Record<string, string>,
    requestId = '',
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.cause_ = message
    this.remedy = remedy
    this.fields = fields
    this.requestId = requestId
  }

  /** ログインが切れているか */
  get isUnauthorized(): boolean {
    return this.status === 401
  }

  /** 更新競合か */
  get isConflict(): boolean {
    return this.status === 409
  }

  /** 返事が届かなかった（通信が切れた・時間切れ）か */
  get isNetwork(): boolean {
    return this.status === 0
  }
}

/** Cookie から値を読む。CSRF トークンの取り出しに使う。 */
function readCookie(name: string): string {
  const prefix = `${name}=`
  for (const part of document.cookie.split(';')) {
    const trimmed = part.trim()
    if (trimmed.startsWith(prefix)) {
      return decodeURIComponent(trimmed.slice(prefix.length))
    }
  }
  return ''
}

/**
 * CSRF トークンの Cookie 名。
 * 製品名ではなく技術識別子を使う。
 */
const CSRF_COOKIE = 'gyomu_csrf'

/* ------------------------------------------------------------ 時間切れ */

/** 既定の時間切れ（ふつうの読み書き）。 */
export const DEFAULT_TIMEOUT_MS = 30_000
/** 添付ファイルの送信（大きなファイル・遅い回線）。 */
export const UPLOAD_TIMEOUT_MS = 5 * 60_000
/** バックアップ・復元・お試し用データなど、親機で時間のかかる処理。 */
export const LONG_TIMEOUT_MS = 10 * 60_000

export interface RequestOptions {
  /** 時間切れまでの長さ（ミリ秒）。省略すれば DEFAULT_TIMEOUT_MS */
  timeoutMs?: number
}

/* ------------------------------------------------------------ 知らせ */

/**
 * 権限・会社で使う機能の「印」（サーバーの X-Gyomu-Access）。
 *
 * 権限の判定はサーバーが要求のたびに行う。管理者がログイン中の人の権限を変えたら、次の応答の印が変わるので、
 * 画面の状態（/api/bootstrap）を読み直し、メニューと画面の出し分けを直す。権限が無いと言われたときも読み直す。
 */
const ACCESS_HEADER = 'X-Gyomu-Access'
type AccessListener = (reason: 'stamp' | 'forbidden') => void
const accessListeners = new Set<AccessListener>()
let knownStamp = ''

/** 画面の状態を読んだときに、その時点の印を覚える。 */
export function rememberAccessStamp(stamp: string | undefined): void {
  knownStamp = stamp ?? ''
}

/** 印が変わった・権限が無いと言われたときに呼ばれる。戻り値の関数で解除する。 */
export function onAccessChange(fn: AccessListener): () => void {
  accessListeners.add(fn)
  return () => { accessListeners.delete(fn) }
}

function notifyAccess(reason: 'stamp' | 'forbidden'): void {
  for (const fn of accessListeners) fn(reason)
}

/** 押し直しに前の結果が返った（X-Gyomu-Replay）ことの知らせ。 */
const replayListeners = new Set<() => void>()
export function onReplay(fn: () => void): () => void {
  replayListeners.add(fn)
  return () => { replayListeners.delete(fn) }
}

/** ログインが切れた（401）ことの知らせ。 */
const unauthorizedListeners = new Set<() => void>()
export function onUnauthorized(fn: () => void): () => void {
  unauthorizedListeners.add(fn)
  return () => { unauthorizedListeners.delete(fn) }
}

/** 親機とのつながり（lost: つながらなかった／ok: 返事が届いた）の知らせ。 */
export type ConnectionEvent = 'lost' | 'ok'
const connectionListeners = new Set<(e: ConnectionEvent) => void>()
export function onConnectionChange(fn: (e: ConnectionEvent) => void): () => void {
  connectionListeners.add(fn)
  return () => { connectionListeners.delete(fn) }
}
function notifyConnection(e: ConnectionEvent): void {
  for (const fn of connectionListeners) fn(e)
}

/* ------------------------------------------------------------ 利用者・問い合わせ番号 */

/**
 * 画面が「いまログインしているのはこの人」と思っている利用者（状態を変える要求に X-Gyomu-User として付ける）。
 * 別のタブで別の人がログインし直したとき、この画面の入力のまま別の人の操作として保存しないよう、親機が断る。
 */
let expectedUser = ''
export function setExpectedUser(id: number | null | undefined): void {
  expectedUser = id ? String(id) : ''
}

/** 問い合わせ番号を作る（要求ごと）。親機はアクセスログと操作履歴に残す。 */
export function newClientRequestId(): string {
  const bytes = new Uint8Array(8)
  crypto.getRandomValues(bytes)
  return 'c-' + Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

/** ログイン・初期設定・招待による参加の要求（401 でもログインの期限切れではない）。 */
function isAuthPath(path: string): boolean {
  return path.startsWith('/api/auth/') || path.startsWith('/api/setup') || path.startsWith('/api/bootstrap') ||
    path.startsWith('/api/join')
}

/** 返事が届かなかった保存（あとの 409 の言い換えに使う）。 */
const uncertainSends = new UncertainSends()

/** 途中の機器（VPN・中継など）が返す、親機の返事ではないエラー。 */
const GATEWAY_STATUSES = new Set([502, 503, 504])

interface ErrorEnvelope {
  error?: { code?: string; message?: string; remedy?: string; fields?: Record<string, string> }
}

async function request<T>(method: Method, path: string, body?: unknown, opts: RequestOptions = {}): Promise<T> {
  const headers: Record<string, string> = {}
  const isForm = typeof FormData !== 'undefined' && body instanceof FormData

  if (body !== undefined && !isForm) {
    headers['Content-Type'] = 'application/json'
  }
  if (method !== 'GET') {
    const token = readCookie(CSRF_COOKIE)
    if (token) headers['X-CSRF-Token'] = token
    if (expectedUser) headers['X-Gyomu-User'] = expectedUser
  }
  const clientRequestId = newClientRequestId()
  headers['X-Client-Request-Id'] = clientRequestId
  const shape = requestShape(body)

  const fail = (kind: TransportFailure, status = 0): ApiError => {
    uncertainSends.remember(method, path)
    const t = transportFailureText(kind, method, shape)
    return new ApiError(status, t.code, t.message, t.remedy, {}, clientRequestId)
  }

  // 時間切れは AbortController で止める（返事の本文を読み終えるまで数える）
  const controller = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, opts.timeoutMs ?? DEFAULT_TIMEOUT_MS)

  let response: Response
  let text: string
  try {
    try {
      response = await fetch(path, {
        method,
        headers,
        credentials: 'same-origin',
        body: body === undefined ? undefined : isForm ? (body as FormData) : JSON.stringify(body),
        signal: controller.signal,
      })
    } catch {
      // ネットワーク断・親機の停止・時間切れ。保存の要求なら「届いたか分からない」と伝える
      if (!timedOut) notifyConnection('lost')
      throw fail(timedOut ? 'timeout' : 'network')
    }
    try {
      text = response.status === 204 ? '' : await response.text()
    } catch {
      // 返事の途中で切れた・時間切れ（親機は処理を終えているかもしれない）
      if (!timedOut) notifyConnection('lost')
      throw fail(timedOut ? 'timeout' : 'network')
    }
  } finally {
    clearTimeout(timer)
  }

  const stamp = response.headers.get(ACCESS_HEADER)
  if (stamp && knownStamp && stamp !== knownStamp) {
    // 同じ変化で何度も読み直さないよう、先に覚えておく（読み直したあと、状態の印で上書きする）
    knownStamp = stamp
    notifyAccess('stamp')
  }

  let parsed: unknown = null
  if (text) {
    try {
      parsed = JSON.parse(text)
    } catch {
      parsed = null
    }
  }

  if (!response.ok) {
    const err = (parsed as ErrorEnvelope | null)?.error
    // 親機の返事ではない 502・503・504（VPN・中継の機器）は、届いたか分からないものとして扱う
    if (!err && GATEWAY_STATUSES.has(response.status)) {
      throw fail('gateway', response.status)
    }
    notifyConnection('ok')
    // 権限が無い・会社で使っていないと言われたら、画面の状態（メニュー）を読み直す
    if ((response.status === 403 && err?.code === 'forbidden') || (response.status === 404 && err?.code === 'module_disabled')) {
      notifyAccess('forbidden')
    }
    // ログインの期限切れ。画面は消さずに、ログインし直しの案内を出す（SessionContext）
    if (response.status === 401 && !isAuthPath(path)) {
      for (const fn of unauthorizedListeners) fn()
    }
    let message = err?.message ?? '処理中に問題が発生しました。'
    let remedy = err?.remedy ?? 'しばらく待ってからもう一度お試しください。'
    // 返事が届かなかった同じ操作のあとの 409 は、前の送信が届いていた可能性が高い
    if (response.status === 409 && err?.code !== 'user_changed' && uncertainSends.take(method, path)) {
      const t = conflictAfterUncertainText(method)
      message = `${t.message}${message ? `（親機の返事: ${message}）` : ''}`
      remedy = t.remedy
    }
    throw new ApiError(
      response.status,
      err?.code ?? 'unknown',
      message,
      remedy,
      err?.fields ?? {},
      clientRequestId,
    )
  }

  notifyConnection('ok')
  uncertainSends.forget(method, path)
  // 押し直しに前の結果が返った（同じ操作は 1 回だけ登録されている）
  if (response.headers.get('X-Gyomu-Replay') === '1') {
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      (parsed as Record<string, unknown>).replay = true
    }
    for (const fn of replayListeners) fn()
  }
  if (response.status === 204) {
    return undefined as T
  }
  return parsed as T
}

export const api = {
  get: <T>(path: string, opts?: RequestOptions) => request<T>('GET', path, undefined, opts),
  post: <T>(path: string, body?: unknown, opts?: RequestOptions) => request<T>('POST', path, body ?? {}, opts),
  patch: <T>(path: string, body: unknown, opts?: RequestOptions) => request<T>('PATCH', path, body, opts),
  put: <T>(path: string, body: unknown, opts?: RequestOptions) => request<T>('PUT', path, body, opts),
  /** 削除する。body には削除の理由など（{ reason }）を渡せる（ごみ箱に入れる削除） */
  del: <T>(path: string, opts?: RequestOptions, body?: unknown) => request<T>('DELETE', path, body, opts),
  /** ファイルを送る（multipart。時間切れは長め） */
  upload: <T>(path: string, form: FormData, opts?: RequestOptions) =>
    request<T>('POST', path, form, { timeoutMs: UPLOAD_TIMEOUT_MS, ...opts }),
}

/** 一覧のクエリ文字列を組み立てる。空の値は送らない。 */
export function query(params: Record<string, string | number | boolean | undefined>): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === '' || value === false) continue
    search.set(key, String(value))
  }
  const s = search.toString()
  return s ? `?${s}` : ''
}
