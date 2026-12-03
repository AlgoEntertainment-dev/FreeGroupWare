/**
 * 社員の招待のリンク（サーバーの handlers_invite.go・app/internal/invite。2026-09-28）。
 *
 * - 管理者（利用者を作れる人）が招待のリンクを作る。リンクは 1 回だけ使え、期限がある。取り消せる
 * - アプリからはメールを送らない（招待に使えるメールの送り方が無い）。リンクを写して、管理者が本人へ渡す
 * - リンクを開いた人は、ログインなしの画面（/join）で、ログイン ID・表示名・パスワードを決めて、この会社の利用者として参加する（新しい会社は作らない）
 * - リンクの合言葉（code）は、画面を開いたらすぐに URL から消し、このページを開いているあいだだけメモリーの中に控える
 */

/** 未使用の招待（使った・取り消した招待は出ない）。 */
export interface InvitationView {
  id: number
  email: string
  roles: string[]
  role_names: string[]
  employee_id: number | null
  employee_name: string
  department_name: string
  expires_at: string
  created_at: string
  created_by_name: string
  /** open = 使える・expired = 期限切れ */
  state: 'open' | 'expired'
}

export interface InvitationList {
  items: InvitationView[]
  total: number
  /** 会社の既定の有効期間（時間） */
  default_hours: number
  hour_choices: { hours: number; label: string }[]
  /** 会社の既定を変えられるか（全社のユーザーの管理を任された人だけ） */
  can_change_default: boolean
}

/** 作った招待（合言葉は、この 1 回だけ返る。サーバーには残らない）。 */
export interface CreatedInvitation {
  id: number
  code: string
  /** /join?code=… */
  path: string
  expires_at: string
  message: string
  /** 社内 LAN のアドレス（社内 LAN へ公開しているときだけ） */
  lan_urls?: string[]
  /** 社内 LAN へ公開しているか */
  lan_exposed?: boolean
}

/** 招待のリンクを開いた人に見せる中身。 */
export interface JoinPreview {
  company_name: string
  role_names: string[]
  expires_at: string
  login_id_min: number
  password_min: number
  employee_name?: string
  department_name?: string
  /** 表示名の案（ひも付ける社員の名前） */
  display_name?: string
}

/** このパソコンの中だけの名前か（localhost・127.x・::1）。 */
export function isLoopbackHost(hostname: string): boolean {
  const h = hostname.toLowerCase().replace(/^\[|\]$/g, '')
  return h === 'localhost' || h.endsWith('.localhost') || h === '::1' || /^127\./.test(h)
}

/**
 * 招待のリンクの頭（https://… や http://192.168.…）を決める。
 *
 * - ふつうは、いま開いている画面と同じ頭（社内のほかのパソコンで開いている管理者）
 * - 親機のこのパソコンで（localhost で）開いているときは、社内 LAN のアドレスを使う（ほかのパソコンから開けるように）。
 *   社内 LAN へ公開していなければ、このパソコンでしか開けないリンクになる（note = local-only。画面で案内する）
 */
export function inviteLinkBase(origin: string, hostname: string, lanUrls: string[] | undefined): {
  base: string
  note: 'lan' | 'local-only' | null
} {
  if (!isLoopbackHost(hostname)) return { base: origin, note: null }
  const lan = (lanUrls ?? []).filter(Boolean)
  if (lan.length > 0) return { base: lan[0]!.replace(/\/+$/, ''), note: 'lan' }
  return { base: origin, note: 'local-only' }
}

/** 招待のリンク（頭 + /join?code=…）。 */
export function inviteLink(base: string, path: string): string {
  return base.replace(/\/+$/, '') + path
}

/* ------------------------------------------------------------ リンクを開いた側（/join） */

/**
 * 開いた招待のリンクの合言葉。**このページを開いているあいだだけ、メモリーの中に**控える
 * （URL から消したあと、ログアウトして続けるときも使えるように。ブラウザの永続の置き場には残さない）。
 * ページを読み込み直すと消えるので、そのときはリンクを開き直してもらう。
 */
let heldJoinCode = ''

/** リンクの合言葉の形（43 文字の英数字・「-」「_」）。 */
export function wellFormedJoinCode(code: string): boolean {
  return /^[A-Za-z0-9_-]{43}$/.test(code)
}

/** 合言葉を控える。 */
export function holdJoinCode(code: string): void {
  heldJoinCode = code
}

/** 控えた合言葉（無ければ空）。 */
export function heldJoinCodeValue(): string {
  return heldJoinCode
}

/** 控えた合言葉を消す（参加した・使えない招待だった）。 */
export function dropJoinCode(): void {
  heldJoinCode = ''
}
