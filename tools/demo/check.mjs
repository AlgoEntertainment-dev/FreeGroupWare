// お試し版を、画面ごとに開いて確かめる（見本の無い画面・読み込みが終わらない画面・画面の誤りを数える）。
//   $env:PLAYWRIGHT_CORE = '…/node_modules/playwright-core'
//   node tools/demo/check.mjs http://localhost:8797/ [画面の写しを置くフォルダ]
import { createRequire } from 'node:module'
import { readFileSync, mkdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const require = createRequire(import.meta.url)
const { chromium } = require(process.env.PLAYWRIGHT_CORE)
const BASE = process.argv[2] ?? 'http://localhost:8797/'
const SHOTS = process.argv[3]
if (SHOTS) mkdirSync(SHOTS, { recursive: true })

const here = dirname(fileURLToPath(import.meta.url))
const appSrc = readFileSync(join(here, '../../app/web/src/App.tsx'), 'utf8')
const SKIP = /^\/(login|setup|join|password)(\/|$)|^\*$/
const routes = [...new Set([...appSrc.matchAll(/path="([^"]+)"/g)].map((m) => m[1]))]
  .filter((p) => p.startsWith('/') && !p.includes(':') && !SKIP.test(p))
// 一覧から開ける詳しい画面も、いくつか見る
routes.push('/quotes/1', '/orders/1', '/invoices/1', '/deliveries/1', '/customers/1', '/projects/1', '/expenses/1', '/approvals/1', '/board/1', '/help/start')

const browser = await chromium.launch()
const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, locale: 'ja-JP' })
const errors = []
page.on('pageerror', (e) => errors.push(`${page.url()} ${e.message}`))
page.on('dialog', (d) => d.dismiss())

const bad = []
for (const r of routes) {
  await page.goto(`${BASE}#${r}`, { waitUntil: 'load' })
  await page.waitForTimeout(900)
  const text = await page.innerText('body')
  const marks = []
  if (text.includes('この内容の見本がありません')) marks.push('見本なし')
  if (text.includes('処理中に問題が発生')) marks.push('問題')
  if (/読み込んでいます/.test(text)) marks.push('読み込み中')
  if (text.includes('見つかりません') || text.includes('ページが見つかりません')) marks.push('見つからない')
  if (marks.length) bad.push(`${r}: ${marks.join('・')}`)
  if (SHOTS) await page.screenshot({ path: join(SHOTS, `${r.replace(/[\/?=&]/g, '_') || 'home'}.png`) })
}
await browser.close()
console.log(`開いた画面 ${routes.length}・気になる画面 ${bad.length}・画面の誤り ${errors.length}`)
for (const b of bad) console.log('  ' + b)
for (const e of errors.slice(0, 20)) console.log('  誤り: ' + e)
