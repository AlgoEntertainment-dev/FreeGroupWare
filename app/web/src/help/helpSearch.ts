/**
 * ヘルプの中を探す（画面名・操作名・利用者がふだん使う言葉から）。
 *
 * - 見る人に出す項目だけを探す（会社で使っていない・権限が無い機能の手順は、探しても出さない）
 * - 全角と半角・大文字と小文字・カタカナとひらがなの違いは気にしない（「タイムカード」でも「たいむかーど」でも見つかる）
 * - 空白で区切った言葉は、すべてが項目のどこかに含まれるものだけを出す（「有給 半日」など）
 * - 見出し・よく使う言葉に当たったものを上に並べる
 */
import type { HelpContext, HelpTopic } from './helpContent'
import { HELP_SECTIONS, HELP_TOPICS, fieldsFor, stepsFor, topicVisible } from './helpContent'

/** 探すための文字の形にそろえる。 */
export function normalizeForSearch(s: string): string {
  return s
    .normalize('NFKC')
    .toLowerCase()
    // カタカナをひらがなに（ァ〜ヶ）
    .replace(/[ァ-ヶ]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 0x60))
    // 長音・空白・記号は比べない
    .replace(/[\s　ー―‐\-、。・,.:：/／「」『』（）()［］[\]【】〈〉《》…!！?？'"“”‘’]/g, '')
}

export interface HelpHit {
  topic: HelpTopic
  /** 並べる順の目安（大きいほど上） */
  score: number
  /** どこに書いてあったか（見出し・手順など） */
  where: string
  /** 当たった部分を含む短い文 */
  snippet: string
}

type Field = { where: string; text: string; weight: number }

function fieldsOf(ctx: HelpContext, t: HelpTopic): Field[] {
  const steps = (where: string, list: HelpTopic['steps'] | undefined, weight: number): Field[] =>
    stepsFor(ctx, list ?? []).map((s) => ({ where, text: s.text, weight }))
  return [
    { where: '見出し', text: t.title, weight: 10 },
    { where: 'よく使う言葉', text: (t.keywords ?? []).join(' '), weight: 8 },
    { where: '何のための操作か', text: t.purpose, weight: 5 },
    ...fieldsFor(ctx, t.fields ?? []).map((f) => ({ where: '入力する項目', text: `${f.name} ${f.meaning} ${f.example ?? ''}`, weight: 4 })),
    ...steps('手順', t.steps, 3),
    ...steps('事前に必要なこと', t.prereq, 2),
    ...steps('ほかの画面への影響', t.effects, 2),
    ...steps('間違えたとき', t.fixes, 2),
    ...steps('できないとき', t.cannot, 2),
    ...steps('補足', t.notes, 2),
    ...steps('次に開く画面', t.next, 1),
  ]
}

/** 当たった言葉のまわりを短く切り出す（元の文のまま。見つからなければ文の頭）。 */
function snippetOf(text: string, word: string): string {
  const max = 60
  if (text.length <= max) return text
  // 正規化の前後で位置がずれるため、1 文字ずつ正規化して位置を探す
  const norm: string[] = []
  const map: number[] = []
  for (let i = 0; i < text.length; i++) {
    const n = normalizeForSearch(text[i] ?? '')
    for (const ch of n) { norm.push(ch); map.push(i) }
  }
  const at = norm.join('').indexOf(word)
  const start = at < 0 ? 0 : Math.max(0, (map[at] ?? 0) - 20)
  const end = Math.min(text.length, start + max)
  return `${start > 0 ? '…' : ''}${text.slice(start, end)}${end < text.length ? '…' : ''}`
}

const sectionOrder = (t: HelpTopic) => HELP_SECTIONS.findIndex((s) => s.key === t.section)

/** 見る人に出す項目の中から、言葉に当たるものを探す。 */
export function searchHelp(ctx: HelpContext, query: string, topics: HelpTopic[] = HELP_TOPICS): HelpHit[] {
  const words = query.split(/[\s　]+/).map(normalizeForSearch).filter(Boolean)
  if (words.length === 0) return []
  const hits: HelpHit[] = []
  topics.forEach((t, order) => {
    if (!topicVisible(ctx, t)) return
    const fields = fieldsOf(ctx, t).map((f) => ({ ...f, norm: normalizeForSearch(f.text) }))
    let score = 0
    let best: { f: Field; word: string } | null = null
    for (const w of words) {
      const matched = fields.filter((f) => f.norm.includes(w))
      if (matched.length === 0) return // すべての言葉が当たるものだけ
      const top = matched.reduce((a, b) => (b.weight > a.weight ? b : a))
      score += top.weight + matched.length * 0.1
      if (!best || top.weight > best.f.weight) best = { f: top, word: w }
    }
    if (!best) return
    // 同じくらいなら、目次の順（まとまりの順・項目の順）
    score -= (sectionOrder(t) * 100 + order) / 100000
    hits.push({ topic: t, score, where: best.f.where, snippet: snippetOf(best.f.text, best.word) })
  })
  return hits.sort((a, b) => b.score - a.score)
}
