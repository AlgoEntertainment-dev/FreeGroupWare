/** リンク（上のメニューの、ヘルプの左の独立した項目）。会社でよく使う Web ページを、分類ごとにまとめて出す。 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { LinkItem, LinksMeta } from '../../api/library'
import {
  SAFE_LINK_REL, departmentTargetText, groupLinksByCategory, linkTargetAttr, safeLinkHref,
} from '../../api/library'
import {
  Badge, EmptyState, ErrorBox, Loading,
} from '../../components/ui'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { CategoryManagerDialog } from './shared'
import { LinkFormDialog } from './LinkFormDialog'

export function LinksPage() {
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [editing, setEditing] = useState<LinkItem | 'new' | null>(null)
  const [deleting, setDeleting] = useState<LinkItem | null>(null)
  const [managingCategories, setManagingCategories] = useState(false)

  const metaQuery = useQuery({
    queryKey: ['links-meta'],
    queryFn: () => api.get<LinksMeta>('/api/links/meta'),
  })
  const meta = metaQuery.data

  const { data, isLoading, error } = useQuery({
    queryKey: ['links'],
    queryFn: () => api.get<{ items: LinkItem[]; total: number; can_manage: boolean }>('/api/links'),
  })

  const createCategory = useMutation({
    mutationFn: (input: { name: string; sort_order: number }) => api.post('/api/link-categories', input),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['links-meta'] }),
  })
  const updateCategory = useMutation({
    mutationFn: (input: { id: number; name: string; sort_order: number; version: number }) =>
      api.patch(`/api/link-categories/${input.id}`, { name: input.name, sort_order: input.sort_order, version: input.version }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['links-meta'] }),
  })
  // 分類の削除は、共通の削除の確かめのダイアログ（DeleteDialog）が /api/link-categories を直接呼ぶ

  const canManage = data?.can_manage ?? false
  const groups = data ? groupLinksByCategory(data.items) : []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>リンク</h1>
          <p className="page-description">会社でよく使う Web ページを、分類ごとにまとめています。</p>
        </div>
        <div className="spacer" />
        {meta?.can.manage_all && (
          <button type="button" className="btn" onClick={() => setManagingCategories(true)}>分類を管理する</button>
        )}
        {canManage && (
          <button type="button" className="btn btn-save" onClick={() => setEditing('new')}>＋ リンクを追加する</button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={metaQuery.error} />
      <ErrorBox error={error} />

      {isLoading ? (
        <div className="card"><Loading /></div>
      ) : !data || data.items.length === 0 ? (
        <div className="card">
          <EmptyState
            icon="🔗"
            title="まだリンクが登録されていません"
            hint="会社でよく使う Web ページ（取引先のサイト・社内システムなど）を登録しておくと、みんなですぐに開けます。"
            action={canManage ? <button type="button" className="btn btn-save" onClick={() => setEditing('new')}>最初のリンクを登録する</button> : undefined}
          />
        </div>
      ) : (
        groups.map((g) => (
          <div className="card link-group" key={g.category_id ?? 'none'}>
            <h2 className="mt-0">{g.category_name}</h2>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr><th>表示名</th><th>説明</th><th>対象部署</th><th></th></tr>
                </thead>
                <tbody>
                  {g.items.map((l) => {
                    const href = l.enabled ? safeLinkHref(l.url) : undefined
                    return (
                      <tr key={l.id}>
                        <td>
                          {href ? (
                            <a href={href} target={linkTargetAttr(l.open_new_tab)} rel={SAFE_LINK_REL}>{l.title}</a>
                          ) : (
                            <span className="link-disabled">{l.title}</span>
                          )}
                          {' '}
                          {!l.enabled && <Badge tone="gray">無効</Badge>}
                          {l.insecure && <Badge tone="orange">暗号化されない接続（http）</Badge>}
                        </td>
                        <td className="text-sm text-weak">{l.description}</td>
                        <td>{departmentTargetText(l.target_all, l.department_names)}</td>
                        <td className="actions">
                          {canManage && (
                            <>
                              <button type="button" className="btn btn-sm" onClick={() => setEditing(l)}>編集</button>{' '}
                              <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeleting(l)}>削除</button>
                            </>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </div>
        ))
      )}

      {editing && meta && (
        <LinkFormDialog
          meta={meta} editing={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)} onSaved={saved.succeed}
        />
      )}

      {managingCategories && meta && (
        <CategoryManagerDialog
          title="リンクの分類を管理する" itemLabel="分類" kind="link_category" items={meta.categories}
          deletePath={(c) => `/api/link-categories/${c.id}?version=${c.version}`}
          onCreate={(name, sortOrder) => createCategory.mutateAsync({ name, sort_order: sortOrder })}
          onUpdate={(id, name, sortOrder, version) => updateCategory.mutateAsync({ id, name, sort_order: sortOrder, version })}
          onDeleted={(message) => {
            saved.succeed(message)
            void queryClient.invalidateQueries({ queryKey: ['links-meta'] })
          }}
          onClose={() => setManagingCategories(false)}
        />
      )}

      {deleting && (
        <DeleteDialog
          kind="link" id={deleting.id} label={deleting.title} path={`/api/links/${deleting.id}?version=${deleting.version}`}
          onCancel={() => setDeleting(null)}
          onDeleted={async (_res, message) => {
            setDeleting(null)
            await queryClient.invalidateQueries({ queryKey: ['links'] })
            saved.succeed(message)
          }}
        />
      )}
    </>
  )
}
