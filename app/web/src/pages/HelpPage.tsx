/**
 * ヘルプ（上の横のメニューの「ヘルプ」）。
 *
 * - /help … 目次（使い始めの手引き・管理者の初期設定・業務別の操作方法・困ったとき）
 * - /help/{まとまり} … そのまとまりの項目を、順番に読めるように並べる（例: /help/start は使い始めの手引き）
 * - /help/{項目} … 1 つの項目（何のための操作か・手順・次に開く画面）。前後の項目へも移れる
 * 本人が使えない機能の手順は出さない。管理者だけの設定の画面へは、開ける人にだけリンクを出す。
 */
import { useEffect, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useSession } from '../app/SessionContext'
import {
  HELP_SECTIONS, fieldsFor, helpLinkView, sectionTopics, stepsFor, topicById, topicNeighbors, topicVisible,
} from '../help/helpContent'
import type { HelpContext, HelpSection, HelpStep, HelpTopic } from '../help/helpContent'
import { searchHelp } from '../help/helpSearch'

const sectionTitleOf = (t: HelpTopic) => HELP_SECTIONS.find((s) => s.key === t.section)?.title ?? ''

/**
 * ヘルプの中を探す欄。目次（/help）では結果をその場に出し、ほかの画面では探すと目次の検索結果（/help?q=…）へ移る。
 * 画面の名前・ボタンの名前・ふだんの言い方で探せる（見る人が使えない機能の項目は出さない）。
 */
function HelpSearchBox({ ctx, showResults }: { ctx: HelpContext; showResults: boolean }) {
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const q = showResults ? (params.get('q') ?? '') : ''
  const [text, setText] = useState(q)
  useEffect(() => setText(q), [q])
  const hits = useMemo(() => (q.trim() ? searchHelp(ctx, q) : []), [ctx, q])
  return (
    <>
      <form
        role="search" className="card help-search"
        onSubmit={(e) => {
          e.preventDefault()
          const v = text.trim()
          navigate(v ? `/help?q=${encodeURIComponent(v)}` : '/help')
        }}
      >
        <label htmlFor="help-q"><strong>ヘルプの中を探す</strong></label>
        <div className="btn-row" style={{ marginTop: 6 }}>
          <input
            id="help-q" type="search" value={text} onChange={(e) => setText(e.target.value)}
            placeholder="例）打刻の直し方・有給・請求書の取消" style={{ flex: 1, minWidth: 0 }}
          />
          <button type="submit" className="btn">探す</button>
        </div>
        <p className="text-sm text-weak mb-0">画面の名前・ボタンの名前・ふだんの言い方（「タイムカード」「有給」など）で探せます。</p>
      </form>
      {q.trim() !== '' && (
        <section className="card help-search" aria-live="polite" aria-labelledby="help-results-title">
          <h2 id="help-results-title">「{q}」で見つかったヘルプ（{hits.length} 件）</h2>
          {hits.length === 0 ? (
            <p className="mb-0">
              見つかりませんでした。言葉を短くするか、ほかの言い方で探してください（例:「タイムカード」→「打刻」）。下の目次からも探せます。
            </p>
          ) : (
            <ol className="help-toc">
              {hits.map((h) => (
                <li key={h.topic.id}>
                  <Link to={`/help/${h.topic.id}`}>{h.topic.title}</Link>
                  <span className="text-sm text-weak">（{sectionTitleOf(h.topic)}・{h.where}）</span>
                  <div className="text-sm">{h.snippet}</div>
                </li>
              ))}
            </ol>
          )}
        </section>
      )}
    </>
  )
}

export function HelpPage() {
  const { id } = useParams()
  const session = useSession()
  const ctx: HelpContext = {
    access: { can: session.can, hasModule: session.hasModule, scopeOf: (p) => session.permissions[p] },
  }
  if (!id) return <HelpIndex ctx={ctx} />
  const section = HELP_SECTIONS.find((s) => s.key === id)
  if (section) return <SectionPage ctx={ctx} section={section} />
  const topic = topicById(id)
  if (!topic) return <HelpMissing />
  const topicSection = HELP_SECTIONS.find((s) => s.key === topic.section)
  if (!topicSection) return <HelpMissing />
  if (!topicVisible(ctx, topic)) return <HelpUnavailable section={topicSection} />
  return <TopicPage ctx={ctx} topic={topic} section={topicSection} />
}

function HelpIndex({ ctx }: { ctx: HelpContext }) {
  return (
    <>
      <div className="page-header">
        <div>
          <h1>ヘルプ</h1>
          <p className="page-description">知りたいことを選んでください。手順は短く分けてあります。あなたが使える機能の手順だけを出しています。</p>
        </div>
      </div>
      <HelpSearchBox ctx={ctx} showResults />
      {/* まとまりごとに畳む（見出しを押すと、中の項目が開く） */}
      <div className="help-topic-list">
        {HELP_SECTIONS.map((s) => {
          const topics = sectionTopics(ctx, s.key)
          return (
            <details key={s.key} className="card help-acc">
              <summary>
                <h2 id={`help-sec-${s.key}`}>{s.title}</h2>
                <span className="help-acc-count">{topics.length} 件</span>
              </summary>
              <div className="help-acc-body">
                <p className="text-sm text-weak">{s.lead}</p>
                {topics.length === 0 ? (
                  <p className="text-sm mb-0">{s.emptyNote}</p>
                ) : (
                  <>
                    <ol className="help-toc">
                      {topics.map((t) => <li key={t.id}><Link to={`/help/${t.id}`}>{t.title}</Link></li>)}
                    </ol>
                    <p className="text-sm mb-0"><Link to={`/help/${s.key}`}>このまとまりを順に読む →</Link></p>
                  </>
                )}
              </div>
            </details>
          )
        })}
      </div>
    </>
  )
}

function SectionPage({ ctx, section }: { ctx: HelpContext; section: HelpSection }) {
  const topics = sectionTopics(ctx, section.key)
  return (
    <>
      <nav className="help-crumbs" aria-label="ヘルプの中の位置">
        <Link to="/help">ヘルプ</Link> › {section.title}
      </nav>
      <div className="page-header">
        <div>
          <h1>{section.title}</h1>
          <p className="page-description">{section.lead}</p>
        </div>
      </div>
      <HelpSearchBox ctx={ctx} showResults={false} />
      {topics.length === 0 ? (
        <div className="card"><p className="mb-0">{section.emptyNote}</p></div>
      ) : (
        <ol className="help-topic-list">
          {topics.map((t, i) => (
            <li key={t.id} className="card help-topic-item">
              <Link to={`/help/${t.id}`}><span className="help-num" aria-hidden="true">{i + 1}</span>{t.title}</Link>
              <p className="text-sm text-weak mb-0">{t.purpose}</p>
            </li>
          ))}
        </ol>
      )}
      <p className="help-back"><Link to="/help">← ヘルプの目次へ</Link></p>
    </>
  )
}

function TopicPage({ ctx, topic, section }: { ctx: HelpContext; topic: HelpTopic; section: HelpSection }) {
  const steps = stepsFor(ctx, topic.steps)
  const next = stepsFor(ctx, topic.next)
  const notes = stepsFor(ctx, topic.notes ?? [])
  const prereq = stepsFor(ctx, topic.prereq ?? [])
  const fields = fieldsFor(ctx, topic.fields ?? [])
  const effects = stepsFor(ctx, topic.effects ?? [])
  const fixes = stepsFor(ctx, topic.fixes ?? [])
  const cannot = stepsFor(ctx, topic.cannot ?? [])
  const around = topicNeighbors(ctx, topic)
  // 「何のための操作か」と「手順」のほかは畳んでおく（見出しを押すと開く）
  const fold = (title: string, body: ReactNode) => (
    <details className="help-acc-item">
      <summary><h2>{title}</h2></summary>
      <div className="help-acc-body">{body}</div>
    </details>
  )
  const list = (title: string, items: HelpStep[]) => items.length > 0 && fold(title, (
    <ul className="help-notes">
      {items.map((s) => <li key={s.text}><StepBody ctx={ctx} step={s} /></li>)}
    </ul>
  ))
  return (
    <>
      <nav className="help-crumbs" aria-label="ヘルプの中の位置">
        <Link to="/help">ヘルプ</Link> › <Link to={`/help/${section.key}`}>{section.title}</Link> › {topic.title}
      </nav>
      <div className="page-header">
        <div><h1>{topic.title}</h1></div>
      </div>
      <HelpSearchBox ctx={ctx} showResults={false} />
      <article className="card help-topic">
        <h2>何のための操作か</h2>
        <p>{topic.purpose}</p>
        {list('事前に必要なこと', prereq)}
        <h2>手順</h2>
        <ol className="help-steps">
          {steps.map((s) => <li key={s.text}><StepBody ctx={ctx} step={s} /></li>)}
        </ol>
        {fields.length > 0 && fold('入力する項目', (
          <dl className="help-fields">
            {fields.map((f) => (
              <div key={f.name}>
                <dt><strong>{f.name}</strong></dt>
                <dd>{f.meaning}{f.example && <span className="text-sm text-weak">（例: {f.example}）</span>}</dd>
              </div>
            ))}
          </dl>
        ))}
        {list('終わったあと・ほかの画面への影響', effects)}
        {list('間違えたとき', fixes)}
        {list('できないとき', cannot)}
        {list('補足', notes)}
        {next.length > 0 && fold('次に開く画面', (
          <ul className="help-next">
            {next.map((s) => <li key={s.text}><StepBody ctx={ctx} step={s} /></li>)}
          </ul>
        ))}
      </article>
      <nav className="help-pager" aria-label="前後の項目">
        {around.prev ? <Link to={`/help/${around.prev.id}`}>← {around.prev.title}</Link> : <span />}
        <Link to={`/help/${section.key}`}>{section.title}の一覧</Link>
        {around.next ? <Link to={`/help/${around.next.id}`}>{around.next.title} →</Link> : <span />}
      </nav>
    </>
  )
}

function StepBody({ ctx, step }: { ctx: HelpContext; step: HelpStep }) {
  const view = step.link ? helpLinkView(ctx, step.link) : null
  return (
    <>
      {step.text}
      {view?.kind === 'link' && <>{' '}<Link to={view.to} className="help-link">{view.label} →</Link></>}
      {view?.kind === 'text' && <>{' '}<span className="help-ask">{view.text}</span></>}
    </>
  )
}

function HelpUnavailable({ section }: { section: HelpSection }) {
  return (
    <>
      <nav className="help-crumbs" aria-label="ヘルプの中の位置">
        <Link to="/help">ヘルプ</Link> › <Link to={`/help/${section.key}`}>{section.title}</Link>
      </nav>
      <div className="card">
        <h1 className="mt-0">この手順は、いまのあなたには出していません</h1>
        <p>会社で使っていない機能か、あなたが使えない機能の手順です。必要なときは、管理者に依頼してください。</p>
        <p className="mb-0"><Link to="/help">← ヘルプの目次へ</Link></p>
      </div>
    </>
  )
}

function HelpMissing() {
  return (
    <div className="card">
      <h1 className="mt-0">お探しのヘルプが見つかりませんでした</h1>
      <p className="mb-0"><Link to="/help">← ヘルプの目次へ</Link></p>
    </div>
  )
}
