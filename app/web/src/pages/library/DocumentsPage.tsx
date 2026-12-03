/**
 * 共有資料（横のメニュー「資料」）。フォルダを開いていく形の画面です。
 *
 * - 開いたときは「いちばん上」。一覧には、いまの階層の子フォルダを先に出し、その下に、この階層の資料を出します
 * - パンくず・「戻る」・左のフォルダの木で、どの階層へも移れます。フォルダは何階層でも作れます
 * - 「＋ フォルダを作る」と「＋ 共有資料を追加する」は、どちらもいま開いている場所に入ります
 * - 検索・部署・種類・タグで絞り込んでいるときだけ、フォルダを横断して探します
 */
import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { DocumentFolder, DocumentItem, DocumentsMeta, FolderSelection } from '../../api/library'
import { folderListParams } from '../../api/library'
import { EmptyState, ErrorBox, Loading } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import { Pager, SearchBox, useListParams } from '../../components/sales'
import { CategoryManagerDialog } from './shared'
import { DocumentFolderTree } from './DocumentFolderTree'
import { DocumentUploadDialog } from './DocumentUploadDialog'
import { DocumentDetailDialog } from './DocumentDetailDialog'
import type { FolderFormValue } from './DocumentFolderBrowser'
import { FolderBreadcrumb, FolderContentsTable, FolderFormDialog } from './DocumentFolderBrowser'
import type { FolderLocation } from './folderNav'
import {
  folderMoveOptions, folderParam, folderPath, folderRows, hasFilters, locationName, nextSortOrder,
  parentLocation, parseFolderParam, resolveLocation,
} from './folderNav'

const PER_PAGE = 50

function TagFilter({ value, onApply }: { value: string; onApply: (v: string) => void }) {
  const [text, setText] = useState(value)
  useEffect(() => setText(value), [value])
  return (
    <input
      type="text" value={text} placeholder="タグで絞り込む（完全一致）" aria-label="タグで絞り込む"
      onChange={(e) => setText(e.target.value)}
      onBlur={() => onApply(text.trim())}
      onKeyDown={(e) => {
        if (e.key === 'Enter') { e.preventDefault(); onApply(text.trim()) }
      }}
      style={{ width: 200 }}
    />
  )
}

/** いま開いているフォルダのダイアログ（作る・名前を変える・移動する）。 */
interface FolderForm {
  mode: 'create' | 'rename' | 'move'
  /** 変えるフォルダ（作るときは 0）。 */
  id: number
  initial: FolderFormValue
}

export function DocumentsPage() {
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const list = useListParams()
  const confirm = useConfirmPopup()

  const q = list.get('q')
  const departmentFilter = list.get('department_id')
  const categoryFilter = list.get('category_id')
  const tagFilter = list.get('tag')
  const filtering = hasFilters({ q, departmentID: departmentFilter, categoryID: categoryFilter, tag: tagFilter })

  const [uploading, setUploading] = useState(false)
  const [managingCategories, setManagingCategories] = useState(false)
  const [detailId, setDetailId] = useState<number | null>(null)
  const [form, setForm] = useState<FolderForm | null>(null)
  const [formBusy, setFormBusy] = useState(false)
  const [formError, setFormError] = useState<unknown>(null)
  const [deleting, setDeleting] = useState<DocumentFolder | null>(null)

  const metaQuery = useQuery({
    queryKey: ['documents-meta'],
    queryFn: () => api.get<DocumentsMeta>('/api/documents/meta'),
  })
  const meta = metaQuery.data
  const folders = meta?.folders ?? []

  // 開いていたフォルダが消された・見られなくなったときは、いちばん上に戻す
  const here: FolderLocation = meta ? resolveLocation(folders, parseFolderParam(list.get('folder'))) : parseFolderParam(list.get('folder'))
  const path = folderPath(folders, here)
  const rows = filtering ? [] : folderRows(folders, here)

  const openLocation = (location: FolderLocation) => list.set({ folder: folderParam(location) })

  // 絞り込んでいるときだけ、フォルダを横断して探す（ふだんは、いまの階層に入っているものだけ）
  const selection: FolderSelection = filtering ? 'all' : here
  const folderParams = folderListParams(selection)
  const { data, isLoading, error } = useQuery({
    queryKey: ['documents', q, departmentFilter, categoryFilter, tagFilter, selection, list.page],
    queryFn: () => api.get<{ items: DocumentItem[]; total: number }>(
      `/api/documents${query({
        q, department_id: departmentFilter, category_id: categoryFilter, tag: tagFilter,
        ...folderParams, page: list.page, per_page: PER_PAGE,
      })}`,
    ),
  })

  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: ['documents-meta'] })
    await queryClient.invalidateQueries({ queryKey: ['documents'] })
  }
  const createFolder = useMutation({
    mutationFn: (body: { name: string; parent_id: number | null; department_id: number | null; sort_order: number }) =>
      api.post('/api/document-folders', body),
    onSuccess: refresh,
  })
  const updateFolder = useMutation({
    mutationFn: (input: { id: number; body: { name: string; parent_id: number | null; department_id: number | null; sort_order: number; version: number } }) =>
      api.patch(`/api/document-folders/${input.id}`, input.body),
    onSuccess: refresh,
  })
  // フォルダ・種類の削除は、共通の削除の確かめのダイアログ（DeleteDialog）が /api/document-folders・/api/document-categories を直接呼ぶ

  const createCategory = useMutation({
    mutationFn: (input: { name: string; sort_order: number }) => api.post('/api/document-categories', input),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['documents-meta'] }),
  })
  const updateCategory = useMutation({
    mutationFn: (input: { id: number; name: string; sort_order: number; version: number }) =>
      api.patch(`/api/document-categories/${input.id}`, { name: input.name, sort_order: input.sort_order, version: input.version }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['documents-meta'] }),
  })

  const openCreateFolder = () => {
    setFormError(null)
    const parent = path.length > 0 ? path[path.length - 1] : undefined
    setForm({
      mode: 'create', id: 0,
      initial: {
        name: '',
        parent_id: here === 'root' ? null : here,
        department_id: parent ? parent.department_id : (meta?.can.target_all ? null : (meta?.selectable_department_ids[0] ?? null)),
      },
    })
  }
  const openFolderForm = (mode: 'rename' | 'move') => (folder: DocumentFolder) => {
    setFormError(null)
    setForm({ mode, id: folder.id, initial: { name: folder.name, parent_id: folder.parent_id, department_id: folder.department_id } })
  }

  const submitFolder = async (value: FolderFormValue) => {
    if (!form) return
    const before = form.id ? folders.find((f) => f.id === form.id) : undefined
    if (before && value.department_id !== before.department_id) {
      if (!(await confirm({
        title: 'このフォルダを見られる部署を変えますか？',
        message: (
          <p>
            フォルダ「{before.name}」の見られる部署を変えます。
            いままで見えていた人が見られなくなることがあります。
          </p>
        ),
        confirmLabel: 'この内容に変える', variant: 'save',
      }))) return
    }
    setFormBusy(true)
    setFormError(null)
    try {
      if (before) {
        await updateFolder.mutateAsync({ id: before.id, body: { ...value, sort_order: before.sort_order, version: before.version } })
        saved.succeed(form.mode === 'move' ? `フォルダ「${value.name}」を移動しました。` : `フォルダの名前を「${value.name}」に変えました。`)
      } else {
        await createFolder.mutateAsync({ ...value, sort_order: nextSortOrder(folders, here) })
        saved.succeed(`フォルダ「${value.name}」を作りました。`)
      }
      setForm(null)
    } catch (e) {
      setFormError(e)
    } finally {
      setFormBusy(false)
    }
  }

  const clearFilters = () => list.set({ q: undefined, department_id: undefined, category_id: undefined, tag: undefined })

  const selectableDepartments = (meta?.departments ?? []).filter((d) => (meta?.selectable_department_ids ?? []).includes(d.id))
  const departmentOptions = [
    ...(meta?.can.target_all ? [{ value: '', label: '（全社共通のフォルダ）' }] : []),
    ...selectableDepartments.map((d) => ({ value: String(d.id), label: d.name })),
  ]
  const empty = !data || (data.items.length === 0 && rows.length === 0)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>共有資料</h1>
          <p className="page-description">部署をまたいで使う資料を、フォルダに分けて、版つきで置いておく場所です。前の版もそのまま残ります。</p>
        </div>
        <div className="spacer" />
        {meta?.can.categories && (
          <button type="button" className="btn" onClick={() => setManagingCategories(true)}>資料の種類を管理する</button>
        )}
        {meta?.can.create && (
          <button type="button" className="btn btn-save" onClick={() => setUploading(true)}>＋ 共有資料を追加する</button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={metaQuery.error} />

      <div className="doclib-grid">
        {meta && (
          <DocumentFolderTree folders={folders} rootCount={meta.root_count} location={here} onOpen={openLocation} />
        )}

        <div className="card">
          <div className="toolbar">
            <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="資料名・説明・タグで探す" />
            <label>
              部署{' '}
              <select value={departmentFilter} onChange={(e) => list.set({ department_id: e.target.value })}>
                <option value="">すべて</option>
                {(meta?.departments ?? []).map((d) => <option key={d.id} value={d.id}>{d.name}</option>)}
              </select>
            </label>
            <label>
              種類{' '}
              <select value={categoryFilter} onChange={(e) => list.set({ category_id: e.target.value })}>
                <option value="">すべて</option>
                {(meta?.categories ?? []).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
              </select>
            </label>
            <TagFilter value={tagFilter} onApply={(v) => list.set({ tag: v })} />
          </div>

          {filtering ? (
            <p className="doclib-crumb">
              絞り込んでいるため、すべてのフォルダを横断して探しています。
              <button type="button" className="linklike" onClick={clearFilters}>絞り込みをやめて、フォルダに戻る</button>
            </p>
          ) : (
            <>
              <FolderBreadcrumb path={path} onOpen={openLocation} />
              <p className="btn-row" style={{ marginBottom: 12 }}>
                {meta?.can.folder && (
                  <button type="button" className="btn btn-sm" onClick={openCreateFolder}>＋ フォルダを作る</button>
                )}
                {meta?.can.create && (
                  <span className="text-sm text-weak">
                    「＋ 共有資料を追加する」で登録した資料は、いまの場所（{locationName(folders, here)}）に入ります。
                  </span>
                )}
              </p>
            </>
          )}

          <ErrorBox error={error} />

          {isLoading || !meta ? (
            <Loading />
          ) : empty ? (
            <EmptyState
              icon="📚"
              title={filtering ? '条件に合う資料が見つかりません' : 'この場所には、まだ何もありません'}
              hint={
                filtering
                  ? '検索の言葉を変えるか、絞り込みを「すべて」に戻してみてください。'
                  : 'フォルダを作って分けるか、この場所に資料を登録できます。'
              }
              action={
                !filtering && meta?.can.create ? (
                  <button type="button" className="btn btn-save" onClick={() => setUploading(true)}>この場所に資料を登録する</button>
                ) : undefined
              }
            />
          ) : (
            <FolderContentsTable
              rows={rows} documents={data.items} can={meta.can}
              showLocation={filtering}
              onOpenFolder={(id) => openLocation(id)}
              onOpenDocument={setDetailId}
              onRenameFolder={openFolderForm('rename')}
              onMoveFolder={openFolderForm('move')}
              onDeleteFolder={setDeleting}
            />
          )}
          <Pager page={list.page} perPage={PER_PAGE} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
        </div>
      </div>

      {form && meta && (
        <FolderFormDialog
          mode={form.mode} initial={form.initial}
          parentOptions={folderMoveOptions(folders, form.id)}
          departmentOptions={departmentOptions}
          placeName={locationName(folders, here)}
          busy={formBusy} error={formError}
          onSubmit={(v) => { void submitFolder(v) }}
          onClose={() => setForm(null)}
        />
      )}

      {deleting && (
        <DeleteDialog
          kind="document_folder" id={deleting.id} label={deleting.name} path={`/api/document-folders/${deleting.id}?version=${deleting.version}`}
          note={<p className="text-sm text-weak">中に資料や下位のフォルダが残っていると削除できません。先にそちらを移すか削除してください。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={async (_res, message) => {
            const wasHere = here === deleting.id
            setDeleting(null)
            if (wasHere) openLocation(parentLocation(folders, deleting.id))
            saved.succeed(message)
            await refresh()
          }}
        />
      )}

      {uploading && meta && (
        <DocumentUploadDialog
          meta={meta}
          defaultFolderId={typeof here === 'number' ? here : null}
          onClose={() => setUploading(false)}
          onUploaded={saved.succeed}
        />
      )}

      {managingCategories && meta && (
        <CategoryManagerDialog
          title="資料の種類を管理する" itemLabel="資料の種類" kind="document_category" items={meta.categories}
          deletePath={(c) => `/api/document-categories/${c.id}?version=${c.version}`}
          onCreate={(name, sortOrder) => createCategory.mutateAsync({ name, sort_order: sortOrder })}
          onUpdate={(id, name, sortOrder, version) => updateCategory.mutateAsync({ id, name, sort_order: sortOrder, version })}
          onDeleted={(message) => {
            saved.succeed(message)
            void queryClient.invalidateQueries({ queryKey: ['documents-meta'] })
          }}
          onClose={() => setManagingCategories(false)}
        />
      )}

      {detailId !== null && meta && (
        <DocumentDetailDialog id={detailId} meta={meta} onClose={() => setDetailId(null)} onSaved={saved.succeed} />
      )}
    </>
  )
}
