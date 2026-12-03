/** 社内掲示板: 一覧・投稿の表示（既読）・投稿と変更。 */
import { useEffect, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { useSubmitKey } from '../../api/submit'
import type { ListResponse } from '../../api/types'
import type { BoardPost, BoardReader, PeopleOptions } from '../../api/schedule'
import { BOARD_CATEGORIES } from '../../api/schedule'
import { useSession } from '../../app/SessionContext'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { GuardedLink } from '../../components/GuardedLink'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime,
} from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { Pager, useFlash, useListParams, useNavigateAfterSave } from '../../components/sales'

export function BoardPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const category = list.get('category')
  const unread = list.get('unread') === '1'
  const expired = list.get('expired') === '1'
  const page = list.page
  const { data, isLoading, error } = useQuery({
    queryKey: ['board', category, unread, expired, page],
    queryFn: () => api.get<ListResponse<BoardPost>>(`/api/board/posts${query({ category, unread: unread ? '1' : '', expired: expired ? '1' : '', page, per_page: 30 })}`),
  })
  const items = data?.items ?? []
  return (
    <>
      <div className="page-header">
        <div>
          <h1>社内掲示板</h1>
          <p className="page-description">会社・部署からのお知らせです。未読のものに「未読」と表示します。</p>
        </div>
        <div className="spacer" />
        {session.can('board.post:create') && <Link to="/board/new" className="btn btn-save">＋ 投稿する</Link>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      <div className="card">
        <div className="toolbar">
          <select aria-label="区分" value={category} onChange={(e) => list.set({ category: e.target.value, unread: unread ? '1' : '', expired: expired ? '1' : '' })}>
            <option value="">すべての区分</option>
            {BOARD_CATEGORIES.map((c) => <option key={c.value} value={c.value}>{c.label}</option>)}
          </select>
          <label className="checkbox-inline">
            <input type="checkbox" checked={unread} onChange={(e) => list.set({ category, unread: e.target.checked ? '1' : '', expired: expired ? '1' : '' })} /> 未読だけ
          </label>
          <label className="checkbox-inline">
            <input type="checkbox" checked={expired} onChange={(e) => list.set({ category, unread: unread ? '1' : '', expired: e.target.checked ? '1' : '' })} /> 掲示の期限が過ぎたものも表示する
          </label>
        </div>
        {isLoading ? <Loading /> : items.length === 0 ? (
          <EmptyState
            icon="📌" title="お知らせはありません"
            hint={session.can('board.post:create') ? '「＋ 投稿する」から、会社・部署へのお知らせを出せます。' : '会社・部署からのお知らせが出ると、ここに並びます。'}
          />
        ) : (
          <ul className="board-list">
            {items.map((p) => (
              <li key={p.id} className={`board-item${p.read ? '' : ' unread'}${p.pinned ? ' pinned' : ''}`}>
                <div>
                  {p.pinned && <Badge tone="orange">先頭に固定</Badge>}{' '}
                  {!p.read && p.status === 'published' && <Badge tone="blue">未読</Badge>}{' '}
                  {p.status !== 'published' && <Badge tone="gray">{p.status_label}</Badge>}{' '}
                  <Link to={`/board/${p.id}`} className="board-title">{p.title}</Link>
                </div>
                <div className="text-sm text-weak">
                  {p.category_label}・{p.department_name ? `${p.department_name}あて` : '全員あて'}・{p.author}・
                  {p.published_at ? formatDateTime(p.published_at) : '未公開'}
                  {p.expires_on && `・掲示の期限 ${formatDate(p.expires_on)}`}
                </div>
              </li>
            ))}
          </ul>
        )}
        <Pager page={page} perPage={30} total={data?.total ?? 0} onPage={(pg) => list.set({ category, unread: unread ? '1' : '', expired: expired ? '1' : '', page: pg })} />
      </div>
    </>
  )
}

export function BoardPostPage() {
  const { id } = useParams()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const after = useNavigateAfterSave()
  const [deleting, setDeleting] = useState(false)
  const { data, isLoading, error } = useQuery({
    queryKey: ['board-post', id],
    queryFn: () => api.get<{ post: BoardPost; approval: { id: number; status_label: string } | null }>(`/api/board/posts/${id ?? ''}`),
  })
  const post = data?.post
  // 開いた投稿はサーバー側で既読になるため、一覧とホームの未読の表示を読み直す
  const postId = post?.id
  useEffect(() => {
    if (postId === undefined) return
    void queryClient.invalidateQueries({ queryKey: ['board'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }, [postId, queryClient])
  const readers = useQuery({
    queryKey: ['board-readers', id],
    queryFn: () => api.get<{ items: BoardReader[]; read: number; total: number }>(`/api/board/posts/${id ?? ''}/readers`),
    enabled: Boolean(post?.can_edit && post.status === 'published'),
  })
  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!post) return null
  return (
    <>
      <div className="page-header">
        <div>
          <h1>{post.title}</h1>
          <p className="page-description">
            {post.category_label}・{post.department_name ? `${post.department_name}あて` : '全員あて'}・{post.author}・
            {post.published_at ? formatDateTime(post.published_at) : '未公開'}
          </p>
        </div>
        <div className="spacer" />
        <Link to="/board" className="btn">← 一覧へ</Link>
        {post.can_edit && post.status !== 'pending' && <Link to={`/board/${post.id}/edit`} className="btn">変更する</Link>}
        {post.can_edit && post.status !== 'pending' && <button type="button" className="btn btn-outline-danger" onClick={() => setDeleting(true)}>削除する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {post.status !== 'published' && (
        <Notice tone={post.status === 'pending' ? 'info' : 'warn'} title={`この投稿は「${post.status_label}」です`}>
          <p className="mb-0">
            {post.status === 'pending' ? '承認されると公開され、対象の人にお知らせが届きます。' : '内容を見直して、もう一度投稿してください。'}
            {data?.approval && <> <GuardedLink to={`/approvals/${data.approval.id}`} fallback={null}>承認の状況を見る</GuardedLink></>}
          </p>
        </Notice>
      )}
      {post.expired && <Notice tone="warn" title="掲示の期限が過ぎています"><p className="mb-0">期限: {formatDate(post.expires_on)}</p></Notice>}
      <div className="card"><div className="board-body">{post.body || '（本文はありません）'}</div></div>
      {readers.data && (
        <div className="card">
          <h2>読んだ人（{readers.data.read} / {readers.data.total} 人）</h2>
          <ul className="compact-list">
            {readers.data.items.map((r) => (
              <li key={r.name}>{r.name}（{r.department || '部署なし'}）：{r.read_at ? `既読 ${formatDateTime(r.read_at)}` : 'まだ読んでいません'}</li>
            ))}
          </ul>
        </div>
      )}
      {deleting && (
        <DeleteDialog
          kind="board_post" id={post.id} label={post.title} path={`/api/board/posts/${post.id}`}
          note={<p className="text-sm text-weak">掲示板から消えます（読んだ人の記録も一緒にごみ箱に入ります）。</p>}
          onCancel={() => setDeleting(false)}
          onDeleted={async (_res, message) => {
            setDeleting(false)
            await queryClient.invalidateQueries({ queryKey: ['board'] })
            after.go('/board', { saved: message })
          }}
        />
      )}
    </>
  )
}

export function BoardEditPage() {
  const { id } = useParams()
  const { data, isLoading, error } = useQuery({
    queryKey: ['board-post', id],
    queryFn: () => api.get<{ post: BoardPost }>(`/api/board/posts/${id ?? ''}`),
    enabled: Boolean(id),
  })
  if (id && isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  return <BoardEditor key={data?.post.version ?? 0} post={data?.post ?? null} />
}

function BoardEditor({ post }: { post: BoardPost | null }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  const confirm = useConfirmPopup()
  const opts = useQuery({ queryKey: ['schedule-people'], queryFn: () => api.get<PeopleOptions>('/api/schedule/people'), enabled: session.hasModule('schedule') })
  const depts = useQuery({ queryKey: ['departments-lite'], queryFn: () => api.get<{ items: { id: number; name: string }[] }>('/api/departments') })
  const [title, setTitle] = useState(post?.title ?? '')
  const [body, setBody] = useState(post?.body ?? '')
  const [category, setCategory] = useState(post?.category ?? 'info')
  const [dept, setDept] = useState(post?.department_id ? String(post.department_id) : '')
  const [pinned, setPinned] = useState(post?.pinned ?? false)
  const [expires, setExpires] = useState(post?.expires_on ?? '')
  const dirty = title !== (post?.title ?? '') || body !== (post?.body ?? '')
  const blocker = useUnsavedGuard(dirty && !after.leaving)
  const canPin = session.can('board.post:manage')
  // 投稿の送信の識別子（api/submit.ts の決まり。押し直しても投稿は 1 件だけ）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const b = { title, body, category, department_id: dept ? Number(dept) : null, pinned, expires_on: expires, version: post?.version ?? 0 }
      return post
        ? api.put<{ id: number; message: string }>(`/api/board/posts/${post.id}`, b)
        : createKey.run((key) => api.post<{ id: number; message: string }>('/api/board/posts', { ...b, request_key: key }))
    },
    onSuccess: async (res) => {
      await queryClient.invalidateQueries({ queryKey: ['board'] })
      await queryClient.invalidateQueries({ queryKey: ['board-post'] })
      after.go(`/board/${res.id}`, { saved: res.message })
    },
  })
  const deptOptions = (depts.data?.items ?? opts.data?.departments ?? []).map((d) => ({ value: String(d.id), label: `${d.name}あて` }))
  return (
    <>
      <div className="page-header">
        <div>
          <h1>{post ? '投稿を変更する' : '掲示板に投稿する'}</h1>
          <p className="page-description">公開すると、対象の人にアプリ内のお知らせが届きます。</p>
        </div>
      </div>
      <ErrorBox error={save.error} />
      {/* 投稿を管理する人は承認を通さないため、案内しない */}
      {!canPin && <ApprovalRouteNotice target="board_post" />}
      <div className="card">
        <TextField label="件名" required value={title} onChange={setTitle} placeholder="例）健康診断の日程について" error={fieldError(save.error, 'title')} />
        <div className="form-grid">
          <SelectField label="区分" value={category} onChange={setCategory} options={BOARD_CATEGORIES} error={fieldError(save.error, 'category')} />
          <SelectField label="だれに向けて" value={dept} onChange={setDept}
            options={[{ value: '', label: '全員あて' }, ...deptOptions]} hint="部署あてにすると、その部署と配下の部署の人にだけ表示します。" />
          <TextField label="掲示の期限（任意）" type="date" value={expires} onChange={setExpires} error={fieldError(save.error, 'expires_on')}
            hint="過ぎると一覧に出なくなります（消えはしません）。" />
        </div>
        <TextAreaField label="本文" value={body} onChange={setBody} rows={10} error={fieldError(save.error, 'body')} />
        {canPin && (
          <div className="checkbox-row">
            <input type="checkbox" id="post-pin" checked={pinned} onChange={(e) => setPinned(e.target.checked)} />
            <label htmlFor="post-pin">一覧の先頭に固定する</label>
          </div>
        )}
      </div>
      <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
        <Link to={post ? `/board/${post.id}` : '/board'} className="btn">やめる</Link>
        <SaveButton
          type="button" busy={save.isPending} disabled={!title.trim()} busyLabel="送っています…"
          onClick={async () => {
            // 投稿済みのものを変えるときは、保存の前に確かめる（新しく投稿するときは、そのまま送る）
            if (post && !(await confirm({
              title: 'この内容で投稿を更新しますか？',
              message: (
                <>
                  <p>
                    「{post.title}」を、入力した内容に更新します。
                    {post.status === 'published' ? '公開中の投稿が、新しい内容に変わります。' : '保存すると公開され、対象の人にお知らせが届きます。'}
                  </p>
                  {!canPin && <p>承認を使う設定のときは、承認を申請します。承認されるまで、この投稿はほかの人に表示されません。</p>}
                </>
              ),
              confirmLabel: '変更を保存する', variant: 'save',
            }))) return
            save.mutate()
          }}
        >
          {post ? '変更を保存する' : '投稿する'}
        </SaveButton>
      </div>
      <UnsavedDialog blocker={blocker} />
    </>
  )
}
