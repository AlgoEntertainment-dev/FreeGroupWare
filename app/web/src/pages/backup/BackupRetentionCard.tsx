/**
 * 世代を残す決まり（毎日・毎週・毎月）。
 *
 *   - いまの決まりと、決めた場所を出す
 *   - 数を変えたら、先に「要る容量を見積もる」で見積もりを出す（決まりは変えない）。見積もりを確かめてから「この決まりにする」
 *   - 見積もりを出してから数を変えたら、見積もり直すまで決められない（判断は api/backup.ts の applyRetentionBlocker）
 * 決めるのは core.setting:update の人だけ（サーバーも、見積もりを確かめた印〔confirm〕が無ければ決めない）。
 */
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { BackupCapacityPrediction, BackupRetention, BackupRetentionUpdated } from '../../api/types'
import {
  type RetentionForm, applyRetentionBlocker, capacityHeadline, retentionFormCheck, retentionSourceText, retentionText,
} from '../../api/backup'
import { ErrorBox, Notice, TextField, fieldError, formatBytes } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'

export function BackupRetentionCard({ retention, canEdit, onSaved }: {
  retention: BackupRetention
  canEdit: boolean
  onSaved: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const current = retention.policy
  const [form, setForm] = useState<RetentionForm>({
    daily: String(current.daily), weekly: String(current.weekly), monthly: String(current.monthly),
  })
  const [preview, setPreview] = useState<BackupCapacityPrediction | null>(null)
  const check = retentionFormCheck(form)
  const blocker = applyRetentionBlocker(form, current, preview)

  const estimate = useMutation({
    mutationFn: () =>
      api.post<BackupCapacityPrediction>('/api/backups/retention/preview', check.policy, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (res) => setPreview(res),
  })
  const save = useMutation({
    mutationFn: () => api.put<BackupRetentionUpdated>('/api/backups/retention', { ...check.policy, confirm: true }),
    onSuccess: async (res) => {
      setPreview(null)
      onSaved(res.message)
      await queryClient.invalidateQueries({ queryKey: ['backups'] })
    },
  })
  const setField = (key: keyof RetentionForm) => (value: string) => {
    setForm((f) => ({ ...f, [key]: value }))
    setPreview(null)
    estimate.reset()
    save.reset()
  }
  const head = preview ? capacityHeadline(preview, formatBytes) : null

  return (
    <div className="card">
      <h2>世代を残す決まり</h2>
      <p>
        いまの決まり: <strong>{retentionText(current)}</strong>（{retentionSourceText(retention.source)}）
      </p>
      <p className="text-sm text-weak">
        毎日は、バックアップを作った日を新しいほうから数えます。毎週・毎月は、今週・今月を含めて、それぞれの週・月のいちばん新しい世代を残します。
        復元前の退避・戻せることを確かめた最新の世代・その日に手動で取った世代は、決まりの外でも残します。
        変わっていないファイルは世代どうしで共有するため、世代を増やしても、増えるのは主にデータベースの写しと、入れ替わったファイルの分です。
      </p>
      {canEdit && (
        <>
          <div className="form-grid">
            <TextField
              label="毎日（1〜90）" type="number" value={form.daily} onChange={setField('daily')}
              error={check.problems.daily ?? fieldError(save.error, 'retention') ?? fieldError(estimate.error, 'retention')}
            />
            <TextField label="毎週（0〜104）" type="number" value={form.weekly} onChange={setField('weekly')} error={check.problems.weekly} />
            <TextField label="毎月（0〜120）" type="number" value={form.monthly} onChange={setField('monthly')} error={check.problems.monthly} />
          </div>
          <ErrorBox error={estimate.error} />
          <ErrorBox error={save.error} />
          {head && (
            <Notice tone={head.tone} title={head.title}>
              <ul className="mb-0">{head.lines.map((l, i) => <li key={i}>{l}</li>)}</ul>
            </Notice>
          )}
          <div className="btn-row">
            <button
              type="button" className="btn" disabled={!check.policy || estimate.isPending}
              onClick={() => estimate.mutate()}
            >
              {estimate.isPending ? '見積もっています…' : '要る容量を見積もる'}
            </button>
            <button
              type="button" className="btn btn-save" disabled={Boolean(blocker) || save.isPending}
              onClick={async () => {
                if (!check.policy || !preview) return
                const ok = await confirm({
                  title: '世代を残す決まりを変えますか？',
                  message: (
                    <p>
                      「{retentionText(check.policy)}」にします。
                      {preview.would_delete.length > 0 && `次のバックアップのときに、古い世代が ${preview.would_delete.length} 個消えます。`}
                      {!preview.fits && '保存先の空きが、見積もりに足りない見込みです。'}
                    </p>
                  ),
                  confirmLabel: 'この決まりにする', variant: 'save',
                })
                if (ok) save.mutate()
              }}
            >
              {save.isPending ? '保存しています…' : 'この決まりにする'}
            </button>
            {blocker && <span className="text-sm text-weak">{blocker}</span>}
          </div>
        </>
      )}
    </div>
  )
}
