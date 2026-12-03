// お試し版（Web で触れる見本）に入れる「親機の返事」を記録する。
//
// 見本のデータを入れた親機を動かしておき、その画面を自動で順に開いて、
// 画面が読んだ /api の返事（GET だけ）を 1 つの JSON にまとめる。保存などの要求は親機へ送らない。
//
// 使い方（PowerShell）:
//   $env:PLAYWRIGHT_CORE = 'C:/…/node_modules/playwright-core'   # playwright-core の場所
//   $env:DEMO_BASE = 'http://localhost:8796'                      # 見本の親機
//   $env:DEMO_LOGIN = 'demo-bucho'; $env:DEMO_PASSWORD = '…'       # 画面を開く利用者（値はログに出さない）
//   node tools/demo/capture.mjs <出力する demo-data.json>
import { createRequire } from 'node:module'
import { readFileSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const require = createRequire(import.meta.url)
const { chromium } = require(process.env.PLAYWRIGHT_CORE)
const BASE = process.env.DEMO_BASE ?? 'http://localhost:8796'
const OUT = process.argv[2]
if (!OUT || !process.env.DEMO_LOGIN || !process.env.DEMO_PASSWORD) {
  console.error('出力先・DEMO_LOGIN・DEMO_PASSWORD を指定してください')
  process.exit(2)
}

// 画面の一覧（App.tsx の path="…" のうち、:id を含まないもの）から始める
const here = dirname(fileURLToPath(import.meta.url))
const appSrc = readFileSync(join(here, '../../app/web/src/App.tsx'), 'utf8')
const SKIP = /^\/(login|setup|join|password)(\/|$)|^\/help\/|^\*$/
const start = [...new Set([...appSrc.matchAll(/path="([^"]+)"/g)].map((m) => m[1]))]
  .filter((p) => p.startsWith('/') && !p.includes(':') && !SKIP.test(p))

// 同じ形の画面（/quotes/1 と /quotes/2 など）は、3 つまで開く
const PER_PATTERN = 3
const pattern = (u) => {
  const url = new URL(u, BASE)
  const names = [...new URLSearchParams(url.search).keys()].sort().join('&')
  return url.pathname.replace(/\/\d+(?=\/|$)/g, '/:id') + (names ? `?${names}` : '')
}

const browser = await chromium.launch()
const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: 'ja-JP', timezoneId: 'Asia/Tokyo' })

// ログイン（CSRF の Cookie を受け取ってから）
await context.request.get(`${BASE}/api/auth/me`)
const csrf = (await context.cookies()).find((c) => c.name.includes('csrf'))?.value ?? ''
const login = await context.request.post(`${BASE}/api/auth/login`, {
  headers: { 'X-CSRF-Token': csrf, Origin: BASE },
  data: { login_id: process.env.DEMO_LOGIN, password: process.env.DEMO_PASSWORD },
})
if (!login.ok()) {
  console.error(`ログインできません（${login.status()}）`)
  process.exit(1)
}

const page = await context.newPage()
// 画面から親機へ、状態を変える要求は送らない（記録のために開くだけ）
await page.route('**/api/**', (route) => {
  if (route.request().method() === 'GET') return route.continue()
  return route.fulfill({ status: 403, contentType: 'application/json', body: '{"error":{"code":"capture","message":"記録中"}}' })
})

const responses = {}
page.on('response', async (res) => {
  const req = res.request()
  if (req.method() !== 'GET') return
  const url = new URL(res.url())
  if (!url.pathname.startsWith('/api/')) return
  const type = (res.headers()['content-type'] ?? '').split(';')[0]
  if (type !== 'application/json') return
  const key = url.pathname + url.search
  const prev = responses[key]
  if (prev && prev.status < 400) return
  try {
    responses[key] = { status: res.status(), type, body: await res.text() }
  } catch {
    // 画面を移ったあとで本文を読めないものは飛ばす
  }
})

const seen = new Set()
const counts = new Map()
const queue = [...start]
let opened = 0
while (queue.length > 0 && opened < 600) {
  const path = queue.shift()
  if (seen.has(path)) continue
  seen.add(path)
  const pat = pattern(path)
  const n = counts.get(pat) ?? 0
  if (n >= PER_PATTERN) continue
  counts.set(pat, n + 1)
  opened++
  try {
    await page.goto(BASE + path, { waitUntil: 'networkidle', timeout: 15000 })
  } catch {
    // 待ちきれない画面も、読めた分だけ記録する
  }
  await page.waitForTimeout(250)
  const links = await page.$$eval('a[href^="/"]', (as) => as.map((a) => a.getAttribute('href')))
  for (const l of links) {
    if (!l || l.startsWith('/api/') || SKIP.test(new URL(l, 'http://x').pathname)) continue
    if (!seen.has(l)) queue.push(l)
  }
  if (opened % 25 === 0) console.log(`開いた画面 ${opened}・記録 ${Object.keys(responses).length}`)
}

await browser.close()
writeFileSync(OUT, JSON.stringify({ captured_at: new Date().toISOString(), responses }))
console.log(`完了: 開いた画面 ${opened}・記録した返事 ${Object.keys(responses).length}`)
