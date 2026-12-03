/**
 * お試し版の「親機の代わり」。/api への要求を、前もって記録した見本の返事で答える。
 *
 * - 読む要求（GET）は、同じ URL の記録を返す。同じ URL が無ければ、問い合わせの条件（?以降）が違うだけの記録を返す
 *   （日付や絞り込みが記録したときと違っても、画面が空にならないように）
 * - 状態を変える要求（保存・削除・申請など）は、保存しないで「お試し版ではできません」と返す
 * - ログアウトだけは成功として返す（お試し版はログインなしで、すぐ元の画面に戻る）
 */

/** 記録した 1 件の返事。 */
export type DemoResponse = { status: number; type: string; body: string }

/** 記録した返事の全部（キーは「パス + ?問い合わせ」）。 */
export type DemoData = { captured_at: string; responses: Record<string, DemoResponse> }

/** 問い合わせの並び順の違いで外れないように、キーをそろえる。 */
export function demoKey(pathname: string, search: string): string {
  const params = new URLSearchParams(search)
  params.sort()
  const s = params.toString()
  return s ? `${pathname}?${s}` : pathname
}

/** 記録を引けるように並べ直したもの。 */
export type DemoIndex = { exact: Map<string, DemoResponse>; byPath: Map<string, DemoResponse> }

export function buildDemoIndex(data: DemoData): DemoIndex {
  const exact = new Map<string, DemoResponse>()
  const byPath = new Map<string, DemoResponse>()
  for (const [rawKey, res] of Object.entries(data.responses)) {
    const q = rawKey.indexOf('?')
    const pathname = q < 0 ? rawKey : rawKey.slice(0, q)
    const search = q < 0 ? '' : rawKey.slice(q)
    exact.set(demoKey(pathname, search), res)
    // 問い合わせの条件が無い記録を優先し、無ければ最初に記録したものを、条件違いのときの代わりにする
    if (q < 0 || !byPath.has(pathname)) byPath.set(pathname, res)
  }
  return { exact, byPath }
}

const json = (status: number, body: unknown): DemoResponse => ({ status, type: 'application/json', body: JSON.stringify(body) })

const READONLY = json(403, {
  error: {
    code: 'demo_readonly',
    message: 'お試し版のため、保存・変更はできません。',
    remedy: '画面の動きを見るための見本です。実際に使うときは、インストール版をお使いください。',
  },
})

const MISSING = json(404, {
  error: {
    code: 'demo_missing',
    message: 'お試し版には、この内容の見本がありません。',
    remedy: 'ほかの画面を開いてみてください。',
  },
})

/** 要求に答える返事を選ぶ。 */
export function demoAnswer(index: DemoIndex, method: string, pathname: string, search: string): DemoResponse {
  const m = method.toUpperCase()
  if (m === 'GET' || m === 'HEAD') {
    return index.exact.get(demoKey(pathname, search)) ?? index.byPath.get(pathname) ?? MISSING
  }
  if (pathname === '/api/auth/logout') return json(200, { ok: true })
  return READONLY
}

/** ブラウザの fetch を差し替え、/api への要求に記録で答える。 */
export async function installDemoFetch(dataUrl: string): Promise<void> {
  const realFetch = window.fetch.bind(window)
  const res = await realFetch(dataUrl, { cache: 'no-cache' })
  if (!res.ok) throw new Error(`お試し版の見本のデータを読めません（${res.status}）`)
  const index = buildDemoIndex((await res.json()) as DemoData)

  window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const url = new URL(raw, window.location.href)
    if (url.origin !== window.location.origin || !url.pathname.startsWith('/api/')) return realFetch(input, init)
    const method = init?.method ?? (input instanceof Request ? input.method : 'GET')
    const answer = demoAnswer(index, method, url.pathname, url.search)
    // 本物の親機のように、少しだけ間をおいて返す（読み込み中の表示も見えるように）
    await new Promise((r) => setTimeout(r, 60))
    return new Response(answer.status === 204 ? null : answer.body, {
      status: answer.status,
      headers: { 'Content-Type': answer.type || 'application/json' },
    })
  }
}

/**
 * 画面の中の、ファイルを取り出すリンク（/api/…）と、ふつうの版の場所のままのリンク（/settings/… など）を、
 * お試し版でも迷わないようにする。前者は「できません」と知らせ、後者はお試し版の中の画面へ移す。
 */
export function installDemoLinkGuard(notAvailable: (what: string) => void): void {
  document.addEventListener('click', (e) => {
    const a = (e.target as Element | null)?.closest?.('a[href]') as HTMLAnchorElement | null
    if (!a) return
    const href = a.getAttribute('href') ?? ''
    if (href.startsWith('/api/')) {
      e.preventDefault()
      notAvailable('ファイルの取り出し')
    } else if (href.startsWith('/') && !href.startsWith('//')) {
      e.preventDefault()
      window.location.hash = href
    }
  }, true)
}
