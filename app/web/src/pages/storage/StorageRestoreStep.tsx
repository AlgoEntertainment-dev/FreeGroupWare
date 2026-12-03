/**
 * はじめての起動の「バックアップから復旧する」。元の PC が壊れた・新しい PC へ移すとき。
 * バックアップを保管したフォルダは、入力するか、この端末の画面に Windows の「フォルダーの選択」を出して選ぶ（出せる起動のときだけ）。
 * 戻したあと、この PC に結び付くもの（親機の識別子・接続の秘密・セッションなど）は作り直す。
 *
 *   1. 業務データの場所を選んで確かめる（新しいフォルダか空のフォルダ。前のデータがあるフォルダは選べない）
 *   2. バックアップを保管したフォルダ（外付けの媒体など）を開いて、バックアップを 1 つ選ぶ（壊れているもの・データベースだけの写しは選べない）
 *   3. 確かめる（暗号化したものはパスフレーズ。この PC には元の PC の鍵が無いため、暗号化していないものの真正性は「確かめられない」がふつう。
 *      そのときは、自分たちのバックアップに間違いないことを確かめてもらう）
 *   4. 始める（親機が決めた場所へ戻して確かめ、いつもの起動へ進む。待つのは StorageSetupStep）
 * パスフレーズは送ったら空にする（確かめと始めるで、2 回入れてもらう）。この口は、この端末（親機）からだけ使える。
 */
import { useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { StorageInitial } from '../../api/storage'
import type { BackupArchive, StorageRestoreListResponse, StorageRestoreStartResponse, VerifyResult } from '../../api/types'
import {
  archiveKindBadges, authenticityText, inspectBackupBlocker, joinBackupPath, startFromBackupBlocker, startSelectable,
  takeSecret, verifyHeadline,
} from '../../api/backup'
import { Badge, ErrorBox, Notice, TextField, fieldError, formatBytes, formatDateTime } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { StoragePlaceFields } from './StoragePlacePicker'
import type { StoragePlace } from './StoragePlacePicker'

interface Props {
  place: StoragePlace
  initial: StorageInitial | undefined
  initialLoading: boolean
  /** 親機が受け付けた（このあと、いつもの起動へ進む） */
  onStarted: (res: StorageRestoreStartResponse) => void
}

export function StorageRestoreStep({ place, initial, initialLoading, onStarted }: Props) {
  const confirm = useConfirmPopup()
  // 送るパスフレーズ（送ったら空にする。要求の状態には入れない）
  const secret = useRef('')
  const [dir, setDir] = useState('')
  const [listed, setListed] = useState<StorageRestoreListResponse | null>(null)
  const [selected, setSelected] = useState('')
  const [inspectPass, setInspectPass] = useState('')
  const [startPass, setStartPass] = useState('')
  const [inspected, setInspected] = useState<{ key: string; result: VerifyResult } | null>(null)
  const [accept, setAccept] = useState(false)

  const placeRes = place.result
  const placePath = placeRes?.check.path || place.path
  const archive: BackupArchive | null = listed?.items.find((a) => a.name === selected) ?? null
  const backupPath = archive && listed ? joinBackupPath(listed.dir, archive.name) : ''
  // 確かめたあとで場所・バックアップを変えたら、前の確かめの結果は使わない
  const key = `${placePath}\n${backupPath}`
  const result = inspected && inspected.key === key ? inspected.result : null

  // フォルダを読む・確かめる・戻すのは、外付けの媒体では時間がかかるため、時間切れを長くする（api/client.ts）
  const list = useMutation({
    mutationFn: (d: string) =>
      api.post<StorageRestoreListResponse>('/api/storage/restore/list', { dir: d }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (res) => {
      setListed(res)
      setSelected('')
      setInspected(null)
      setAccept(false)
    },
  })
  // この端末（親機）の画面に Windows の「フォルダーの選択」を出して、バックアップを保管したフォルダを選ぶ
  const pickDir = useMutation({
    mutationFn: () => api.post<{ path: string; canceled: boolean; timed_out: boolean }>(
      '/api/storage/pick-folder', { purpose: 'backup', start: dir.trim() }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (res) => {
      if (res.canceled || !res.path) return
      setDir(res.path)
      list.mutate(res.path)
    },
  })
  const inspect = useMutation({
    mutationFn: (v: { path: string; backup: string; key: string }) =>
      api.post<VerifyResult>('/api/storage/restore/inspect', {
        path: v.path, backup: v.backup, passphrase: takeSecret(secret),
      }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (res, v) => {
      setInspected({ key: v.key, result: res })
      setAccept(false)
    },
  })
  const start = useMutation({
    mutationFn: (v: { path: string; backup: string; accept: boolean }) =>
      api.post<StorageRestoreStartResponse>('/api/storage/restore', {
        path: v.path, backup: v.backup, passphrase: takeSecret(secret), accept_unverified: v.accept,
      }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (res) => onStarted(res),
  })

  const choose = (name: string) => {
    setSelected(name)
    setAccept(false)
    setInspectPass('')
    setStartPass('')
    inspect.reset()
    start.reset()
  }

  const busy = inspect.isPending || start.isPending
  const encrypted = Boolean(archive?.encrypted || result?.encrypted)
  const inspectBlock = inspectBackupBlocker({ place: placeRes, archive, passphrase: inspectPass })
  const startBlock = startFromBackupBlocker({
    place: placeRes, archive, inspected: result, acceptUnverified: accept, passphrase: startPass,
  })

  const runInspect = () => {
    secret.current = inspectPass
    setInspectPass('')
    inspect.mutate({ path: placePath, backup: backupPath, key })
  }
  const runStart = async () => {
    const ok = await confirm({
      title: 'このバックアップから復旧しますか？',
      message: (
        <>
          <p>
            <span className="mono">{placePath}</span> に、バックアップ「<span className="mono">{archive?.name}</span>」の中身を戻して始めます。
          </p>
          <p className="mb-0">戻して確かめ終えるまで、数分かかることがあります。</p>
        </>
      ),
      confirmLabel: 'このバックアップから復旧する', variant: 'save',
    })
    if (!ok) return
    secret.current = startPass
    setStartPass('')
    start.mutate({ path: placePath, backup: backupPath, accept })
  }

  return (
    <div>
      <Notice tone="info">
        <ul className="mb-0">
          <li>この端末（親機）からだけ操作できます。</li>
          <li>業務データの場所は、この PC の内蔵ドライブの、新しいフォルダか空のフォルダにしてください。</li>
          <li>バックアップは、外付けの媒体（USB メモリ・外付けの SSD・HDD など）から読めます。先につないでおいてください。</li>
        </ul>
      </Notice>

      <h3>1. 業務データの場所を決める</h3>
      <StoragePlaceFields
        place={place} initial={initial} loading={initialLoading} radioName="restore-place"
        customLabel="ほかの場所を入力する"
        customHint="新しいフォルダか、空のフォルダを入力してください（前に使っていた業務データのフォルダは選べません）。"
      />
      {placeRes?.existing.found && (
        <Notice tone="warn" title="このフォルダには、前に使っていた業務データがあります">
          <p className="mb-0">
            バックアップから始めるときは、新しいフォルダか、空のフォルダを選んでください（前のデータと混ぜないため）。
            {placeRes.existing.message ? ` ${placeRes.existing.message}` : ''}
          </p>
        </Notice>
      )}

      <h3>2. バックアップを選ぶ</h3>
      <TextField
        label="バックアップを保管したフォルダ" value={dir} onChange={setDir}
        placeholder="例）E:\バックアップ"
        hint="外付けの媒体をつないで、バックアップを保管したフォルダ（世代の置き場 gyomu-store があるフォルダか、backup- で始まる .zip・.zip.enc を入れたフォルダ）を入力するか、「フォルダを選ぶ」で選んでください。"
        error={fieldError(list.error, 'dir')}
      />
      <div className="btn-row">
        {initial?.folder_picker?.available && (
          <button type="button" className="btn" disabled={pickDir.isPending || list.isPending || busy} onClick={() => pickDir.mutate()}>
            {pickDir.isPending ? 'この端末の画面で選んでいます…' : 'フォルダを選ぶ'}
          </button>
        )}
        <button type="button" className="btn" disabled={!dir.trim() || list.isPending || busy} onClick={() => list.mutate(dir.trim())}>
          {list.isPending ? '探しています…' : 'バックアップを探す'}
        </button>
      </div>
      <ErrorBox error={pickDir.error} />
      <ErrorBox error={list.error} />
      {listed && (listed.items.length === 0 ? (
        <Notice tone="warn">
          <p className="mb-0"><span className="mono">{listed.dir}</span> に、バックアップ（世代・.zip・.zip.enc）が見つかりません。</p>
        </Notice>
      ) : (
        <fieldset className="storage-choices">
          <legend>バックアップ（新しい順）</legend>
          {listed.items.map((a) => {
            const sel = startSelectable(a)
            return (
              <label key={a.name} className="storage-choice" style={sel.ok ? undefined : { cursor: 'not-allowed', opacity: 0.75 }}>
                <input
                  type="radio" name="restore-archive"
                  disabled={!sel.ok || busy}
                  checked={selected === a.name}
                  onChange={() => choose(a.name)}
                />
                <span>
                  <strong>{formatDateTime(a.created_at)}</strong>{' '}
                  {a.note || (a.encrypted ? '（暗号化しているため、種類は読めません）' : '—')}
                  {archiveKindBadges(a).map((k) => <span key={k}>{' '}<Badge tone="gray">{k}</Badge></span>)}{' '}
                  {a.encrypted ? <Badge tone="blue">暗号化あり</Badge> : <Badge tone="gray">暗号化なし</Badge>}
                  <span className="text-sm text-weak storage-choice-note">
                    <span className="mono">{a.name}</span>・{formatBytes(a.size_bytes)}
                  </span>
                  {!sel.ok && <span className="text-sm storage-choice-note" style={{ color: 'var(--danger)' }}>{sel.reason}</span>}
                </span>
              </label>
            )
          })}
        </fieldset>
      ))}

      <h3>3. バックアップを確かめる</h3>
      {archive?.encrypted && (
        <TextField
          label="パスフレーズ" required type="password" autoComplete="off"
          value={inspectPass} onChange={setInspectPass}
          hint="バックアップを作ったときに決めたパスフレーズです（元の PC の「バックアップの暗号化」で決めたもの）。送ったら、この欄は空にします。"
        />
      )}
      <div className="btn-row">
        <button type="button" className="btn" disabled={Boolean(inspectBlock) || busy} onClick={runInspect}>
          {inspect.isPending ? '確かめています…' : 'このバックアップを確かめる'}
        </button>
        {inspectBlock && <span className="text-sm text-weak">{inspectBlock}</span>}
      </div>
      {inspect.isPending && <p className="text-sm text-weak">大きいバックアップは、確かめるのに数分かかることがあります。</p>}
      <ErrorBox error={inspect.error} />
      {result && <InspectResult result={result} accept={accept} onAccept={setAccept} />}

      <h3>4. このバックアップから復旧する</h3>
      {encrypted && result?.ok && (
        <TextField
          label="パスフレーズ（始めるときに、もう一度）" required type="password" autoComplete="off"
          value={startPass} onChange={setStartPass}
          hint="安全のため、確かめたあとはパスフレーズを画面に残していません。もう一度入れてください。送ったら、この欄は空にします。"
        />
      )}
      <ErrorBox error={start.error} />
      <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 20 }}>
        <button type="button" className="btn btn-save" disabled={Boolean(startBlock) || busy} onClick={() => { void runStart() }}>
          {start.isPending ? '戻しています…' : 'このバックアップから復旧する →'}
        </button>
      </div>
      {startBlock && <p className="text-sm text-weak" style={{ textAlign: 'right' }}>{startBlock}</p>}
    </div>
  )
}

/** 確かめた結果（見出し・真正性・作成日時・版・件数・作った場所。真正性を確かめられないときの確認）。 */
function InspectResult({ result, accept, onAccept }: {
  result: VerifyResult
  accept: boolean
  onAccept: (v: boolean) => void
}) {
  const head = verifyHeadline(result, { fmt: formatDateTime, setup: true })
  const au = authenticityText(result.authenticity, { ok: result.ok })
  const m = result.manifest
  return (
    <>
      <Notice tone={head.tone} title={head.title}>
        {head.lines.length > 0 ? <ul>{head.lines.map((l, i) => <li key={i}>{l}</li>)}</ul> : null}
      </Notice>
      <table className="kv">
        <tbody>
          <tr>
            <th>真正性</th>
            <td>
              <Badge tone={au.tone}>{au.label}</Badge>
              {result.authenticity_message && <div className="text-sm">{result.authenticity_message}</div>}
            </td>
          </tr>
          <tr><th>作成日時</th><td>{formatDateTime(m.created_at)}</td></tr>
          <tr><th>作成したバージョン</th><td>{m.app_version || '—'}</td></tr>
          <tr><th>添付ファイル</th><td>{m.attachment_count} 件</td></tr>
          <tr><th>共有資料（すべての版）</th><td>{m.shared_document_count ?? 0} 件</td></tr>
          {result.other_place && <tr><th>作った場所</th><td>別の PC・別の業務データの場所で作ったものです。</td></tr>}
        </tbody>
      </table>
      {result.ok && result.authenticity === 'unverifiable' && (
        <Notice tone="warn" title="この PC では、真正性を確かめられません">
          <p>
            この PC には、元の PC の鍵が無いためです（暗号化していないバックアップは、ふつうこうなります）。
            中身が書庫の記録と一致することは確かめました。
          </p>
          <div className="checkbox-row mb-0">
            <input
              type="checkbox" id="start-accept-unverified"
              checked={accept} onChange={(e) => onAccept(e.target.checked)}
            />
            <label htmlFor="start-accept-unverified" style={{ fontWeight: 400, marginBottom: 0 }}>
              自分たちが作って保管したバックアップに間違いないことを確かめました
            </label>
          </div>
        </Notice>
      )}
    </>
  )
}
