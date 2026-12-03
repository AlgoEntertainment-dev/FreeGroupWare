/**
 * 添付ファイルの一覧・追加・削除。
 *
 * 「ファイルを選ぶ」だけで済むようにし、専門用語を出さない。
 */
import { useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { useSession } from '../app/SessionContext'
import { useTouchDevice } from '../app/device'
import { useSubmitKey } from '../api/submit'
import { ErrorBox, formatBytes, formatDateTime } from './ui'
import { DeleteDialog } from './DeleteDialog'

interface Attachment {
  id: number
  original_name: string
  size_bytes: number
  uploader_name: string
  uploaded_at: string
  /** 見る人が外せるファイルか（添付を削除する権限がある人は、どれでも。無い人は、自分で付けたファイルだけ） */
  can_delete?: boolean
}

interface AttachmentListResponse {
  items: Attachment[]
  total: number
  limits: {
    max_bytes: number
    max_label: string
    allowed_ext: string[]
  }
}

interface Props {
  ownerType: string
  ownerId: number
  /** 元の記録を直せるか。添付の追加・削除は、これに加えて添付の権限（追加・削除）があるときだけ出す。 */
  canEdit: boolean
}

/**
 * 添付を見る権限（attachment.file:read）が無い人には、欄ごと出さない（読み込んで「権限がありません」と出さない）。
 * 追加のボタンは、元の記録を直せて、添付を追加する権限もある人にだけ出す。削除のボタンは、元の記録を直せるときに、
 * サーバーが「外せる」と返したファイル（添付を削除する権限がある人はどれでも、無い人は自分で付けたものだけ）にだけ出す。
 */
export function AttachmentPanel({ ownerType, ownerId, canEdit }: Props) {
  const session = useSession()
  const canRead = session.can('attachment.file:read')
  const canUpload = canEdit && session.can('attachment.file:create')
  const queryClient = useQueryClient()
  const touch = useTouchDevice()
  const fileInput = useRef<HTMLInputElement>(null)
  const cameraInput = useRef<HTMLInputElement>(null)
  const [uploadError, setUploadError] = useState<unknown>(null)
  const [deleting, setDeleting] = useState<Attachment | null>(null)
  const [dragOver, setDragOver] = useState(false)

  const queryKey = ['attachments', ownerType, ownerId]

  const { data, isLoading, error } = useQuery({
    queryKey,
    queryFn: () =>
      api.get<AttachmentListResponse>(
        `/api/attachments?owner_type=${encodeURIComponent(ownerType)}&owner_id=${ownerId}`,
      ),
    enabled: ownerId > 0 && canRead,
  })

  // 送信の識別子（api/submit.ts の決まり）。同じファイルの押し直しは 1 件だけ登録される。
  // 別のファイルを選んだら、別の登録なので新しい識別子にする
  const uploadKey = useSubmitKey()
  const upload = useMutation({
    mutationFn: (file: File) =>
      uploadKey.run((key) => {
        const form = new FormData()
        form.append('owner_type', ownerType)
        form.append('owner_id', String(ownerId))
        form.append('request_key', key)
        form.append('file', file)
        // 共通の api.upload（CSRF・問い合わせ番号・時間切れは長め）。Content-Type はブラウザに任せる
        return api.upload<Attachment>('/api/attachments', form)
      }, `${ownerType}:${ownerId}:${file.name}:${file.size}:${file.lastModified}`),
    onSuccess: async () => {
      setUploadError(null)
      if (fileInput.current) fileInput.current.value = ''
      if (cameraInput.current) cameraInput.current.value = ''
      await queryClient.invalidateQueries({ queryKey })
    },
    onError: (e) => setUploadError(e),
  })

  const handleFiles = (files: FileList | null) => {
    if (!files || files.length === 0) return
    const file = files[0]
    if (file) upload.mutate(file)
  }

  const limits = data?.limits
  const items = data?.items ?? []

  if (!canRead) return null

  return (
    <div>
      <h3>添付ファイル</h3>

      <ErrorBox error={error} />
      <ErrorBox error={uploadError} />

      {isLoading ? (
        <p className="text-weak">読み込んでいます…</p>
      ) : items.length === 0 ? (
        <p className="text-weak">まだファイルは登録されていません。</p>
      ) : (
        <ul className="attach-list">
          {items.map((a) => (
            <li className="attach-item" key={a.id}>
              <span aria-hidden="true">📎</span>
              <span className="attach-name">{a.original_name}</span>
              <span className="text-sm text-weak">
                {formatBytes(a.size_bytes)}
                {a.uploader_name && ` ／ ${a.uploader_name}`}
                {a.uploaded_at && ` ／ ${formatDateTime(a.uploaded_at)}`}
              </span>
              <span style={{ flex: 1 }} />
              <a
                className="btn btn-sm"
                href={`/api/attachments/${a.id}/download`}
                // 同一オリジンのダウンロード。新しいタブは開かない。
              >
                ダウンロード
              </a>
              {canEdit && a.can_delete && (
                <button
                  type="button"
                  className="btn btn-sm btn-outline-danger"
                  onClick={() => setDeleting(a)}
                >
                  削除
                </button>
              )}
            </li>
          ))}
        </ul>
      )}

      {canUpload && (
        <div
          className={`attach-drop${dragOver ? ' over' : ''}`}
          onDragOver={(e) => {
            e.preventDefault()
            setDragOver(true)
          }}
          onDragLeave={() => setDragOver(false)}
          onDrop={(e) => {
            e.preventDefault()
            setDragOver(false)
            handleFiles(e.dataTransfer.files)
          }}
        >
          <input
            ref={fileInput}
            type="file"
            style={{ display: 'none' }}
            onChange={(e) => handleFiles(e.target.files)}
          />
          {/* スマートフォン・タブレットでは、その場で撮った写真をそのまま付けられる。
              撮った写真も「ファイルを選ぶ」と同じ道を通るので、ウイルスの検査も同じように行う */}
          <input
            ref={cameraInput}
            type="file"
            accept="image/*"
            capture="environment"
            style={{ display: 'none' }}
            onChange={(e) => handleFiles(e.target.files)}
          />
          <div className="btn-row" style={{ justifyContent: 'center' }}>
            <button
              type="button"
              className="btn btn-save"
              onClick={() => fileInput.current?.click()}
              disabled={upload.isPending}
            >
              {upload.isPending ? '登録しています…' : 'ファイルを選ぶ'}
            </button>
            {touch && (
              <button
                type="button"
                className="btn"
                onClick={() => cameraInput.current?.click()}
                disabled={upload.isPending}
              >
                📷 カメラで撮る
              </button>
            )}
          </div>
          <p className="text-sm text-weak" style={{ marginBottom: 0, marginTop: 10 }}>
            {touch
              ? '撮った写真は、そのまま添付として登録されます。'
              : 'ここへファイルをドラッグしても登録できます。'}
          </p>
          {limits && (
            <p className="text-sm text-weak" style={{ marginBottom: 0 }}>
              1つあたり {limits.max_label} まで／
              登録できる形式：{limits.allowed_ext.join('、')}
            </p>
          )}
        </div>
      )}

      {deleting && (
        <DeleteDialog
          kind="attachment" id={deleting.id} label={deleting.original_name} path={`/api/attachments/${deleting.id}`}
          title="このファイルを削除しますか？"
          note={<p className="text-sm text-weak">一覧から外れます。ファイルの中身は、ごみ箱から完全に消えるまで残ります。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={async () => {
            setDeleting(null)
            await queryClient.invalidateQueries({ queryKey })
          }}
        />
      )}
    </div>
  )
}
