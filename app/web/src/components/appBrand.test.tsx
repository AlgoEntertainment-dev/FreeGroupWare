import { describe, expect, it } from 'vitest'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { AppBrand, appBrandView, companyLogoUrl } from './Layout'
import type { CompanyBrand } from './Layout'

// 画面の左上に出すもの（会社名か、会社の画像）。画像が未登録・壊れている・読めないときは会社名へ戻し、
// 会社名も空なら製品名へ戻すこと（左上が空白にならない）。

const html = (el: ReactElement) => renderToStaticMarkup(el)

// 製品名は、ここでは決め打ちにしない（製品名の文字列はソースに書かない）。
const productName = 'テスト製品'

const brand = (over: Partial<CompanyBrand> = {}): CompanyBrand => ({
  display: 'name',
  company_name: '見本工業株式会社',
  has_logo: false,
  shows_logo: false,
  logo_version: '',
  logo_original_name: '',
  logo_size_bytes: 0,
  logo_content_type: '',
  logo_updated_at: '',
  limits: { max_bytes: 2 << 20, max_label: '2 MB', allowed_ext: ['.png', '.jpg', '.jpeg'], allowed_text: 'PNG・JPEG' },
  ...over,
})

const withLogo = (over: Partial<CompanyBrand> = {}) =>
  brand({
    display: 'logo', has_logo: true, shows_logo: true, logo_version: 'abc123def456',
    logo_original_name: 'logo.png', logo_size_bytes: 1234, logo_content_type: 'image/png', ...over,
  })

describe('画面の左上に出すもの', () => {
  it('「会社名」を選んだら、登録した会社名を出す', () => {
    expect(appBrandView(brand(), productName)).toEqual({ kind: 'text', text: '見本工業株式会社' })
  })

  it('「会社画像」を選んだら、画像を出す（URL には差し替えが分かる印が付く）', () => {
    const view = appBrandView(withLogo(), productName)
    expect(view.kind).toBe('logo')
    if (view.kind !== 'logo') return
    expect(view.src).toBe('/api/company/logo?v=abc123def456')
    // 読み上げの文字は会社名（画像の代わりに読まれる）
    expect(view.alt).toBe('見本工業株式会社')
  })

  it('選び方を切り替えると、出るものが変わる', () => {
    const logo = withLogo()
    expect(appBrandView(logo, productName).kind).toBe('logo')
    expect(appBrandView({ ...logo, display: 'name' }, productName)).toEqual({ kind: 'text', text: '見本工業株式会社' })
  })

  it('画像が未登録のときは、会社名へ戻す', () => {
    const view = appBrandView(brand({ display: 'logo', has_logo: false, shows_logo: false }), productName)
    expect(view).toEqual({ kind: 'text', text: '見本工業株式会社' })
  })

  it('画像が壊れている・読めないときは、会社名へ戻す', () => {
    expect(appBrandView(withLogo(), productName, true)).toEqual({ kind: 'text', text: '見本工業株式会社' })
  })

  it('会社名も空なら、製品名へ戻す（左上が空白にならない）', () => {
    expect(appBrandView(brand({ company_name: '' }), productName)).toEqual({ kind: 'text', text: productName })
    expect(appBrandView(brand({ company_name: '   ' }), productName)).toEqual({ kind: 'text', text: productName })
    // 画像を選んでいて、画像が読めず、会社名も空
    expect(appBrandView(withLogo({ company_name: '' }), productName, true)).toEqual({ kind: 'text', text: productName })
  })

  it('まだ左上の設定を取れていないときは、製品名を出す', () => {
    expect(appBrandView(undefined, productName)).toEqual({ kind: 'text', text: productName })
    expect(appBrandView(null, productName)).toEqual({ kind: 'text', text: productName })
  })

  it('画像の場所は、印があるときだけ印を付ける', () => {
    expect(companyLogoUrl('abc')).toBe('/api/company/logo?v=abc')
    expect(companyLogoUrl('')).toBe('/api/company/logo')
  })
})

describe('左上の部品', () => {
  it('「会社名」のときは、文字だけを出す（画像の枠は出さない）', () => {
    const out = html(<AppBrand brand={brand()} productName={productName} />)
    expect(out).toContain('見本工業株式会社')
    expect(out).not.toContain('<img')
  })

  it('「会社画像」のときは、画像を出す', () => {
    const out = html(<AppBrand brand={withLogo()} productName={productName} />)
    expect(out).toContain('<img')
    expect(out).toContain('/api/company/logo?v=abc123def456')
    expect(out).toContain('alt="見本工業株式会社"')
  })

  it('画像が無いときは、設定が「会社画像」でも会社名を出す', () => {
    const out = html(<AppBrand brand={brand({ display: 'logo' })} productName={productName} />)
    expect(out).not.toContain('<img')
    expect(out).toContain('見本工業株式会社')
  })

  it('設定をまだ取れていないときは、製品名を出す', () => {
    expect(html(<AppBrand productName={productName} />)).toContain(productName)
  })
})
