/**
 * ブラウザの持ち物の試験。
 *
 * 共有の端末・借りた端末で、次に使う人へ業務データが残らないようにするため、
 * 画面は業務データをブラウザの永続の置き場（localStorage・sessionStorage・IndexedDB）に置かない。
 * 置いてよいのは Cookie（ログインの印。HttpOnly でブラウザの外から読めない）と、
 * 画面の入れ物だけを控える仕掛け（public/sw.js）の控えだけ。
 *
 * この試験は、その決めを守れているかを画面のソースから確かめる（あとから足された分も落ちる）。
 */
import { describe, expect, it } from 'vitest'
// 画面のソースをまとめて文字として読む（Vite・Vitest の ?raw）
import sw from '../../public/sw.js?raw'
import pwa from './pwa.ts?raw'

const sources = import.meta.glob('../**/*.{ts,tsx}', { query: '?raw', eager: true, import: 'default' })

/** ブラウザの永続の置き場を使う書き方（見つけたら落とす）。 */
const FORBIDDEN = ['localStorage', 'sessionStorage', 'indexedDB', 'IDBFactory', 'document.cookie =']

describe('ブラウザの持ち物', () => {
  it('画面のソースを読めている（読めていないのに通らないように）', () => {
    expect(Object.keys(sources).length).toBeGreaterThan(50)
  })

  it('業務データをブラウザの永続の置き場に置いていない', () => {
    const found: string[] = []
    for (const [path, text] of Object.entries(sources)) {
      if (path.endsWith('app/storage.test.ts')) continue
      for (const word of FORBIDDEN) {
        if (text.includes(word)) found.push(`${path}: ${word}`)
      }
    }
    expect(
      found,
      `ブラウザの永続の置き場を使っています。共有の端末に業務データを残さないため、使わないでください:\n${found.join('\n')}`,
    ).toEqual([])
  })

  it('控える仕掛け（sw.js）は、業務データの道（/api/）に手を出さない', () => {
    expect(sw).toContain("url.pathname.startsWith('/api/')")
    // 控えてよいのは、画面のファイルと絵だけ
    expect(sw).toContain("pathname.startsWith('/assets/')")
    expect(sw).toContain("pathname.startsWith('/icons/')")
    // 200 で返ってきたものだけを控える（合言葉・ログインの求めの画面を控えない）
    expect(sw).toMatch(/res\.ok/)
    // ログアウトのときに消せる
    expect(sw).toContain('clear-cache')
  })

  it('平文（http://）では控える仕掛けを登録しない', () => {
    expect(pwa).toContain('window.isSecureContext === true')
  })
})
