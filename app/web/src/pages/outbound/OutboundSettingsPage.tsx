/**
 * 社外送信の設定（送り方・上限・送らない宛先）と、社外通知の設定（利用者の依頼 §16・§17）。
 *
 * - 何も設定していなければ、社外へは送りません（既定）。暗号化しない送信は選べません
 * - メールサーバーの合言葉は、封をして親機に保存します（画面には戻りません）
 * - 社外通知は既定で無効。会社管理者が有効にし、宛先（社員に登録してある業務用のメールアドレス）を
 *   確かめ、試験送信をしてから使います。いつでも止められます
 */
import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { outboundApi, outboundModeLabel } from '../../api/outbound'
import type {
  OutboundNoticeView, OutboundSettings, OutboundSettingsInput, OutboundSuppression,
} from '../../api/outbound'
import { useSession } from '../../app/SessionContext'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import {
  Badge, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDateTime,
} from '../../components/ui'

export function OutboundSettingsPage() {
  const session = useSession()
  const canManage = session.can('outbound.mail:manage')
  const canNotice = session.can('outbound.notice:manage')
  const settings = useQuery({ queryKey: ['outbound', 'settings'], queryFn: outboundApi.settings, enabled: canManage })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>社外送信の設定</h1>
          <p className="page-description">
            取引先へ帳票を送る方法と、社外へのお知らせを決めます。社内メールとは別の仕組みで、混ざりません。
          </p>
        </div>
      </div>

      <Notice tone="info" title="送る前に決めること（運用）">
        <ul className="mb-0">
          <li>送信元のドメインの設定（SPF・DKIM・DMARC）を整えてください。整えないと、届かない・迷惑メールに入ることがあります。</li>
          <li>宛先不明で戻ってきた（バウンス）・迷惑メールとして申告された宛先は、「送らない宛先」に入れてください。</li>
          <li>困ったときは「送信を止める」で、帳票の送信も社外通知もいったん全部止められます。</li>
        </ul>
      </Notice>

      <ErrorBox error={settings.error} />
      {canManage && settings.isLoading && <Loading />}
      {canManage && settings.data && <TransportForm data={settings.data} />}
      {canManage && <SuppressionCard />}
      {canNotice && <NoticeCard />}
      {!canManage && !canNotice && (
        <Notice tone="warn">
          <p className="mb-0">この画面を使うには、社外送信の設定か社外通知の権限が要ります。</p>
        </Notice>
      )}
    </>
  )
}

/** 送り方（会社のメールサーバー）。 */
function TransportForm({ data }: { data: OutboundSettings }) {
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const [f, setF] = useState<OutboundSettingsInput>({
    mode: data.mode, host: data.host, port: data.port, security: data.security, username: data.username,
    password: '', from_address: data.from_address, from_name: data.from_name, reply_to: data.reply_to,
    stopped: data.stopped, stopped_reason: data.stopped_reason,
    per_user_hourly: data.per_user_hourly, per_company_hourly: data.per_company_hourly,
    per_customer_daily: data.per_customer_daily,
  })
  useEffect(() => {
    setF((prev) => ({ ...prev, mode: data.mode, stopped: data.stopped }))
  }, [data.mode, data.stopped])

  const save = useMutation({
    mutationFn: () => outboundApi.saveSettings(f),
    onSuccess: async () => {
      feedback.succeed('社外送信の設定を保存しました（操作履歴に残りました）。')
      setF({ ...f, password: '' })
      await queryClient.invalidateQueries({ queryKey: ['outbound'] })
    },
  })
  const check = useMutation({
    mutationFn: outboundApi.check,
    onSuccess: async () => {
      feedback.succeed('自社の差出人あてに 1 通送りました。届いているか確かめてください。')
      await queryClient.invalidateQueries({ queryKey: ['outbound'] })
    },
  })

  return (
    <section className="card" aria-labelledby="outbound-transport-title">
      <h2 id="outbound-transport-title">送り方</h2>
      <p className="hint">
        いまの設定: {outboundModeLabel(data.mode)}
        {data.verified ? '（本物の送信を確かめ済み）' : '（本物の送信は未確認）'}
        {data.last_checked_at && `・最後に確かめたのは ${formatDateTime(data.last_checked_at)}`}
      </p>
      {data.last_error && (
        <Notice tone="danger" title="前回の送信でうまくいきませんでした">
          <p className="mb-0">{data.last_error}</p>
        </Notice>
      )}
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={save.error} />
      <ErrorBox error={check.error} />
      <form
        onSubmit={(e) => {
          e.preventDefault()
          save.mutate()
        }}
      >
        <div className="form-grid">
          <SelectField
            label="送り方"
            value={f.mode}
            onChange={(v) => setF({ ...f, mode: v as OutboundSettings['mode'] })}
            options={[
              { value: 'none', label: '設定なし（社外へは送りません）' },
              { value: 'smtp', label: '会社のメールサーバー（SMTP）' },
            ]}
            error={fieldError(save.error, 'mode')}
            hint="設定なしのあいだは、帳票も社外通知も外へ送りません。"
          />
          {f.mode === 'smtp' && (
            <>
              <TextField
                label="メールサーバー（ホスト名）" value={f.host} onChange={(v) => setF({ ...f, host: v })}
                placeholder="smtp.example.jp" error={fieldError(save.error, 'host')}
              />
              <TextField
                label="つなぐ番号（ポート）" type="number" value={String(f.port)}
                onChange={(v) => setF({ ...f, port: Number(v) })} error={fieldError(save.error, 'port')}
              />
              <SelectField
                label="暗号化のしかた" value={f.security}
                onChange={(v) => setF({ ...f, security: v as OutboundSettings['security'] })}
                options={[
                  { value: 'starttls', label: 'STARTTLS（587 など）' },
                  { value: 'tls', label: 'TLS（465 など）' },
                ]}
                error={fieldError(save.error, 'security')}
                hint="暗号化しない送信はできません（合言葉と本文が、そのまま流れないようにするため）。"
              />
              <TextField
                label="利用者名" value={f.username} onChange={(v) => setF({ ...f, username: v })}
                autoComplete="off" error={fieldError(save.error, 'username')}
                hint="空なら認証しません。"
              />
              <TextField
                label="合言葉（パスワード）" type="password" value={f.password ?? ''}
                onChange={(v) => setF({ ...f, password: v })} autoComplete="new-password"
                hint={data.has_password
                  ? '保存してあります。変えるときだけ入れてください（画面には戻りません）。'
                  : 'この親機の中だけで開ける形（封をして）保存します。'}
              />
            </>
          )}
          {f.mode !== 'none' && (
            <>
              <TextField
                label="差出人のメールアドレス" value={f.from_address}
                onChange={(v) => setF({ ...f, from_address: v })} placeholder="info@example.jp"
                error={fieldError(save.error, 'from_address')}
                hint="このドメインに、SPF・DKIM・DMARC を設定してください。"
              />
              <TextField
                label="差出人の名前" value={f.from_name} onChange={(v) => setF({ ...f, from_name: v })}
                error={fieldError(save.error, 'from_name')}
              />
              <TextField
                label="返信先（空なら差出人と同じ）" value={f.reply_to}
                onChange={(v) => setF({ ...f, reply_to: v })} error={fieldError(save.error, 'reply_to')}
              />
            </>
          )}
          <TextField
            label="1 時間にひとりが送れる数" type="number" value={String(f.per_user_hourly)}
            onChange={(v) => setF({ ...f, per_user_hourly: Number(v) })}
          />
          <TextField
            label="1 時間に会社全体で送れる数" type="number" value={String(f.per_company_hourly)}
            onChange={(v) => setF({ ...f, per_company_hourly: Number(v) })}
          />
          <TextField
            label="1 日に同じお客様へ送れる数" type="number" value={String(f.per_customer_daily)}
            onChange={(v) => setF({ ...f, per_customer_daily: Number(v) })}
          />
        </div>
        <div className="field">
          <label>
            <input
              type="checkbox" checked={f.stopped}
              onChange={(e) => setF({ ...f, stopped: e.target.checked })}
            />
            {' '}送信を止める（帳票の送信も社外通知も、いったん全部止めます）
          </label>
        </div>
        {f.stopped && (
          <TextAreaField
            label="止める理由（記録に残ります）" value={f.stopped_reason}
            onChange={(v) => setF({ ...f, stopped_reason: v })} rows={2}
          />
        )}
        <div className="dialog-actions">
          <SaveButton busy={save.isPending}>設定を保存する</SaveButton>
          <SaveButton
            type="button" variant="save" busy={check.isPending} busyLabel="送っています…"
            disabled={data.mode === 'none' || data.stopped} onClick={() => check.mutate()}
          >
            送信を確かめる（自社あてに 1 通）
          </SaveButton>
        </div>
      </form>
    </section>
  )
}

/** 送らない宛先（バウンス・迷惑メールの申告・先方からの停止の求め）。 */
function SuppressionCard() {
  const queryClient = useQueryClient()
  const [address, setAddress] = useState('')
  const [reason, setReason] = useState('bounce')
  const [note, setNote] = useState('')
  const list = useQuery({ queryKey: ['outbound', 'suppressions'], queryFn: () => outboundApi.suppressions(true) })
  const add = useMutation({
    mutationFn: () => outboundApi.suppress(address, reason, note),
    onSuccess: async () => {
      setAddress('')
      setNote('')
      await queryClient.invalidateQueries({ queryKey: ['outbound', 'suppressions'] })
    },
  })
  const release = useMutation({
    mutationFn: (id: number) => outboundApi.release(id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['outbound', 'suppressions'] })
    },
  })
  const items: OutboundSuppression[] = list.data?.items ?? []
  return (
    <section className="card" aria-labelledby="outbound-suppress-title">
      <h2 id="outbound-suppress-title">送らない宛先</h2>
      <p className="hint">
        ここに入れた宛先へは、帳票も社外通知も送りません（外したことも記録に残ります）。
      </p>
      <ErrorBox error={list.error} />
      <ErrorBox error={add.error} />
      <ErrorBox error={release.error} />
      <form
        onSubmit={(e) => {
          e.preventDefault()
          add.mutate()
        }}
      >
        <div className="form-grid">
          <TextField
            label="メールアドレス" value={address} onChange={setAddress}
            error={fieldError(add.error, 'address')}
          />
          <SelectField
            label="理由" value={reason} onChange={setReason}
            options={(list.data?.reasons ?? []).map((r) => ({ value: r.code, label: r.label }))}
            error={fieldError(add.error, 'reason')}
          />
          <TextField label="覚え書き" value={note} onChange={setNote} />
        </div>
        <div className="dialog-actions">
          <SaveButton busy={add.isPending}>送らない宛先に入れる</SaveButton>
        </div>
      </form>
      {list.isLoading && <Loading />}
      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data cards">
            <thead>
              <tr>
                <th>メールアドレス</th>
                <th>理由</th>
                <th>入れた日時</th>
                <th>状態</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {items.map((s) => (
                <tr key={s.id}>
                  <td>{s.address}</td>
                  <td>{s.label}</td>
                  <td>{formatDateTime(s.created_at)}</td>
                  <td>
                    {s.released_at
                      ? <Badge tone="gray">{`外しました（${formatDateTime(s.released_at)}）`}</Badge>
                      : <Badge tone="red">送りません</Badge>}
                  </td>
                  <td>
                    {!s.released_at && (
                      <button type="button" className="btn" onClick={() => release.mutate(s.id)}>
                        外す
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

/** 社外通知（既定で無効）。 */
function NoticeCard() {
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const view = useQuery({ queryKey: ['outbound', 'notices'], queryFn: outboundApi.notices })
  const [form, setForm] = useState<{ enabled: boolean; per_user_daily: number; login_url: string; categories: Record<string, boolean> } | null>(null)
  const [confirmAddress, setConfirmAddress] = useState<Record<number, string>>({})
  const [addUser, setAddUser] = useState('')

  useEffect(() => {
    if (view.data && !form) {
      setForm({
        enabled: view.data.settings.enabled,
        per_user_daily: view.data.settings.per_user_daily,
        login_url: view.data.settings.login_url,
        categories: { ...view.data.settings.categories },
      })
    }
  }, [view.data, form])

  const save = useMutation({
    mutationFn: () => outboundApi.saveNotices(form ?? { enabled: false, per_user_daily: 20, login_url: '', categories: {} }),
    onSuccess: async (v) => {
      feedback.succeed('社外通知の設定を保存しました（操作履歴に残りました）。')
      applyView(v)
    },
  })
  const stop = useMutation({
    mutationFn: outboundApi.stopNotices,
    onSuccess: async (v) => {
      feedback.succeed('社外通知を止めました。')
      applyView(v)
    },
  })
  const addRecipient = useMutation({
    mutationFn: (userId: number) => outboundApi.addNoticeRecipient(userId),
    onSuccess: async (v) => {
      setAddUser('')
      applyView(v)
    },
  })
  const confirmRecipient = useMutation({
    mutationFn: (v: { userId: number; address: string }) => outboundApi.confirmNoticeRecipient(v.userId, v.address),
    onSuccess: async (v) => applyView(v),
  })
  const stopRecipient = useMutation({
    mutationFn: (userId: number) => outboundApi.stopNoticeRecipient(userId),
    onSuccess: async (v) => applyView(v),
  })
  const testSend = useMutation({
    mutationFn: (userId: number) => outboundApi.testNotice(userId),
    onSuccess: async () => {
      feedback.succeed('試験送信を 1 通だけ送りました。届いているか確かめてください。')
      await queryClient.invalidateQueries({ queryKey: ['outbound'] })
    },
  })

  function applyView(v: OutboundNoticeView) {
    queryClient.setQueryData(['outbound', 'notices'], v)
    setForm({
      enabled: v.settings.enabled, per_user_daily: v.settings.per_user_daily,
      login_url: v.settings.login_url, categories: { ...v.settings.categories },
    })
  }

  const data = view.data
  return (
    <section className="card" aria-labelledby="outbound-notice-title">
      <h2 id="outbound-notice-title">社外通知（承認待ち・36 協定など）</h2>
      <Notice tone="info">
        <p className="mb-0">
          社外通知は既定で無効です。メールに入れるのは短い見出しとログインの画面への案内だけで、
          金額・氏名・件名などの中身は入れません。メールから直接、承認や変更はできません。
        </p>
      </Notice>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={view.error} />
      <ErrorBox error={save.error} />
      <ErrorBox error={stop.error} />
      <ErrorBox error={addRecipient.error} />
      <ErrorBox error={confirmRecipient.error} />
      <ErrorBox error={testSend.error} />
      {view.isLoading && <Loading />}
      {data && form && (
        <>
          {!data.can_send && (
            <Notice tone="warn">
              <p className="mb-0">
                送り方を設定していない（または止めている）ため、有効にしても社外通知は届きません。
              </p>
            </Notice>
          )}
          <form
            onSubmit={(e) => {
              e.preventDefault()
              save.mutate()
            }}
          >
            <div className="field">
              <label>
                <input
                  type="checkbox" checked={form.enabled}
                  onChange={(e) => setForm({ ...form, enabled: e.target.checked })}
                />
                {' '}社外通知を使う（会社管理者が決めます）
              </label>
            </div>
            <div className="form-grid">
              <TextField
                label="ログインの画面の場所（本文に入れます）" value={form.login_url}
                onChange={(v) => setForm({ ...form, login_url: v })}
                placeholder="https://192.168.1.10:8443/"
                error={fieldError(save.error, 'login_url')}
                hint="ここから先は必ずログインが要ります。メールから直接承認できる仕掛けは作りません。"
              />
              <TextField
                label="ひとりに 1 日に送る上限" type="number" value={String(form.per_user_daily)}
                onChange={(v) => setForm({ ...form, per_user_daily: Number(v) })}
              />
            </div>
            <h3>知らせる種類</h3>
            <div className="table-wrap">
              <table className="data cards">
                <thead>
                  <tr>
                    <th>知らせる</th>
                    <th>種類</th>
                    <th>いつ届くか</th>
                  </tr>
                </thead>
                <tbody>
                  {data.categories.map((c) => (
                    <tr key={c.code}>
                      <td>
                        <input
                          type="checkbox" checked={form.categories[c.code] ?? false}
                          disabled={!c.available}
                          aria-label={c.label}
                          onChange={(e) => setForm({
                            ...form, categories: { ...form.categories, [c.code]: e.target.checked },
                          })}
                        />
                      </td>
                      <td>{c.label}</td>
                      <td>
                        {c.description}
                        {!c.available && <div className="hint">{c.note}</div>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="dialog-actions">
              <SaveButton busy={save.isPending}>社外通知の設定を保存する</SaveButton>
              <SaveButton
                type="button" variant="danger" busy={stop.isPending} busyLabel="止めています…"
                disabled={!data.settings.enabled} onClick={() => stop.mutate()}
              >
                いますぐ止める
              </SaveButton>
            </div>
          </form>

          <h3>宛先（社員に登録してある業務用のメールアドレス）</h3>
          <p className="hint">
            宛先は、確かめてからでないと届きません。登録の宛先が変わったときも、確かめ直すまで送りません。
          </p>
          <div className="form-grid">
            <SelectField
              label="宛先に足す人" value={addUser} onChange={setAddUser}
              options={[
                { value: '', label: '（選んでください）' },
                ...data.candidates.map((c) => ({ value: String(c.user_id), label: `${c.name}（${c.registered_address}）` })),
              ]}
            />
          </div>
          <div className="dialog-actions">
            <SaveButton
              type="button" busy={addRecipient.isPending} disabled={addUser === ''}
              onClick={() => addRecipient.mutate(Number(addUser))}
            >
              宛先に足す
            </SaveButton>
          </div>
          <div className="table-wrap">
            <table className="data cards">
              <thead>
                <tr>
                  <th>名前</th>
                  <th>宛先</th>
                  <th>状態</th>
                  <th>確かめ</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {data.recipients.map((r) => (
                  <tr key={r.id}>
                    <td>{r.name}</td>
                    <td>
                      {r.address}
                      {r.changed && <div className="hint">{`いまの登録: ${r.registered_address}`}</div>}
                    </td>
                    <td>
                      <Badge tone={r.status === 'confirmed' && !r.changed ? 'green' : r.status === 'stopped' ? 'gray' : 'orange'}>
                        {r.status_label}
                      </Badge>
                      {r.suppressed && <div className="hint">「送らない宛先」に入っています。</div>}
                    </td>
                    <td>
                      <TextField
                        label="宛先をもう一度入れる"
                        value={confirmAddress[r.user_id] ?? ''}
                        onChange={(v) => setConfirmAddress({ ...confirmAddress, [r.user_id]: v })}
                        error={fieldError(confirmRecipient.error, 'confirm_address')}
                      />
                      <button
                        type="button" className="btn"
                        disabled={(confirmAddress[r.user_id] ?? '') === ''}
                        onClick={() => confirmRecipient.mutate({ userId: r.user_id, address: confirmAddress[r.user_id] ?? '' })}
                      >
                        確かめる
                      </button>
                    </td>
                    <td>
                      <button
                        type="button" className="btn"
                        disabled={r.status !== 'confirmed' || !data.can_send}
                        onClick={() => testSend.mutate(r.user_id)}
                      >
                        試験送信
                      </button>
                      {' '}
                      <button type="button" className="btn" onClick={() => stopRecipient.mutate(r.user_id)}>
                        止める
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          {data.logs.length > 0 && (
            <>
              <h3>社外通知の記録</h3>
              <div className="table-wrap">
                <table className="data cards">
                  <thead>
                    <tr>
                      <th>日時</th>
                      <th>種類</th>
                      <th>宛先</th>
                      <th>結果</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.logs.map((l) => (
                      <tr key={l.id}>
                        <td>{formatDateTime(l.created_at)}</td>
                        <td>{l.label || l.category}</td>
                        <td>{l.address}</td>
                        <td>
                          {l.status === 'sent' ? '送りました' : l.status === 'failed' ? '送れませんでした' : '送りませんでした'}
                          {l.note && <div className="hint">{l.note}</div>}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
        </>
      )}
    </section>
  )
}
