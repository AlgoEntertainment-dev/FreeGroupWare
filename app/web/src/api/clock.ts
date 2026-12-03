/**
 * 親機の時計。
 *
 * 画面の「今日」（伝票の日付の初期値など）は、このパソコンの時計ではなく親機の時計から決める。
 * 社外のパソコンの時計がずれていても、日付の初期値がずれないように。
 * 親機は起動の状態（/api/bootstrap）に server_time を入れて返す。画面は通信にかかった時間の半分を差し引いて、
 * パソコンの時計とのずれ（offset）を求める。記録は日本時間（Asia/Tokyo）で行う。
 */

/** これより大きくずれていたら、画面に小さく知らせる。 */
export const CLOCK_SKEW_WARN_MS = 3 * 60_000

const TIME_ZONE = 'Asia/Tokyo'

let offsetMs = 0

/**
 * 親機の時刻から、パソコンの時計とのずれを求めて覚える。
 * sentAt・receivedAt は要求を送った・返事を受け取ったときのパソコンの時刻（Date.now()）。
 */
export function setServerClock(serverTimeISO: string | undefined, sentAt: number, receivedAt: number): number {
  const server = serverTimeISO ? Date.parse(serverTimeISO) : Number.NaN
  if (Number.isNaN(server)) return offsetMs
  offsetMs = Math.round(server - (sentAt + receivedAt) / 2)
  return offsetMs
}

/** 親機の時計とのずれ（ミリ秒。親機が進んでいれば正）。 */
export function clockOffsetMs(): number {
  return offsetMs
}

/** 親機の時計でのいま。 */
export function serverNow(): Date {
  return new Date(Date.now() + offsetMs)
}

/** 日本時間の日付（YYYY-MM-DD）。 */
export function tokyoDate(d: Date): string {
  return new Intl.DateTimeFormat('sv-SE', { timeZone: TIME_ZONE }).format(d)
}

/** 親機の時計での、日本時間の今日（YYYY-MM-DD）。 */
export function serverToday(): string {
  return tokyoDate(serverNow())
}

/** 知らせるほどずれているときの、ずれの分数（四捨五入。ずれが小さければ 0）。 */
export function clockSkewMinutes(offset: number = offsetMs): number {
  if (Math.abs(offset) <= CLOCK_SKEW_WARN_MS) return 0
  return Math.round(Math.abs(offset) / 60_000)
}

/** テスト用: ずれを 0 に戻す。 */
export function resetServerClock(): void {
  offsetMs = 0
}
