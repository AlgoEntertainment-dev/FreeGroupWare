/**
 * 接続設定の画面の「社外・別拠点から VPN 経由で使う」部分。
 *
 * - いま許可している範囲（この親機自身・社内 LAN・許可した VPN の範囲）と、この画面を開いている端末の接続元
 * - VPN の接続元の範囲・使ってよい名前の追加と、外す操作（保存の前に必ず確認のポップアップ。保存すると、すぐに効く）
 * - 最近断った接続（接続元・理由）。登録の入力欄へ写せる
 *
 * 範囲・名前を登録しても、ログイン・使える機能・部署の範囲・承認の権限の確かめは、そのまま（入口の絞り込みだけ）。
 * 入力の確かめはサーバーと同じ決まり（networkRules.ts）。最後に確かめるのはサーバー。
 */
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ApiError, api } from '../api/client'
import type { NetworkHost, NetworkInfo, NetworkRange, NetworkSource } from '../api/types'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { Badge, ErrorBox, Notice, TextField, formatDateTime } from '../components/ui'
import {
  MAX_HOSTS, MAX_SOURCES, checkHostName, checkLabel, checkVpnSource, isMachineName,
  rangeKindLabel, rejectionReasonLabel,
} from './networkRules'

interface SaveResult {
  rev: number
  message: string
  /** ファイアウォールの規則があれば、受け付ける接続元も直した結果 */
  firewall?: { applied: boolean; message: string }
}

const SOURCE_LABEL_EMPTY = '何の範囲かが分かる名前を入れてください（例: Tailscale、本社のルーターの VPN）。'
const HOST_LABEL_EMPTY = '何の名前かが分かる説明を入れてください（例: Tailscale の名前）。'

/** 接続設定の画面に置く、社外・別拠点から使うための設定（「公開範囲」の下に置く）。 */
export function RemoteAccessSection({ info, canEdit }: { info: NetworkInfo; canEdit: boolean }) {
  // 「最近断った接続」から写した値（範囲・名前の入力欄）
  const [sourceDraft, setSourceDraft] = useState('')
  const [hostDraft, setHostDraft] = useState('')
  return (
    <>
      <AllowedRangesCard info={info} />
      <VpnSourcesCard info={info} canEdit={canEdit} cidr={sourceDraft} setCidr={setSourceDraft} />
      <AllowedHostsCard info={info} canEdit={canEdit} name={hostDraft} setName={setHostDraft} />
      <RejectionsCard info={info} canEdit={canEdit} onUseSource={setSourceDraft} onUseHost={setHostDraft} />
    </>
  )
}

/** 一覧まるごとを保存する（読んだときの版を添える。ほかの管理者が先に変えていたら断られ、いまの内容を読み直す）。 */
function useSaveList<T>(path: string, rev: number, onSaved: (message: string) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (items: T[]) => api.put<SaveResult>(path, { rev, items }),
    onSuccess: async (result) => {
      const fw = result.firewall
      let message = result.message
      if (fw?.applied) message += ` ${fw.message}`
      else if (fw) message += ' ファイアウォールの規則は自動で直せませんでした。下の「Windows ファイアウォール」の案内のとおりに直してください。'
      onSaved(message)
      await queryClient.invalidateQueries({ queryKey: ['network'] })
    },
    onError: async (error) => {
      if (error instanceof ApiError && error.status === 409) {
        await queryClient.invalidateQueries({ queryKey: ['network'] })
      }
    },
  })
}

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

/* ------------------------------------------------------ いま許可している範囲 */

const KIND_TONE: Record<NetworkRange['kind'], 'gray' | 'green' | 'blue' | 'orange'> = {
  loopback: 'gray', local: 'green', vpn: 'blue', any: 'orange',
}

function AllowedRangesCard({ info }: { info: NetworkInfo }) {
  const ranges = info.allowed_ranges ?? []
  return (
    <div className="card">
      <h2>いま許可している範囲</h2>
      <p>
        この画面を開いている端末の接続元：<code>{info.client_ip}</code>
        {info.client_kind ? `（${rangeKindLabel(info.client_kind)}）` : ''}
      </p>
      {info.lan_off_now && (
        <Notice tone="warn">
          <p className="mb-0">公開を止めたため、いまは、この親機自身からの接続だけを受け付けています。</p>
        </Notice>
      )}
      {info.expose !== 'lan' && (
        <Notice tone="info">
          <p className="mb-0">
            いまは「この端末のみ」で動いているため、この親機自身からだけ使えます。
            下の表の社内 LAN・VPN の範囲は、社内LANへ公開して親機のアプリを起動し直したときに受け付ける範囲です。
          </p>
        </Notice>
      )}
      <div className="table-wrap">
        <table className="data">
          <thead><tr><th>種類</th><th>範囲</th><th>説明</th></tr></thead>
          <tbody>
            {ranges.map((r) => (
              <tr key={`${r.kind}:${r.cidr}`}>
                <td><Badge tone={KIND_TONE[r.kind]}>{rangeKindLabel(r.kind)}</Badge></td>
                <td><code>{r.cidr}</code></td>
                <td>{r.label}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="text-sm text-weak mb-0">
        この範囲から来た人も、使うにはログインが必要です。使える機能・部署の範囲・承認の権限も、これまでどおりです。
        範囲の外からは「この端末からは使えない設定です」という案内の画面になります。
      </p>
    </div>
  )
}

/* ---------------------------------------------------------- VPN の接続元 */

function VpnSourcesCard({ info, canEdit, cidr, setCidr }: {
  info: NetworkInfo
  canEdit: boolean
  cidr: string
  setCidr: (value: string) => void
}) {
  const confirm = useConfirmPopup()
  const [label, setLabel] = useState('')
  const [errors, setErrors] = useState<{ cidr?: string; label?: string }>({})
  const [note, setNote] = useState('')
  const sources = info.vpn_sources ?? []
  const current = sources.map((s) => ({ cidr: s.cidr, label: s.label }))
  const save = useSaveList<{ cidr: string; label: string }>('/api/network/vpn-sources', info.vpn_sources_rev ?? 0, setNote)
  const minV4 = info.limits?.min_ipv4_bits ?? 10
  const minV6 = info.limits?.min_ipv6_bits ?? 48

  const add = async () => {
    setNote('')
    const checked = checkVpnSource(cidr)
    let cidrError = checked.error
    if (!cidrError && sources.some((s) => s.cidr === checked.cidr)) {
      cidrError = `同じ範囲（${checked.cidr}）は、もう登録してあります。`
    } else if (!cidrError && sources.length >= MAX_SOURCES) {
      cidrError = `登録できる範囲は ${MAX_SOURCES} 個までです。使っていない範囲を外してください。`
    }
    const labelError = checkLabel(label, SOURCE_LABEL_EMPTY) ?? undefined
    setErrors({ cidr: cidrError, label: labelError })
    if (cidrError || labelError || !checked.cidr) return
    const item = { cidr: checked.cidr, label: label.trim() }
    const ok = await confirm({
      title: 'この範囲からの接続を受け付けますか？',
      message: (
        <>
          <p>
            <code>{item.cidr}</code>（{item.label}）から、この親機のログインの画面を開けるようになります。
            <strong>保存すると、すぐに効きます</strong>（起動し直す必要はありません）。
          </p>
          <p>使うにはログインが必要です。使える機能・部署の範囲・承認の権限は、これまでどおりです。</p>
          <p>会社の VPN の範囲だと確かめたものだけを登録してください。あとで外せます。</p>
        </>
      ),
      confirmLabel: '受け付ける',
      variant: 'save',
    })
    if (!ok) return
    save.mutate([...current, item], {
      onSuccess: () => {
        setCidr('')
        setLabel('')
      },
    })
  }

  const remove = async (target: NetworkSource) => {
    setNote('')
    const ok = await confirm({
      title: 'この範囲を外しますか？',
      message: (
        <>
          <p>
            <code>{target.cidr}</code>（{target.label}）からの接続を、<strong>保存すると、すぐに断ります</strong>。
            この範囲からログインしている人も、次の操作から使えなくなります。
          </p>
          {target.overlaps_lan && <p>この範囲のうち、社内 LAN と重なる部分は、外しても社内 LAN として受け付けます。</p>}
          <p>あとで登録し直せます。</p>
        </>
      ),
      confirmLabel: '外す',
    })
    if (ok) save.mutate(current.filter((s) => s.cidr !== target.cidr))
  }

  const vpnURLs = info.vpn_urls ?? []

  return (
    <div className="card">
      <h2>VPN の接続元（社外・別の事務所から使う）</h2>
      <p>
        社外や別の事務所から、会社の VPN を通して使うときの、接続元の範囲を登録します。
        登録した範囲からは、ログインの画面を開けるようになります（使うにはログインが必要です）。
      </p>
      <p className="text-sm text-weak">
        VPN の方式によって、親機に届く接続元が違います。分からないときは、VPN につないだ端末でいちど親機のアドレスを開き、
        下の「最近断った接続」に出た接続元を確かめてから、その VPN の範囲を登録してください。
      </p>
      {info.expose !== 'lan' && (
        <Notice tone="warn">
          <p className="mb-0">
            いまは「この端末のみ」で動いているため、登録しても VPN からはつなげません。
            上の「公開範囲」で社内LANへ公開し、親機のアプリを起動し直してください。
          </p>
        </Notice>
      )}
      {note && <Notice tone="ok"><p className="mb-0">{note}</p></Notice>}
      <ErrorBox error={save.error} />

      {sources.length === 0 ? (
        <p className="text-weak">登録している範囲はありません（社内 LAN と、この親機自身からだけ使えます）。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>範囲</th><th>名前</th><th>注意</th>{canEdit && <th aria-label="操作" />}</tr>
            </thead>
            <tbody>
              {sources.map((s) => (
                <tr key={s.cidr}>
                  <td><code>{s.cidr}</code></td>
                  <td>{s.label}</td>
                  <td className="text-sm">
                    {s.overlaps_lan ? '社内 LAN と重なっています（重なる部分は、登録しなくても受け付けています）' : ''}
                  </td>
                  {canEdit && (
                    <td>
                      <button
                        type="button" className="btn btn-sm btn-outline-danger"
                        disabled={save.isPending} onClick={() => void remove(s)}
                      >
                        外す
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {canEdit && (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            void add()
          }}
        >
          <h3>範囲を追加する</h3>
          <div className="form-grid">
            <TextField
              label="範囲" required value={cidr} placeholder="例: 100.64.0.0/10"
              onChange={(v) => {
                setCidr(v)
                setErrors((cur) => ({ ...cur, cidr: undefined }))
              }}
              error={errors.cidr}
              hint={`1 つのアドレスだけなら 192.168.100.10 のように。「/」のあとの数字は ${minV4}〜32（IPv6 は ${minV6}〜128）`}
            />
            <TextField
              label="名前" required value={label} placeholder="例: Tailscale"
              onChange={(v) => {
                setLabel(v)
                setErrors((cur) => ({ ...cur, label: undefined }))
              }}
              error={errors.label}
              hint="何の範囲かが分かる名前（40 文字まで）"
            />
          </div>
          <div className="btn-row">
            <button type="submit" className="btn btn-save" disabled={save.isPending}>
              {save.isPending ? '保存しています…' : '追加する'}
            </button>
          </div>
        </form>
      )}

      {vpnURLs.length > 0 && (
        <Notice tone="info" title="この親機そのものが VPN に入っています">
          <p>VPN の中からは、次のアドレスでも開けます（その VPN の範囲を、上で登録してから）。</p>
          {vpnURLs.map((u) => (
            <div className="url-row" key={u.url}>
              <code>{u.url}</code>
              <span className="iface">{u.name}</span>
              <div style={{ flex: 1 }} />
              <CopyButton text={u.url} />
            </div>
          ))}
        </Notice>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 使ってよい名前 */

function AllowedHostsCard({ info, canEdit, name, setName }: {
  info: NetworkInfo
  canEdit: boolean
  name: string
  setName: (value: string) => void
}) {
  const confirm = useConfirmPopup()
  const [label, setLabel] = useState('')
  const [errors, setErrors] = useState<{ name?: string; label?: string }>({})
  const [note, setNote] = useState('')
  const hosts = info.allowed_hosts ?? []
  const machine = info.machine_names ?? []
  const current = hosts.map((h) => ({ name: h.name, label: h.label }))
  const save = useSaveList<{ name: string; label: string }>('/api/network/allowed-hosts', info.allowed_hosts_rev ?? 0, setNote)

  const add = async () => {
    setNote('')
    const checked = checkHostName(name)
    let nameError = checked.error
    if (!nameError && checked.name && isMachineName(checked.name, machine)) {
      nameError = 'この名前は親機の名前なので、登録しなくても使えます。'
    } else if (!nameError && hosts.some((h) => h.name === checked.name)) {
      nameError = `同じ名前（${checked.name}）は、もう登録してあります。`
    } else if (!nameError && hosts.length >= MAX_HOSTS) {
      nameError = `登録できる名前は ${MAX_HOSTS} 個までです。使っていない名前を外してください。`
    }
    const labelError = checkLabel(label, HOST_LABEL_EMPTY) ?? undefined
    setErrors({ name: nameError, label: labelError })
    if (nameError || labelError || !checked.name) return
    const item = { name: checked.name, label: label.trim() }
    const ok = await confirm({
      title: 'この名前で開けるようにしますか？',
      message: (
        <>
          <p>
            <code>{item.name}</code>（{item.label}）で、この親機の画面を開けるようになります。
            <strong>保存すると、すぐに効きます</strong>。
          </p>
          <p>
            会社の VPN の名前など、心当たりのある名前だけを登録してください。
            知らない名前を登録すると、別のサイトから、この親機を操作されるおそれがあります。
          </p>
        </>
      ),
      confirmLabel: '登録する',
      variant: 'save',
    })
    if (!ok) return
    save.mutate([...current, item], {
      onSuccess: () => {
        setName('')
        setLabel('')
      },
    })
  }

  const remove = async (target: NetworkHost) => {
    setNote('')
    const ok = await confirm({
      title: 'この名前を外しますか？',
      message: (
        <>
          <p>
            <code>{target.name}</code> で開いている画面は、保存すると、次の操作から「この名前では開けません」になります。
            数字のアドレスや親機の名前では、そのまま開けます。
          </p>
          <p>あとで登録し直せます。</p>
        </>
      ),
      confirmLabel: '外す',
    })
    if (ok) save.mutate(current.filter((h) => h.name !== target.name))
  }

  const freeNames = [...machine, 'その名前に .local などが付いた名前', '数字のアドレス（IP アドレス）', 'localhost']

  return (
    <div className="card">
      <h2>使ってよい名前（VPN の名前など）</h2>
      <p>
        安全のため、この親機は、数字のアドレス（IP アドレス）・localhost・親機の名前でだけ開けるようにしています
        （別のサイトに名前を向け直されて、この親機を操作されないように）。
        VPN の名前（例: office-pc.tail1234.ts.net）で開くときは、ここに登録してください。
      </p>
      <p className="text-sm text-weak">登録しなくても使える名前：{freeNames.join('、')}</p>
      {note && <Notice tone="ok"><p className="mb-0">{note}</p></Notice>}
      <ErrorBox error={save.error} />

      {hosts.length === 0 ? (
        <p className="text-weak">登録している名前はありません。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>名前</th><th>説明</th>{canEdit && <th aria-label="操作" />}</tr></thead>
            <tbody>
              {hosts.map((h) => (
                <tr key={h.name}>
                  <td><code>{h.name}</code></td>
                  <td>{h.label}</td>
                  {canEdit && (
                    <td>
                      <button
                        type="button" className="btn btn-sm btn-outline-danger"
                        disabled={save.isPending} onClick={() => void remove(h)}
                      >
                        外す
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {canEdit && (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            void add()
          }}
        >
          <h3>名前を追加する</h3>
          <div className="form-grid">
            <TextField
              label="名前" required value={name} placeholder="例: office-pc.tail1234.ts.net"
              onChange={(v) => {
                setName(v)
                setErrors((cur) => ({ ...cur, name: undefined }))
              }}
              error={errors.name}
              hint="ブラウザのアドレス（http://名前:8765/）を貼り付けても、名前だけを取り出します"
            />
            <TextField
              label="説明" required value={label} placeholder="例: Tailscale の名前"
              onChange={(v) => {
                setLabel(v)
                setErrors((cur) => ({ ...cur, label: undefined }))
              }}
              error={errors.label}
              hint="何の名前かが分かる説明（40 文字まで）"
            />
          </div>
          <div className="btn-row">
            <button type="submit" className="btn btn-save" disabled={save.isPending}>
              {save.isPending ? '保存しています…' : '追加する'}
            </button>
          </div>
        </form>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 最近断った接続 */

function RejectionsCard({ info, canEdit, onUseSource, onUseHost }: {
  info: NetworkInfo
  canEdit: boolean
  onUseSource: (value: string) => void
  onUseHost: (value: string) => void
}) {
  const [note, setNote] = useState('')
  const list = info.recent_rejections ?? []
  return (
    <div className="card">
      <h2>最近断った接続</h2>
      <p className="text-sm text-weak">
        許可していない接続元や、登録していない名前で開こうとした接続です（新しい順に 20 件まで。親機のアプリを起動し直すと消えます）。
        心当たりのない接続元・名前は登録しないでください。
      </p>
      {note && <Notice tone="ok"><p className="mb-0">{note}</p></Notice>}
      {list.length === 0 ? (
        <p className="text-weak mb-0">ありません。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>最後の日時</th><th>接続元</th><th>理由</th><th>名前・開いた場所</th><th>回数</th>
                {canEdit && <th aria-label="操作" />}
              </tr>
            </thead>
            <tbody>
              {list.map((r) => (
                <tr key={`${r.reason}|${r.ip}|${r.host ?? ''}`}>
                  <td>{formatDateTime(r.last_at)}</td>
                  <td><code>{r.ip}</code></td>
                  <td>{rejectionReasonLabel(r.reason)}</td>
                  <td className="text-sm">{r.host ? <>{r.host}<br /></> : null}{r.path}</td>
                  <td>{r.count}</td>
                  {canEdit && (
                    <td>
                      {r.reason === 'outside_allowed_ranges' && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={() => {
                            onUseSource(r.ip)
                            setNote(`上の「VPN の接続元」の入力欄に ${r.ip} を写しました。1 つのアドレスだけを登録すると、VPN の中でアドレスが変わったときに使えなくなります。VPN の管理画面で範囲を確かめて、範囲で登録してください。`)
                          }}
                        >
                          範囲の欄へ写す
                        </button>
                      )}
                      {r.reason === 'unknown_host' && r.host && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={() => {
                            onUseHost(r.host ?? '')
                            setNote(`上の「使ってよい名前」の入力欄に ${r.host ?? ''} を写しました。会社の VPN の名前など、心当たりのある名前か確かめてから登録してください。`)
                          }}
                        >
                          名前の欄へ写す
                        </button>
                      )}
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
