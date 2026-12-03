/**
 * 接続設定の画面で使う、入力の確かめ（VPN の接続元の範囲・使ってよい名前）と表示の言葉。
 *
 * サーバー（app/internal/netguard の sources.go・hosts.go）と同じ決まり・同じ文で、入力してすぐに誤りを見せる。
 * 最後に確かめるのはサーバー（ここを通っても、サーバーが断ることはある）。
 */

export const MAX_SOURCES = 32
export const MAX_HOSTS = 32
export const MAX_LABEL = 40
/** IPv4 の範囲の「/」のあとの数字の下限（Tailscale の 100.64.0.0/10 まで） */
export const MIN_IPV4_BITS = 10
/** IPv6 の範囲の「/」のあとの数字の下限（1 つの組織分の /48 まで） */
export const MIN_IPV6_BITS = 48

export const SOURCE_MESSAGES = {
  empty: '範囲を入力してください（例: 100.64.0.0/10）。',
  syntax: '範囲の書き方が正しくありません。192.168.100.0/24 のように「アドレス/数字」で、' +
    '1 つのアドレスだけなら 192.168.100.10 のように入力してください。',
  all: 'すべての接続元（/0）は登録できません。VPN の接続元の範囲だけを登録してください。',
  tooBroad4: `範囲が広すぎます。「/」のあとの数字は ${MIN_IPV4_BITS}〜32 にしてください` +
    '（数字が小さいほど広くなります。例: 192.168.100.0/24 は 256 個）。',
  tooBroad6: `範囲が広すぎます。IPv6 の「/」のあとの数字は ${MIN_IPV6_BITS}〜128 にしてください。`,
  public4: 'インターネット上のアドレス（グローバルアドレス）は登録できません。' +
    'VPN の接続元の範囲は、ふつう 10.・172.16.〜172.31.・192.168.・100.64.〜100.127. のどれかで始まります。VPN の管理画面で確かめてください。',
  public6: 'インターネット上の IPv6 アドレスは登録できません。登録できるのは fd で始まる範囲など（fc00::/7 の中）だけです。',
} as const

export const HOST_MESSAGES = {
  empty: '名前を入力してください（例: office-pc.tail1234.ts.net）。',
  ip: '数字のアドレス（IP アドレス）は、登録しなくても使えます。',
  localhost: 'localhost は、登録しなくても使えます。',
  wildcard: '「*」は使えません。名前を 1 つずつ登録してください。',
  syntax: '名前に使えない文字があります。使えるのは英字・数字・「-」・「_」・「.」です（例: office-pc.tail1234.ts.net）。',
  long: '名前が長すぎます（253 文字まで）。',
} as const

/** 全角の英数字・記号を半角にし、空白を除く（日本語入力のまま打った範囲・名前を受け付ける）。 */
export function normalizeInput(s: string): string {
  let out = ''
  for (const ch of s) {
    const code = ch.codePointAt(0) ?? 0
    if (code >= 0xff01 && code <= 0xff5e) out += String.fromCodePoint(code - 0xfee0)
    else if (ch === '　' || /\s/.test(ch)) continue
    else out += ch
  }
  return out
}

type Family = 4 | 6
interface Prefix { family: Family; bytes: number[]; bits: number }

function parseIPv4(s: string): number[] | null {
  const parts = s.split('.')
  if (parts.length !== 4) return null
  const out: number[] = []
  for (const p of parts) {
    // 先頭の 0（192.168.01.1）はサーバーと同じく受け付けない
    if (!/^\d{1,3}$/.test(p) || (p.length > 1 && p.startsWith('0'))) return null
    const n = Number(p)
    if (n > 255) return null
    out.push(n)
  }
  return out
}

function parseIPv6(input: string): number[] | null {
  if (input.includes('%')) return null // ゾーン（fe80::1%eth0）は範囲に書けない
  let s = input
  let v4: number[] | null = null
  const lastColon = s.lastIndexOf(':')
  if (lastColon >= 0 && s.slice(lastColon + 1).includes('.')) {
    v4 = parseIPv4(s.slice(lastColon + 1))
    if (!v4) return null
    s = s.slice(0, lastColon + 1) + '0:0'
  }
  const halves = s.split('::')
  if (halves.length > 2) return null
  const toGroups = (part: string): number[] | null => {
    if (part === '') return []
    const out: number[] = []
    for (const g of part.split(':')) {
      if (!/^[0-9a-fA-F]{1,4}$/.test(g)) return null
      out.push(parseInt(g, 16))
    }
    return out
  }
  const left = toGroups(halves[0] ?? '')
  if (!left) return null
  let groups: number[]
  if (halves.length === 2) {
    const right = toGroups(halves[1] ?? '')
    if (!right) return null
    const fill = 8 - left.length - right.length
    if (fill < 1) return null
    groups = [...left, ...new Array<number>(fill).fill(0), ...right]
  } else {
    if (left.length !== 8) return null
    groups = left
  }
  if (v4) {
    const [a = 0, b = 0, c = 0, d = 0] = v4
    groups[6] = (a << 8) | b
    groups[7] = (c << 8) | d
  }
  const bytes: number[] = []
  for (const g of groups) bytes.push(g >> 8, g & 0xff)
  return bytes
}

function maskBytes(bytes: number[], bits: number): number[] {
  return bytes.map((b, i) => {
    const start = i * 8
    if (bits >= start + 8) return b
    if (bits <= start) return 0
    return b & ((0xff << (8 - (bits - start))) & 0xff)
  })
}

function contains(p: Prefix, bytes: number[]): boolean {
  if (bytes.length !== p.bytes.length) return false
  const m = maskBytes(bytes, p.bits)
  return m.every((b, i) => b === p.bytes[i])
}

function overlaps(a: Prefix, b: Prefix): boolean {
  if (a.family !== b.family) return false
  const bits = Math.min(a.bits, b.bits)
  const x = maskBytes(a.bytes, bits)
  const y = maskBytes(b.bytes, bits)
  return x.every((v, i) => v === y[i])
}

function formatIPv6(bytes: number[]): string {
  const groups: number[] = []
  for (let i = 0; i < 16; i += 2) groups.push(((bytes[i] ?? 0) << 8) | (bytes[i + 1] ?? 0))
  // いちばん長い 0 の並び（2 つ以上）を「::」にする（RFC 5952。サーバーの表記と同じ）
  let bestStart = -1
  let bestLen = 0
  for (let i = 0; i < 8;) {
    if (groups[i] !== 0) { i++; continue }
    let j = i
    while (j < 8 && groups[j] === 0) j++
    if (j - i >= 2 && j - i > bestLen) { bestStart = i; bestLen = j - i }
    i = j
  }
  const hex = groups.map((g) => g.toString(16))
  if (bestStart < 0) return hex.join(':')
  return `${hex.slice(0, bestStart).join(':')}::${hex.slice(bestStart + bestLen).join(':')}`
}

function formatPrefix(p: Prefix): string {
  const addr = p.family === 4 ? p.bytes.join('.') : formatIPv6(p.bytes)
  return `${addr}/${p.bits}`
}

function parsePrefix(text: string): Prefix | null {
  let addrText = text
  let bits: number | null = null
  const slash = text.indexOf('/')
  if (slash >= 0) {
    addrText = text.slice(0, slash)
    const bitsText = text.slice(slash + 1)
    if (!/^\d{1,3}$/.test(bitsText) || (bitsText.length > 1 && bitsText.startsWith('0'))) return null
    bits = Number(bitsText)
  }
  const v4 = parseIPv4(addrText)
  const family: Family = v4 ? 4 : 6
  const bytes = v4 ?? parseIPv6(addrText)
  if (!bytes) return null
  const max = family === 4 ? 32 : 128
  if (bits === null) bits = max
  if (bits > max) return null
  return { family, bytes, bits }
}

function mustPrefix(text: string): Prefix {
  const p = parsePrefix(text)
  if (!p) throw new Error(`範囲の定義が正しくありません: ${text}`)
  return p
}

const PRIVATE_V4 = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '100.64.0.0/10'].map(mustPrefix)
const PRIVATE_V6 = [mustPrefix('fc00::/7')]
const SPECIAL: Array<[Prefix, string]> = [
  [mustPrefix('127.0.0.0/8'), '127. で始まる範囲は、この親機自身です。はじめから受け付けているため、登録はいりません。'],
  [mustPrefix('::1/128'), '::1 は、この親機自身です。はじめから受け付けているため、登録はいりません。'],
  [mustPrefix('169.254.0.0/16'), '169.254. で始まる範囲（自動で割り当てられるアドレス）は登録できません。'],
  [mustPrefix('fe80::/10'), 'fe80: で始まる範囲（リンクローカル）は登録できません。'],
  [mustPrefix('224.0.0.0/4'), 'マルチキャストの範囲（224.〜239. で始まる範囲）は登録できません。'],
  [mustPrefix('ff00::/8'), 'マルチキャストの範囲（ff で始まる範囲）は登録できません。'],
  [mustPrefix('0.0.0.0/8'), '0. で始まる範囲は登録できません。'],
  [mustPrefix('::/128'), ':: は登録できません。'],
  [mustPrefix('240.0.0.0/4'), '240. 以上で始まる範囲は登録できません。'],
]

export type SourceCheck = { cidr: string; error?: undefined } | { cidr?: undefined; error: string }

/**
 * VPN の接続元の範囲 1 つを確かめ、そろえた形（例 192.168.100.0/24）にする。
 * 1 つのアドレスは /32（IPv6 は /128）。範囲の途中のアドレスは範囲の先頭にそろえる。
 */
export function checkVpnSource(input: string): SourceCheck {
  const s = normalizeInput(input)
  if (s === '') return { error: SOURCE_MESSAGES.empty }
  let p = parsePrefix(s)
  if (!p) return { error: SOURCE_MESSAGES.syntax }
  // IPv4 を IPv6 の形で書いた範囲（::ffff:192.168.100.0/120）は IPv4 の範囲にそろえる
  const mapped = p.family === 6 && p.bytes.slice(0, 10).every((b) => b === 0) && p.bytes[10] === 0xff && p.bytes[11] === 0xff
  if (mapped) {
    if (p.bits < 96) return { error: SOURCE_MESSAGES.tooBroad4 }
    p = { family: 4, bytes: p.bytes.slice(12), bits: p.bits - 96 }
  }
  p = { ...p, bytes: maskBytes(p.bytes, p.bits) }
  if (p.bits === 0) return { error: SOURCE_MESSAGES.all }

  const v4 = p.family === 4
  const allowed = v4 ? PRIVATE_V4 : PRIVATE_V6
  const minBits = v4 ? MIN_IPV4_BITS : MIN_IPV6_BITS
  const tooBroad = v4 ? SOURCE_MESSAGES.tooBroad4 : SOURCE_MESSAGES.tooBroad6
  for (const b of allowed) {
    if (b.bits <= p.bits && contains(b, p.bytes)) {
      return p.bits < minBits ? { error: tooBroad } : { cidr: formatPrefix(p) }
    }
  }
  for (const b of allowed) {
    if (p.bits < b.bits && contains(p, b.bytes)) return { error: tooBroad }
  }
  for (const [sp, msg] of SPECIAL) {
    if (overlaps(sp, p)) return { error: msg }
  }
  return { error: v4 ? SOURCE_MESSAGES.public4 : SOURCE_MESSAGES.public6 }
}

function normalizeHost(hostport: string): string {
  let h = hostport.trim().toLowerCase()
  if (h === '') return ''
  if (h.startsWith('[')) {
    const end = h.indexOf(']')
    return end > 0 ? h.slice(1, end) : h
  }
  if ((h.match(/:/g) ?? []).length === 1) h = h.slice(0, h.lastIndexOf(':'))
  return h.endsWith('.') ? h.slice(0, -1) : h
}

/** 貼り付けたアドレス（http://名前:8765/）から、名前だけを取り出す。 */
export function hostFromInput(input: string): string {
  let s = normalizeInput(input).toLowerCase()
  const scheme = s.indexOf('://')
  if (scheme >= 0) s = s.slice(scheme + 3)
  const cut = s.search(/[/?#]/)
  if (cut >= 0) s = s.slice(0, cut)
  const at = s.lastIndexOf('@')
  if (at >= 0) s = s.slice(at + 1)
  return normalizeHost(s)
}

export type HostCheck = { name: string; error?: undefined } | { name?: undefined; error: string }

/** 使ってよい名前 1 つを確かめ、そろえた形（小文字）にする。 */
export function checkHostName(input: string): HostCheck {
  const s = hostFromInput(input)
  if (s === '') return { error: HOST_MESSAGES.empty }
  if (s === 'localhost') return { error: HOST_MESSAGES.localhost }
  if (s.includes('*')) return { error: HOST_MESSAGES.wildcard }
  if (parseIPv4(s) || parseIPv6(s)) return { error: HOST_MESSAGES.ip }
  if (s.length > 253) return { error: HOST_MESSAGES.long }
  for (const label of s.split('.')) {
    if (label === '' || label.length > 63 || label.startsWith('-') || label.endsWith('-') || !/^[a-z0-9_-]+$/.test(label)) {
      return { error: HOST_MESSAGES.syntax }
    }
  }
  return { name: s }
}

/** インターネットで取れない名前の末尾（サーバーの netguard の localSuffixes と同じ）。 */
const LOCAL_SUFFIXES = ['local', 'lan', 'home', 'home.arpa', 'localdomain', 'internal', 'intranet', 'corp']

/**
 * 名前が親機の名前か（そのまま、または .local などインターネットで取れない末尾が付いたもの）。
 * 親機の名前は登録しなくても使える（サーバーの IsMachineName と同じ決まり）。machineNames は小文字。
 */
export function isMachineName(name: string, machineNames: string[]): boolean {
  const h = name.toLowerCase()
  return machineNames.some((m) => {
    if (h === m) return true
    if (!h.startsWith(`${m}.`)) return false
    const rest = h.slice(m.length + 1)
    return LOCAL_SUFFIXES.some((s) => rest === s || rest.endsWith(`.${s}`))
  })
}

/** 動いている公開範囲を、どこで決めたか（優先順位は 環境変数 ＞ 接続設定の画面 ＞ config.yaml ＞ 既定）。 */
export function exposeSourceLabel(source: string): string {
  switch (source) {
    case 'env': return '親機の環境変数 GYOMU_EXPOSE で指定'
    case 'admin': return 'この画面で保存した値'
    case 'config': return '設定ファイル config.yaml で指定'
    default: return '既定の設定'
  }
}

/** 名前（説明）の確かめ。制御文字を除いて空・長すぎなら、その説明を返す（よければ null）。 */
export function checkLabel(input: string, emptyMessage: string): string | null {
  // eslint-disable-next-line no-control-regex
  const s = input.replace(/[\u0000-\u001f\u007f]/g, '').trim()
  if (s === '') return emptyMessage
  if ([...s].length > MAX_LABEL) return `名前は ${MAX_LABEL} 文字までにしてください。`
  return null
}

/** 保存の前の確認に出す、増えたもの・外したもの。 */
export function summarizeChanges(before: string[], after: string[]): { added: string[]; removed: string[] } {
  const was = new Set(before)
  const now = new Set(after)
  return {
    added: after.filter((k) => !was.has(k)),
    removed: before.filter((k) => !now.has(k)),
  }
}

/** 「いま受け付けている範囲」の種類の言葉。 */
export function rangeKindLabel(kind: string): string {
  switch (kind) {
    case 'loopback': return 'この親機自身'
    case 'local': return '社内 LAN'
    case 'vpn': return 'VPN（許可した範囲）'
    case 'any': return '制限なし'
    default: return '受け付けていない'
  }
}

/** 最近断った接続の理由の言葉。 */
export function rejectionReasonLabel(reason: string): string {
  switch (reason) {
    case 'outside_allowed_ranges': return '許可していない接続元'
    case 'unknown_host': return '登録していない名前で開いた'
    case 'lan_off': return '公開を止めている間の、親機以外からの接続'
    default: return reason
  }
}
