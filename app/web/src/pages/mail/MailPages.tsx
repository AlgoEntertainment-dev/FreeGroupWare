/**
 * 社内メールの画面: 受信・未読・送信済み・下書き・ごみ箱・添付の一覧・書く・詳細。
 *
 * - 登録した人どうしの連絡だけ（外部のメールアドレスには送れない）
 * - 一覧に件名が出ただけでは既読にしない。詳細を開いたときに、その人の分だけ既読になる
 * - 送ったメールは変えられない（訂正は新しいメールとして送る）。ごみ箱へ・戻す・完全に消すは、自分の箱だけを変える
 * - 受け取ったメールからは、返信・全員に返信・転送ができる（どれも親機が下書きを作る。転送は宛先が空で、元の添付は写して付く）
 * - 添付は 1 つずつ送って検査する（検査中は「送る」を押せない）。受け付けなかったものは、名前つきで理由を出す
 * - 添付は、ボタンから選ぶ・カメラで撮る・添付の欄へドラッグして落とす、のどれでも付けられる（どれも同じ道を通る）
 * - 画面の出し分けは利便性のため。アクセス制御は親機で行う
 */
import { useCallback, useEffect, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import {
  attachmentHref, bulkActionsFor, changedCount, invalidRecipientIds, MAIL_PER_PAGE, mailApi, recipientSummary,
  sendBlockReason, uploadStatusLabel,
} from '../../api/mail'
import type { BulkAction, MailDraft, MailFolder, MailPerson, UploadItem } from '../../api/mail'
import { useSession } from '../../app/SessionContext'
import { useTouchDevice } from '../../app/device'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { SavedBanner, SaveButton, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { UserPicker } from '../../components/UserPicker'
import type { PickerDepartment } from '../../components/pickList'
import type { PickerPerson } from '../../components/pickPeople'
import {
  Badge, DataCards, EmptyState, ErrorBox, Loading, Notice, TextAreaField, TextField,
  fieldError, formatBytes, formatDateTime,
} from '../../components/ui'
import { mailComposeTitle, mailKindLabel, mailKindTag } from './kind'
import { MailTabs, Pager } from './shared'

type BoxFolder = 'inbox' | 'unread' | 'sent' | 'trash'

function useMailMeta() {
  return useQuery({ queryKey: ['mail', 'meta'], queryFn: mailApi.meta, staleTime: 30_000 })
}

function useMailCounts() {
  return useQuery({ queryKey: ['mail', 'counts'], queryFn: mailApi.counts })
}

/** 社内メールの一覧の画面（フォルダごと）。 */
export function MailListPage({ folder }: { folder: MailFolder }) {
  const session = useSession()
  const canCreate = session.can('mail.message:create')
  const counts = useMailCounts()
  return (
    <>
      <div className="page-header">
        <div>
          <h1>社内メール</h1>
          <p className="page-description">会社に登録した人どうしの連絡です（外部のメールアドレスには送れません）。</p>
        </div>
        <div className="spacer" />
        {canCreate && <Link to="/mail/compose" className="btn btn-save">＋ 新しいメール</Link>}
      </div>
      <MailTabs current={folder} counts={counts.data} canCreate={canCreate} />
      {folder === 'drafts' ? <DraftList /> : folder === 'attachments' ? <AttachmentList /> : <BoxList folder={folder} />}
    </>
  )
}

/** 受信・未読・送信済み・ごみ箱（選んでまとめて操作できる）。 */
function BoxList({ folder }: { folder: BoxFolder }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const [page, setPage] = useState(1)
  const [selected, setSelected] = useState<Set<number>>(new Set())
  const list = useQuery({
    queryKey: ['mail', 'list', folder, page],
    queryFn: () => mailApi.list(folder === 'unread' ? 'inbox' : folder, folder === 'unread', page),
  })
  const items = list.data?.items ?? []
  const actions = bulkActionsFor(folder)

  // 見ている行が変わったら、選択を見えている行だけにする
  useEffect(() => {
    setSelected((cur) => new Set([...cur].filter((id) => items.some((it) => it.id === id))))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [list.data])

  const bulk = useMutation({
    mutationFn: ({ action, ids }: { action: BulkAction; ids: number[] }) => mailApi.bulk(action, ids),
    onSuccess: async (r, v) => {
      setSelected(new Set())
      const label = actions.find((a) => a.action === v.action)?.label ?? ''
      feedback.succeed(r.skipped > 0 ? `${r.changed} 通を「${label}」にしました（${r.skipped} 通はそのままです）。` : `${r.changed} 通を「${label}」にしました。`)
      await queryClient.invalidateQueries({ queryKey: ['mail'] })
      void session.refresh()
    },
  })

  const run = async (action: BulkAction) => {
    const ids = [...selected]
    if (ids.length === 0) return
    if (action === 'purge') {
      const ok = await confirm({
        title: `選んだ ${ids.length} 通を完全に消しますか？`,
        message: (
          <>
            <p>あなたの箱から見えなくなります。<strong>元に戻せません。</strong></p>
            <p>送った人・ほかの宛先の人の箱からは消えません。</p>
          </>
        ),
        confirmLabel: '完全に消す',
      })
      if (!ok) return
    }
    bulk.mutate({ action, ids })
  }

  const allOnPage = items.length > 0 && items.every((it) => selected.has(it.id))
  const toggleAll = () => setSelected(allOnPage ? new Set() : new Set(items.map((it) => it.id)))
  const toggle = (id: number) => setSelected((cur) => {
    const next = new Set(cur)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    return next
  })

  const emptyText: Record<BoxFolder, string> = {
    inbox: '受け取った社内メールはありません。', unread: '読んでいない社内メールはありません。',
    sent: '送った社内メールはありません。', trash: 'ごみ箱は空です。',
  }

  return (
    <div className="card">
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={list.error} />
      <ErrorBox error={bulk.error} />
      {folder === 'trash' && (
        <p className="text-sm text-weak">ごみ箱の中は、会社で決めた日数を過ぎると、自動であなたの箱から完全に消えます。</p>
      )}
      {actions.length > 0 && items.length > 0 && (
        <div className="mail-toolbar" role="toolbar" aria-label="選んだメールの操作">
          <span className="text-sm">{selected.size > 0 ? `${selected.size} 通を選んでいます` : 'メールを選ぶと、まとめて操作できます'}</span>
          {actions.map((a) => (
            <button
              key={a.action} type="button" className={`btn btn-sm${a.danger ? ' btn-outline-danger' : ''}`}
              disabled={selected.size === 0 || bulk.isPending} onClick={() => void run(a.action)}
            >
              {a.label}
            </button>
          ))}
        </div>
      )}
      {list.isLoading ? (
        <Loading />
      ) : items.length === 0 ? (
        <EmptyState icon="✉️" title={emptyText[folder]} />
      ) : (
        /* スマートフォンの幅では 1 件ずつのカードになる（件名を大きく） */
        <DataCards>
          <table className="data mail-table cards">
            <thead>
              <tr>
                {actions.length > 0 && (
                  <th className="mail-check">
                    <input type="checkbox" aria-label="このページのメールをすべて選ぶ" checked={allOnPage} onChange={toggleAll} />
                  </th>
                )}
                <th>{folder === 'sent' ? '宛先' : folder === 'trash' ? '差出人・宛先' : '差出人'}</th>
                <th>件名</th>
                <th className="num">添付</th>
                <th>日時</th>
              </tr>
            </thead>
            <tbody>
              {items.map((it) => (
                <tr key={it.id} className={it.is_unread ? 'mail-unread' : undefined}>
                  {actions.length > 0 && (
                    <td className="mail-check" data-label="選ぶ">
                      <input
                        type="checkbox" aria-label={`「${it.subject || '件名なし'}」を選ぶ`}
                        checked={selected.has(it.id)} onChange={() => toggle(it.id)}
                      />
                    </td>
                  )}
                  <td className="mail-who" data-label={folder === 'sent' ? '宛先' : '差出人'}>
                    {it.role === 'sender' ? `宛先: ${recipientSummary(it)}` : it.sender_name}
                  </td>
                  <td className="mail-subject-cell cell-main" data-label="件名">
                    {it.is_unread && <Badge tone="blue">未読</Badge>}{' '}
                    {mailKindTag(it.kind) && <span className="text-sm text-weak">{mailKindTag(it.kind)} </span>}
                    <Link to={`/mail/messages/${it.id}`}>{it.subject || '（件名なし）'}</Link>
                  </td>
                  <td className="num" data-label="添付">{it.attachment_count > 0 ? <span title={`添付 ${it.attachment_count} 件`}>📎 {it.attachment_count}</span> : ''}</td>
                  <td className="mail-when" data-label="日時">{formatDateTime(it.sent_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </DataCards>
      )}
      <Pager page={page} total={list.data?.total ?? 0} perPage={MAIL_PER_PAGE} onPage={setPage} />
    </div>
  )
}

/** 下書き（続きを書く・消す）。 */
function DraftList() {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const [page, setPage] = useState(1)
  const list = useQuery({ queryKey: ['mail', 'drafts', page], queryFn: () => mailApi.drafts(page) })
  const remove = useMutation({
    mutationFn: (id: number) => mailApi.deleteDraft(id),
    onSuccess: async () => {
      feedback.succeed('下書きを消しました。')
      await queryClient.invalidateQueries({ queryKey: ['mail'] })
    },
  })
  const items = list.data?.items ?? []
  return (
    <div className="card">
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={list.error} />
      <ErrorBox error={remove.error} />
      {list.isLoading ? (
        <Loading />
      ) : items.length === 0 ? (
        <EmptyState icon="📝" title="下書きはありません。" hint="書きかけのメールは「下書きに保存」で、ここに残せます。" />
      ) : (
        <DataCards>
          <table className="data mail-table cards">
            <thead>
              <tr><th>宛先</th><th>件名</th><th className="num">添付</th><th>最後に保存した日時</th><th></th></tr>
            </thead>
            <tbody>
              {items.map((d) => (
                <tr key={d.id}>
                  <td className="mail-who" data-label="宛先">{recipientSummary(d)}</td>
                  <td className="mail-subject-cell cell-main" data-label="件名">
                    <Link to={`/mail/compose?draft=${d.id}`}>{d.subject || '（件名なし）'}</Link>
                  </td>
                  <td className="num" data-label="添付">{d.attachment_count > 0 ? `📎 ${d.attachment_count}` : ''}</td>
                  <td className="mail-when" data-label="最後に保存した日時">{formatDateTime(d.updated_at)}</td>
                  <td className="actions">
                    <Link to={`/mail/compose?draft=${d.id}`} className="btn btn-sm">続きを書く</Link>{' '}
                    <button
                      type="button" className="btn btn-sm btn-outline-danger" disabled={remove.isPending}
                      onClick={async () => {
                        const ok = await confirm({
                          title: 'この下書きを消しますか？',
                          message: <p>「{d.subject || '件名なし'}」と、付けた添付を消します。<strong>元に戻せません。</strong></p>,
                          confirmLabel: '消す',
                        })
                        if (ok) remove.mutate(d.id)
                      }}
                    >
                      削除
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </DataCards>
      )}
      <Pager page={page} total={list.data?.total ?? 0} perPage={MAIL_PER_PAGE} onPage={setPage} />
    </div>
  )
}

/** 添付の一覧（受信・送信済みのメールの添付。ごみ箱のものは出さない）。 */
function AttachmentList() {
  const [page, setPage] = useState(1)
  const list = useQuery({ queryKey: ['mail', 'attachments', page], queryFn: () => mailApi.attachments(page) })
  const items = list.data?.items ?? []
  return (
    <div className="card">
      <ErrorBox error={list.error} />
      {list.isLoading ? (
        <Loading />
      ) : items.length === 0 ? (
        <EmptyState icon="📎" title="添付はありません。" />
      ) : (
        <DataCards>
          <table className="data mail-table cards">
            <thead>
              <tr><th>ファイル</th><th className="num">大きさ</th><th>メール</th><th>差出人</th><th>日時</th></tr>
            </thead>
            <tbody>
              {items.map((a) => (
                <tr key={a.id}>
                  <td className="mail-subject-cell cell-main" data-label="ファイル"><a href={attachmentHref(a.id)}>📎 {a.name}</a></td>
                  <td className="num nowrap" data-label="大きさ">{formatBytes(a.size_bytes)}</td>
                  <td className="mail-subject-cell" data-label="メール"><Link to={`/mail/messages/${a.message_id}`}>{a.subject || '（件名なし）'}</Link></td>
                  <td className="mail-who" data-label="差出人">{a.role === 'sender' ? 'あなた（送信済み）' : a.sender_name}</td>
                  <td className="mail-when" data-label="日時">{formatDateTime(a.sent_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </DataCards>
      )}
      <Pager page={page} total={list.data?.total ?? 0} perPage={MAIL_PER_PAGE} onPage={setPage} />
    </div>
  )
}

/* ------------------------------------------------------------------ 詳細 */

/** メールの詳細（開くと既読になる）。送った人には既読の状況を出す。 */
export function MailDetailPage() {
  const { id: raw } = useParams()
  const id = Number(raw)
  const session = useSession()
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const canCreate = session.can('mail.message:create')
  const justSent = (location.state as { sent?: boolean } | null)?.sent === true
  const counts = useMailCounts()
  const msg = useQuery({ queryKey: ['mail', 'message', id], queryFn: () => mailApi.message(id), enabled: id > 0, retry: false })
  const m = msg.data
  const receipts = useQuery({
    queryKey: ['mail', 'receipts', id], queryFn: () => mailApi.receipts(id), enabled: m?.role === 'sender',
  })

  // 開いたら既読になるので、未読の数（メニュー・フォルダ）を読み直す
  const refresh = session.refresh
  useEffect(() => {
    if (!m) return
    void queryClient.invalidateQueries({ queryKey: ['mail', 'counts'] })
    void queryClient.invalidateQueries({ queryKey: ['mail', 'list'] })
    void refresh()
  }, [m?.id, queryClient, refresh]) // eslint-disable-line react-hooks/exhaustive-deps

  // 返信・全員に返信・転送は、どれも親機で下書きを作ってから、書く画面へ移る
  const startDraft = useMutation({
    mutationFn: (kind: 'reply' | 'reply_all' | 'forward') =>
      kind === 'forward' ? mailApi.forward(id) : mailApi.reply(id, kind === 'reply_all'),
    onSuccess: (d) => navigate(`/mail/compose?draft=${d.id}`, { state: { excluded: d.excluded ?? [] } }),
  })
  const bulk = useMutation({
    mutationFn: (action: BulkAction) => mailApi.bulk(action, [id]),
    onSuccess: async (_r, action) => {
      await queryClient.invalidateQueries({ queryKey: ['mail'] })
      void refresh()
      if (action === 'purge') {
        navigate('/mail/trash', { replace: true })
        return
      }
      feedback.succeed(action === 'trash' ? 'ごみ箱へ移しました（「ごみ箱」から元に戻せます）。' : action === 'restore' ? '元に戻しました。' : '未読に戻しました。')
    },
  })

  if (msg.isLoading) return <Loading />
  if (msg.error || !m) {
    return (
      <>
        <ErrorBox error={msg.error} />
        <p><Link to="/mail">社内メールの受信へ戻る</Link></p>
      </>
    )
  }

  const back = m.trashed_at ? '/mail/trash' : m.role === 'sender' ? '/mail/sent' : '/mail'
  return (
    <>
      <div className="page-header">
        <div>
          <h1 className="mail-title">{m.subject || '（件名なし）'}</h1>
        </div>
        <div className="spacer" />
        <Link to={back} className="btn btn-sm">一覧へ戻る</Link>
      </div>
      <MailTabs counts={counts.data} canCreate={canCreate} />
      {justSent && <Notice tone="ok"><p className="mb-0">送りました。宛先の人にお知らせが届きます。</p></Notice>}
      {m.trashed_at && <Notice tone="warn"><p className="mb-0">このメールは、あなたのごみ箱にあります。</p></Notice>}
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={startDraft.error} />
      <ErrorBox error={bulk.error} />

      <div className="card">
        <table className="kv mail-meta">
          <tbody>
            <tr>
              <th>差出人</th>
              <td>{m.sender.name}{m.sender.department && <span className="text-sm text-weak">（{m.sender.department}）</span>}</td>
            </tr>
            <tr>
              <th>宛先</th>
              <td>{m.to_all ? `全員（${m.recipient_count} 人）` : m.recipients.map((p) => p.name).join('、')}</td>
            </tr>
            <tr><th>日時</th><td>{formatDateTime(m.sent_at)}</td></tr>
            {mailKindTag(m.kind) && <tr><th>種類</th><td>{mailKindLabel(m.kind)}</td></tr>}
          </tbody>
        </table>
        <div className="mail-body">{m.body || '（本文なし）'}</div>
        {m.attachments.length > 0 && (
          <>
            <h3 className="mail-section-title">添付（{m.attachments.length} 件）</h3>
            <ul className="attach-list">
              {m.attachments.map((a) => (
                <li className="attach-item" key={a.id}>
                  <span aria-hidden="true">📎</span>
                  <span className="attach-name">{a.name}</span>
                  <span className="text-sm text-weak">{formatBytes(a.size_bytes)}</span>
                  <span style={{ flex: 1 }} />
                  <a className="btn btn-sm" href={attachmentHref(a.id)}>保存する</a>
                </li>
              ))}
            </ul>
          </>
        )}
        <div className="btn-row mail-actions">
          {canCreate && !m.trashed_at && (
            <>
              <button type="button" className="btn btn-save" disabled={startDraft.isPending} onClick={() => startDraft.mutate('reply')}>返信</button>
              <button type="button" className="btn" disabled={startDraft.isPending} onClick={() => startDraft.mutate('reply_all')}>全員に返信</button>
              <button type="button" className="btn" disabled={startDraft.isPending} onClick={() => startDraft.mutate('forward')}>転送</button>
            </>
          )}
          {m.role === 'recipient' && !m.trashed_at && (
            <button type="button" className="btn" disabled={bulk.isPending} onClick={() => bulk.mutate('unread')}>未読に戻す</button>
          )}
          {m.trashed_at ? (
            <>
              <button type="button" className="btn" disabled={bulk.isPending} onClick={() => bulk.mutate('restore')}>元に戻す</button>
              <button
                type="button" className="btn btn-outline-danger" disabled={bulk.isPending}
                onClick={async () => {
                  const ok = await confirm({
                    title: 'このメールを完全に消しますか？',
                    message: (
                      <>
                        <p>あなたの箱から見えなくなります。<strong>元に戻せません。</strong></p>
                        <p>送った人・ほかの宛先の人の箱からは消えません。</p>
                      </>
                    ),
                    confirmLabel: '完全に消す',
                  })
                  if (ok) bulk.mutate('purge')
                }}
              >
                完全に消す
              </button>
            </>
          ) : (
            <button type="button" className="btn btn-outline-danger" disabled={bulk.isPending} onClick={() => bulk.mutate('trash')}>ごみ箱へ移す</button>
          )}
        </div>
        {canCreate && (
          <p className="text-sm text-weak mb-0">送ったメールは直せません。訂正は、新しいメールとして送ってください（「返信」「転送」を使うと、元のメールとつながります）。</p>
        )}
      </div>

      {m.role === 'sender' && (
        <section className="card mail-receipts" aria-labelledby="mail-receipts-title">
          <div className="card-head">
            <h2 id="mail-receipts-title">既読の状況</h2>
            {receipts.data && <span className="text-sm">既読 {receipts.data.read} 人・未読 {receipts.data.unread} 人</span>}
          </div>
          <p className="text-sm text-weak">宛先の人がメールを開いたときに既読になります（この状況を見られるのは、送ったあなただけです）。</p>
          <ErrorBox error={receipts.error} />
          {receipts.isLoading ? (
            <Loading />
          ) : (
            <div className="table-wrap">
              <table className="data">
                <thead><tr><th>宛先</th><th>部署</th><th>状態</th><th>初めて開いた日時</th></tr></thead>
                <tbody>
                  {(receipts.data?.items ?? []).map((r) => (
                    <tr key={r.user_id}>
                      <td>{r.name}</td>
                      <td>{r.department}</td>
                      <td>{r.read ? <Badge tone="green">既読</Badge> : <Badge tone="gray">未読</Badge>}</td>
                      <td className="mail-when">{r.first_read_at ? formatDateTime(r.first_read_at) : '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}
    </>
  )
}

/* ------------------------------------------------------------------ 書く */

function errorText(e: unknown): string {
  if (e instanceof ApiError) return [e.cause_, e.remedy].filter((v) => v).join(' ')
  if (e instanceof Error) return e.message
  return '受け付けませんでした。'
}

const toPicker = (p: MailPerson): PickerPerson => ({ id: p.id, name: p.name, department: p.department, login_id: p.login_id })

/** 下書きの答えから、宛先に入れた部署を画面の形にする。 */
function toPickerDepartments(d: MailDraft): PickerDepartment[] {
  return (d.departments ?? []).map((x) => ({
    id: x.id, name: x.name, count: x.count, includeChildren: x.include_children,
  }))
}

/**
 * 宛先の欄の下に出す案内。
 * 実人数が分かるときは「○／100 人」を出す（個人と部署を展開し、重複を除いた数）。
 * 全員宛て送信の権限を持つ人には上限が効かないので、人数だけを出す。
 */
export function recipientHint(limit: number | undefined, count: number | undefined, canSendAll?: boolean): string | undefined {
  if (count === undefined) {
    return limit === undefined ? undefined : `宛先は ${limit} 人までです（部署を入れたときは、展開して重複を除いた実人数で数えます）。`
  }
  if (canSendAll) return `いまの宛先：${count} 人`
  if (limit === undefined) return `いまの宛先：${count} 人`
  return `いまの宛先：${count}／${limit} 人（部署は展開して重複を除いた実人数で数えます）`
}

/** 添付の欄へ落としたもの（ブラウザが渡す DataTransfer のうち、ここで使うところだけ）。 */
interface DroppedStuff {
  items?: ArrayLike<{
    kind: string
    getAsFile: () => File | null
    webkitGetAsEntry?: () => { isDirectory?: boolean } | null
  }> | null
  files?: ArrayLike<File> | null
}

/**
 * 落としたものから、添付にできるファイルだけを取り出す。
 *
 * フォルダ・文字・リンクなど、ファイルでないものは取り出さない（落としても何も起きないだけで、壊れない）。
 * 取り出したファイルは「ファイルを選ぶ」と同じ道（addFiles）を通すので、数・大きさ・形式の確かめも
 * ウイルスの検査も、親機で同じように行われる。
 */
export function droppedFiles(dt: DroppedStuff | null | undefined): File[] {
  if (!dt) return []
  const items = dt.items
  if (items && items.length > 0) {
    const out: File[] = []
    for (let i = 0; i < items.length; i++) {
      const it = items[i]
      if (!it || it.kind !== 'file') continue
      // フォルダは添付にできない（中のファイルを勝手に送らない）
      const entry = it.webkitGetAsEntry ? it.webkitGetAsEntry() : null
      if (entry && entry.isDirectory) continue
      const f = it.getAsFile()
      if (f) out.push(f)
    }
    return out
  }
  return dt.files ? Array.from(dt.files) : []
}

/** 社内メールを書く（下書きを作ってそこへ書き足す。?draft=ID で続きから）。 */
export function MailComposePage() {
  const navigate = useNavigate()
  const location = useLocation()
  const [params, setParams] = useSearchParams()
  const draftParam = Number(params.get('draft') ?? '0')
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const meta = useMailMeta()
  const counts = useMailCounts()
  const loaded = useQuery({
    queryKey: ['mail', 'draft', draftParam], queryFn: () => mailApi.draft(draftParam), enabled: draftParam > 0, retry: false,
  })

  const [draft, setDraft] = useState<MailDraft | null>(null)
  const draftRef = useRef<MailDraft | null>(null)
  const [filledFor, setFilledFor] = useState(0)
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [recipients, setRecipients] = useState<PickerPerson[]>([])
  // 宛先に入れた部署（送るときに、その部署の人へ展開される）
  const [departments, setDepartments] = useState<PickerDepartment[]>([])
  // 宛先に入れられる部署の一覧（人数つき）。ポップアップの「部署から選ぶ」に渡す
  const departmentList = useQuery({
    queryKey: ['mail', 'departments'],
    queryFn: () => mailApi.listDepartments(),
  })
  const departmentOptions: PickerDepartment[] = (departmentList.data ?? []).map((d) => ({
    id: d.id, name: d.name, count: d.count, countWithChildren: d.count_with_children,
  }))
  const [toAll, setToAll] = useState(false)
  const [invalidIds, setInvalidIds] = useState<number[]>([])
  const [uploads, setUploads] = useState<UploadItem[]>([])
  const [excluded] = useState<MailPerson[]>((location.state as { excluded?: MailPerson[] } | null)?.excluded ?? [])
  const [dirty, setDirty] = useState(false)
  const [busy, setBusy] = useState<'' | 'save' | 'send'>('')
  const [error, setError] = useState<unknown>(null)
  const [sentId, setSentId] = useState(0)
  const fileInput = useRef<HTMLInputElement>(null)
  // 指で操作する端末だけに「カメラで撮る」を出す
  const touch = useTouchDevice()
  const cameraInput = useRef<HTMLInputElement>(null)
  // 添付の欄の上にファイルを持ってきているあいだは、落とせる場所として枠を強調する
  const [dragOver, setDragOver] = useState(false)

  // いまの実人数（個人＋部署を展開し、重複・自分・送れない人を除いた数）。「○／100 人」に出す。
  // **数え方は親機の送信のときとまったく同じ**（画面では数えない）
  const headcountKey = JSON.stringify({
    r: recipients.map((r) => r.id).sort((a, b) => a - b),
    d: departments.map((x) => [x.id, !!x.includeChildren]).sort(),
  })
  const headcount = useQuery({
    queryKey: ['mail', 'recipient-count', headcountKey],
    queryFn: () => mailApi.countRecipients(
      recipients.map((r) => r.id),
      departments.map((d) => ({ id: d.id, include_children: !!d.includeChildren })),
    ).then((r) => r.count),
    enabled: !toAll && (recipients.length > 0 || departments.length > 0),
  })

  const keep = (d: MailDraft) => {
    draftRef.current = d
    setDraft(d)
  }

  // 続きから書くときは、保存してある下書きを 1 回だけ入れる（書き足した内容を上書きしない）
  useEffect(() => {
    const d = loaded.data
    if (!d || filledFor === d.id) return
    keep(d)
    setFilledFor(d.id)
    setSubject(d.subject)
    setBody(d.body)
    setRecipients(d.recipients.map(toPicker))
    setDepartments(toPickerDepartments(d))
    setToAll(d.to_all)
    setInvalidIds(d.invalid_recipients.map((p) => p.id))
    setDirty(false)
  }, [loaded.data, filledFor])

  // 送れたら、その詳細へ移る（未保存の確かめが外れてから）
  useEffect(() => {
    if (sentId > 0) navigate(`/mail/messages/${sentId}`, { replace: true, state: { sent: true } })
  }, [sentId, navigate])

  const blocker = useUnsavedGuard(dirty && busy === '' && sentId === 0)
  const edit = <T,>(set: (v: T) => void) => (v: T) => {
    set(v)
    setDirty(true)
  }

  const saveDraft = async (): Promise<MailDraft> => {
    const cur = draftRef.current
    const payload = {
      subject, body, recipient_ids: recipients.map((r) => r.id), to_all: toAll,
      // 部署も宛先と同じく全置き換え（送らないと、保存してある部署が消える）
      departments: departments.map((d) => ({ id: d.id, include_children: !!d.includeChildren })),
    }
    const d = cur ? await mailApi.updateDraft(cur.id, payload, cur.version) : await mailApi.createDraft(payload)
    keep(d)
    setDepartments(toPickerDepartments(d))
    setInvalidIds(d.invalid_recipients.map((p) => p.id))
    if (!cur) {
      setFilledFor(d.id)
      setParams({ draft: String(d.id) }, { replace: true })
    }
    setDirty(false)
    void queryClient.invalidateQueries({ queryKey: ['mail', 'counts'] })
    void queryClient.invalidateQueries({ queryKey: ['mail', 'drafts'] })
    return d
  }

  const onSaveDraft = async () => {
    setError(null)
    setBusy('save')
    try {
      await saveDraft()
      feedback.succeed('下書きに保存しました。「下書き」から続きを書けます。')
    } catch (e) {
      setError(e)
      const ids = invalidRecipientIds(e)
      if (ids.length > 0) setInvalidIds(ids)
    } finally {
      setBusy('')
    }
  }

  const refreshAttachments = async (id: number) => {
    try {
      const fresh = await mailApi.draft(id)
      const cur = draftRef.current
      if (cur && cur.id === id) keep({ ...cur, attachments: fresh.attachments })
    } catch {
      // 読み直せなくても、次に開いたときに出る
    }
  }

  // 添付は 1 つずつ送って検査する（送っているあいだは「検査中」。受け付けたか・受け付けなかったかを、名前つきで出す）。
  // ボタンから選んだファイル（FileList）も、落としたファイル（File の並び）も、ここを通る
  const addFiles = async (list: FileList | File[] | null) => {
    if (!list || list.length === 0) return
    const files = Array.from(list)
    const stamp = Date.now()
    const items: UploadItem[] = files.map((f, i) => ({ key: `${stamp}-${i}-${f.name}`, name: f.name, size: f.size, status: 'scanning' }))
    setUploads((u) => [...u, ...items])
    const mark = (key: string, patch: Partial<UploadItem>) => setUploads((u) => u.map((x) => (x.key === key ? { ...x, ...patch } : x)))
    let d = draftRef.current
    if (!d) {
      try {
        d = await saveDraft()
      } catch (e) {
        items.forEach((it) => mark(it.key, { status: 'rejected', message: errorText(e) }))
        setError(e)
        return
      }
    }
    for (let i = 0; i < files.length; i++) {
      const item = items[i]
      const file = files[i]
      if (!item || !file) continue
      try {
        const att = await mailApi.upload(d.id, file)
        mark(item.key, { status: 'accepted', attachmentId: att.id })
      } catch (e) {
        mark(item.key, { status: 'rejected', message: errorText(e) })
      }
    }
    await refreshAttachments(d.id)
    // 受け付けたものは、添付の一覧に出る（ここには、受け付けなかったものだけを残す）
    setUploads((u) => u.filter((x) => x.status !== 'accepted' || !items.some((it) => it.key === x.key)))
  }

  const removeAttachment = async (attachmentId: number, name: string) => {
    const d = draftRef.current
    if (!d) return
    const ok = await confirm({ title: 'この添付を外しますか？', message: <p>「{name}」を、この下書きから外します。</p>, confirmLabel: '外す' })
    if (!ok) return
    try {
      await mailApi.removeAttachment(d.id, attachmentId)
      await refreshAttachments(d.id)
    } catch (e) {
      setError(e)
    }
  }

  const send = async () => {
    setError(null)
    setBusy('send')
    try {
      const d = await saveDraft()
      if (d.to_all) {
        let n = await mailApi.countAll()
        for (let attempt = 0; attempt < 3; attempt++) {
          const ok = await confirm({
            title: `全員（${n} 人）に送りますか？`,
            message: (
              <>
                <p>社内メールを使える人全員（あなたを除く {n} 人）に届きます。</p>
                <p>送ったあとは、件名・本文・宛先・添付を変えられません。</p>
              </>
            ),
            confirmLabel: `全員（${n} 人）に送る`, variant: 'submit',
          })
          if (!ok) return
          try {
            const res = await mailApi.send(d.id, d.version, n)
            setDirty(false)
            setSentId(res.id)
            void queryClient.invalidateQueries({ queryKey: ['mail'] })
            return
          } catch (e) {
            const changed = changedCount(e)
            if (changed === null) throw e
            n = changed // 人数が変わった。新しい人数で確かめ直す
          }
        }
        return
      }
      const ok = await confirm({
        title: 'このメールを送りますか？',
        message: (
          <>
            <p>宛先 {d.recipients.length} 人・添付 {d.attachments.length} 件です。</p>
            <p>送ったあとは、件名・本文・宛先・添付を変えられません（直すときは、新しいメールとして送ります）。</p>
          </>
        ),
        confirmLabel: '送る', variant: 'submit',
      })
      if (!ok) return
      const res = await mailApi.send(d.id, d.version)
      setDirty(false)
      setSentId(res.id)
      void queryClient.invalidateQueries({ queryKey: ['mail'] })
    } catch (e) {
      setError(e)
      const ids = invalidRecipientIds(e)
      if (ids.length > 0) setInvalidIds(ids)
    } finally {
      setBusy('')
    }
  }

  const search = useCallback((q: string) => mailApi.searchRecipients(q).then((items) => items.map(toPicker)), [])
  const countAll = useCallback(() => mailApi.countAll(), [])

  if (draftParam > 0 && loaded.isLoading) return <Loading />
  if (draftParam > 0 && loaded.error) {
    return (
      <>
        <ErrorBox error={loaded.error} />
        <p><Link to="/mail/drafts">下書きの一覧へ戻る</Link></p>
      </>
    )
  }

  const limits = meta.data?.limits
  const attachments = draft?.attachments ?? []
  const blockReason = sendBlockReason({
    uploads, invalidCount: recipients.filter((r) => invalidIds.includes(r.id)).length,
    recipientCount: recipients.length, toAll, subject,
  })
  const uploading = uploads.some((u) => u.status === 'scanning')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{mailComposeTitle(draft?.kind)}</h1>
          <p className="page-description">登録した人どうしの連絡です。送ったあとは変えられません（訂正は新しいメールとして送ります）。</p>
        </div>
      </div>
      <MailTabs counts={counts.data} canCreate />
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      {draft?.kind === 'forward' && (
        <Notice tone="info" title="元のメールを転送します">
          <p className="mb-0">元のメールの本文を引用し、添付も写して付けています。転送先を選んでから送ってください。</p>
        </Notice>
      )}
      {excluded.length > 0 && (
        <Notice tone="warn" title="宛先から除いた人がいます">
          <p className="mb-0">
            {excluded.map((p) => p.name).join('、')}
            （無効・削除された人、または社内メールを使えない人のため、宛先に入れていません）
          </p>
        </Notice>
      )}
      <div className="card">
        <ErrorBox error={error} />
        <form onSubmit={(e) => { e.preventDefault(); void send() }}>
          <UserPicker
            label="宛先" value={recipients} onChange={edit(setRecipients)} search={search} selfId={meta.data?.self_id}
            invalidIds={invalidIds} allowAll={meta.data?.can.send_all} toAll={toAll}
            onToAllChange={(on) => { setToAll(on); setDirty(true) }} countAll={countAll} disabled={busy !== ''}
            departmentOptions={departmentOptions}
            departments={departments} onDepartmentsChange={edit(setDepartments)}
            error={fieldError(error, 'recipients')}
            hint={recipientHint(limits?.max_recipients, headcount.data, meta.data?.can.send_all)}
          />
          <TextField label="件名" value={subject} onChange={edit(setSubject)} required error={fieldError(error, 'subject')} disabled={busy !== ''} />
          <TextAreaField label="本文" value={body} onChange={edit(setBody)} rows={12} error={fieldError(error, 'body')} />

          <div className="field">
            <label htmlFor="mail-file">添付</label>
            {/* この枠の中へファイルを落としても添付できる。落としたファイルも「ファイルを選ぶ」と同じ道（addFiles）を
                通るので、数・大きさ・形式の確かめも、ウイルスの検査も同じように行う。
                ファイルでないもの（文字・リンク）やフォルダを落としたときは、何も起きない */}
            <div
              className={`attach-drop mail-drop${dragOver ? ' over' : ''}`}
              onDragOver={(e) => {
                // 受け取らないとき（保存中・送信中）も、ここで止める（ブラウザが落としたファイルを開いて、書きかけが消えないように）
                e.preventDefault()
                e.dataTransfer.dropEffect = busy === '' ? 'copy' : 'none'
                if (busy === '') setDragOver(true)
              }}
              onDragLeave={() => setDragOver(false)}
              onDrop={(e) => {
                e.preventDefault()
                setDragOver(false)
                if (busy !== '') return
                void addFiles(droppedFiles(e.dataTransfer))
              }}
            >
              <input
                id="mail-file" ref={fileInput} type="file" multiple style={{ display: 'none' }}
                onChange={(e) => { void addFiles(e.target.files); e.target.value = '' }}
              />
              {/* スマートフォン・タブレットでは、その場で撮った写真をそのまま付けられる。
                  撮った写真も「ファイルを選ぶ」と同じ道を通るので、ウイルスの検査も同じように行う */}
              <input
                id="mail-camera" ref={cameraInput} type="file" accept="image/*" capture="environment" style={{ display: 'none' }}
                onChange={(e) => { void addFiles(e.target.files); e.target.value = '' }}
              />
              <div className="btn-row">
                <button type="button" className="btn" onClick={() => fileInput.current?.click()} disabled={busy !== ''}>ファイルを選ぶ</button>
                {touch && (
                  <button type="button" className="btn" onClick={() => cameraInput.current?.click()} disabled={busy !== ''}>
                    📷 カメラで撮る
                  </button>
                )}
                {limits && (
                  <span className="text-sm text-weak">
                    1 通に {limits.max_files} 個・合計 {limits.max_total_mb} MB まで／1 つ {formatBytes(limits.max_file_bytes)} まで／
                    形式：{limits.allowed_ext.join('、')}
                  </span>
                )}
              </div>
              {!touch && <p className="text-sm text-weak mail-drop-hint">ここへファイルをドラッグして落としても添付できます。</p>}
              {(attachments.length > 0 || uploads.length > 0) && (
                <ul className="attach-list mail-uploads" aria-live="polite">
                  {attachments.map((a) => (
                    <li className="attach-item" key={`a-${a.id}`}>
                      <span aria-hidden="true">📎</span>
                      <span className="attach-name">{a.name}</span>
                      <span className="text-sm text-weak">{formatBytes(a.size_bytes)}</span>
                      <span className="upload-status is-accepted">{uploadStatusLabel('accepted')}</span>
                      <span style={{ flex: 1 }} />
                      <button type="button" className="btn btn-sm btn-outline-danger" disabled={busy !== ''} onClick={() => void removeAttachment(a.id, a.name)}>外す</button>
                    </li>
                  ))}
                  {uploads.map((u) => (
                    <li className="attach-item" key={u.key}>
                      <span aria-hidden="true">{u.status === 'rejected' ? '⚠️' : '⏳'}</span>
                      <span className="attach-name">{u.name}</span>
                      <span className="text-sm text-weak">{formatBytes(u.size)}</span>
                      <span className={`upload-status is-${u.status}`}>{uploadStatusLabel(u.status)}</span>
                      <span style={{ flex: 1 }} />
                      {u.status === 'rejected' && (
                        <button type="button" className="btn btn-sm" onClick={() => setUploads((cur) => cur.filter((x) => x.key !== u.key))}>閉じる</button>
                      )}
                      {u.message && <span className="mail-upload-note">{u.message}</span>}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </div>

          <div className="btn-row">
            <SaveButton busy={busy === 'send'} disabled={busy !== '' || blockReason !== ''} variant="submit" busyLabel="送っています…">送る</SaveButton>
            <SaveButton type="button" busy={busy === 'save'} disabled={busy !== '' || uploading} onClick={() => void onSaveDraft()} busyLabel="保存しています…">
              下書きに保存
            </SaveButton>
            <Link to={draft ? '/mail/drafts' : '/mail'} className="btn">やめる</Link>
            {blockReason && <span className="text-sm action-blocked" role="status">{blockReason}</span>}
          </div>
        </form>
      </div>
      <UnsavedDialog blocker={blocker} />
    </>
  )
}
