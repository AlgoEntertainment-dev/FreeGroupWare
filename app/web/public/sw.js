/*
  画面の入れ物だけを控える小さな仕掛け（Service Worker）。

  決め（守ること）
    - 控えるのは「画面の入れ物」（index.html・/assets/ の中の画面のファイル・ホーム画面の絵）だけ。
      業務データ（/api/ の返事・添付ファイル・帳票）は 1 件も控えない。共有の端末で、次に使う人へ中身が残らないようにする
    - /api/ の要求には一切手を出さない（そのまま親機へ通す）
    - つながらないときは、控えてある画面の入れ物か、つながらないことを知らせる画面を出す
    - 200 で返ってきたものだけを控える（合言葉・ログインの求め〈401〉の画面は控えない）
*/

const CACHE = 'gyomu-shell-v1'
/** つながらないときに出す画面 */
const OFFLINE = '/offline.html'

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches
      .open(CACHE)
      .then((cache) => cache.addAll([OFFLINE]))
      .then(() => self.skipWaiting()),
  )
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((names) => Promise.all(names.filter((n) => n !== CACHE).map((n) => caches.delete(n))))
      .then(() => self.clients.claim()),
  )
})

/** 画面の入れ物として控えてよい道か（業務データの道は false）。 */
function isShellPath(pathname) {
  return (
    pathname.startsWith('/assets/') ||
    pathname.startsWith('/icons/') ||
    pathname === '/apple-touch-icon.png' ||
    pathname === '/favicon.ico' ||
    pathname === OFFLINE
  )
}

self.addEventListener('fetch', (event) => {
  const req = event.request
  if (req.method !== 'GET') return

  let url
  try {
    url = new URL(req.url)
  } catch {
    return
  }
  // ほかのサイトへの要求と、業務データの道には手を出さない
  if (url.origin !== self.location.origin) return
  if (url.pathname.startsWith('/api/')) return

  // 画面を開く要求: まず親機へ聞き、つながらなければ控えてある入れ物を出す
  if (req.mode === 'navigate') {
    event.respondWith(
      fetch(req)
        .then((res) => {
          // 画面の入れ物（index.html）は、どの道で開いても同じもの。'/' として 1 つだけ控える
          if (res.ok && res.headers.get('Content-Type')?.includes('text/html')) {
            const copy = res.clone()
            caches.open(CACHE).then((c) => c.put('/', copy)).catch(() => {})
          }
          return res
        })
        .catch(async () => {
          const cache = await caches.open(CACHE)
          return (await cache.match('/')) ?? (await cache.match(OFFLINE)) ?? Response.error()
        }),
    )
    return
  }

  if (!isShellPath(url.pathname)) return

  // 画面のファイル（名前に印の付いた、中身の変わらないもの）: 控えてあればそれを使う
  event.respondWith(
    caches.match(req).then((hit) => {
      if (hit) return hit
      return fetch(req).then((res) => {
        if (res.ok && res.type === 'basic') {
          const copy = res.clone()
          caches.open(CACHE).then((c) => c.put(req, copy)).catch(() => {})
        }
        return res
      })
    }),
  )
})

// ログアウト・端末の解除のときに、控えてあるものを消す（画面から送る）
self.addEventListener('message', (event) => {
  if (event.data === 'clear-cache') {
    event.waitUntil(caches.keys().then((names) => Promise.all(names.map((n) => caches.delete(n)))))
  }
})
