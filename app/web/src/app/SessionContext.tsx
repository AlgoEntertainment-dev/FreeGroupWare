/**
 * ログイン状態・権限・製品名を画面全体へ供給する。
 *
 * 製品名はここ（サーバーから取得した値）だけを参照する。
 * 画面のどこにも製品名の文字列リテラルを書かない。
 *
 * 親機とのつながり
 *   - 定期の読み直し（60 秒ごと）や保存が親機に届かなくても、画面と入力は消さない。つながりが切れた印を立て、
 *     間を空けながら（2・4・8・15・30 秒）自動でつなぎ直す。つながったら印を下ろす
 *   - ログインが切れた（401・読み直しで「ログインしていない」）ときは、ログインし直しの案内を出す。
 *     案内の「ログイン画面へ」を押すまで画面は消さない（まだ保存していない入力を写しておける）
 *   - 別のタブで別の人がログインしたら、この画面のまま保存しないよう案内する（親機も X-Gyomu-User で断る）
 *   - 親機の時刻から、このパソコンの時計とのずれを求める（api/clock.ts）
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  api, onAccessChange, onConnectionChange, onUnauthorized, rememberAccessStamp, setExpectedUser,
} from '../api/client'
import { clockSkewMinutes, setServerClock } from '../api/clock'
import { DEMO_MODE } from '../demo/demoMode'
import type { Bootstrap, CurrentUser, RestorePendingInfo } from '../api/types'
import type { EraseResult } from '../api/erase'

/** 親機とのつながり。 */
export interface ConnectionState {
  /** 親機とつながらない（読み直し・保存が届かなかった） */
  lost: boolean
  /** 次につなぎ直す時刻（Date.now() の値。つながっていれば null） */
  nextRetryAt: number | null
  /** つながりが戻った直後（「親機とつながりました」を少しの間出す） */
  recovered: boolean
}

interface SessionValue {
  loading: boolean
  setupCompleted: boolean
  /** はじめての起動で、業務データの保存場所がまだ決まっていない（はじめの設定の最初に決める） */
  storageRequired: boolean
  authenticated: boolean
  user: CurrentUser | null
  permissions: Record<string, string>
  enabledModules: Set<string>
  unreadNotifications: number
  pendingApprovals: number
  /** 未読の社内メールの数（お知らせの未読とは別。社内メールを使っていて、見る権限がある人だけ親機が返す） */
  unreadMail: number
  branding: {
    displayName: string
    shortName: string
    themeColor: string
    tagline: string
  }
  version: string
  /** 会社のデータの全消去を予約している（ほかの操作は親機が断る。画面は案内だけを出す）。 */
  eraseScheduled: boolean
  /** バックアップから戻す準備をしている（登録・変更を止めている。親機のアプリを起動し直すと戻す）。 */
  restorePending: RestorePendingInfo | null
  /** 全消去のあとの、はじめての起動の画面に出す結果。 */
  eraseResult: EraseResult | null
  /** 上のメニューの大分類の並び（本人が長押しで並べ替えた順。空なら決まった順）。 */
  navOrder: string[]
  /** ヘルプの案内を閉じる（「ヘルプを見る」「あとで」のどちらでも。以後は出さない）。 */
  /** 権限を持っているか。画面の出し分けにのみ使う（アクセス制御はサーバー側で行う）。 */
  can: (permission: string) => boolean
  /** モジュールが有効か。 */
  hasModule: (moduleId: string) => boolean
  /** 状態を読み直す。 */
  refresh: () => Promise<void>
  /** 親機とのつながり。 */
  connection: ConnectionState
  /** いますぐつなぎ直す。 */
  reconnect: () => void
  /** ログインが切れた（ログインし直しの案内を出す。画面はまだ消さない）。 */
  sessionExpired: boolean
  /** 別のタブで、ログインしている人が変わった。 */
  userChanged: boolean
  /** ログイン画面へ進む（案内の「ログイン画面へ」。ここで初めて画面を切り替える）。 */
  endSession: () => void
  /** このパソコンの時計と親機の時計のずれ（分。小さければ 0）。 */
  clockSkewMinutes: number
}

const SessionContext = createContext<SessionValue | null>(null)

/** 並びを決めていないとき（描くたびに別の空の並びを作らない） */
const NO_ORDER: string[] = []

const FALLBACK_BRANDING = {
  displayName: '',
  shortName: '',
  themeColor: '#1f6f3f',
  tagline: '',
}

/** 画面を開いたままのときに、状態（権限・件数）を読み直す間隔 */
const REFRESH_INTERVAL_MS = 60_000
/** 画面へ戻ったとき（フォーカス）の読み直しを、続けて何度もしないための間 */
const FOCUS_REFRESH_GAP_MS = 5_000
/** つながらないときに、つなぎ直すまでの間（だんだん空ける） */
export const RETRY_STEPS_MS = [2_000, 4_000, 8_000, 15_000, 30_000]
/** 状態の読み直しの時間切れ（ふつうの要求より短く。つながらないことに早く気づくため） */
const BOOTSTRAP_TIMEOUT_MS = 15_000
/** 「親機とつながりました」を出しておく長さ */
const RECOVERED_NOTICE_MS = 4_000

export function SessionProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient()
  const [loading, setLoading] = useState(true)
  const [boot, setBoot] = useState<Bootstrap | null>(null)
  const bootRef = useRef<Bootstrap | null>(null)
  /** ログインが切れた・利用者が変わったときの、まだ画面に当てていない最新の状態 */
  const pendingBoot = useRef<Bootstrap | null>(null)
  const inFlight = useRef<Promise<void> | null>(null)
  const lastRefresh = useRef(0)
  const failures = useRef(0)
  const [connection, setConnection] = useState<ConnectionState>({ lost: false, nextRetryAt: null, recovered: false })
  const [sessionExpired, setSessionExpired] = useState(false)
  const [userChanged, setUserChanged] = useState(false)
  const [skew, setSkew] = useState(0)

  const applyBoot = useCallback((data: Bootstrap | null) => {
    bootRef.current = data
    // 状態を変える要求に「この画面の利用者」を付ける（別のタブで入れ替わったら親機が断る）
    setExpectedUser(data?.authenticated ? data.user?.id : null)
    setBoot(data)
  }, [])

  const markLost = useCallback(() => {
    failures.current += 1
    const wait = RETRY_STEPS_MS[Math.min(failures.current - 1, RETRY_STEPS_MS.length - 1)] ?? 30_000
    setConnection({ lost: true, nextRetryAt: Date.now() + wait, recovered: false })
  }, [])

  const markOk = useCallback(() => {
    if (failures.current === 0) return
    failures.current = 0
    setConnection({ lost: false, nextRetryAt: null, recovered: true })
  }, [])

  const refresh = useCallback(async () => {
    if (inFlight.current) return inFlight.current
    const run = (async () => {
      const sentAt = Date.now()
      try {
        const data = await api.get<Bootstrap>('/api/bootstrap', { timeoutMs: BOOTSTRAP_TIMEOUT_MS })
        setServerClock(data.server_time, sentAt, Date.now())
        // お試し版は、記録した日を「今日」として見せる（時計のずれは知らせない）
        setSkew(DEMO_MODE ? 0 : clockSkewMinutes())
        rememberAccessStamp(data.access_stamp)
        markOk()
        const prev = bootRef.current
        if (prev?.authenticated && prev.user) {
          if (!data.authenticated) {
            // ログインが切れた。画面は残したまま、ログインし直しの案内を出す
            pendingBoot.current = data
            setSessionExpired(true)
            return
          }
          if (data.user && data.user.id !== prev.user.id) {
            // 別のタブで別の人がログインした。この画面の入力を、別の人の操作として保存しない
            pendingBoot.current = data
            setUserChanged(true)
            return
          }
          // 同じ人のまま（別のタブでログインし直した場合も含む）。案内を下ろす
          setSessionExpired(false)
          setUserChanged(false)
        }
        applyBoot(data)
      } catch {
        // 親機に接続できない。画面と入力は消さずに、つなぎ直すのを待つ（初めての読み込みなら案内の画面を出す）
        markLost()
      } finally {
        lastRefresh.current = Date.now()
        setLoading(false)
      }
    })()
    inFlight.current = run
    try {
      await run
    } finally {
      inFlight.current = null
    }
  }, [applyBoot, markLost, markOk])

  useEffect(() => {
    void refresh()
  }, [refresh])

  // つながらないあいだは、間を空けながら自動でつなぎ直す
  useEffect(() => {
    if (!connection.lost || connection.nextRetryAt === null) return
    const t = window.setTimeout(() => { void refresh() }, Math.max(0, connection.nextRetryAt - Date.now()))
    return () => window.clearTimeout(t)
  }, [connection, refresh])

  // 「親機とつながりました」は少しの間だけ出す
  useEffect(() => {
    if (!connection.recovered) return
    const t = window.setTimeout(() => setConnection((c) => ({ ...c, recovered: false })), RECOVERED_NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [connection.recovered])

  // どの要求でも、つながらなかったらすぐに確かめ（つなぎ直しを始め）、返事が届いたら印を下ろす
  useEffect(() => onConnectionChange((e) => {
    if (e === 'ok') {
      markOk()
    } else if (failures.current === 0) {
      void refresh()
    }
  }), [markOk, refresh])

  // ログインが切れた（401）。画面は消さずに案内する
  useEffect(() => onUnauthorized(() => {
    if (bootRef.current?.authenticated) setSessionExpired(true)
  }), [])

  const reconnect = useCallback(() => {
    void refresh()
  }, [refresh])

  const endSession = useCallback(() => {
    const cur = bootRef.current
    const next = pendingBoot.current
      ?? (cur ? { ...cur, authenticated: false, user: undefined, permissions: {}, enabled_modules: [] } : null)
    pendingBoot.current = null
    setSessionExpired(false)
    setUserChanged(false)
    // 前の人の一覧・詳細を、ログインし直したあとに見せない
    queryClient.clear()
    applyBoot(next)
  }, [applyBoot, queryClient])


  // 権限が変わった（応答の印が変わった・権限が無いと言われた）ら、状態を読み直し、開いている画面のデータも取り直す。
  // 取り直すと、使えなくなった画面はサーバーが断り、メニューからも消える
  useEffect(() => onAccessChange((reason) => {
    void refresh().then(() => {
      if (reason === 'stamp') void queryClient.invalidateQueries()
    })
  }), [refresh, queryClient])

  // 開いたままの画面でも、一定の間隔と、画面へ戻ったときに読み直す（権限・承認待ち・未読の件数）
  useEffect(() => {
    const tick = () => {
      if (document.visibilityState === 'visible') void refresh()
    }
    const onFocus = () => {
      if (Date.now() - lastRefresh.current > FOCUS_REFRESH_GAP_MS) void refresh()
    }
    const timer = window.setInterval(tick, REFRESH_INTERVAL_MS)
    window.addEventListener('focus', onFocus)
    document.addEventListener('visibilitychange', onFocus)
    // ブラウザがネットワークにつながり直したら、すぐに確かめる
    window.addEventListener('online', onFocus)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener('focus', onFocus)
      document.removeEventListener('visibilitychange', onFocus)
      window.removeEventListener('online', onFocus)
    }
  }, [refresh])

  // 製品名をブラウザのタブと基調色へ反映する。
  // 基調色は、スマートフォンのブラウザの上の帯の色（theme-color）にも当てる
  useEffect(() => {
    const name = boot?.branding.display_name
    if (name) document.title = name
    const color = boot?.branding.theme_color
    if (color) {
      document.documentElement.style.setProperty('--brand', color)
      let meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]')
      if (!meta) {
        meta = document.createElement('meta')
        meta.name = 'theme-color'
        document.head.appendChild(meta)
      }
      meta.content = color
    }
  }, [boot])

  const value = useMemo<SessionValue>(() => {
    const permissions = boot?.permissions ?? {}
    const enabled = new Set(boot?.enabled_modules ?? [])

    return {
      loading,
      setupCompleted: boot?.setup_completed ?? false,
      storageRequired: boot?.storage_required ?? false,
      authenticated: boot?.authenticated ?? false,
      user: boot?.user ?? null,
      permissions,
      enabledModules: enabled,
      unreadNotifications: boot?.unread_notifications ?? 0,
      pendingApprovals: boot?.pending_approvals ?? 0,
      unreadMail: boot?.unread_mail ?? 0,
      branding: boot
        ? {
            displayName: boot.branding.display_name,
            shortName: boot.branding.short_name,
            themeColor: boot.branding.theme_color,
            tagline: boot.branding.tagline,
          }
        : FALLBACK_BRANDING,
      version: boot?.version ?? '',
      eraseScheduled: boot?.erase_scheduled ?? false,
      restorePending: boot?.restore_pending ?? null,
      eraseResult: boot?.erase_result ?? null,
      navOrder: boot?.nav_order ?? NO_ORDER,
      can: (permission: string) => permission in permissions,
      hasModule: (moduleId: string) => enabled.has(moduleId),
      refresh,
      connection,
      reconnect,
      sessionExpired,
      userChanged,
      endSession,
      clockSkewMinutes: skew,
    }
  }, [boot, loading, refresh, connection, reconnect, sessionExpired, userChanged, endSession, skew])

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>
}

export function useSession(): SessionValue {
  const ctx = useContext(SessionContext)
  if (!ctx) {
    throw new Error('SessionProvider の外で useSession が呼ばれました')
  }
  return ctx
}
