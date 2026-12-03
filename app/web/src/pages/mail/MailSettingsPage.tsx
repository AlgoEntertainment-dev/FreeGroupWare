/**
 * 社内メールの設定（上限・保持の期間）と、会社全体の統計。
 *
 * - 上限（宛先の数・添付の数・添付の合計）は管理の権限、保持の期間は保持の権限、統計は統計の権限の人にだけ出す
 * - 選べる範囲（上限の上限）は親機で決まっている。変更は操作履歴に残る
 * - 統計は件数と容量だけ（件名・本文・名前は出さない）。管理・統計の権限でも、ほかの人のメールの中身は見られない
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { mailApi } from '../../api/mail'
import type { MailRange, MailSettingsResponse } from '../../api/mail'
import { useSession } from '../../app/SessionContext'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { SavedBanner, SaveButton, useSaveFeedback } from '../../components/form'
import { ErrorBox, Loading, Notice, TextField, fieldError, formatBytes } from '../../components/ui'

export function MailSettingsPage() {
  const session = useSession()
  const canManage = session.can('mail.admin:manage')
  const canRetention = session.can('mail.admin:retention')
  const canStats = session.can('mail.admin:stats')
  const settings = useQuery({ queryKey: ['mail', 'settings'], queryFn: mailApi.settings, enabled: canManage || canRetention })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>社内メールの設定</h1>
          <p className="page-description">会社の社内メールの上限・保持の期間を決め、会社全体の件数と容量を確かめます。</p>
        </div>
      </div>
      <Notice tone="info">
        <p className="mb-0">
          この画面の権限では、ほかの人のメールの件名・本文・宛先・既読の状況は見られません。
          見る必要があるときは、監査の権限を持つ人が「社内メールの監査」で理由を入れて見ます（見るたびに操作履歴に残ります）。
        </p>
      </Notice>
      <ErrorBox error={settings.error} />
      {(canManage || canRetention) && settings.isLoading && <Loading />}
      {settings.data && (
        <>
          {canManage && <LimitsForm data={settings.data} />}
          {canRetention && <RetentionForm data={settings.data} />}
        </>
      )}
      {canStats && <StatsCard />}
    </>
  )
}

function rangeHint(r: MailRange, unit: string): string {
  return `${r.min}〜${r.max} ${unit}で入れます（既定は ${r.default} ${unit}）。`
}

function LimitsForm({ data }: { data: MailSettingsResponse }) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const s = data.settings
  const [f, setF] = useState({ max_recipients: String(s.max_recipients), max_files: String(s.max_files), max_total_mb: String(s.max_total_mb) })
  const save = useMutation({
    mutationFn: () => mailApi.saveLimits({
      max_recipients: Number(f.max_recipients), max_files: Number(f.max_files), max_total_mb: Number(f.max_total_mb),
    }),
    onSuccess: async () => {
      feedback.succeed('上限を保存しました（操作履歴に残りました）。')
      await queryClient.invalidateQueries({ queryKey: ['mail'] })
    },
  })
  return (
    <section className="card" aria-labelledby="mail-limits-title">
      <h2 id="mail-limits-title">上限（1 通あたり）</h2>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={save.error} />
      <form
        onSubmit={async (e) => {
          e.preventDefault()
          const ok = await confirm({
            title: '社内メールの上限を変えますか？',
            message: <p>次に送るメール・次に付ける添付から、新しい上限で確かめます。</p>,
            confirmLabel: '保存する', variant: 'save',
          })
          if (ok) save.mutate()
        }}
      >
        <div className="form-grid">
          <TextField
            label="宛先の上限（人）" type="number" value={f.max_recipients} onChange={(v) => setF({ ...f, max_recipients: v })}
            hint={rangeHint(data.ranges.max_recipients, '人')} error={fieldError(save.error, 'max_recipients')}
          />
          <TextField
            label="添付の数（個）" type="number" value={f.max_files} onChange={(v) => setF({ ...f, max_files: v })}
            hint={rangeHint(data.ranges.max_files, '個')} error={fieldError(save.error, 'max_files')}
          />
          <TextField
            label="添付の合計（MB）" type="number" value={f.max_total_mb} onChange={(v) => setF({ ...f, max_total_mb: v })}
            hint={rangeHint(data.ranges.max_total_mb, 'MB')} error={fieldError(save.error, 'max_total_mb')}
          />
        </div>
        <p className="text-sm text-weak">
          宛先の上限は、全員宛て送信の権限の無い人に効きます（その人は、送れる人全員を 1 人ずつ選んで送ることもできません）。
          数えるのは、1 人ずつ選んだ人と、宛先に入れた部署を送る時点で展開した人を合わせ、重複を除いた実人数です。
          1 つのファイルの大きさと、受け付ける形式は、添付ファイルと同じ決まりです。
        </p>
        <SaveButton busy={save.isPending}>上限を保存する</SaveButton>
      </form>
    </section>
  )
}

function RetentionForm({ data }: { data: MailSettingsResponse }) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const feedback = useSaveFeedback()
  const s = data.settings
  const [f, setF] = useState({ trash_days: String(s.trash_days), min_retention_days: String(s.min_retention_days) })
  const save = useMutation({
    mutationFn: () => mailApi.saveRetention({ trash_days: Number(f.trash_days), min_retention_days: Number(f.min_retention_days) }),
    onSuccess: async () => {
      feedback.succeed('保持の期間を保存しました（操作履歴に残りました）。')
      await queryClient.invalidateQueries({ queryKey: ['mail'] })
    },
  })
  return (
    <section className="card" aria-labelledby="mail-retention-title">
      <h2 id="mail-retention-title">保持の期間</h2>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={save.error} />
      <form
        onSubmit={async (e) => {
          e.preventDefault()
          const ok = await confirm({
            title: '社内メールの保持の期間を変えますか？',
            message: (
              <>
                <p>ごみ箱の中は、ここで決めた日数を過ぎると、その人の箱から自動で完全に消えます。</p>
                <p>全員が消したメールの本文と添付は、送った日から最低の日数を過ぎたら、毎日の片付けで親機から消えます。</p>
              </>
            ),
            confirmLabel: '保存する', variant: 'save',
          })
          if (ok) save.mutate()
        }}
      >
        <div className="form-grid">
          <TextField
            label="ごみ箱に置く日数（日）" type="number" value={f.trash_days} onChange={(v) => setF({ ...f, trash_days: v })}
            hint={rangeHint(data.ranges.trash_days, '日')} error={fieldError(save.error, 'trash_days')}
          />
          <TextField
            label="送った日から残す最低の日数（日）" type="number" value={f.min_retention_days}
            onChange={(v) => setF({ ...f, min_retention_days: v })}
            hint={rangeHint(data.ranges.min_retention_days, '日')} error={fieldError(save.error, 'min_retention_days')}
          />
        </div>
        <p className="text-sm text-weak">
          会社全体から完全に消す操作（専用の権限と、直前のパスワードの入れ直しが要ります）は、この日数より優先してすぐ消します。
          バックアップの世代の中には、消す前のデータが残ります。
        </p>
        <SaveButton busy={save.isPending}>保持の期間を保存する</SaveButton>
      </form>
    </section>
  )
}

function StatsCard() {
  const stats = useQuery({ queryKey: ['mail', 'stats'], queryFn: mailApi.stats })
  const s = stats.data
  return (
    <section className="card" aria-labelledby="mail-stats-title">
      <h2 id="mail-stats-title">会社全体の統計</h2>
      <p className="text-sm text-weak">件数と容量だけです（件名・本文・名前は出しません）。</p>
      <ErrorBox error={stats.error} />
      {stats.isLoading ? (
        <Loading />
      ) : s ? (
        <div className="stat-grid">
          <Stat label="送ったメール（すべて）" value={`${s.sent_total} 通`} />
          <Stat label="最近 30 日に送ったメール" value={`${s.sent_last_30_days} 通`} />
          <Stat label="最近 30 日に送った人" value={`${s.senders_last_30_days} 人`} />
          <Stat label="下書き" value={`${s.drafts} 通`} />
          <Stat label="添付の数" value={`${s.attachment_count} 個`} />
          <Stat label="添付の容量" value={formatBytes(s.attachment_bytes)} />
          <Stat label="ごみ箱に入っている分" value={`${s.trash_rows} 件`} />
          <Stat label="全員が消し、保持の日数を待っているメール" value={`${s.waiting_purge} 通`} />
        </div>
      ) : null}
    </section>
  )
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="stat">
      <div className="stat-label">{label}</div>
      <div className="stat-value">{value}</div>
    </div>
  )
}
