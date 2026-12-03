/**
 * 共有資料の詳細（ダイアログ）。
 *
 * - 資料の情報・版の履歴を表示し、権限があれば、情報の変更・削除・新しい版への差し替え・過去の版への復元ができる
 * - 「新しい版に差し替える」は、ブラウザで直接編集できるように見せかけない。ダウンロード → 手元で編集 → 新しい版として
 *   アップロード、の 3 段の手順を示す。前の版は消えず、いつでも戻せる
 * - 新しい版の登録・復元は、画面が読んだときの現在の版（base_version）を送る。ほかの人が先に差し替えていたら
 *   409（document_version_conflict）になるので、黙って上書きせず、資料を読み直してから知らせる
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError } from '../../api/client'
import type { DocumentItem, DocumentVersion, DocumentsMeta } from '../../api/library'
import {
  departmentTargetText, documentDownloadUrl, documentPreviewUrl, folderSelectOptions, isAiDraft, isPdfFormat,
  uploadRulesText, versionLabel, formatDocBytes,
} from '../../api/library'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { DeleteDialog } from '../../components/DeleteDialog'
import { SaveButton, MoreDetails } from '../../components/form'
import {
  Badge, ConfirmDialog, ErrorBox, Field, Loading, SelectField, TextAreaField, TextField, fieldError, formatDateTime,
} from '../../components/ui'
import type { TargetValue } from './shared'
import { TagsField, TargetDepartmentsField } from './shared'
import { DEMO_MODE, demoNotAvailable } from '../../demo/demoMode'

interface Props {
  id: number
  meta: DocumentsMeta
  onClose: () => void
  onSaved: (message: string) => void
}

interface EditState {
  title: string
  description: string
  folderId: number | null
  categoryId: number | null
  target: TargetValue
  tags: string[]
}

function editStateFrom(doc: DocumentItem): EditState {
  return {
    title: doc.title, description: doc.description, folderId: doc.folder_id, categoryId: doc.category_id,
    target: { targetAll: doc.target_all, departmentIds: doc.department_ids }, tags: doc.tags,
  }
}

export function DocumentDetailDialog({ id, meta, onClose, onSaved }: Props) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [edit, setEdit] = useState<EditState | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [restoring, setRestoring] = useState<DocumentVersion | null>(null)
  const [restoreNote, setRestoreNote] = useState('')
  const [previewing, setPreviewing] = useState<DocumentVersion | null>(null)
  const [versionNote, setVersionNote] = useState('')
  const [versionFile, setVersionFile] = useState<File | null>(null)

  const { data: doc, isLoading, error } = useQuery({
    queryKey: ['document', id],
    queryFn: () => api.get<DocumentItem>(`/api/documents/${id}`),
  })

  const invalidateAfterChange = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['documents'] }),
    queryClient.invalidateQueries({ queryKey: ['documents-meta'] }),
  ])

  const update = useMutation({
    mutationFn: (body: {
      title: string; description: string; folder_id: number | null; category_id: number | null
      target_all: boolean; department_ids: number[]; tags: string[]; version: number
    }) => api.patch<DocumentItem | { ok: true; visible: false }>(`/api/documents/${id}`, body),
    onSuccess: async (res) => {
      await invalidateAfterChange()
      if ('id' in res) {
        await queryClient.invalidateQueries({ queryKey: ['document', id] })
        setEdit(null)
        onSaved('資料の情報を更新しました。')
      } else {
        onSaved('資料の情報を更新しました。対象部署が変わったため、この資料はもうあなたには見えなくなりました。')
        onClose()
      }
    },
  })

  const onVersionConflict = async (e: unknown) => {
    if (e instanceof ApiError && e.code === 'document_version_conflict') {
      // 黙って上書きしない。資料を読み直して、いまの版を画面に反映する
      await queryClient.invalidateQueries({ queryKey: ['document', id] })
    }
  }

  const addVersion = useMutation({
    mutationFn: () => {
      if (!doc || !versionFile) throw new Error('ファイルを選んでください。')
      const form = new FormData()
      form.append('meta', JSON.stringify({ base_version: doc.current_version, note: versionNote }))
      form.append('file', versionFile)
      return api.upload<{ id: number; version_no: number }>(`/api/documents/${id}/versions`, form)
    },
    onSuccess: async () => {
      setVersionNote(''); setVersionFile(null)
      await queryClient.invalidateQueries({ queryKey: ['document', id] })
      await invalidateAfterChange()
      onSaved('新しい版として登録しました。前の版もそのまま残しています。')
    },
    onError: onVersionConflict,
  })

  const restore = useMutation({
    mutationFn: (input: { from: number; note: string }) =>
      api.post<{ id: number; version_no: number }>(`/api/documents/${id}/versions/${input.from}/restore`, {
        base_version: doc?.current_version ?? 0, note: input.note,
      }),
    onSuccess: async () => {
      setRestoring(null); setRestoreNote('')
      await queryClient.invalidateQueries({ queryKey: ['document', id] })
      await invalidateAfterChange()
      onSaved('選んだ版の内容を、新しい版として登録しました。')
    },
    onError: onVersionConflict,
  })

  const startEdit = () => { if (doc) setEdit(editStateFrom(doc)) }

  const submitEdit = async () => {
    if (!edit || !doc) return
    if (!(await confirm({
      title: 'この内容で資料の情報を保存しますか？',
      message: <p>資料「{doc.title}」の情報を、入力した内容に更新します。</p>,
      confirmLabel: 'この内容に更新する', variant: 'save',
    }))) return
    update.mutate({
      title: edit.title, description: edit.description, folder_id: edit.folderId, category_id: edit.categoryId,
      target_all: edit.target.targetAll, department_ids: edit.target.departmentIds, tags: edit.tags, version: doc.version,
    })
  }

  const can = meta.can
  // フォルダを選び直すと、その資料がその場所へ移る（「（いちばん上に置く）」はフォルダに入れない）
  const folderOptions = [{ value: '', label: '（いちばん上に置く）' }, ...folderSelectOptions(meta.folders)]
  const categoryOptions = [{ value: '', label: '（種類を選ばない）' }, ...meta.categories.map((c) => ({ value: String(c.id), label: c.name }))]

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        {isLoading ? (
          <Loading />
        ) : error || !doc ? (
          <>
            <h2>資料を読み込めませんでした</h2>
            <ErrorBox error={error} />
            <div className="dialog-actions"><button type="button" className="btn" onClick={onClose}>閉じる</button></div>
          </>
        ) : edit ? (
          <>
            <h2>資料の情報を編集</h2>
            <ErrorBox error={update.error} />
            <form onSubmit={(e) => { e.preventDefault(); void submitEdit() }}>
              <TextField label="資料名" required value={edit.title} onChange={(v) => setEdit({ ...edit, title: v })} error={fieldError(update.error, 'title')} />
              <TextAreaField label="説明" value={edit.description} onChange={(v) => setEdit({ ...edit, description: v })} error={fieldError(update.error, 'description')} />
              <div className="form-grid">
                <SelectField
                  label="フォルダ" value={edit.folderId ? String(edit.folderId) : ''}
                  onChange={(v) => setEdit({ ...edit, folderId: v ? Number(v) : null })}
                  options={folderOptions} error={fieldError(update.error, 'folder_id')}
                />
                <SelectField
                  label="資料の種類" value={edit.categoryId ? String(edit.categoryId) : ''}
                  onChange={(v) => setEdit({ ...edit, categoryId: v ? Number(v) : null })}
                  options={categoryOptions} error={fieldError(update.error, 'category_id')}
                />
              </div>
              <TargetDepartmentsField
                departments={meta.departments} selectableIds={meta.selectable_department_ids}
                canTargetAll={can.target_all} value={edit.target} onChange={(v) => setEdit({ ...edit, target: v })}
                error={fieldError(update.error, 'department_ids')}
              />
              <TagsField value={edit.tags} onChange={(v) => setEdit({ ...edit, tags: v })} error={fieldError(update.error, 'tags')} />
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setEdit(null)} disabled={update.isPending}>キャンセル</button>
                <SaveButton busy={update.isPending}>この内容に更新する</SaveButton>
              </div>
            </form>
          </>
        ) : (
          <>
            <h2>
              {doc.title}
              {isAiDraft(doc.status) && <> <Badge tone="orange">AI作成の下書き</Badge></>}
            </h2>
            <p className="btn-row">
              <a className="btn btn-sm btn-save" href={documentDownloadUrl(doc.id, doc.current_version)}>現在の版をダウンロード</a>
              {can.update && <button type="button" className="btn btn-sm" onClick={startEdit}>情報を編集する</button>}
              {can.delete && <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeleting(true)}>削除する</button>}
            </p>

            <table className="kv">
              <tbody>
                <tr><th>説明</th><td>{doc.description || '（説明はありません）'}</td></tr>
                <tr><th>資料の種類</th><td>{doc.category_name || '（種類なし）'}</td></tr>
                <tr><th>対象部署</th><td>{departmentTargetText(doc.target_all, doc.department_names)}</td></tr>
                <tr><th>フォルダ</th><td>{doc.folder_name || 'いちばん上（フォルダに入れていない）'}</td></tr>
                <tr>
                  <th>タグ</th>
                  <td>
                    {doc.tags.length === 0 ? '（タグなし）' : doc.tags.map((t) => <span className="filter-chip" key={t} style={{ marginRight: 6 }}>{t}</span>)}
                  </td>
                </tr>
                <tr><th>登録</th><td>{doc.created_by_name}／{formatDateTime(doc.created_at)}</td></tr>
                <tr><th>更新</th><td>{doc.updated_by_name}／{formatDateTime(doc.updated_at)}</td></tr>
                <tr><th>現在のファイル</th><td>{doc.file_name}（{doc.format_label}・{formatDocBytes(doc.size_bytes)}）</td></tr>
                <tr><th>SHA-256</th><td className="mono text-sm" style={{ overflowWrap: 'anywhere' }}>{doc.sha256}</td></tr>
                <tr><th>いまの版</th><td>{versionLabel(doc.current_version)}</td></tr>
              </tbody>
            </table>

            <h3>版の履歴</h3>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>版</th><th>ファイル名</th><th>形式</th><th className="num">大きさ</th><th>メモ</th>
                    <th>登録者</th><th>登録日時</th><th></th>
                  </tr>
                </thead>
                <tbody>
                  {(doc.versions ?? []).map((v) => (
                    <tr key={v.no} className={v.current ? 'row-focus' : undefined}>
                      <td className="nowrap">
                        {versionLabel(v.no)}{v.current && <> <Badge tone="green">いまの版</Badge></>}
                        {v.restored_from !== null && (
                          <div className="text-sm text-weak">（{versionLabel(v.restored_from)}から復元）</div>
                        )}
                      </td>
                      <td>{v.original_name}</td>
                      <td>{v.format_label}</td>
                      <td className="num">{formatDocBytes(v.size_bytes)}</td>
                      <td>{v.note}</td>
                      <td>{v.created_by_name}</td>
                      <td className="nowrap">{formatDateTime(v.created_at)}</td>
                      <td className="actions">
                        <a className="btn btn-sm" href={documentDownloadUrl(doc.id, v.no)}>ダウンロード</a>{' '}
                        {v.preview && (
                          isPdfFormat(v.format) ? (
                            <button type="button" className="btn btn-sm" onClick={() => (DEMO_MODE ? demoNotAvailable('資料の表示') : window.open(documentPreviewUrl(doc.id, v.no), '_blank'))}>
                              プレビュー
                            </button>
                          ) : (
                            <button type="button" className="btn btn-sm" onClick={() => setPreviewing(v)}>プレビュー</button>
                          )
                        )}{' '}
                        {!v.current && can.restore && (
                          <button type="button" className="btn btn-sm" onClick={() => { setRestoring(v); setRestoreNote('') }}>
                            この版に戻す
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            {can.replace && (
              <MoreDetails label="新しい版に差し替える">
                <ol className="steps" style={{ listStyle: 'none', padding: 0 }}>
                  <li><span className="step-no">1</span>「現在の版をダウンロード」で、いまのファイルを手元に保存する</li>
                  <li><span className="step-no">2</span>お手元の Excel・Word などで開いて編集し、保存する</li>
                  <li><span className="step-no">3</span>編集したファイルを、下から新しい版としてアップロードする</li>
                </ol>
                <p className="text-sm text-weak">
                  前の版は消えず、あとからいつでも「この版に戻す」で戻せます。{uploadRulesText(meta.allowed_text, meta.max_bytes)}
                </p>
                <ErrorBox error={addVersion.error} />
                <Field label="編集したファイル" required>
                  {(id2) => (
                    <input
                      id={id2} type="file" accept={meta.formats.flatMap((f) => f.exts).join(',')}
                      onChange={(e) => setVersionFile(e.target.files?.[0] ?? null)}
                    />
                  )}
                </Field>
                <TextField label="メモ（任意）" value={versionNote} onChange={setVersionNote} hint="何を直したかなど、あとで分かるように書けます。" />
                <div className="btn-row">
                  <SaveButton
                    busy={addVersion.isPending} disabled={!versionFile}
                    onClick={() => addVersion.mutate()}
                  >
                    新しい版としてアップロードする
                  </SaveButton>
                </div>
              </MoreDetails>
            )}

            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose}>閉じる</button>
            </div>
          </>
        )}

        {deleting && doc && (
          <DeleteDialog
            kind="document" id={doc.id} label={doc.title} path={`/api/documents/${id}?version=${doc.version}`}
            note={<p className="text-sm text-weak">ファイルと過去の版も、一緒にごみ箱に入ります（戻すと、版もそのまま戻ります）。</p>}
            onCancel={() => setDeleting(false)}
            onDeleted={async (_res, message) => {
              setDeleting(false)
              await invalidateAfterChange()
              onSaved(message)
              onClose()
            }}
          />
        )}

        {restoring && doc && (
          <ConfirmDialog
            title={`${versionLabel(restoring.no)}の内容に戻しますか？`}
            message={(
              <>
                <p>
                  {versionLabel(restoring.no)}（{restoring.original_name}）の内容を、新しい版
                  （{versionLabel(doc.current_version + 1)}）として登録します。いまの版もそのまま残ります。
                </p>
                <div className="field">
                  <label htmlFor="restore-note">メモ（任意）</label>
                  <textarea id="restore-note" rows={2} value={restoreNote} onChange={(e) => setRestoreNote(e.target.value)} />
                </div>
              </>
            )}
            confirmLabel="この版に戻す"
            busy={restore.isPending} error={restore.error}
            onCancel={() => { setRestoring(null); setRestoreNote('') }}
            onConfirm={() => restoring && restore.mutate({ from: restoring.no, note: restoreNote })}
          />
        )}

        {previewing && doc && (
          <div className="dialog-backdrop" onClick={() => setPreviewing(null)}>
            <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
              <h2>{previewing.original_name}</h2>
              <img src={documentPreviewUrl(doc.id, previewing.no)} alt={previewing.original_name} style={{ maxWidth: '100%', display: 'block' }} />
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setPreviewing(null)}>閉じる</button>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
