/**
 * 上の横のメニュー（ヘッダーの下に置く）。
 *
 * - 大分類を横に 1 列で並べる。幅が足りなければ、入りきらない大分類を右端の「その他」へ移す（2026-09-28）。
 *   「その他」を開くと、移した大分類とその画面がすべて出る（文字を小さくしない・はみ出した部分を隠さない）。
 *   どこまで並べるかは、画面の幅（表示の倍率）だけで決まる。画面の切り替え・件数・開け閉めでは変わらない
 * - 大分類の幅は、画面を切り替えても変わらない（いまの大分類は太字になるが、太字の幅をいつも取ってある〈2026-09-27〉）。
 *   件数の印を出しうる大分類は、件数が 0 のときも印の場所（決まった幅）を取る。100 以上は「99+」（読み上げは正しい数）
 * - 大分類にカーソルを合わせる（または押す）と、そのすぐ下に画面の一覧を縦に出す。本文の上に重ねるので、本文は動かない
 * - 大分類から一覧へカーソルを動かす途中で閉じないよう、離れてから少し待って閉じる
 * - キーボード: Tab で大分類へ、Enter・Space で開く、←→ で隣の大分類、↓ で一覧を開いて先頭へ、一覧の中は ↑↓（Home・End）、
 *   Esc で閉じて、もとの大分類へ戻る。開いているかは aria-expanded で伝える
 * - タッチ: 押すと開き、もう一度押すか外側を押すと閉じる
 * - 右端の大分類でも、一覧が画面の外へはみ出さないように左へずらす
 * - スマートフォンの幅（768px 未満）では、「メニュー」を押すと縦の並びで開く。このときは「その他」を使わず、
 *   すべての大分類を縦に並べる。画面を移る・Esc で閉じる。account には、名前・パスワード変更・ログアウト（狭い画面では上のヘッダーに出さない）が入る
 * - 並べ替え（2026-11-24）: 大分類を長押し（指でもマウスでも）すると持ち上がり、そのまま動かして離すと、その順になる（本人の分だけ保存）。
 *   長押しの前に指が動いたら、ふつうのスクロール・押す操作のまま。キーボードでは Alt を押しながら ←→（狭い画面では ↑↓）。
 *   Esc で並べ替えをやめる。「その他」に入った大分類は、並びの後ろのまま（横に並んだ大分類だけを動かせる）
 */
import { Fragment, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { FocusEvent, KeyboardEvent, MouseEvent, PointerEvent, ReactNode } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { canHaveCount, countText, dropIndex, findCurrent, groupItems, moveKey, panelKeyTarget, panelShift, splitOverflow, topKeyAction } from './navMenu'
import type { NavBadge, NavCategory, NavItem } from './navMenu'

/** カーソルが通り過ぎただけで開かないように、少し待ってから開く */
const OPEN_DELAY_MS = 80
/** 大分類から一覧へ動かす途中で閉じないように、離れてから少し待って閉じる */
const CLOSE_DELAY_MS = 320
/** 「その他」の鍵（大分類の鍵と重ならない名前） */
export const MORE_KEY = '__more'
/** 「その他」の画面がこれより多ければ、一覧を段に分けて並べる（縦に長くなりすぎないように） */
const WIDE_MORE_LINKS = 12
/** 「メニュー」を押して開く縦の並びにする幅（styles.css の @media と同じ） */
const NARROW_QUERY = '(max-width: 767px)'
/** これだけ押し続けると、並べ替えが始まる */
const LONG_PRESS_MS = 450
/** 長押しの途中で、これより動いたら並べ替えにしない（スクロール・ふつうの押す操作） */
const PRESS_SLOP_PX = 8

interface Props {
  categories: NavCategory[]
  /** 件数の印（承認待ち・未読のお知らせ・未読の社内メール。お知らせと社内メールは別に数える） */
  counts: Record<NavBadge, number>
  /** 狭い画面で、メニューの下に出すもの（名前・パスワード変更・ログアウト） */
  account?: ReactNode
  /** 最初の描画で横に並べる大分類の数（省略すれば、すべて。幅を測ったあとは、幅で決める） */
  initialVisibleCount?: number
  /** 長押しで並べ替えたときに、新しい大分類の並び（鍵の順。「その他」に入ったものも後ろに含む）を受け取る。省略すれば並べ替えない */
  onReorder?: (keys: string[]) => void
}

const COUNT_WORDS: Record<NavBadge, string> = { approvals: '承認待ち', notifications: '未読', mail: '未読の社内メール' }

/** 大分類の件数の印の合計（大分類そのものの件数と、画面の一覧の件数）と、その読み上げの言葉。 */
function categoryCount(c: NavCategory, counts: Record<NavBadge, number>): { count: number; word: string } {
  let count = 0
  let word = ''
  const add = (badge: NavBadge | undefined) => {
    if (!badge) return
    const n = counts[badge] ?? 0
    if (n > 0 && word === '') word = COUNT_WORDS[badge]
    count += n
  }
  add(c.badge)
  for (const it of c.items) add(it.badge)
  return { count, word }
}

/** 件数の印（決まった幅の場所の中に出す。0 なら場所だけ）。 */
function CountSlot({ count, word }: { count: number; word: string }) {
  return (
    <span className="topnav-count">
      {count > 0 ? (
        <span className="badge badge-count" title={`${word} ${count} 件`}>
          <span aria-hidden="true">{countText(count)}</span>
          <span className="sr-only">{word} {count} 件</span>
        </span>
      ) : null}
    </span>
  )
}

/** 大分類の中身（名前・開く印・件数の印の場所）。並びの項目と、幅を測る写しで同じものを使う。
 * 名前だけを項目の真ん中に置き、開く印と件数の印は名前のすぐ右に添える（幅に入れない。styles.css） */
function TopInner({ label, slot, caret }: { label: string; slot: ReactNode | null; caret: boolean }) {
  return (
    <span className="topnav-name">
      <span className="topnav-label" data-label={label}>{label}</span>
      {caret ? <span className="topnav-caret" aria-hidden="true">▾</span> : null}
      {slot}
    </span>
  )
}

/** 狭い画面（メニューを押して開く縦の並び）か。 */
function subscribeNarrow(onChange: () => void): () => void {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {}
  const mq = window.matchMedia(NARROW_QUERY)
  if (typeof mq.addEventListener === 'function') {
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }
  // 古い Safari（addEventListener の無い MediaQueryList）
  mq.addListener(onChange)
  return () => mq.removeListener(onChange)
}
function narrowNow(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(NARROW_QUERY).matches
}

interface PanelProps {
  items: NavItem[]
  currentTo: string | undefined
  counts: Record<NavBadge, number>
  onPick: () => void
  /** 見出しの id の頭（ページの中で重ならないように） */
  idPrefix: string
}

/** 画面の一覧（見出しがあれば、見出しごとに分けて出す）。 */
export function PanelItems({ items, currentTo, counts, onPick, idPrefix }: PanelProps) {
  const links = (list: NavItem[]) =>
    list.map((item) => {
      const here = currentTo === item.to
      return (
        <li key={item.to}>
          <Link
            to={item.to}
            className={here ? 'is-current' : undefined}
            aria-current={here ? 'page' : undefined}
            onClick={onPick}
          >
            <span className="nav-icon" aria-hidden="true">{item.icon}</span>
            <span>{item.label}</span>
            {item.badge && counts[item.badge] > 0 ? (
              <span className="badge badge-count" title={`${COUNT_WORDS[item.badge]} ${counts[item.badge]} 件`}>
                <span aria-hidden="true">{countText(counts[item.badge])}</span>
                <span className="sr-only">{COUNT_WORDS[item.badge]} {counts[item.badge]} 件</span>
              </span>
            ) : null}
          </Link>
        </li>
      )
    })
  return (
    <>
      {groupItems(items).map((g, i) => {
        if (g.label === null) return <Fragment key={`${idPrefix}-n${i}`}>{links(g.items)}</Fragment>
        const headId = `${idPrefix}-g${i}`
        return (
          <li key={headId} className="topnav-group">
            <span className="topnav-group-head" id={headId}>{g.label}</span>
            <ul className="topnav-sublist" aria-labelledby={headId}>{links(g.items)}</ul>
          </li>
        )
      })}
    </>
  )
}

/** 「その他」の中身（入りきらない大分類。画面の一覧のある大分類は、見出しとその画面）。 */
export function MoreItems({ overflow, current, counts, onPick }: {
  overflow: NavCategory[]
  current: { category: string; to: string } | null
  counts: Record<NavBadge, number>
  onPick: () => void
}) {
  return (
    <>
      {overflow.map((c) => {
        if (c.to) {
          const here = current?.category === c.key
          const { count, word } = categoryCount(c, counts)
          return (
            <li key={c.key}>
              <Link to={c.to} className={here ? 'is-current' : undefined} aria-current={here ? 'page' : undefined} onClick={onPick}>
                <span className="nav-icon" aria-hidden="true">{c.icon}</span>
                <span>{c.label}</span>
                {count > 0 ? (
                  <span className="badge badge-count" title={`${word} ${count} 件`}>
                    <span aria-hidden="true">{countText(count)}</span>
                    <span className="sr-only">{word} {count} 件</span>
                  </span>
                ) : null}
              </Link>
            </li>
          )
        }
        const headId = `topnav-more-${c.key}`
        return (
          <li key={c.key} className={`topnav-group${current?.category === c.key ? ' is-current' : ''}`}>
            <span className="topnav-group-head" id={headId}>{c.label}</span>
            <ul className="topnav-sublist" aria-labelledby={headId}>
              <PanelItems items={c.items} currentTo={current?.category === c.key ? current.to : undefined}
                counts={counts} onPick={onPick} idPrefix={headId} />
            </ul>
          </li>
        )
      })}
    </>
  )
}

/** 幅を測る写しの目印（大分類の並び・件数の印の有無・開く印の有無が変わったら測り直す）。 */
function layoutSignature(categories: NavCategory[]): string {
  return categories.map((c) => `${c.key}:${c.label}:${c.to ? 'L' : 'P'}:${canHaveCount(c) ? 'C' : ''}`).join('|')
}

function px(v: string): number {
  const n = parseFloat(v)
  return Number.isFinite(n) ? n : 0
}

export function TopNav({ categories, counts, account, initialVisibleCount, onReorder }: Props) {
  const { pathname } = useLocation()
  const narrow = useSyncExternalStore(subscribeNarrow, narrowNow, () => false)
  const [openKey, setOpenKey] = useState<string | null>(null)
  /** 狭い画面で、「メニュー」を押して開いているか（広い画面では、この印は効かない） */
  const [drawerOpen, setDrawerOpen] = useState(false)
  /** 押して開いた（カーソルが離れても閉じない） */
  const [pinned, setPinned] = useState(false)
  const [shift, setShift] = useState(0)
  /** 横に並べる大分類の数（残りは「その他」） */
  const [visibleCount, setVisibleCount] = useState(initialVisibleCount ?? categories.length)
  const rootRef = useRef<HTMLElement | null>(null)
  const toggleRef = useRef<HTMLButtonElement | null>(null)
  const listRef = useRef<HTMLUListElement | null>(null)
  const measureRef = useRef<HTMLUListElement | null>(null)
  const timerRef = useRef<number | undefined>(undefined)
  const topRefs = useRef(new Map<string, HTMLElement>())
  const panelRefs = useRef(new Map<string, HTMLUListElement>())
  const focusAfterOpen = useRef<'first' | 'last' | null>(null)

  /** 並べ替えの途中: 動かしている大分類と、いまの仮の並び（横に並んだ大分類の鍵） */
  const [dragKey, setDragKey] = useState<string | null>(null)
  const [dragOrder, setDragOrder] = useState<string[] | null>(null)
  const [reorderNote, setReorderNote] = useState('')
  const pressRef = useRef<{ x: number; y: number; timer: number; touch: boolean } | null>(null)
  /** 並べ替えを終えた直後の「押した」を、画面の移動・一覧の開け閉めにしない */
  const swallowClick = useRef(false)

  const current = findCurrent(categories, pathname)
  const baseShown = narrow ? categories : categories.slice(0, Math.min(visibleCount, categories.length))
  const shown = dragOrder
    ? dragOrder.map((k) => baseShown.find((c) => c.key === k)).filter((c): c is NavCategory => c !== undefined)
    : baseShown
  const overflow = narrow ? [] : categories.slice(baseShown.length)
  /** 横の並びの鍵（大分類と、あれば「その他」） */
  const rowKeys = [...shown.map((c) => c.key), ...(overflow.length > 0 ? [MORE_KEY] : [])]
  const moreCount = overflow.reduce(
    (acc, c) => {
      const x = categoryCount(c, counts)
      return { count: acc.count + x.count, word: acc.word || x.word }
    },
    { count: 0, word: '' },
  )
  const moreHasSlot = overflow.some(canHaveCount)
  const moreIsCurrent = overflow.some((c) => c.key === current?.category)
  const signature = layoutSignature(categories)

  const hasPanel = (key: string) =>
    key === MORE_KEY ? overflow.length > 0 : (categories.find((c) => c.key === key)?.items.length ?? 0) > 0

  // 横に並べる数を、幅から決める（狭い画面では「その他」を使わない）。
  // 並べられる幅（画面の幅・表示の倍率）と、大分類それぞれの幅（文字の大きさ）が変わったときだけ測り直す
  useLayoutEffect(() => {
    if (narrow) {
      setVisibleCount(categories.length)
      return
    }
    const list = listRef.current
    const meas = measureRef.current
    if (!list || !meas) return
    const count = categories.length
    const hasCount = categories.map(canHaveCount)
    const compute = () => {
      const cs = getComputedStyle(list)
      const available = list.clientWidth - px(cs.paddingLeft) - px(cs.paddingRight)
      const nodes = Array.from(meas.children) as HTMLElement[]
      const width = (i: number) => nodes[i]?.getBoundingClientRect().width ?? 0
      const widths = Array.from({ length: count }, (_, i) => width(i))
      // 測れない（画面に出ていない）ときは、すべて並べたまま（入りきらなければ折り返す）
      if (available <= 0 || widths.every((w) => w === 0)) {
        setVisibleCount(count)
        return
      }
      // どの大分類も、いちばん広い大分類（「その他」を含む）の幅にそろえる（styles.css の --topnav-cell）
      const cell = Math.ceil(Math.max(...widths, width(count), width(count + 1)))
      list.style.setProperty('--topnav-cell', `${cell}px`)
      setVisibleCount(splitOverflow({
        widths, hasCount, available, gap: px(cs.columnGap),
        moreWidth: width(count), moreWidthWithCount: width(count + 1), equal: true,
      }))
    }
    compute()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', compute)
      return () => window.removeEventListener('resize', compute)
    }
    const ro = new ResizeObserver(() => compute())
    ro.observe(list)
    ro.observe(meas)
    return () => ro.disconnect()
    // categories は signature で見る（中身の同じ並びを、描くたびに測り直さない）
  }, [narrow, signature])

  // 並べる数が変わったら（画面の幅が変わった）、開いている一覧を閉じる（開いていた大分類が「その他」へ移ることがある）
  useEffect(() => {
    setOpenKey(null)
    setPinned(false)
  }, [visibleCount, narrow])

  const clearTimer = () => {
    if (timerRef.current !== undefined) {
      window.clearTimeout(timerRef.current)
      timerRef.current = undefined
    }
  }

  const panelLinks = (key: string) =>
    Array.from(panelRefs.current.get(key)?.querySelectorAll<HTMLAnchorElement>('a') ?? [])

  const focusPanel = (key: string, which: 'first' | 'last') => {
    const links = panelLinks(key)
    ;(which === 'first' ? links[0] : links[links.length - 1])?.focus()
  }

  const openMenu = (key: string, pin: boolean, focus: 'first' | 'last' | null = null) => {
    clearTimer()
    setPinned(pin)
    if (openKey === key) {
      if (focus) focusPanel(key, focus)
      return
    }
    focusAfterOpen.current = focus
    setOpenKey(key)
  }

  const closeMenu = (returnFocus = false) => {
    clearTimer()
    const key = openKey
    setOpenKey(null)
    setPinned(false)
    if (returnFocus && key) topRefs.current.get(key)?.focus()
  }

  // 外側を押す・Esc で閉じる（最新の閉じ方を使う）
  const closeRef = useRef(closeMenu)
  closeRef.current = closeMenu
  const openKeyRef = useRef(openKey)
  openKeyRef.current = openKey
  useEffect(() => {
    if (!openKey) return
    const onPointerDown = (e: globalThis.PointerEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) closeRef.current()
    }
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') closeRef.current(rootRef.current?.contains(document.activeElement) ?? false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [openKey])

  // 狭い画面の「メニュー」は、Esc で閉じて「メニュー」のボタンへ戻る（一覧が開いていれば、先に一覧だけを閉じる）
  useEffect(() => {
    if (!drawerOpen) return
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape' || openKeyRef.current) return
      setDrawerOpen(false)
      toggleRef.current?.focus()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [drawerOpen])

  // 画面を移ったら閉じる（狭い画面の「メニュー」も閉じる）
  useEffect(() => {
    setOpenKey(null)
    setPinned(false)
    setDrawerOpen(false)
  }, [pathname])

  useEffect(() => () => clearTimer(), [])

  // 開いた一覧の位置（右端からはみ出さないように）と、キーボードで開いたときの移り先
  useLayoutEffect(() => {
    if (!openKey) return
    const place = () => {
      const panel = panelRefs.current.get(openKey)
      const anchor = topRefs.current.get(openKey)?.parentElement
      if (!panel || !anchor) return
      const a = anchor.getBoundingClientRect()
      const width = panel.getBoundingClientRect().width
      setShift(panelShift(a.left, width, document.documentElement.clientWidth))
    }
    place()
    if (focusAfterOpen.current) {
      focusPanel(openKey, focusAfterOpen.current)
      focusAfterOpen.current = null
    }
    window.addEventListener('resize', place)
    return () => window.removeEventListener('resize', place)
  }, [openKey])

  const setTop = (key: string) => (el: HTMLElement | null) => {
    if (el) topRefs.current.set(key, el)
    else topRefs.current.delete(key)
  }
  const setPanel = (key: string) => (el: HTMLUListElement | null) => {
    if (el) panelRefs.current.set(key, el)
    else panelRefs.current.delete(key)
  }

  /* ---------------------------------------------------------- 並べ替え（長押し） */

  const labelOf = (key: string) => categories.find((c) => c.key === key)?.label ?? ''

  /** 新しい横の並びに、「その他」に入った大分類を後ろに足して渡す（変わっていなければ渡さない） */
  const commitOrder = (keys: string[]) => {
    const all = [...keys, ...categories.map((c) => c.key).filter((k) => !keys.includes(k))]
    if (all.join('|') !== categories.map((c) => c.key).join('|')) onReorder?.(all)
  }

  const cancelPress = () => {
    if (pressRef.current) window.clearTimeout(pressRef.current.timer)
    pressRef.current = null
  }

  const endDrag = (save: boolean) => {
    cancelPress()
    if (save && dragOrder) commitOrder(dragOrder)
    if (dragKey) setReorderNote(save ? `「${labelOf(dragKey)}」の位置を決めました。` : '並べ替えをやめました。')
    setDragKey(null)
    setDragOrder(null)
    // 離したときの「押した」を受け流したあとは、ふつうに戻す（「押した」が来ないこともある）
    window.setTimeout(() => { swallowClick.current = false }, 0)
  }

  const onPressStart = (key: string) => (e: PointerEvent<HTMLLIElement>) => {
    if (!onReorder || e.button !== 0 || dragKey) return
    cancelPress()
    const el = e.currentTarget
    const pointerId = e.pointerId
    const timer = window.setTimeout(() => {
      pressRef.current = null
      clearTimer()
      setOpenKey(null)
      setPinned(false)
      swallowClick.current = true
      setDragKey(key)
      setDragOrder(baseShown.map((c) => c.key))
      setReorderNote(`「${labelOf(key)}」を並べ替えています。動かして、離すとその位置になります。`)
      try { el.setPointerCapture(pointerId) } catch { /* 指がもう離れている */ }
      if (typeof navigator !== 'undefined' && typeof navigator.vibrate === 'function') navigator.vibrate(15)
    }, LONG_PRESS_MS)
    pressRef.current = { x: e.clientX, y: e.clientY, timer, touch: e.pointerType !== 'mouse' }
  }

  const onPressMove = (e: PointerEvent<HTMLLIElement>) => {
    const press = pressRef.current
    if (press && !dragKey) {
      if (Math.hypot(e.clientX - press.x, e.clientY - press.y) > PRESS_SLOP_PX) cancelPress()
      return
    }
    if (!dragKey || !dragOrder) return
    const pos = narrow ? e.clientY : e.clientX
    // 動かしている大分類のほかの、項目の中心（隣の中心を越えたら入れ替わる）
    const others = dragOrder.filter((k) => k !== dragKey).map((k) => {
      const r = topRefs.current.get(k)?.parentElement?.getBoundingClientRect()
      if (!r) return Number.POSITIVE_INFINITY
      return narrow ? r.top + r.height / 2 : r.left + r.width / 2
    })
    const last = others[others.length - 1]
    const at = last !== undefined && pos >= last ? others.length : dropIndex(others, pos)
    const next = moveKey(dragOrder, dragKey, at)
    if (next.join('|') !== dragOrder.join('|')) setDragOrder(next)
  }

  const onPressEnd = () => {
    if (dragKey) endDrag(true)
    else cancelPress()
  }

  const reorderProps = (key: string) => onReorder ? {
    onPointerDown: onPressStart(key),
    onPointerMove: onPressMove,
    onPointerUp: onPressEnd,
    onPointerCancel: () => (dragKey ? endDrag(false) : cancelPress()),
    // リンクを持ち上げる（ブラウザのドラッグ）と、長押しの並べ替えが途中で止まるので、させない
    onDragStart: (e: MouseEvent) => e.preventDefault(),
    onClickCapture: (e: MouseEvent) => {
      if (!swallowClick.current) return
      e.preventDefault()
      e.stopPropagation()
      swallowClick.current = false
    },
    // 指の長押しで出る、リンクのメニュー（新しいタブで開く など）を出さない
    onContextMenu: (e: MouseEvent) => {
      if (pressRef.current?.touch || dragKey) e.preventDefault()
    },
  } : {}

  // 並べ替えのあいだは、指を動かしても画面をスクロールさせない。Esc でやめる
  const endDragRef = useRef(endDrag)
  endDragRef.current = endDrag
  useEffect(() => {
    if (!dragKey) return
    const noScroll = (e: TouchEvent) => { if (e.cancelable) e.preventDefault() }
    const onKey = (e: globalThis.KeyboardEvent) => { if (e.key === 'Escape') endDragRef.current(false) }
    document.addEventListener('touchmove', noScroll, { passive: false })
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('touchmove', noScroll)
      document.removeEventListener('keydown', onKey)
    }
  }, [dragKey])

  useEffect(() => () => {
    if (pressRef.current) window.clearTimeout(pressRef.current.timer)
  }, [])

  /** キーボード: Alt を押しながら ←→（狭い画面では ↑↓）で、隣と入れ替える。入れ替えのキーなら true */
  const keyboardMove = (key: string, e: KeyboardEvent): boolean => {
    if (!onReorder || !e.altKey || key === MORE_KEY) return false
    const back = narrow ? 'ArrowUp' : 'ArrowLeft'
    const fwd = narrow ? 'ArrowDown' : 'ArrowRight'
    if (e.key !== back && e.key !== fwd) return false
    e.preventDefault()
    const keys = baseShown.map((c) => c.key)
    const i = keys.indexOf(key)
    const to = e.key === back ? i - 1 : i + 1
    if (i < 0 || to < 0 || to >= keys.length) return true
    commitOrder(moveKey(keys, key, to))
    setReorderNote(`「${labelOf(key)}」を ${to + 1} 番目にしました。`)
    // 並びが変わったあとも、同じ大分類にフォーカスを置いたまま
    window.setTimeout(() => topRefs.current.get(key)?.focus(), 0)
    return true
  }

  const onEnter = (key: string) => (e: PointerEvent) => {
    if (e.pointerType !== 'mouse') return
    clearTimer()
    if (openKey === key) return
    if (openKey) {
      // ほかの一覧が開いていれば、すぐに切り替える
      openMenu(key, false)
      return
    }
    timerRef.current = window.setTimeout(() => {
      timerRef.current = undefined
      setPinned(false)
      setOpenKey(key)
    }, OPEN_DELAY_MS)
  }

  const onLeave = (key: string) => (e: PointerEvent) => {
    if (e.pointerType !== 'mouse') return
    clearTimer()
    if (openKey !== key || pinned) return
    timerRef.current = window.setTimeout(() => {
      timerRef.current = undefined
      setOpenKey((k) => (k === key ? null : k))
    }, CLOSE_DELAY_MS)
  }

  const onTopClick = (key: string) => () => {
    if (openKey === key) {
      // カーソルで開いていたものは、押すと開いたままにする。押して開いたものは、もう一度押すと閉じる
      if (pinned) closeMenu()
      else setPinned(true)
      return
    }
    openMenu(key, true)
  }

  const onTopKeyDown = (key: string, index: number) => (e: KeyboardEvent) => {
    if (keyboardMove(key, e)) return
    const act = topKeyAction(e.key, index, rowKeys.length, hasPanel(key), openKey !== null)
    if (!act) return
    e.preventDefault()
    switch (act.kind) {
      case 'move': {
        const next = rowKeys[act.index]
        if (!next) return
        const wasOpen = openKey !== null
        topRefs.current.get(next)?.focus()
        if (wasOpen) {
          if (hasPanel(next)) openMenu(next, true)
          else closeMenu()
        }
        break
      }
      case 'open':
        openMenu(key, true, act.focus)
        break
      case 'close':
        closeMenu(true)
        break
    }
  }

  const onPanelKeyDown = (key: string) => (e: KeyboardEvent<HTMLUListElement>) => {
    const links = panelLinks(key)
    const target = panelKeyTarget(e.key, links.indexOf(document.activeElement as HTMLAnchorElement), links.length)
    if (target === null) return
    e.preventDefault()
    if (target === 'close') {
      e.stopPropagation()
      closeMenu(true)
      return
    }
    links[target]?.focus()
  }

  // フォーカスが大分類の外へ出たら閉じる（Tab で次へ進んだとき）
  const onCatBlur = (key: string) => (e: FocusEvent<HTMLLIElement>) => {
    const next = e.relatedTarget as Node | null
    if (openKey === key && next && !e.currentTarget.contains(next)) closeMenu()
  }

  /** 一覧を開く大分類（と「その他」）の並びの項目。wide なら、一覧を段に分けて並べる（長くなりすぎないように） */
  const panelCategory = (key: string, index: number, label: string, isCurrent: boolean, slot: ReactNode | null,
    panelLabel: string, content: ReactNode, wide = false) => {
    const open = openKey === key
    const panelId = key === MORE_KEY ? 'topnav-panel-more' : `topnav-panel-${key}`
    return (
      <li
        key={key}
        className={`topnav-cat${open ? ' is-open' : ''}${key === MORE_KEY ? ' topnav-more' : ''}${dragKey === key ? ' is-dragging' : ''}`}
        {...(key === MORE_KEY ? {} : reorderProps(key))}
        onPointerEnter={onEnter(key)}
        onPointerLeave={onLeave(key)}
        onBlur={onCatBlur(key)}
      >
        <button
          type="button"
          ref={setTop(key)}
          className={`topnav-top${isCurrent ? ' is-current' : ''}`}
          aria-expanded={open}
          aria-controls={panelId}
          aria-current={isCurrent ? 'true' : undefined}
          onClick={onTopClick(key)}
          onKeyDown={onTopKeyDown(key, index)}
        >
          <TopInner label={label} slot={slot} caret />
        </button>
        <ul
          id={panelId}
          ref={setPanel(key)}
          className={`topnav-panel${wide ? ' is-wide' : ''}`}
          hidden={!open}
          style={open ? { left: shift } : undefined}
          aria-label={panelLabel}
          onKeyDown={onPanelKeyDown(key)}
        >
          {content}
        </ul>
      </li>
    )
  }

  return (
    <nav className={`topnav${drawerOpen ? ' is-open' : ''}`} aria-label="メインメニュー" ref={rootRef}>
      {/* 狭い画面（スマートフォン）だけに出る。広い画面では CSS で隠す */}
      <button
        type="button"
        ref={toggleRef}
        className="topnav-toggle"
        aria-expanded={drawerOpen}
        aria-controls="topnav-list"
        onClick={() => {
          setDrawerOpen((v) => !v)
          closeMenu()
        }}
      >
        <span className="bars" aria-hidden="true">☰</span>
        <span>メニュー</span>
      </button>
      <ul className={`topnav-list${dragKey ? ' is-reordering' : ''}`} id="topnav-list" ref={listRef}>
        {shown.map((c, index) => {
          const isCurrent = current?.category === c.key
          const { count, word } = categoryCount(c, counts)
          const slot = canHaveCount(c) ? <CountSlot count={count} word={word} /> : null
          if (c.to) {
            return (
              <li key={c.key} className={`topnav-cat${dragKey === c.key ? ' is-dragging' : ''}`} {...reorderProps(c.key)}>
                <Link
                  to={c.to}
                  ref={setTop(c.key)}
                  className={`topnav-top${isCurrent ? ' is-current' : ''}`}
                  aria-current={isCurrent ? 'page' : undefined}
                  onKeyDown={onTopKeyDown(c.key, index)}
                >
                  <TopInner label={c.label} slot={slot} caret={false} />
                </Link>
              </li>
            )
          }
          return panelCategory(c.key, index, c.label, isCurrent, slot, `${c.label}の画面`,
            <PanelItems items={c.items} currentTo={isCurrent ? current?.to : undefined} counts={counts}
              onPick={() => closeMenu()} idPrefix={`topnav-${c.key}`} />)
        })}
        {overflow.length > 0
          ? panelCategory(MORE_KEY, shown.length, 'その他', moreIsCurrent,
            moreHasSlot ? <CountSlot count={moreCount.count} word={moreCount.word} /> : null,
            'その他の大分類と画面',
            <MoreItems overflow={overflow} current={current} counts={counts} onPick={() => closeMenu()} />,
            overflow.reduce((n, c) => n + (c.to ? 1 : c.items.length), 0) > WIDE_MORE_LINKS)
          : null}
      </ul>
      {/* 大分類の幅を測る写し（見えない・読み上げない・押せない）。並べる数を決めるのに使う。
          外側の囲いは幅も高さも 0 で、はみ出しを切る（写しの幅で、画面に横のスクロールを出さない） */}
      {!narrow ? (
        <div className="topnav-measure" aria-hidden="true">
          <ul className="topnav-measure-row" ref={measureRef}>
            {categories.map((c) => (
              <li key={c.key} className="topnav-cat">
                <span className="topnav-top">
                  <TopInner label={c.label} slot={canHaveCount(c) ? <span className="topnav-count" /> : null} caret={!c.to} />
                </span>
              </li>
            ))}
            <li className="topnav-cat">
              <span className="topnav-top"><TopInner label="その他" slot={null} caret /></span>
            </li>
            <li className="topnav-cat">
              <span className="topnav-top"><TopInner label="その他" slot={<span className="topnav-count" />} caret /></span>
            </li>
          </ul>
        </div>
      ) : null}
      {/* 並べ替えの知らせ（読み上げ用） */}
      {onReorder ? <p className="sr-only" role="status" aria-live="polite">{reorderNote}</p> : null}
      {/* 狭い画面では、名前・パスワード変更・ログアウトをここに置く（上のヘッダーには出さない） */}
      {account ? <div className="topnav-account">{account}</div> : null}
    </nav>
  )
}
