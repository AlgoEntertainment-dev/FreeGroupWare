/**
 * リンクの登録・変更のダイアログ。
 *
 * URL は、サーバーが「http である」「秘密の情報が入っていそう」を確かめる（422 code 'link_url_warning'）。
 * その説明を見せ、「確かめたうえで保存する」を押したときだけ acknowledge_warnings: true で送り直す
 * （黙って確かめたことにはしない）。
 */
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api, ApiError } from '../../api/client'
import type { LinkInput, LinkItem, LinksMeta } from '../../api/library'
import { isSafeHttpUrl } from '../../api/library'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { SaveButton } from '../../components/form'
import { ErrorBox, SelectField, TextAreaField, TextField, fieldError } from '../../components/ui'
import type { TargetValue } from './shared'
import { TargetDepartmentsField } from './shared'

interface Props {
  meta: LinksMeta
  /** null なら新しく登録する。 */
  editing: LinkItem | null
  onClose: () => void
  onSaved: (message: string) => void
}

export function LinkFormDialog({ meta, editing, onClose, onSaved }: Props) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [title, setTitle] = useState(editing?.title ?? '')
  const [url, setUrl] = useState(editing?.url ?? '')
  const [description, setDescription] = useState(editing?.description ?? '')
  const [categoryId, setCategoryId] = useState<number | null>(editing?.category_id ?? null)
  const [target, setTarget] = useState<TargetValue>({
    targetAll: editing?.target_all ?? false, departmentIds: editing?.department_ids ?? [],
  })
  const [sortOrder, setSortOrder] = useState(editing?.sort_order ?? 0)
  const [openNewTab, setOpenNewTab] = useState(editing?.open_new_tab ?? true)
  const [enabled, setEnabled] = useState(editing?.enabled ?? true)

  const save = useMutation({
    mutationFn: (acknowledgeWarnings: boolean) => {
      const body: LinkInput = {
        title, url, description, category_id: categoryId,
        target_all: target.targetAll, department_ids: target.departmentIds,
        sort_order: sortOrder, open_new_tab: openNewTab, enabled,
        acknowledge_warnings: acknowledgeWarnings, version: editing?.version ?? 0,
      }
      return editing ? api.patch(`/api/links/${editing.id}`, body) : api.post('/api/links', body)
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['links'] })
      onSaved(editing ? 'リンクを変更しました。' : 'リンクを登録しました。')
      onClose()
    },
  })

  const handleSubmit = async () => {
    if (editing) {
      if (!(await confirm({
        title: 'この内容でリンクを保存しますか？',
        message: <p>リンク「{editing.title}」を、入力した内容に更新します。</p>,
        confirmLabel: 'この内容に更新する', variant: 'save',
      }))) return
    }
    save.mutate(false)
  }

  const hasUrlWarning = save.error instanceof ApiError && save.error.code === 'link_url_warning'
  const urlLooksUnsafe = url.trim() !== '' && !isSafeHttpUrl(url)
  const categoryOptions = [{ value: '', label: '（分類なし）' }, ...meta.categories.map((c) => ({ value: String(c.id), label: c.name }))]

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{editing ? 'リンクを編集' : 'リンクを追加'}</h2>
        <ErrorBox error={save.error} />
        {hasUrlWarning && (
          <p className="btn-row">
            <button type="button" className="btn btn-save" onClick={() => save.mutate(true)} disabled={save.isPending}>
              確かめたうえで保存する
            </button>
          </p>
        )}
        <form onSubmit={(e) => { e.preventDefault(); void handleSubmit() }}>
          <TextField label="表示名" required value={title} onChange={setTitle} error={fieldError(save.error, 'title')} />
          <TextField
            label="URL" required value={url} onChange={setUrl}
            placeholder="https://www.example.jp/"
            hint={urlLooksUnsafe ? 'https:// か http:// で始まる Web ページの URL を入力してください。' : 'できるだけ https:// で始まる URL にしてください。'}
            error={fieldError(save.error, 'url')}
          />
          <p className="text-sm text-weak">
            URL に ID・パスワード・アクセストークンなどを入れないでください。リンク先のログイン情報は、このアプリには保存しません。
          </p>
          <TextAreaField label="説明" value={description} onChange={setDescription} error={fieldError(save.error, 'description')} />
          <div className="form-grid">
            <SelectField
              label="分類" value={categoryId ? String(categoryId) : ''}
              onChange={(v) => setCategoryId(v ? Number(v) : null)}
              options={categoryOptions} error={fieldError(save.error, 'category_id')}
            />
            <TextField
              label="表示順" type="number" value={String(sortOrder)}
              onChange={(v) => setSortOrder(Number(v) || 0)} hint="小さいほど先に出ます。"
            />
          </div>
          <TargetDepartmentsField
            departments={meta.departments} selectableIds={meta.selectable_department_ids}
            canTargetAll={meta.can.target_all} value={target} onChange={setTarget}
            error={fieldError(save.error, 'department_ids')}
          />
          <div className="checkbox-row">
            <input type="checkbox" id="link-newtab" checked={openNewTab} onChange={(e) => setOpenNewTab(e.target.checked)} />
            <label htmlFor="link-newtab">新しいタブで開く</label>
          </div>
          <div className="checkbox-row">
            <input type="checkbox" id="link-enabled" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
            <label htmlFor="link-enabled">有効にする（外すと、見る人には表示されなくなります）</label>
          </div>
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
            <SaveButton busy={save.isPending}>{editing ? 'この内容に更新する' : 'このリンクを登録する'}</SaveButton>
          </div>
        </form>
      </div>
    </div>
  )
}
