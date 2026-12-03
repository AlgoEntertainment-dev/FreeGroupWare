/** ログイン後の共通レイアウト（ヘッダー＋その下の横のメニュー＋本文）。 */
import { useState } from 'react'
import { Link, NavLink, Outlet, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { useSession } from '../app/SessionContext'
import { clearOfflineCache } from '../app/pwa'
import { Badge, Notice } from './ui'
import { RestorePendingBanner } from './RestorePendingBanner'
import { HeaderSearch } from './HeaderSearch'
import { PrintMeta } from './PrintMeta'
import { ScreenHelpLink } from './ScreenHelpLink'
import { TestClockBanner } from './TestClockBanner'
import { TopNav } from './TopNav'
import { applyNavOrder, visibleNav } from './navMenu'
import { DEMO_MODE } from '../demo/demoMode'

/* ------------------------------------------------ 画面の左上に出すもの */

/**
 * 会社の「画面の左上に出すもの」（サーバーの GET /api/company/brand の応答）。
 *
 * 製品の名前（session.branding）とは別のもの。ここにあるのは、その会社の名前と、その会社の画像である。
 */
export interface CompanyBrand {
  /** 選び方（name = 会社名・logo = 会社の画像） */
  display: 'name' | 'logo'
  /** 登録した会社名（空のこともある） */
  company_name: string
  /** 画像を登録しているか。shows_logo は、いまの選び方で実際に画像が出るか */
  has_logo: boolean
  shows_logo: boolean
  /** 画像の印（差し替えたら変わる。画像が無ければ空） */
  logo_version: string
  logo_original_name: string
  logo_size_bytes: number
  logo_content_type: string
  logo_updated_at: string
  /** 登録できる画像の決まり（会社情報の画面の案内に使う） */
  limits: { max_bytes: number; max_label: string; allowed_ext: string[]; allowed_text: string }
}

/** 会社の画像の場所。印を付けて、差し替えたときにブラウザが古い画像を出し続けないようにする。 */
export function companyLogoUrl(version: string): string {
  return version ? `/api/company/logo?v=${encodeURIComponent(version)}` : '/api/company/logo'
}

/**
 * 左上に出すものを決める。
 *
 * 1. 「会社画像を表示」を選んでいて、画像があり、読めたときは、その画像
 * 2. そうでなければ、登録した会社名（画像が未登録・壊れている・読めないときも、ここへ戻る）
 * 3. 会社名も空なら、製品名（左上が空白にならないように）
 */
export function appBrandView(
  brand: CompanyBrand | undefined | null,
  productName: string,
  logoBroken = false,
): { kind: 'logo'; src: string; alt: string } | { kind: 'text'; text: string } {
  const companyName = (brand?.company_name ?? '').trim()
  const text = companyName || productName
  if (!brand || brand.display !== 'logo' || !brand.has_logo || logoBroken) {
    return { kind: 'text', text }
  }
  return { kind: 'logo', src: companyLogoUrl(brand.logo_version), alt: text }
}

/**
 * 左上の中身（会社名か、会社の画像）。
 *
 * 画像が読めなかったときは会社名へ戻す（左上が空白にならず、画面も落ちない）。
 * 読めなかったのは「その版の画像」なので、差し替えたらもう一度試す。
 */
export function AppBrand({ brand, productName }: { brand?: CompanyBrand | null; productName: string }) {
  const [brokenVersion, setBrokenVersion] = useState('')
  const broken = Boolean(brand?.logo_version) && brand?.logo_version === brokenVersion
  const view = appBrandView(brand, productName, broken)
  if (view.kind === 'text') return <>{view.text}</>
  return (
    <img
      src={view.src}
      alt={view.alt}
      className="appbar-logo"
      /* ヘッダーの高さ（56px）に収める。縦横の比は変えない */
      style={{ display: 'block', maxHeight: 40, maxWidth: 220, width: 'auto', height: 'auto', objectFit: 'contain' }}
      onError={() => setBrokenVersion(brand?.logo_version ?? '')}
    />
  )
}

export function Layout() {
  const session = useSession()
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  // 画面の左上に出すもの（会社名か、会社の画像）。ログインしていればだれでも取れる。
  // まだ取れていないあいだ・取れなかったときは、製品名のまま出す（左上が空白にならないように）
  const brand = useQuery({
    queryKey: ['company-brand'],
    queryFn: () => api.get<CompanyBrand>('/api/company/brand'),
    staleTime: 60_000,
  })

  const logout = useMutation({
    mutationFn: () => api.post('/api/auth/logout'),
    onSuccess: async () => {
      // 自分でログアウトしたときは、ログインが切れたとき（refresh は「ログインの期限が切れました」の案内を出して画面を残す）とは違う。
      // 表示中の読み込みを止め、ログインしていない状態をすぐ当ててから（endSession は画面のデータも消す）、ログインの画面へ移る。
      // 前は refresh を呼んでいたため期限切れとして扱われ、画面が残ったまま「ログインの期限が切れました」と出ていた
      await queryClient.cancelQueries()
      session.endSession()
      // 共有の端末で次に使う人へ残さないよう、控えてある画面の入れ物も消す
      clearOfflineCache()
      navigate('/login', { replace: true })
    },
  })

  // モジュールが増えても迷わないよう、用途ごとの大分類に分ける（要件 12）。使える画面が無い大分類は出さない
  // 並びは、本人が長押しで並べ替えた順（並べ替えた直後は、保存の返事を待たずにこの画面の順を使う）
  const [movedOrder, setMovedOrder] = useState<{ user: number | undefined; keys: string[] } | null>(null)
  const [orderNote, setOrderNote] = useState('')
  const userId = session.user?.id
  const navOrder = movedOrder && movedOrder.user === userId ? movedOrder.keys : session.navOrder
  const categories = applyNavOrder(visibleNav(
    { can: session.can, hasModule: session.hasModule, scopeOf: (p) => session.permissions[p] },
  ), navOrder)
  const saveNavOrder = (keys: string[]) => {
    setMovedOrder({ user: userId, keys })
    setOrderNote('')
    api.put('/api/me/nav-order', { keys }).then(
      () => {},
      () => {
        // お試し版は保存しない（この画面を開いているあいだだけ、並べ替えた順で出す）
        if (!DEMO_MODE) setOrderNote('メニューの並びを保存できませんでした。もう一度並べ替えるか、画面を開き直してください。')
      },
    )
  }

  // 本人の操作（パスワード変更・ログアウト）。広い画面はヘッダーに、狭い画面はメニューの中に置く
  const accountActions = (
    <>
      <NavLink to="/password" className="btn btn-sm">
        パスワード変更
      </NavLink>
      {/* ログイン中の端末（なくした端末・共有の端末を解除する） */}
      <NavLink to="/sessions" className="btn btn-sm">
        ログイン中の端末
      </NavLink>
      <button
        type="button"
        className="btn btn-sm"
        onClick={() => logout.mutate()}
        disabled={logout.isPending}
      >
        ログアウト
      </button>
    </>
  )

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">本文へ移動</a>
      <header className="appbar">
        <div className="appbar-inner">
          <Link to="/" className="appbar-brand" title={brand.data?.company_name || session.branding.displayName}>
            <AppBrand brand={brand.data} productName={session.branding.displayName} />
          </Link>
          {/* 全データから検索（ログインしていればだれでも。見られる記録だけが出る） */}
          <HeaderSearch />
          <div className="appbar-spacer" />
          <div className="appbar-user">
            <strong>{session.user?.display_name}</strong>
            <span>
              {(session.user?.roles ?? []).map((r) => (
                <Badge key={r} tone="gray">{roleLabel(r)}</Badge>
              ))}
            </span>
          </div>
          {/* 狭い画面（スマートフォン）では、ここではなくメニューの中に出す */}
          <div className="appbar-account">{accountActions}</div>
        </div>
      </header>

      <TopNav
        categories={categories}
        counts={{ approvals: session.pendingApprovals, notifications: session.unreadNotifications, mail: session.unreadMail }}
        onReorder={saveNavOrder}
        account={
          <>
            <span className="who">{session.user?.display_name}</span>
            {accountActions}
          </>
        }
      />

      <main className="content" id="main-content" tabIndex={-1}>
        <PrintMeta />
        {orderNote ? <div role="alert"><Notice tone="warn"><p className="mb-0">{orderNote}</p></Notice></div> : null}
        {/* バックアップから戻す準備のあいだ（登録・変更を止めている。全員） */}
        <RestorePendingBanner />
        <TestClockBanner />
        {/* 画面ごとの「この画面のヘルプ」（その画面の手順の項目があり、見る人が使えるときだけ） */}
        <ScreenHelpLink />
        <Outlet />
      </main>
    </div>
  )
}

export function roleLabel(code: string): string {
  switch (code) {
    case 'admin': return '管理者'
    case 'approver': return '承認者'
    case 'employee': return '一般社員'
    case 'viewer': return '閲覧専用'
    default: return code
  }
}
