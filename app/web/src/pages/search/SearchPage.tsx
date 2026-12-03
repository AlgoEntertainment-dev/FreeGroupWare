/**
 * 全データから検索（横断検索）。
 *
 * - 探す言葉は URL に載せない。ヘッダーの検索欄からは router の state で受け取り、戻ったときのために state に残す
 * - 見る人が見られる記録だけを、種類ごとにまとめて出す（件数も見られるものの数。2 万件に届いたら「2万件以上」）
 * - 一致した言葉の強調は、サーバーが返す区切りを文字として並べる（HTML として読まない）
 * - 入力の候補（ブラウザの入力の履歴・言葉の予測）は出さない
 */
import { useEffect, useMemo, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { ApiError, api } from '../../api/client'
import {
  EMPTY_FORM, FACET, activeFilterCount, availableFacets, buildRequest, canIncludeDeleted, checkQuery, countLabel,
  formFromState, formProblems, ignoredNotice, includeDeletedLabel, indexNotice, pageCount, readyToSearch, resultLink, searchApi,
  segmentsOf, statusChoices, toggleKind, unreadLabel,
} from '../../api/search'
import type { SearchForm, SearchFormProblems, SearchGroup, SearchItem, SearchSegment } from '../../api/search'
import { useSession } from '../../app/SessionContext'
import { GuardedLink } from '../../components/GuardedLink'
import {
  Badge, EmptyState, ErrorBox, Field, Loading, Notice, SelectField, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { PersonSelect } from '../ops/common'

export function SearchPage() {
  const session = useSession()
  const location = useLocation()
  const navigate = useNavigate()
  const userId = session.user?.id ?? null
  const incomingAt = (location.state as { at?: unknown } | null)?.at

  // ヘッダーの検索欄から来たとき（{ q }）・戻ってきたとき（{ form }）は、その条件で探す
  const [form, setForm] = useState<SearchForm>(() => formFromState(location.state))
  const [submitted, setSubmitted] = useState<SearchForm | null>(() => {
    const f = formFromState(location.state)
    return readyToSearch(f) ? f : null
  })
  const [problems, setProblems] = useState<SearchFormProblems>({})
  const [run, setRun] = useState(0)
  const [filtersOpen, setFiltersOpen] = useState(() => activeFilterCount(formFromState(location.state)) > 0)
  const handledAt = useRef<unknown>(incomingAt)
  const inputRef = useRef<HTMLInputElement>(null)

  const meta = useQuery({ queryKey: ['search-meta'], queryFn: searchApi.meta, staleTime: 60_000 })
  const canDept = session.can('core.department:read')
  const depts = useQuery({
    queryKey: ['departments-lite'],
    queryFn: () => api.get<{ items: { id: number; name: string }[] }>('/api/departments'),
    enabled: canDept,
    staleTime: 60_000,
  })

  const start = (next: SearchForm, { quietEmpty = false } = {}) => {
    if (quietEmpty && !next.q.trim()) {
      setProblems({})
      setSubmitted(null)
      inputRef.current?.focus()
      return
    }
    const qProblem = checkQuery(next.q)
    const found = { ...(qProblem ? { q: qProblem } : {}), ...formProblems(next) }
    setProblems(found)
    if (Object.keys(found).length > 0) {
      if (found.amountMin || found.amountMax || found.dateTo) setFiltersOpen(true)
      return
    }
    setSubmitted(next)
    setRun((n) => n + 1)
    // 戻ったときに同じ条件で探し直せるよう、条件を画面の state に残す（URL には載せない）
    navigate(location.pathname, { replace: true, state: { form: next } })
  }

  // ヘッダーの検索欄から、もう一度探したとき（この画面を開いたまま）
  useEffect(() => {
    if (incomingAt === undefined || incomingAt === handledAt.current) return
    handledAt.current = incomingAt
    const next = formFromState(location.state)
    setForm(next)
    start(next, { quietEmpty: true })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [incomingAt])

  useEffect(() => {
    if (!submitted) inputRef.current?.focus()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const request = useMemo(() => (submitted ? buildRequest(submitted, userId) : null), [submitted, userId])
  const result = useQuery({
    queryKey: ['search', request, run],
    queryFn: () => searchApi.search(request!),
    enabled: request !== null,
    retry: false,
    staleTime: 0,
    gcTime: 30_000,
    refetchOnWindowFocus: false,
  })

  const set = (patch: Partial<SearchForm>) => setForm((f) => ({ ...f, ...patch }))
  const kinds = meta.data?.kinds ?? []
  const facets = availableFacets(meta.data, form.kinds)
  const statuses = statusChoices(meta.data, form.kinds)
  const showDeleted = canIncludeDeleted(meta.data, form.kinds)
  const filterCount = activeFilterCount(form)

  const onKinds = (next: string[]) => {
    const keepStatus = statusChoices(meta.data, next).some((s) => s.code === form.status)
    set({ kinds: next, ...(keepStatus ? {} : { status: '' }) })
  }
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    start(form)
  }
  const onlyKind = (kind: string) => {
    const next = { ...(submitted ?? form), kinds: [kind] }
    setForm(next)
    start(next)
  }

  const data = result.data
  const single = (submitted?.kinds.length ?? 0) === 1

  return (
    <>
      <div className="page-header">
        <div>
          <h1>全データから検索</h1>
          <p className="page-description">
            あなたが見られる記録を、種類をまたいでまとめて探します。探した言葉は、操作履歴にも画面のアドレス（URL）にも残りません。
          </p>
        </div>
      </div>

      <form className="card search-form" onSubmit={onSubmit} autoComplete="off" role="search" aria-label="全データから検索">
        <div className="search-main">
          <Field label="探す言葉" error={problems.q} hint="2 文字以上。空白で区切ると、すべての言葉を含むものだけが出ます（8 個・200 文字まで）。">
            {(id) => (
              <input
                id={id} ref={inputRef} type="text" value={form.q} onChange={(e) => set({ q: e.target.value })}
                autoComplete="off" autoCorrect="off" spellCheck={false} maxLength={200}
              />
            )}
          </Field>
          <div className="search-actions">
            <button type="submit" className="btn btn-save">検索する</button>
            <button type="button" className="btn" onClick={() => { setForm({ ...EMPTY_FORM, q: form.q }); setProblems({}) }}>
              条件をクリア
            </button>
          </div>
        </div>

        <details className="search-filters" open={filtersOpen} onToggle={(e) => setFiltersOpen((e.currentTarget as HTMLDetailsElement).open)}>
          <summary>絞り込み{filterCount > 0 ? `（${filterCount} 件の条件）` : '（種類・部署・担当者・日付・金額など）'}</summary>

          <fieldset className="search-kinds-box">
            <legend>探す種類（選ばなければ、見られるすべての種類）</legend>
            {meta.isLoading ? <Loading /> : (
              <div className="search-kinds">
                {kinds.map((k) => (
                  <label key={k.kind}>
                    <input type="checkbox" checked={form.kinds.includes(k.kind)} onChange={() => onKinds(toggleKind(form.kinds, k.kind))} />
                    {k.label}
                  </label>
                ))}
              </div>
            )}
            {form.kinds.length > 0 && (
              <button type="button" className="btn btn-sm" onClick={() => onKinds([])}>種類の選択を外す</button>
            )}
          </fieldset>

          <div className="search-filter-grid">
            {facets.has(FACET.department) && canDept && depts.data && (
              <SelectField
                label="部署" value={form.departmentId} onChange={(v) => set({ departmentId: v })}
                options={[{ value: '', label: 'すべての部署' }, ...depts.data.items.map((d) => ({ value: String(d.id), label: d.name }))]}
              />
            )}
            {facets.has(FACET.staff) && (
              <PersonSelect label="担当者" value={form.staffId} onChange={(id) => set({ staffId: id })} />
            )}
            {facets.has(FACET.date) && (
              <>
                <Field label="日付（から）">
                  {(id) => <input id={id} type="date" value={form.dateFrom} onChange={(e) => set({ dateFrom: e.target.value })} />}
                </Field>
                <Field label="日付（まで）" error={problems.dateTo}>
                  {(id) => <input id={id} type="date" value={form.dateTo} onChange={(e) => set({ dateTo: e.target.value })} />}
                </Field>
              </>
            )}
            {statuses.length > 0 && (
              <SelectField
                label="状態" value={form.status} onChange={(v) => set({ status: v })}
                options={[{ value: '', label: 'すべての状態' }, ...statuses.map((s) => ({ value: s.code, label: s.label }))]}
              />
            )}
            {facets.has(FACET.amount) && (
              <>
                <Field label="金額（から）" error={problems.amountMin}>
                  {(id) => (
                    <input id={id} type="text" inputMode="numeric" autoComplete="off" value={form.amountMin}
                      onChange={(e) => set({ amountMin: e.target.value })} placeholder="例: 10,000" />
                  )}
                </Field>
                <Field label="金額（まで）" error={problems.amountMax}>
                  {(id) => (
                    <input id={id} type="text" inputMode="numeric" autoComplete="off" value={form.amountMax}
                      onChange={(e) => set({ amountMax: e.target.value })} placeholder="例: 50,000" />
                  )}
                </Field>
              </>
            )}
            {facets.has(FACET.number) && (
              <Field label="番号" hint="見積番号・伝票番号などの一部">
                {(id) => (
                  <input id={id} type="text" autoComplete="off" value={form.number} maxLength={100}
                    onChange={(e) => set({ number: e.target.value })} />
                )}
              </Field>
            )}
          </div>

          <div className="search-checks">
            {facets.has(FACET.attachment) && (
              <Check checked={form.hasAttachment} onChange={(v) => set({ hasAttachment: v })}>添付ファイルがあるものだけ</Check>
            )}
            {facets.has(FACET.creator) && userId !== null && (
              <Check checked={form.mine} onChange={(v) => set({ mine: v })}>自分が作成したものだけ</Check>
            )}
            {facets.has(FACET.unread) && (
              <Check checked={form.unread} onChange={(v) => set({ unread: v })}>{unreadLabel(meta.data, form.kinds)}</Check>
            )}
            {showDeleted && (
              <Check checked={form.includeDeleted} onChange={(v) => set({ includeDeleted: v })}>
                {includeDeletedLabel(meta.data, form.kinds)}
              </Check>
            )}
          </div>
          {!filtersOpen ? null : (
            <p className="text-sm text-weak mb-0">
              条件は、その項目を持つ種類にだけ効きます（例: 金額の条件を入れると、金額の無い種類は結果に出ません）。
            </p>
          )}
        </details>
      </form>

      {meta.data && indexNotice(meta.data.index) && !data && (
        <Notice tone="warn">{indexNotice(meta.data.index)}</Notice>
      )}

      {submitted && result.isLoading && <div className="card"><Loading label="探しています…" /></div>}
      {result.error && <SearchError error={result.error} />}

      {data && (
        <>
          {indexNotice(data.index) && <Notice tone="warn">{indexNotice(data.index)}</Notice>}
          {ignoredNotice(data.ignored_terms) && <Notice tone="info">{ignoredNotice(data.ignored_terms)}</Notice>}
          {data.groups.length === 0 ? (
            <div className="card">
              <EmptyState
                icon="🔎"
                title="見つかりませんでした"
                hint="言葉を短くする・別の言い方にする・絞り込みの条件を外すと、見つかることがあります。"
                action={<Link to="/help/trouble-search">検索しても出ないとき</Link>}
              />
            </div>
          ) : (
            <>
              <p className="search-summary" role="status">
                「{data.terms.join(' ')}」を含む記録が {data.groups.length} 種類で見つかりました。
                {single ? '' : ' 種類ごとに新しい順に並べています。'}
              </p>
              {data.groups.map((g) => (
                <KindGroup
                  key={`${g.kind}-${run}`} group={g} base={submitted!} userId={userId} single={single} onOnly={onlyKind}
                />
              ))}
            </>
          )}
        </>
      )}
    </>
  )
}

function Check({ checked, onChange, children }: { checked: boolean; onChange: (v: boolean) => void; children: ReactNode }) {
  return (
    <label className="checkbox-row">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>{children}</span>
    </label>
  )
}

/** 検索の誤り。親機に届かなかったときは、保存ではないので「もう一度探す」とだけ案内する。 */
function SearchError({ error }: { error: unknown }) {
  if (error instanceof ApiError && error.isNetwork) {
    return (
      <Notice tone="danger" title="親機に届きませんでした">
        <p className="mb-0">つながりを確かめてから、もう一度「検索する」を押してください（検索では何も変わりません）。</p>
      </Notice>
    )
  }
  return <ErrorBox error={error} />
}

/** 1 つの種類の結果（種類ごとにページを送る）。 */
function KindGroup({ group, base, userId, single, onOnly }: {
  group: SearchGroup
  base: SearchForm
  userId: number | null
  single: boolean
  onOnly: (kind: string) => void
}) {
  const [page, setPage] = useState(1)
  const request = page > 1 ? buildRequest(base, userId, { kinds: [group.kind], page, perPage: group.per_page }) : null
  const more = useQuery({
    queryKey: ['search', request],
    queryFn: () => searchApi.search(request!),
    enabled: request !== null,
    retry: false,
    gcTime: 30_000,
    refetchOnWindowFocus: false,
    placeholderData: keepPreviousData,
  })
  const shown = page > 1 ? more.data?.groups.find((g) => g.kind === group.kind) : group
  const total = (page > 1 ? shown?.total : undefined) ?? group.total
  const pages = pageCount(total, group.per_page)
  const headingId = `search-group-${group.kind}`

  return (
    <section className="card search-group" aria-labelledby={headingId}>
      <div className="card-head">
        <h2 id={headingId}>
          {group.label}
          <span className="search-count">{countLabel({ total, capped: group.capped })}</span>
        </h2>
        {!single && total > group.items.length && (
          <button type="button" className="btn btn-sm" onClick={() => onOnly(group.kind)}>この種類だけで探す</button>
        )}
      </div>
      {more.error ? <SearchError error={more.error} /> : null}
      {page > 1 && !shown ? <Loading label="探しています…" /> : <ResultTable label={group.label} items={shown?.items ?? []} />}
      {pages > 1 && (
        <nav className="pagination" aria-label={`${group.label}の結果のページ`}>
          <button type="button" className="btn btn-sm" disabled={page <= 1 || more.isFetching} onClick={() => setPage(page - 1)}>前へ</button>
          <span className="info">{page} / {pages} ページ</span>
          <button type="button" className="btn btn-sm" disabled={page >= pages || more.isFetching} onClick={() => setPage(page + 1)}>次へ</button>
        </nav>
      )}
    </section>
  )
}

function ResultTable({ label, items }: { label: string; items: SearchItem[] }) {
  return (
    <div className="table-wrap">
      <table className="data search-results">
        <thead>
          <tr>
            <th scope="col">種類</th>
            <th scope="col">番号</th>
            <th scope="col">件名・名称</th>
            <th scope="col">相手先</th>
            <th scope="col">担当者</th>
            <th scope="col">部署</th>
            <th scope="col">日付</th>
            <th scope="col">状態</th>
            <th scope="col">一致した項目</th>
            <th scope="col">抜粋</th>
            <th scope="col">更新日時</th>
          </tr>
        </thead>
        <tbody>
          {items.map((it) => <ResultRow key={`${it.kind}-${it.id}`} label={label} item={it} />)}
        </tbody>
      </table>
    </div>
  )
}

function ResultRow({ label, item }: { label: string; item: SearchItem }) {
  const title = <Segments segs={segmentsOf(item.title_segments, item.title || '（名前なし）')} />
  // 削除済みのものは、ふつうの画面では開けない。ごみ箱を見られる人には、ごみ箱の画面へのリンクになる（サーバーが入れる）
  const link = resultLink(item)
  const snippet = segmentsOf(item.snippet, '')
  return (
    <tr className={item.deleted ? 'row-muted' : undefined}>
      <td data-label="種類" className="nowrap">{label}</td>
      <td data-label="番号" className="nowrap">{item.number}</td>
      <td className="col-title">
        {link ? <GuardedLink to={link}>{title}</GuardedLink> : <span>{title}</span>}
        {item.deleted && <> <Badge tone="red">削除済み</Badge></>}
        {item.has_attachment && <span className="search-attach" role="img" aria-label="添付ファイルあり" title="添付ファイルあり"> 📎</span>}
        {item.amount !== null && <span className="search-sub">{formatYen(item.amount)}</span>}
      </td>
      <td data-label="相手先" className="col-party">{item.counterparty}</td>
      <td data-label="担当者" className="nowrap">{item.staff}</td>
      <td data-label="部署" className="nowrap">{item.department}</td>
      <td data-label="日付" className="nowrap">{/^\d{4}-\d{2}-\d{2}$/.test(item.date) ? formatDate(item.date) : item.date}</td>
      <td data-label="状態" className="nowrap">{item.status_label || item.status}</td>
      <td data-label="一致した項目">{(item.matched_fields ?? []).join('・')}</td>
      <td data-label="抜粋" className="col-snippet">
        {snippet.length > 0 && (
          <>
            {item.snippet_field && <span className="search-snippet-field">{item.snippet_field}：</span>}
            <Segments segs={snippet} />
          </>
        )}
      </td>
      <td data-label="更新日時">{item.updated_at ? formatDateTime(item.updated_at) : ''}</td>
    </tr>
  )
}

/** 区切りを文字として並べる（一致した部分だけ印を付ける）。 */
function Segments({ segs }: { segs: SearchSegment[] }) {
  return (
    <>
      {segs.map((s, i) => (s.hit ? <mark key={i} className="search-hit">{s.text}</mark> : <span key={i}>{s.text}</span>))}
    </>
  )
}
