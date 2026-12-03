/** 接続設定・バックアップ・操作履歴・通知・承認設定・パスワード変更。 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../api/client'
import type {
  ApprovalRoute, ApprovalTarget, AuditLog, AutostartInfo,
  Department, FirewallResult, ListResponse, NetworkInfo, Notification,
} from '../api/types'
import { useSession } from '../app/SessionContext'
import {
  Badge, ConfirmDialog, DataCards, EmptyState, ErrorBox, Loading, Notice, TextField,
  fieldError, formatDateTime,
} from '../components/ui'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { DeleteDialog } from '../components/DeleteDialog'
import { Pager, useListParams } from '../components/sales'
import { ExportButtons } from '../components/ExportButtons'
import { SortNote, SortTh, listSorter } from '../components/SortHeader'
import type { SortDefs } from '../components/listSort'
import { ApprovalRouteEditor, emptyRouteDraft, toRouteDraft } from './ApprovalRouteEditor'
import type { RouteDraft } from './ApprovalRouteEditor'
import { DelegationPanel } from './DelegationPanel'
import { RemoteAccessSection } from './NetworkRemotePanels'
import { exposeSourceLabel } from './networkRules'
import { LanHttpsCard } from './network/LanHttpsCard'

// 「保存・バックアップ設定」は pages/backup/BackupPage.tsx（ルートの登録は、ここからの名前のまま）
export { BackupPage } from './backup/BackupPage'

/* ------------------------------------------------------------ 接続設定 */

export function NetworkPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()

  const [acknowledged, setAcknowledged] = useState(false)
  const [message, setMessage] = useState('')
  const [copied, setCopied] = useState('')
  const [confirmExpose, setConfirmExpose] = useState<'localhost' | 'lan' | null>(null)

  const network = useQuery({
    queryKey: ['network'],
    queryFn: () => api.get<NetworkInfo>('/api/network'),
  })
  const autostart = useQuery({
    queryKey: ['autostart'],
    queryFn: () => api.get<AutostartInfo>('/api/system/autostart'),
    enabled: session.can('core.setting:read'),
  })

  const updateExpose = useMutation({
    mutationFn: (expose: 'localhost' | 'lan') =>
      api.patch('/api/network', { expose, acknowledged }),
    onSuccess: async (result: unknown) => {
      setConfirmExpose(null)
      // 公開をやめたときは、ファイアウォールの規則も消す（消せなかったときのコマンドは、ファイアウォールの欄に出る）
      const r = result as { message?: string; firewall?: FirewallResult } | null
      setMessage([r?.message ?? '保存しました。', r?.firewall?.message ?? ''].filter(Boolean).join(' '))
      await queryClient.invalidateQueries({ queryKey: ['network'] })
    },
  })

  const configureFirewall = useMutation({
    mutationFn: () => api.post<FirewallResult>('/api/network/firewall'),
    onSuccess: async (result) => {
      setMessage(result.message)
      await queryClient.invalidateQueries({ queryKey: ['network'] })
    },
  })

  const toggleAutostart = useMutation({
    mutationFn: (enabled: boolean) => api.patch('/api/system/autostart', { enabled }),
    onSuccess: async () => {
      setMessage('自動起動の設定を変更しました。')
      await queryClient.invalidateQueries({ queryKey: ['autostart'] })
    },
  })

  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(text)
      setTimeout(() => setCopied(''), 2500)
    } catch {
      setMessage('コピーできませんでした。アドレスを選択して手動でコピーしてください。')
    }
  }

  if (network.isLoading) return <Loading />
  if (network.error) return <ErrorBox error={network.error} />
  if (!network.data) return null

  const info = network.data
  const canEdit = session.can('core.network:update')
  // 保存した公開範囲（起動し直す前の値を含む）。公開を止めた直後は、起動し直す前から「この端末のみ」
  const effectiveExpose = info.lan_off_now ? 'localhost' : (info.expose_saved || info.expose)
  // 環境変数 GYOMU_EXPOSE で決まっているときは、画面では変えられない（優先順位のいちばん上）
  const exposeLocked = info.expose_source === 'env'

  return (
    <>
      <div className="page-header">
        <div>
          <h1>接続設定</h1>
          <p className="page-description">
            この親機に、ほかのパソコン（子機）からつなぐための設定です。
          </p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={updateExpose.error} />
      <ErrorBox error={configureFirewall.error} />
      <ErrorBox error={toggleAutostart.error} />

      <div className="card">
        <h2>この親機のアドレス</h2>
        <p>子機のブラウザに、次のアドレスを入力してもらってください。</p>

        <div className="url-row">
          <code>{info.local_url}</code>
          <span className="iface">この親機自身から使う場合</span>
          <div style={{ flex: 1 }} />
          <button type="button" className="btn btn-sm" onClick={() => copy(info.local_url)}>
            {copied === info.local_url ? 'コピーしました' : 'コピー'}
          </button>
        </div>

        {info.expose === 'lan' ? (
          info.lan_urls.length === 0 ? (
            <Notice tone="warn">
              <p className="mb-0">
                社内LANのアドレスが見つかりませんでした。ネットワークに接続されているかご確認ください。
              </p>
            </Notice>
          ) : (
            info.lan_urls.map((iface) => (
              <div className="url-row" key={iface.url}>
                <code>{iface.url}</code>
                <span className="iface">{iface.name}（{iface.cidr}）</span>
                <div style={{ flex: 1 }} />
                <button type="button" className="btn btn-sm" onClick={() => copy(iface.url)}>
                  {copied === iface.url ? 'コピーしました' : 'コピー'}
                </button>
              </div>
            ))
          )
        ) : (
          <Notice tone="info">
            <p className="mb-0">
              現在は「この端末のみ」の設定です。子機から使うには、下の「公開範囲」で社内LANを選んでください。
            </p>
          </Notice>
        )}

        {info.expose === 'lan' && (
          <p className="text-sm text-weak">
            社外・別の事務所からは、先に会社の VPN につないでから開きます。VPN の接続元の範囲は、下の「VPN の接続元」で許可します。
          </p>
        )}

        <Notice tone="warn" title="アドレスが変わらないようにしてください">
          <p className="mb-0">
            親機のIPアドレスは、ネットワーク機器の都合で変わることがあります。
            変わると子機からつながらなくなるため、
            <strong>固定IP</strong> の設定、またはルーターの <strong>DHCP予約</strong> をおすすめします。
            設定方法はネットワーク機器の説明書をご確認ください。
          </p>
        </Notice>
      </div>

      <div className="card">
        <h2>公開範囲</h2>
        <Notice tone="danger" title="社内LANへ公開する前に、必ずお読みください">
          <ul>
            {info.warnings.map((w) => <li key={w}>{w}</li>)}
          </ul>
        </Notice>

        <p>
          いま動いている設定：
          <strong>
            {info.lan_off_now
              ? 'この端末のみ（公開を止めました）'
              : info.expose === 'lan' ? '社内LANの子機と、許可した VPN の範囲からも使える' : 'この端末のみ（安全）'}
          </strong>
          {info.expose_source && (
            <span className="text-sm text-weak">（{exposeSourceLabel(info.expose_source)}）</span>
          )}
        </p>
        {info.restart_required && (
          <Notice tone="warn" title="親機のアプリを起動し直してください">
            <p className="mb-0">
              {info.expose_saved === 'lan'
                ? '保存した「社内LAN」を使うには、親機のアプリを起動し直してください。起動し直すまでは、この親機からだけ使えます。'
                : '保存した「この端末のみ」は、すでに効いています（親機以外からの接続は断っています）。次に親機のアプリを起動したときから、待ち受けもこの親機だけになります。'}
            </p>
          </Notice>
        )}
        {exposeLocked && (
          <Notice tone="info">
            <p className="mb-0">
              公開範囲は、親機の環境変数 GYOMU_EXPOSE で決まっているため、この画面では変えられません。
              変えるときは、環境変数を消すか変えてから、親機のアプリを起動し直してください。
            </p>
          </Notice>
        )}

        {canEdit && !exposeLocked && (
          <>
            {effectiveExpose === 'localhost' && (
              <div className="checkbox-row">
                <input
                  type="checkbox" id="ack"
                  checked={acknowledged}
                  onChange={(e) => setAcknowledged(e.target.checked)}
                />
                <label htmlFor="ack" style={{ fontWeight: 400, marginBottom: 0 }}>
                  上の注意事項を読み、社内ネットワークが安全であることを確認しました。
                </label>
              </div>
            )}
            <div className="btn-row">
              {effectiveExpose === 'localhost' ? (
                <button
                  type="button" className="btn btn-save"
                  disabled={!acknowledged}
                  onClick={() => setConfirmExpose('lan')}
                >
                  社内LANへ公開する
                </button>
              ) : (
                <button
                  type="button" className="btn btn-outline-danger"
                  onClick={() => setConfirmExpose('localhost')}
                >
                  公開をやめて、この端末のみにする
                </button>
              )}
            </div>
          </>
        )}
      </div>

      <LanHttpsCard canEdit={canEdit} />

      <RemoteAccessSection info={info} canEdit={canEdit} />

      <div className="card">
        <h2>Windows ファイアウォール</h2>
        <p>
          子機・VPN から接続するには、Windows のファイアウォールで通信を許可する必要があります。
          <strong>プライベートネットワーク</strong>の、<strong>社内 LAN（LocalSubnet）と、許可した VPN の範囲</strong>からの、
          このアプリのポート（{info.port}）への通信だけを許可します。
        </p>
        <p>
          現在の状態：{!info.firewall_configured
            ? <Badge tone="orange">未設定</Badge>
            : info.firewall_needs_update
              ? <Badge tone="orange">受け付ける範囲が古い</Badge>
              : <Badge tone="green">設定済み</Badge>}
        </p>
        {info.firewall_remote_ips && (
          <p className="text-sm">
            受け付ける接続元（いまの範囲から作る値）：<code>{info.firewall_remote_ips}</code>
            <span className="text-weak">（LocalSubnet は、親機と同じネットワーク＝社内 LAN のことです）</span>
            {info.firewall_configured && info.firewall_remote_applied && info.firewall_remote_applied !== info.firewall_remote_ips && (
              <>
                <br />
                {info.firewall_remote_read ? '規則にいま入っている接続元' : 'アプリが最後に設定した接続元'}：
                <code>{info.firewall_remote_applied}</code>
              </>
            )}
          </p>
        )}
        {info.firewall_needs_update && effectiveExpose === 'lan' && (
          <Notice tone="warn">
            <p className="mb-0">
              規則はありますが、受け付ける接続元が、いまの範囲と違います（導入のときに作った規則か、範囲を変えたあとに直せなかった規則です）。
              「規則を直す」を押すか、下のコマンドを実行してください。
            </p>
          </Notice>
        )}
        {effectiveExpose === 'localhost' && info.firewall_configured && (
          <Notice tone="warn" title="使っていないファイアウォールの規則が残っています">
            <p>
              社内LANへの公開をやめましたが、規則が残っています。
              コマンドプロンプトを「管理者として実行」して、次のコマンドを貼り付けてください。
            </p>
            <pre className="command">{info.manual_firewall_remove_command}</pre>
            <button
              type="button" className="btn btn-sm"
              onClick={() => copy(info.manual_firewall_remove_command ?? '')}
            >
              {copied === info.manual_firewall_remove_command ? 'コピーしました' : 'コマンドをコピー'}
            </button>
          </Notice>
        )}

        {canEdit && effectiveExpose === 'lan' && (!info.firewall_configured || info.firewall_needs_update) && (
          <>
            <div className="btn-row" style={{ marginBottom: 12 }}>
              <button
                type="button" className="btn btn-save"
                onClick={async () => {
                  const ok = await confirm({
                    title: info.firewall_configured ? 'ファイアウォールの規則を直しますか？' : 'Windows ファイアウォールを自動で設定しますか？',
                    message: (
                      <>
                        <p>
                          {info.firewall_configured
                            ? 'Windows ファイアウォールの規則の、受け付ける接続元を、いまの範囲に直します。'
                            : '子機・VPN からこの親機へつなぐ通信を許可する規則を、Windows ファイアウォールに追加します。'}
                          許可するのは、プライベートネットワークの、次の接続元からの、ポート {info.port} への通信だけです。
                        </p>
                        <p><code>{info.firewall_remote_ips}</code></p>
                        <p>LocalSubnet は、親機と同じネットワーク（社内 LAN）のことです。</p>
                      </>
                    ),
                    confirmLabel: info.firewall_configured ? '規則を直す' : '自動で設定する', variant: 'save',
                  })
                  if (ok) configureFirewall.mutate()
                }}
                disabled={configureFirewall.isPending}
              >
                {configureFirewall.isPending ? '設定しています…' : info.firewall_configured ? '規則を直す' : '自動で設定する'}
              </button>
            </div>
            {!info.is_elevated && (
              <Notice tone="warn" title="管理者権限が必要です">
                <p>
                  このアプリは管理者の権限で動いていないため、自動では設定できません。
                  コマンドプロンプトを「管理者として実行」して、次のコマンドを貼り付けてください。実行したら、この画面を読み直してください。
                </p>
                <pre className="command">{info.manual_firewall_command}</pre>
                <button
                  type="button" className="btn btn-sm"
                  onClick={() => copy(info.manual_firewall_command)}
                >
                  {copied === info.manual_firewall_command ? 'コピーしました' : 'コマンドをコピー'}
                </button>
              </Notice>
            )}
          </>
        )}

        <Notice tone="info" title="VPN からつながらないとき（Windows のネットワークの種類）">
          <p className="mb-0">
            この規則は、プライベートネットワークだけに効きます。親機に VPN（Tailscale など）を入れて、そのネットワークが
            「パブリック ネットワーク」になっていると、VPN からの通信は Windows ファイアウォールで止まり、ブラウザには
            「接続できません」と出ます（この親機の案内の画面も出ません）。確かめ方と直し方は、ヘルプの「社外・別拠点から使う」をご覧ください。
          </p>
        </Notice>
      </div>

      {autostart.data && (
        <div className="card">
          <h2>Windows 起動時の自動起動</h2>
          <p>
            パソコンを起動したときに、このシステムを自動で立ち上げます。
            親機を再起動しても、子機からすぐ使えるようになります。
          </p>
          {!autostart.data.supported ? (
            <Notice tone="info">
              <p className="mb-0">この環境では自動起動を設定できません。</p>
            </Notice>
          ) : (
            <>
              <p>
                現在の状態：{autostart.data.enabled
                  ? <Badge tone="green">自動起動する</Badge>
                  : <Badge tone="gray">自動起動しない</Badge>}
              </p>
              {session.can('core.setting:update') && (
                <div className="btn-row">
                  <button
                    type="button"
                    className={`btn ${autostart.data.enabled ? '' : 'btn-save'}`}
                    onClick={async () => {
                      const enabled = autostart.data!.enabled
                      const ok = await confirm(enabled
                        ? {
                            title: '自動起動をやめますか？',
                            message: <p>パソコンを起動しても、このシステムは自動では立ち上がらなくなります。親機を再起動したあとは、このシステムを起動するまで子機から使えません。</p>,
                            confirmLabel: '自動起動をやめる',
                          }
                        : {
                            title: '自動起動するようにしますか？',
                            message: <p>パソコンを起動したときに、このシステムが自動で立ち上がるように Windows に登録します。親機を再起動しても、子機からすぐ使えるようになります。</p>,
                            confirmLabel: '自動起動するようにする', variant: 'save',
                          })
                      if (ok) toggleAutostart.mutate(!enabled)
                    }}
                    disabled={toggleAutostart.isPending}
                  >
                    {autostart.data.enabled ? '自動起動をやめる' : '自動起動するようにする'}
                  </button>
                </div>
              )}
            </>
          )}
        </div>
      )}

      {confirmExpose && (
        <ConfirmDialog
          title={confirmExpose === 'lan' ? '社内LANへ公開しますか？' : '公開をやめますか？'}
          message={
            confirmExpose === 'lan' ? (
              <>
                <p>社内ネットワークにつながっている端末と、許可した VPN の範囲から、このシステムを使えるようになります（使うにはログインが必要です）。</p>
                <p>
                  通信は暗号化されていません。社外からは、必ず会社の VPN を通して使ってください。
                  ルーターのポート開放で、インターネットへ公開しないでください。
                </p>
                <p>
                  <strong>
                    {info.expose === 'lan'
                      ? '保存すると、すぐに、ふたたび子機・VPN から使えるようになります。'
                      : '保存したあと、親機のアプリを起動し直すと使えるようになります。'}
                  </strong>
                </p>
              </>
            ) : info.expose === 'lan' ? (
              <>
                <p>
                  <strong>保存すると、すぐに、この親機以外（子機・VPN）からの接続を断ります。</strong>
                  子機・VPN で開いている画面は、次の操作から使えなくなります。
                </p>
                <p>Windows ファイアウォールの規則も消します（管理者の権限が無いときは、消すためのコマンドを表示します）。</p>
                <p>次に親機のアプリを起動したときから、待ち受けもこの親機だけになります。あとで公開し直せます。</p>
              </>
            ) : (
              <p>保存した「社内LAN」を取り消し、この端末からのみ使える設定に戻します（いまも、この端末からだけ使えます）。</p>
            )
          }
          confirmLabel={confirmExpose === 'lan' ? '公開する' : '公開をやめる'}
          variant={confirmExpose === 'lan' ? 'save' : 'danger'}
          busy={updateExpose.isPending} error={updateExpose.error}
          onCancel={() => setConfirmExpose(null)}
          onConfirm={() => updateExpose.mutate(confirmExpose)}
        />
      )}
    </>
  )
}

/* ------------------------------------------------------------ 操作履歴 */

/** 操作履歴で、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const AUDIT_SORTS = {
  occurred_at: { label: '日時', kind: 'date' },
  actor: { label: '利用者', kind: 'text', words: { asc: 'ログインIDの順', desc: 'ログインIDの逆の順' } },
  action: { label: '操作', kind: 'text', words: { asc: '種類ごとにまとまる順', desc: '種類ごとにまとまる逆の順' } },
  ip: { label: '接続元', kind: 'text', words: { asc: '接続元ごとにまとまる順', desc: '接続元ごとにまとまる逆の順' } },
} satisfies SortDefs

const AUDIT_PER_PAGE = 50

export function AuditPage() {
  // 検索語・並び順・ページは URL に持つ（検索・並べ替えを変えたら 1 ページ目に戻る）
  const list = useListParams()
  const keyword = list.get('q')
  const sorter = listSorter(list, AUDIT_SORTS)
  const params = query({ q: keyword || undefined, ...sorter.params, page: list.page, per_page: AUDIT_PER_PAGE })

  const { data, isLoading, error } = useQuery({
    queryKey: ['audit', params],
    queryFn: () => api.get<ListResponse<AuditLog>>(`/api/audit-logs${params}`),
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>操作履歴</h1>
          <p className="page-description">
            誰が・いつ・何をしたかの記録です。この記録は書き換えたり消したりできません。
          </p>
        </div>
        <div className="spacer" />
        {/* 一覧と同じ検索・並び順で保存する（新しいものから 500 件まで） */}
        <ExportButtons path={`/api/audit-logs/export${query({ q: keyword || undefined, ...sorter.params })}`} label="操作履歴" />
      </div>

      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <input
            type="text" placeholder="内容・利用者で検索" aria-label="内容・利用者で検索"
            value={keyword}
            onChange={(e) => list.set({ q: e.target.value })}
            style={{ minWidth: 280 }}
          />
        </div>

        <SortNote sorter={sorter} />
        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState title="該当する記録がありません" />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="occurred_at" />
                  <SortTh sorter={sorter} k="actor" />
                  <SortTh sorter={sorter} k="action" />
                  <th>内容</th>
                  <SortTh sorter={sorter} k="ip" />
                </tr>
              </thead>
              <tbody>
                {data.items.map((log) => (
                  <tr key={log.id}>
                    <td className="nowrap text-sm">{formatDateTime(log.occurred_at)}</td>
                    <td>{log.actor_login_id || '—'}</td>
                    <td><Badge tone={auditTone(log.action)}>{log.action_label}</Badge></td>
                    <td>{log.summary}</td>
                    <td className="mono text-sm text-weak">{log.ip}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={list.page} perPage={AUDIT_PER_PAGE} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>
    </>
  )
}

function auditTone(action: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  if (action.startsWith('login_fail') || action === 'login_locked' || action === 'delete') return 'red'
  if (action.startsWith('approval_approve') || action === 'login_success') return 'green'
  if (action.startsWith('approval_re') || action.includes('restore')) return 'orange'
  if (action === 'create' || action === 'update') return 'blue'
  return 'gray'
}

/* -------------------------------------------------------------- お知らせ */

/** お知らせで、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const NOTIFICATION_SORTS = {
  created_at: { label: '日時', kind: 'date' },
  read: { label: '未読', kind: 'text', words: { asc: '未読のものから', desc: '読んだものから' } },
  severity: { label: '重要度', kind: 'text', words: { asc: '重要なものから', desc: '重要度の低いものから' } },
  title: { label: '件名', kind: 'text' },
} satisfies SortDefs

const NOTIFICATIONS_PER_PAGE = 50

export function NotificationsPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // 未読だけ・並び順・ページは URL に持つ（並べ替え・絞り込みを変えたら 1 ページ目に戻る）
  const list = useListParams()
  const onlyUnread = list.get('unread') === '1'
  const sorter = listSorter(list, NOTIFICATION_SORTS)
  const params = query({
    unread: onlyUnread ? 'true' : undefined, ...sorter.params, page: list.page, per_page: NOTIFICATIONS_PER_PAGE,
  })

  const { data, isLoading, error } = useQuery({
    queryKey: ['notifications', params],
    queryFn: () => api.get<ListResponse<Notification> & { unread: number }>(`/api/notifications${params}`),
  })

  const markRead = useMutation({
    mutationFn: (id: number) => api.post(`/api/notifications/${id}/read`),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['notifications'] })
      await session.refresh()
    },
  })

  const markAll = useMutation({
    mutationFn: () => api.post('/api/notifications/read-all'),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['notifications'] })
      await session.refresh()
    },
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>お知らせ</h1>
          <p className="page-description">承認の依頼や、システムからの連絡が届きます。</p>
        </div>
        <div className="spacer" />
        <button
          type="button" className="btn"
          onClick={() => markAll.mutate()}
          disabled={markAll.isPending || (data?.unread ?? 0) === 0}
        >
          すべて既読にする
        </button>
      </div>

      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <div className="checkbox-row" style={{ marginBottom: 0 }}>
            <input
              type="checkbox" id="unread-only"
              checked={onlyUnread}
              onChange={(e) => list.set({ unread: e.target.checked ? '1' : undefined })}
            />
            <label htmlFor="unread-only" style={{ fontWeight: 400, marginBottom: 0 }}>
              未読のみ表示
            </label>
          </div>
        </div>

        <SortNote sorter={sorter} />
        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState title="お知らせはありません" />
        ) : (
          /* スマートフォンの幅では 1 件ずつのカードになる（件名を大きく） */
          <DataCards>
            <table className="data cards">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="created_at" />
                  <SortTh sorter={sorter} k="read" />
                  <SortTh sorter={sorter} k="severity" />
                  <SortTh sorter={sorter} k="title" />
                  <th><span className="sr-only">操作</span></th>
                </tr>
              </thead>
              <tbody>
                {data.items.map((n) => (
                  <tr key={n.id}>
                    <td className="nowrap text-sm" data-label="日時">{formatDateTime(n.created_at)}</td>
                    <td data-label="読んだか">{n.is_read ? <span className="text-weak">既読</span> : <Badge tone="blue">未読</Badge>}</td>
                    <td data-label="種類">
                      {n.severity === 'critical' ? <Badge tone="red">重要</Badge>
                        : n.severity === 'warn' ? <Badge tone="orange">注意</Badge>
                          : <span className="text-weak">お知らせ</span>}
                    </td>
                    <td className="cell-main" data-label="内容">
                      <strong>{n.title}</strong>
                      {n.body && <div className="text-sm">{n.body}</div>}
                    </td>
                    <td className="actions">
                      {n.link_path && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={() => {
                            if (!n.is_read) markRead.mutate(n.id)
                            navigate(n.link_path)
                          }}
                        >
                          開く
                        </button>
                      )}{' '}
                      {!n.is_read && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={() => markRead.mutate(n.id)}
                        >
                          既読にする
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
        <Pager page={list.page} perPage={NOTIFICATIONS_PER_PAGE} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>
    </>
  )
}

/* ------------------------------------------------------------ 承認の設定 */

export function ApprovalSettingsPage() {
  const session = useSession()
  // 作る・変える・消す・切り替えるボタンは、承認設定を変えられる人（approval.route:update）にだけ出す（見るだけの人が押して断られないように）
  const canEdit = session.can('approval.route:update')
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [message, setMessage] = useState('')
  const [editing, setEditing] = useState<RouteDraft | null>(null)
  const [deletingRoute, setDeletingRoute] = useState<ApprovalRoute | null>(null)

  const departments = useQuery({
    queryKey: ['departments'],
    queryFn: () => api.get<ListResponse<Department>>('/api/departments'),
  })
  const approvers = useQuery({
    queryKey: ['approvers'],
    queryFn: () =>
      api.get<{
        users: {
          id: number
          login_id: string
          display_name: string
          department_name: string
          can_approve: boolean
        }[]
        roles: { id: number; code: string; name: string }[]
      }>('/api/approval-approvers'),
  })

  const targets = useQuery({
    queryKey: ['approval-targets'],
    queryFn: () => api.get<ListResponse<ApprovalTarget>>('/api/approval-targets'),
  })
  const routes = useQuery({
    queryKey: ['approval-routes'],
    queryFn: () => api.get<ListResponse<ApprovalRoute>>('/api/approval-routes'),
  })
  // 承認ルートを作れる手続き
  const routeTargets = targets.data?.items ?? []
  // 承認が必要な設定なのに、使える承認ルートが無い手続き（使っている機能の分）。このままでは申請できない
  const unrouted = routeTargets.filter((t) => t.needs_route && t.module_enabled)
  // 申請の画面の「承認設定を開く」から来たとき（?target=手続き）は、その手続きの行を見せて強調する
  const [params] = useSearchParams()
  const focusTarget = params.get('target') ?? ''
  useEffect(() => {
    if (!focusTarget || targets.isLoading) return
    document.getElementById(`approval-target-${focusTarget}`)?.scrollIntoView({ block: 'center' })
  }, [focusTarget, targets.isLoading])

  const toggle = useMutation({
    mutationFn: ({ code, enabled }: { code: string; enabled: boolean }) =>
      api.patch(`/api/approval-targets/${code}`, { enabled }),
    onSuccess: async () => {
      setMessage('承認の設定を変更しました。')
      await queryClient.invalidateQueries({ queryKey: ['approval-targets'] })
      await queryClient.invalidateQueries({ queryKey: ['approval-readiness'] })
    },
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>承認設定</h1>
          <p className="page-description">
            どの手続きに承認を必要とするか、誰が承認するかを決めます。
          </p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={targets.error} />
      <ErrorBox error={toggle.error} />
      {!canEdit && (
        <Notice tone="info">
          <p className="mb-0">承認設定は見るだけです。変えるときは、管理者に依頼してください。</p>
        </Notice>
      )}

      <Notice tone="info">
        <p className="mb-0">
          承認を「必要」にするには、先に承認ルート（誰が承認するか）を作る必要があります。
          ルートが 1 つも無い手続きは、有効にできません。承認が必要な手続きの、最後の使っているルートは削除・停止できません。
        </p>
      </Notice>

      {unrouted.length > 0 && (
        <Notice tone="warn" title="承認ルートが無いため、申請できない手続きがあります">
          <p>
            {unrouted.map((t) => t.name).join('・')} は承認が必要な設定ですが、使える承認ルートがありません。
            このままでは、申請すると断られます。
          </p>
          <p className="mb-0">
            {canEdit
              ? '下の表の「ルートを作る」から、だれが承認するかを決めてください。承認を不要にしたいときは「承認を不要にする」を押してください（自動では不要にしません）。'
              : '承認設定を変えられる管理者に、だれが承認するかを決めてもらってください（自動では決めません）。'}
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>承認が使える手続き</h2>
        {targets.isLoading ? (
          <Loading />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>手続き</th>
                  <th>関係する機能</th>
                  <th className="num">使っているルート</th>
                  <th>承認</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {(targets.data?.items ?? []).map((t) => {
                  const noRoute = t.needs_route && t.module_enabled
                  return (
                    <tr
                      key={t.code}
                      id={`approval-target-${t.code}`}
                      className={[noRoute ? 'row-warn' : '', t.code === focusTarget ? 'target-focus' : ''].filter(Boolean).join(' ') || undefined}
                    >
                      <td>
                        <strong>{t.name}</strong>
                        <span className="text-sm text-weak" style={{ display: 'block' }}>
                          {t.description}
                        </span>
                        {noRoute && (
                          <span className="text-sm need-route" style={{ display: 'block' }}>
                            承認が必要ですが、使える承認ルートがありません。このままでは申請できません。
                          </span>
                        )}
                      </td>
                      <td className="text-sm">{t.module_name}</td>
                      <td className="num">
                        {t.active_route_count}
                        {t.route_count > t.active_route_count && (
                          <span className="text-sm text-weak" style={{ display: 'block' }}>停止中 {t.route_count - t.active_route_count}</span>
                        )}
                      </td>
                      <td className="nowrap">
                        {t.enabled
                          ? (noRoute ? <Badge tone="red">必要（ルートなし）</Badge> : <Badge tone="green">必要</Badge>)
                          : <Badge tone="gray">不要</Badge>}
                      </td>
                      <td className="actions">
                        {!canEdit ? null : (
                          <>
                            {t.active_route_count === 0 && (
                              <button type="button" className="btn btn-sm btn-save" onClick={() => setEditing(emptyRouteDraft(t.code))}>
                                ルートを作る
                              </button>
                            )}{' '}
                            <button
                              type="button"
                              className={`btn btn-sm ${t.enabled || t.active_route_count === 0 ? '' : 'btn-save'}`}
                              onClick={async () => {
                                const ok = await confirm(t.enabled
                                  ? {
                                      title: `「${t.name}」の承認を不要にしますか？`,
                                      message: <p>これから出す「{t.name}」の申請は、承認なしで決まります。</p>,
                                      confirmLabel: '承認を不要にする',
                                    }
                                  : {
                                      title: `「${t.name}」の承認を必要にしますか？`,
                                      message: <p>これから出す「{t.name}」の申請は、承認のきまりで決まる人が承認してから決まります。</p>,
                                      confirmLabel: '承認を必要にする', variant: 'save',
                                    })
                                if (ok) toggle.mutate({ code: t.code, enabled: !t.enabled })
                              }}
                              disabled={toggle.isPending || (!t.enabled && t.active_route_count === 0)}
                              title={!t.enabled && t.active_route_count === 0
                                ? '先に承認ルートを作成してください' : undefined}
                            >
                              {t.enabled ? '承認を不要にする' : '承認を必要にする'}
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <div className="page-header" style={{ marginBottom: 12 }}>
          <div>
            <h2 className="mt-0">承認のきまり</h2>
            <p className="page-description">
              「誰が承認するか」を決めます。金額によって承認する人を変えることもできます。
            </p>
          </div>
          <div className="spacer" />
          {canEdit && (
            <button
              type="button"
              className="btn btn-save"
              onClick={() =>
                setEditing(emptyRouteDraft(routeTargets[0]?.code ?? 'expense_request'))
              }
            >
              ＋ 承認のきまりを作る
            </button>
          )}
        </div>

        {routes.isLoading ? (
          <Loading />
        ) : !routes.data || routes.data.items.length === 0 ? (
          <EmptyState
            title="まだ承認のきまりがありません"
            hint={canEdit
              ? '「承認のきまりを作る」から決めましょう。作ると、その手続きに承認を設定できるようになります。'
              : '承認のきまりは、承認設定を変えられる管理者が作ります。'}
            action={canEdit ? (
              <button
                type="button"
                className="btn btn-save"
                onClick={() =>
                  setEditing(emptyRouteDraft(routeTargets[0]?.code ?? 'expense_request'))
                }
              >
                最初の承認のきまりを作る
              </button>
            ) : undefined}
          />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>手続き</th>
                  <th>きまりの名前</th>
                  <th>使うとき</th>
                  <th>承認する人（上から順）</th>
                  <th>状態</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {routes.data.items.map((r) => (
                  <tr key={r.id}>
                    <td>{targetName(targets.data?.items ?? [], r.target_type)}</td>
                    <td><strong>{r.name}</strong></td>
                    <td className="text-sm">{conditionLabel(r.condition_json)}</td>
                    <td className="text-sm">
                      {r.steps
                        .map((st) => st.name || approverKindLabel(st.approver_kind))
                        .join(' → ')}
                    </td>
                    <td>
                      {r.is_active
                        ? <Badge tone="green">使う</Badge>
                        : <Badge tone="gray">停止中</Badge>}
                    </td>
                    <td className="actions">
                      {canEdit && (
                        <>
                          <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => setEditing(toRouteDraft(r))}
                          >
                            変更する
                          </button>{' '}
                          <button
                            type="button"
                            className="btn btn-sm btn-outline-danger"
                            onClick={() => setDeletingRoute(r)}
                          >
                            削除
                          </button>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {/* 代理承認（全員分）。出張・休みの人の代わりに、管理者が設定・終了できる */}
      <DelegationPanel mode="all" />

      {editing && (
        <ApprovalRouteEditor
          draft={editing}
          targets={routeTargets}
          departments={departments.data?.items ?? []}
          approvers={approvers.data}
          onClose={() => setEditing(null)}
          onSaved={(m) => {
            setEditing(null)
            setMessage(m)
          }}
        />
      )}

      {deletingRoute && (
        <DeleteDialog
          kind="approval_route" id={deletingRoute.id} label={deletingRoute.name} path={`/api/approval-routes/${deletingRoute.id}`}
          note={<p className="text-sm text-weak">手続き中の申請が使っているきまりや、承認が必要な手続きで使っている最後のきまりは削除できません（先に別のきまりを作るか、その手続きの承認を不要にしてください）。</p>}
          onCancel={() => setDeletingRoute(null)}
          onDeleted={async (_res, message) => {
            setDeletingRoute(null)
            setMessage(message)
            await queryClient.invalidateQueries({ queryKey: ['approval-routes'] })
            await queryClient.invalidateQueries({ queryKey: ['approval-targets'] })
            await queryClient.invalidateQueries({ queryKey: ['approval-readiness'] })
          }}
        />
      )}
    </>
  )
}

/** 条件式を、利用者に分かる言い方へ直す。 */
function conditionLabel(json: string): string {
  if (!json.trim()) return 'いつも'
  try {
    const parsed = JSON.parse(json) as { all?: { field: string; op: string; value: number }[] }
    const all = parsed.all ?? []
    const lower = all.find((p) => p.field === 'amount' && p.op === '>=')
    const upper = all.find((p) => p.field === 'amount' && p.op === '<')
    const yen = (n: number) => n.toLocaleString('ja-JP')

    if (lower && upper) return `${yen(lower.value)}円以上 ${yen(upper.value)}円未満`
    if (lower) return `${yen(lower.value)}円以上`
    if (upper) return `${yen(upper.value)}円未満`
  } catch {
    return '（条件の指定に誤りがあります）'
  }
  return 'いつも'
}

/** 手続きコードを日本語名へ直す。 */
function targetName(targets: ApprovalTarget[], code: string): string {
  return targets.find((t) => t.code === code)?.name ?? code
}

function approverKindLabel(kind: string): string {
  switch (kind) {
    case 'user': return '指名した人'
    case 'role': return '役割で指定'
    case 'department': return '部署で指定'
    case 'manager': return '上長'
    default: return kind
  }
}

/* -------------------------------------------------------- パスワード変更 */

export function ChangePasswordPage() {
  const session = useSession()
  const navigate = useNavigate()
  // 「confirm」は確認用のパスワード欄に使っているため、確認のポップアップは別の名前にする
  const confirmPopup = useConfirmPopup()

  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [localError, setLocalError] = useState('')
  const [done, setDone] = useState(false)

  const change = useMutation({
    mutationFn: () =>
      api.post('/api/me/password', { current_password: current, new_password: next }),
    onSuccess: async () => {
      setDone(true)
      await session.refresh()
    },
  })

  if (done) {
    return (
      <div className="card">
        <Notice tone="ok" title="パスワードを変更しました">
          <p>安全のため、いったんログアウトしました。新しいパスワードでログインしてください。</p>
        </Notice>
        <button type="button" className="btn btn-save" onClick={() => navigate('/login', { replace: true })}>
          ログイン画面へ
        </button>
      </div>
    )
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>パスワードの変更</h1>
          <p className="page-description">
            変更すると、安全のため、ほかのパソコンやブラウザで開いている画面も含めて、すべてログアウトされます。
          </p>
        </div>
        <div className="spacer" />
        {/* パスワードを変えずに、なくした端末だけを追い出したいとき */}
        <Link to="/sessions" className="btn btn-sm">ログイン中の端末を見る</Link>
      </div>

      {localError && (
        <div className="error-box"><p className="cause">{localError}</p></div>
      )}
      <ErrorBox error={change.error} />

      <div className="card" style={{ maxWidth: 520 }}>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            setLocalError('')
            if (next !== confirm) {
              setLocalError('新しいパスワードが一致しません。同じものを 2 回入力してください。')
              return
            }
            void (async () => {
              const ok = await confirmPopup({
                title: '新しいパスワードに変更しますか？',
                message: <p>変更すると、安全のため、ほかのパソコンやブラウザで開いている画面も含めて、すべてログアウトされます。新しいパスワードでログインし直してください。</p>,
                confirmLabel: 'パスワードを変更する', variant: 'save',
              })
              if (ok) change.mutate()
            })()
          }}
        >
          <TextField
            label="現在のパスワード" required type="password"
            value={current} onChange={setCurrent} autoComplete="current-password"
            error={fieldError(change.error, 'current_password')}
          />
          <TextField
            label="新しいパスワード" required type="password"
            value={next} onChange={setNext} autoComplete="new-password"
            hint="10文字以上。長いほど安全です。日本語も使えます。"
            error={fieldError(change.error, 'new_password')}
          />
          <TextField
            label="新しいパスワード（確認）" required type="password"
            value={confirm} onChange={setConfirm} autoComplete="new-password"
          />
          <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
            <button type="submit" className="btn btn-save" disabled={change.isPending}>
              {change.isPending ? '変更しています…' : 'パスワードを変更する'}
            </button>
          </div>
        </form>
      </div>
    </>
  )
}
