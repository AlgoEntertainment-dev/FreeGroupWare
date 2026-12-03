/**
 * 共有資料を追加するダイアログ。
 *
 * 複数のファイルを一度に選べる。ファイルが 1 つだけなら、資料名を付けられる（空ならファイル名から
 * 付く）。複数のときは、それぞれのファイル名がそのまま資料名になる。すべて登録するか、1 つも登録しない。
 */
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { DocumentsMeta } from '../../api/library'
import { folderSelectOptions, formatDocBytes, uploadRulesText } from '../../api/library'
import { useSubmitKey } from '../../api/submit'
import { ErrorBox, Field, SelectField, TextAreaField, TextField, fieldError } from '../../components/ui'
import { SaveButton } from '../../components/form'
import type { TargetValue } from './shared'
import { TagsField, TargetDepartmentsField } from './shared'

interface Props {
  meta: DocumentsMeta
  /** ダイアログを開いたときに選んでおくフォルダ（いま開いている場所。いちばん上なら null）。 */
  defaultFolderId: number | null
  onClose: () => void
  onUploaded: (message: string) => void
}

interface PickedFile {
  key: string
  file: File
}

function pickedKey(f: File): string {
  return `${f.name}:${f.size}:${f.lastModified}`
}

export function DocumentUploadDialog({ meta, defaultFolderId, onClose, onUploaded }: Props) {
  const queryClient = useQueryClient()
  const [files, setFiles] = useState<PickedFile[]>([])
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [folderId, setFolderId] = useState<number | null>(defaultFolderId)
  const [categoryId, setCategoryId] = useState<number | null>(null)
  const [target, setTarget] = useState<TargetValue>({ targetAll: false, departmentIds: [] })
  const [tags, setTags] = useState<string[]>([])

  const addFiles = (list: FileList | null) => {
    if (!list) return
    setFiles((cur) => {
      const next = [...cur]
      for (const f of Array.from(list)) {
        const key = pickedKey(f)
        if (!next.some((p) => p.key === key)) next.push({ key, file: f })
      }
      return next.slice(0, 20)
    })
  }

  const uploadKey = useSubmitKey()
  const upload = useMutation({
    mutationFn: () => uploadKey.run((key) => {
      const body = {
        title: files.length === 1 ? title.trim() : '',
        description, folder_id: folderId, category_id: categoryId,
        target_all: target.targetAll, department_ids: target.departmentIds, tags, request_key: key,
      }
      const form = new FormData()
      form.append('meta', JSON.stringify(body))
      for (const p of files) form.append('files', p.file)
      return api.upload<{ id: number; ids: number[] }>('/api/documents', form)
    }, files.map((p) => p.key).join('|')),
    onSuccess: async (data) => {
      await queryClient.invalidateQueries({ queryKey: ['documents'] })
      await queryClient.invalidateQueries({ queryKey: ['documents-meta'] })
      onUploaded(data.ids.length > 1 ? `資料を ${data.ids.length} 件登録しました。` : '資料を登録しました。')
      onClose()
    },
  })

  const folderOptions = [{ value: '', label: '（いちばん上に置く）' }, ...folderSelectOptions(meta.folders)]
  const categoryOptions = [{ value: '', label: '（種類を選ばない）' }, ...meta.categories.map((c) => ({ value: String(c.id), label: c.name }))]

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>共有資料を追加する</h2>
        <p className="text-sm text-weak">{uploadRulesText(meta.allowed_text, meta.max_bytes)}</p>
        <ErrorBox error={upload.error} />

        <form onSubmit={(e) => { e.preventDefault(); upload.mutate() }}>
          <Field label="ファイル" required error={fieldError(upload.error, 'files')}>
            {(id) => (
              <>
                <input
                  id={id} type="file" multiple
                  accept={meta.formats.flatMap((f) => f.exts).join(',')}
                  onChange={(e) => { addFiles(e.target.files); e.target.value = '' }}
                />
                {files.length > 0 && (
                  <ul className="attach-list" style={{ marginTop: 10 }}>
                    {files.map((p) => (
                      <li className="attach-item" key={p.key}>
                        <span aria-hidden="true">📄</span>
                        <span className="attach-name">{p.file.name}</span>
                        <span className="text-sm text-weak">{formatDocBytes(p.file.size)}</span>
                        <span style={{ flex: 1 }} />
                        <button
                          type="button" className="btn btn-sm btn-outline-danger"
                          onClick={() => setFiles((cur) => cur.filter((x) => x.key !== p.key))}
                        >
                          外す
                        </button>
                      </li>
                    ))}
                  </ul>
                )}
              </>
            )}
          </Field>

          {files.length === 1 ? (
            <TextField
              label="資料名" value={title} onChange={setTitle}
              hint="空のままにすると、ファイル名から付けます。"
              error={fieldError(upload.error, 'title')}
            />
          ) : files.length > 1 ? (
            <p className="text-sm text-weak">複数のファイルを選んでいるため、それぞれのファイル名がそのまま資料名になります。</p>
          ) : null}

          <TextAreaField label="説明" value={description} onChange={setDescription} error={fieldError(upload.error, 'description')} />
          <div className="form-grid">
            <SelectField
              label="フォルダ" value={folderId ? String(folderId) : ''}
              onChange={(v) => setFolderId(v ? Number(v) : null)}
              options={folderOptions} error={fieldError(upload.error, 'folder_id')}
            />
            <SelectField
              label="資料の種類" value={categoryId ? String(categoryId) : ''}
              onChange={(v) => setCategoryId(v ? Number(v) : null)}
              options={categoryOptions} error={fieldError(upload.error, 'category_id')}
            />
          </div>
          <TargetDepartmentsField
            departments={meta.departments} selectableIds={meta.selectable_department_ids}
            canTargetAll={meta.can.target_all} value={target} onChange={setTarget}
            error={fieldError(upload.error, 'department_ids')}
          />
          <TagsField value={tags} onChange={setTags} error={fieldError(upload.error, 'tags')} />

          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={upload.isPending}>キャンセル</button>
            <SaveButton busy={upload.isPending} disabled={files.length === 0}>この内容で登録する</SaveButton>
          </div>
        </form>
      </div>
    </div>
  )
}
