/**
 * 「接続設定」の画面に置く、社内 LAN の HTTPS（暗号化）のカード。
 *
 * - 親機の中だけの認証局で、社内 LAN 向けのサーバーの証明書を作る。子機には公開の証明書（.cer）だけを配る
 *   （秘密鍵は入らない）。子機に証明書を入れるかどうかは会社の判断。このアプリから子機の設定を変えることはない
 * - 証明書の警告が出たときは、先へ進まず、指紋を見比べてから会社の管理者に連絡してもらう案内だけを出す
 *   （警告を無視させる文・「詳細設定」から進ませる文は、どこにも書かない。lanHttps.test.ts で確かめる）
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import {
  CA_DOWNLOAD_NOTE, CA_NOT_YET_NOTE, CERT_WARNING_NOTICE, excludedNamesNotice, formatFingerprint, installSteps,
  REGENERATE_CONFIRM_MESSAGE, statusText,
} from '../../api/lanHttps'
import type { LanHttpsView } from '../../api/lanHttps'
import { Badge, ErrorBox, Loading, Notice, formatDateTime } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'

interface SaveResult {
  ok: boolean
  saved: string
  restart_required: boolean
  message: string
}

interface RegenerateResult {
  ok: boolean
  message: string
}

/** アドレスをコピーするボタン（社内LANのアドレス欄と同じ見た目・動き。components/sales.tsx 内は private なのでここに複製）。 */
function CopyButton({ text }: { text: string }) {
  const [done, setDone] = useState(false)
  return (
    <button
      type="button" className="btn btn-sm"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(text)
          setDone(true)
          setTimeout(() => setDone(false), 2500)
        } catch {
          // コピーできないブラウザでは、選んでコピーしてもらう（文字は画面に出ている）
        }
      }}
    >
      {done ? 'コピーしました' : 'コピー'}
    </button>
  )
}

/** 画面で保存した値を真偽値にする（空＝まだ保存していないので、いま動いている値を使う）。 */
function savedBool(view: LanHttpsView): boolean {
  return view.saved === '' ? view.enabled : view.saved === 'true'
}

/** 「接続設定」の画面に置く、社内 LAN の HTTPS のカード。この起動で使えないときは何も出さない。 */
export function LanHttpsCard({ canEdit }: { canEdit: boolean }) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [message, setMessage] = useState('')
  // まだ保存していないチェックの変更（null ならサーバーの値のまま）
  const [pendingChecked, setPendingChecked] = useState<boolean | null>(null)

  const https = useQuery({
    queryKey: ['network-https'],
    queryFn: () => api.get<LanHttpsView>('/api/network/https'),
  })

  const save = useMutation({
    mutationFn: (enabled: boolean) => api.put<SaveResult>('/api/network/https', { enabled }),
    onSuccess: async (result) => {
      setMessage(result.message)
      setPendingChecked(null)
      await queryClient.invalidateQueries({ queryKey: ['network-https'] })
    },
  })

  const regenerate = useMutation({
    mutationFn: () => api.post<RegenerateResult>('/api/network/https/regenerate-ca'),
    onSuccess: async (result) => {
      setMessage(result.message)
      await queryClient.invalidateQueries({ queryKey: ['network-https'] })
    },
  })

  if (https.isLoading) {
    return (
      <div className="card">
        <h2>社内 LAN の HTTPS（暗号化）</h2>
        <Loading />
      </div>
    )
  }
  if (https.error) {
    return (
      <div className="card">
        <h2>社内 LAN の HTTPS（暗号化）</h2>
        <ErrorBox error={https.error} />
      </div>
    )
  }
  if (!https.data) return null
  const view = https.data
  // この起動で使えないときは、カードごと出さない
  if (!view.available) return null

  const current = savedBool(view)
  const isChecked = pendingChecked ?? current
  const changed = pendingChecked !== null && pendingChecked !== current

  return (
    <div className="card">
      <h2>
        社内 LAN の HTTPS（暗号化）{' '}
        {view.active ? <Badge tone="green">使っている</Badge> : <Badge tone="gray">使っていない</Badge>}
      </h2>
      <p>{statusText(view)}</p>

      {view.problem && (
        <Notice tone="danger" title="使うと決めていますが、いま用意できていません">
          <p className="mb-0">{view.problem}</p>
        </Notice>
      )}
      {view.ca_problem && (
        <Notice tone="danger" title="認証局を読み込めません">
          <p className="mb-0">{view.ca_problem}</p>
        </Notice>
      )}

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={save.error} />
      <ErrorBox error={regenerate.error} />

      {canEdit && (
        <>
          <div className="checkbox-row">
            <input
              type="checkbox" id="lan-https-enabled"
              checked={isChecked}
              onChange={(e) => setPendingChecked(e.target.checked)}
            />
            <label htmlFor="lan-https-enabled" style={{ fontWeight: 400, marginBottom: 0 }}>
              社内 LAN の HTTPS を使う
            </label>
          </div>
          <div className="btn-row">
            <button
              type="button" className="btn btn-save"
              disabled={!changed || save.isPending}
              onClick={() => save.mutate(isChecked)}
            >
              {save.isPending ? '保存しています…' : '保存する'}
            </button>
          </div>
          {view.restart_required && (
            <Notice tone="warn">
              <p className="mb-0">保存しました。アプリを起動し直すと効きます。</p>
            </Notice>
          )}
        </>
      )}

      {(view.ca || canEdit) && (
        <>
          <h3>親機の認証局</h3>
          {view.ca ? (
            <table className="kv">
              <tbody>
                <tr><th>指紋（SHA-256）</th><td className="mono">{formatFingerprint(view.ca.fingerprint_sha256)}</td></tr>
                <tr><th>名前</th><td>{view.ca.subject}</td></tr>
                <tr><th>期限</th><td>{formatDateTime(view.ca.not_before)} 〜 {formatDateTime(view.ca.not_after)}</td></tr>
              </tbody>
            </table>
          ) : (
            // まだ認証局が無い（HTTPS を一度も使っていない）: 取り出すと作る。HTTPS を使う前に、先に子機へ配れる
            <p className="text-sm">{CA_NOT_YET_NOTE}</p>
          )}

          {canEdit && (
            <div className="btn-row">
              <a
                className="btn btn-sm" href="/api/network/https/ca-certificate"
                // 取り出したあと（はじめてなら認証局を作ったあと）に、指紋・期限を読み直す
                onClick={() => { setTimeout(() => { void queryClient.invalidateQueries({ queryKey: ['network-https'] }) }, 1500) }}
              >
                公開の証明書を取り出す（.cer）
              </a>
            </div>
          )}
          <p className="text-sm text-weak">{CA_DOWNLOAD_NOTE}</p>

          {canEdit && view.ca && (
            <div className="btn-row">
              <button
                type="button" className="btn btn-outline-danger"
                disabled={regenerate.isPending}
                onClick={async () => {
                  const ok = await confirm({
                    title: '認証局を作り直しますか？',
                    message: <p>{REGENERATE_CONFIRM_MESSAGE}</p>,
                    confirmLabel: '作り直す',
                  })
                  if (ok) regenerate.mutate()
                }}
              >
                {regenerate.isPending ? '作り直しています…' : '認証局を作り直す'}
              </button>
            </div>
          )}
        </>
      )}

      <h3>子機に入れる手順</h3>
      <ol>
        {installSteps.map((step) => <li key={step}>{step}</li>)}
      </ol>
      <Notice tone="warn">
        <p className="mb-0">{CERT_WARNING_NOTICE}</p>
      </Notice>

      {view.https_urls.length > 0 && (
        <>
          <h3>子機から開くアドレス（https）</h3>
          {view.https_urls.map((url) => (
            <div className="url-row" key={url}>
              <code>{url}</code>
              <div style={{ flex: 1 }} />
              <CopyButton text={url} />
            </div>
          ))}
        </>
      )}

      {view.active && view.server_certificate && (
        <>
          <h3>いま使っているサーバーの証明書</h3>
          <p className="text-sm">
            入っている名前・アドレス：{[...view.server_certificate.dns_names, ...view.server_certificate.ips].join('、') || 'なし'}
          </p>
          <p className="text-sm">
            期限：{formatDateTime(view.server_certificate.not_before)} 〜 {formatDateTime(view.server_certificate.not_after)}
          </p>
          {view.server_certificate.excluded && view.server_certificate.excluded.length > 0 && (
            <Notice tone="info">
              <p className="mb-0">{excludedNamesNotice(view.server_certificate.excluded)}</p>
            </Notice>
          )}
        </>
      )}

      <p className="text-sm text-weak mb-0">
        この端末（{view.local_url}）は、そのまま http で使えます。
      </p>
    </div>
  )
}
