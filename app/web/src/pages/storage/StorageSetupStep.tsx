/**
 * はじめての起動の「業務データの保存場所」と「バックアップから始める」。
 *
 * 親機のアプリは、保存場所が決まるまでデータベースを開かず、この端末（localhost）からだけこの画面を受け付ける。
 * いちばん上で、はじめ方を選ぶ（2 つ）。
 *   - 新しく使い始める（前の業務データのフォルダを選べば引き継げる）
 *       1. 勧める場所（%ProgramData%\<会社>\<製品>\data）か、ほかの内蔵ドライブ、または入力した場所を選ぶ
 *       2. 「この場所を確かめる」で、置けない場所（OneDrive・ネットワーク・共有フォルダ・USB など・一時フォルダ・システムのフォルダ）・
 *          ファイルシステム・空き容量・書き込みを親機が確かめる（確かめだけでは何も残さない）
 *       3. 「この場所に決める」。前に使っていた業務データのフォルダなら、「引き継ぐ」を選んだときだけ引き継ぐ（混ぜない）
 *   - バックアップから復旧する（元の PC が壊れた・新しい PC へ移す。StorageRestoreStep）
 * 決めたら、親機がいつもの起動を続ける。つながり直すまで待ってから次へ進む。バックアップから始めたときは、
 * ログインの前にすること（元の PC の管理者でログイン・暗号化のパスフレーズ）を読んでもらってから、ログインの画面へ進む。
 */
import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { StartChoice, StartMode, StorageChooseResponse, StorageInitial } from '../../api/storage'
import { canChooseStorage, startChoices, waitForRestart } from '../../api/storage'
import { fetchSetupCompleted } from '../../api/backup'
import { useSession } from '../../app/SessionContext'
import { ErrorBox, Loading, Notice } from '../../components/ui'
import { EraseResultCard } from './EraseResultCard'
import { StoragePlaceFields, useStoragePlace } from './StoragePlacePicker'
import { StorageRestoreStep } from './StorageRestoreStep'

interface Props {
  /** 決めて、親機がいつもの起動を終えたら呼ぶ（reconnected は、前の業務データを引き継いだ・バックアップから始めたとき true） */
  onDone: (reconnected: boolean) => void | Promise<void>
}

interface Waiting {
  message: string
  reconnected: boolean
  /** バックアップから始めた（戻して確かめ終えるまで、数分かかることがある） */
  restored: boolean
}

export function StorageSetupStep({ onDone }: Props) {
  const session = useSession()
  const initial = useQuery({
    queryKey: ['storage-initial'],
    queryFn: () => api.get<StorageInitial>('/api/storage/initial'),
    staleTime: Infinity,
  })
  // 選んだ場所と確かめた結果は、はじめ方を切り替えても残す
  const place = useStoragePlace(initial.data)
  const [mode, setMode] = useState<StartMode>('new')
  const [useExisting, setUseExisting] = useState(false)
  const [waiting, setWaiting] = useState<Waiting | null>(null)
  const [timedOut, setTimedOut] = useState(false)
  // バックアップから始めて、親機の準備が終わったときの結果（ready: 戻せた・failed: はじめの設定が入っていない）
  const [restoreEnd, setRestoreEnd] = useState<'ready' | 'failed' | null>(null)

  const result = place.result

  const wait = async (w: Waiting) => {
    setWaiting(w)
    setTimedOut(false)
    setRestoreEnd(null)
    if (!(await waitForRestart(w.restored ? { timeoutMs: LONG_TIMEOUT_MS } : {}))) {
      setTimedOut(true)
      return
    }
    if (w.restored) {
      // 戻せたなら、元の PC のはじめの設定が入っている（入っていなければ、戻せていない）
      setRestoreEnd((await fetchSetupCompleted()) ? 'ready' : 'failed')
      return
    }
    await onDone(w.reconnected)
  }

  const choose = useMutation({
    mutationFn: () => api.post<StorageChooseResponse>('/api/storage/initial', {
      path: result?.check.path ?? place.path,
      use_existing: useExisting,
    }),
    onSuccess: (res) => { void wait({ message: res.message, reconnected: res.reconnected, restored: false }) },
  })

  if (waiting) {
    return (
      <div>
        <h2>{waiting.restored ? 'バックアップから戻しています' : '業務データの保存場所を準備しています'}</h2>
        <Notice tone="info"><p className="mb-0">{waiting.message}</p></Notice>
        {restoreEnd === 'ready' ? (
          <>
            <Notice tone="ok" title="バックアップから戻しました">
              <p className="mb-0">次の画面で、ログインしてください。</p>
            </Notice>
            <AfterRestoreGuide />
            <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 20 }}>
              <button type="button" className="btn btn-save" onClick={() => { void onDone(true) }}>
                ログインの画面へ →
              </button>
            </div>
          </>
        ) : restoreEnd === 'failed' ? (
          <Notice tone="danger" title="バックアップから戻せませんでした">
            <p>
              業務データの場所は決まり、親機は起動しましたが、バックアップの中身が入っていません（はじめの設定がまだの状態です）。
              親機のパソコンに出たお知らせの窓と、記録（%ProgramData%\Gyomu\logs の gyomu.log）で、理由を確かめてください。
            </p>
            <p className="mb-0">
              <button type="button" className="btn" onClick={() => { void onDone(false) }}>
                このまま新しく設定を続ける
              </button>
            </p>
          </Notice>
        ) : timedOut ? (
          <Notice tone="warn" title="親機の準備が終わりません">
            <p>親機のパソコンに、止まった理由のお知らせの窓が出ていないか確かめてください（記録は %ProgramData%\Gyomu\logs の gyomu.log にあります）。</p>
            <p className="mb-0">
              <button type="button" className="btn" onClick={() => { void wait(waiting) }}>
                もう一度待つ
              </button>
            </p>
          </Notice>
        ) : (
          <>
            <Loading
              label={waiting.restored
                ? '親機が戻して確かめ終えるのを待っています（数分かかることがあります）…'
                : '親機が準備を終えるのを待っています…'}
            />
            {waiting.restored && <AfterRestoreGuide />}
          </>
        )}
      </div>
    )
  }

  const canChoose = canChooseStorage(result, useExisting)

  return (
    <div>
      {/* 会社のデータの全消去のあとの、はじめての起動: 結果を先に出す */}
      {session.eraseResult && <EraseResultCard result={session.eraseResult} onDismissed={() => session.refresh()} />}
      <h2>業務データの保存場所を決めてください</h2>
      <p className="text-sm text-weak">
        データベース・添付ファイル・共有資料・バックアップを置く場所です。
        プログラム{initial.data?.program_dir ? <>（<span className="mono">{initial.data.program_dir}</span>）</> : null}とは別の場所に置くため、
        アプリを入れ直したり新しい版にしたりしても、業務データはそのまま残ります。あとから「設定」の「保存・バックアップ設定」で移せます。
      </p>
      <StartChoiceList choices={startChoices()} mode={mode} onChange={setMode} />
      <ErrorBox error={initial.error} />

      {mode === 'restore' ? (
        <StorageRestoreStep
          place={place} initial={initial.data} initialLoading={initial.isLoading}
          onStarted={(res) => { void wait({ message: res.message, reconnected: true, restored: true }) }}
        />
      ) : (
        <>
          <Notice tone="info">
            <p className="mb-0">
              この PC の内蔵ドライブを選んでください。OneDrive・ネットワークドライブ・共有フォルダ・USB メモリなどの取り外せるドライブ・
              一時フォルダ・Windows のフォルダには置けません（データベースが壊れたり、消えたりするおそれがあるため）。
            </p>
          </Notice>
          <StoragePlaceFields
            place={place} initial={initial.data} loading={initial.isLoading} radioName="storage-place"
            customLabel="ほかの場所を入力する（前に使っていた業務データのフォルダも、ここで選べます）"
            customHint="新しいフォルダか、空のフォルダを入力してください。Windows を入れ直したときなどは、前に使っていた業務データのフォルダ（data-location.json があるフォルダ）を入力すると、引き継いで使えます。"
            onChecked={(res) => setUseExisting(res.existing.usable)}
          />
          {result && result.existing.found && (result.existing.usable ? (
            <Notice tone="info" title="前に使っていた業務データがあります">
              <p>{result.existing.message}</p>
              <div className="checkbox-row">
                <input
                  type="checkbox" id="storage-use-existing"
                  checked={useExisting} onChange={(e) => setUseExisting(e.target.checked)}
                />
                <label htmlFor="storage-use-existing" style={{ fontWeight: 400, marginBottom: 0 }}>
                  このデータを引き継いで使う（中身はそのまま使います。引き継がないときは、別の空のフォルダを選んでください）
                </label>
              </div>
            </Notice>
          ) : (
            <Notice tone="warn" title="このフォルダの業務データは使えません">
              <p className="mb-0">{result.existing.message}</p>
            </Notice>
          ))}
          <ErrorBox error={choose.error} />
          <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 20 }}>
            <button type="button" className="btn btn-save" disabled={!canChoose || choose.isPending} onClick={() => choose.mutate()}>
              {choose.isPending ? '決めています…' : useExisting ? 'このデータを引き継いで次へ →' : 'この場所に決めて次へ →'}
            </button>
          </div>
          {!result && (
            <p className="text-sm text-weak" style={{ textAlign: 'right' }}>先に「この場所を確かめる」を押してください。</p>
          )}
        </>
      )}
    </div>
  )
}

/** バックアップから始めたあとにすること（ログインの前に読んでもらう）。 */
function AfterRestoreGuide() {
  return (
    <Notice tone="info" title="戻し終えたら">
      <ul>
        <li>元の PC の管理者のログイン ID とパスワードでログインしてください。</li>
        <li>
          この PC 用に作り直したもの（親機の識別子など）と、片付けたもの（ログインのセッションなど）は、ログインしたあと
          「保存・バックアップ設定」の「新しい PC への復旧」で確かめられます。
        </li>
        <li>バックアップの暗号化を使うときは、「保存・バックアップ設定」でパスフレーズを決め直してください。</li>
      </ul>
    </Notice>
  )
}

/** はじめ方の選び方（新しく使い始める・バックアップから復旧する）。 */
export function StartChoiceList({ choices, mode, onChange }: {
  choices: StartChoice[]
  mode: StartMode
  onChange: (mode: StartMode) => void
}) {
  return (
    <fieldset className="storage-choices">
      <legend>はじめ方</legend>
      {choices.map((c) => (
        <label key={c.mode} className="storage-choice">
          <input type="radio" name="storage-mode" checked={mode === c.mode} onChange={() => onChange(c.mode)} />
          <span>
            {c.label}
            <span className="text-sm text-weak storage-choice-note">{c.note}</span>
          </span>
        </label>
      ))}
    </fieldset>
  )
}
