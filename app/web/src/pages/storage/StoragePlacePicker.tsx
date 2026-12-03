/**
 * 業務データの場所を選んで確かめる部品（はじめての起動の「新しく始める」と「バックアップから始める」で使う）。
 *
 * 勧める場所・ほかの内蔵ドライブの候補か、入力した場所を選び、「この場所を確かめる」で親機に確かめてもらう（確かめだけでは何も残さない）。
 * 選んだ場所と確かめた結果は、はじめ方を切り替えても残す（useStoragePlace を呼ぶ側が持つ）。
 */
import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { StorageCheckResponse, StorageInitial } from '../../api/storage'
import { humanBytes } from '../../api/storage'
import { ErrorBox, Loading, TextField } from '../../components/ui'
import { StorageCheckList } from './StorageCheckList'

const CUSTOM = '__custom__'

/** 選んだ場所と、その場所を確かめた結果（確かめたあとで場所を変えたら、前の結果は使わない）。 */
export function useStoragePlace(initial: StorageInitial | undefined) {
  const [choice, setChoice] = useState<string | null>(null)
  const [custom, setCustom] = useState('')
  const [checked, setChecked] = useState<{ path: string; res: StorageCheckResponse } | null>(null)

  const selected = choice ?? initial?.default_path ?? ''
  const path = selected === CUSTOM ? custom.trim() : selected
  const result = checked && checked.path === path ? checked.res : null

  const check = useMutation({
    mutationFn: (p: string) => api.post<StorageCheckResponse>('/api/storage/check', { path: p }),
    onSuccess: (res, p) => setChecked({ path: p, res }),
  })
  return { selected, setChoice, custom, setCustom, path, result, check }
}

export type StoragePlace = ReturnType<typeof useStoragePlace>

export function StoragePlaceFields({ place, initial, loading, radioName, customLabel, customHint, onChecked }: {
  place: StoragePlace
  initial: StorageInitial | undefined
  loading: boolean
  /** ラジオボタンの名前（ほかの選ぶところと混ざらないように） */
  radioName: string
  customLabel: string
  customHint: string
  /** 確かめたとき（前の業務データを引き継ぐかの既定を決めるなど） */
  onChecked?: (res: StorageCheckResponse) => void
}) {
  const candidates = initial?.candidates ?? []
  return (
    <>
      {loading ? <Loading /> : (
        <fieldset className="storage-choices">
          <legend>保存場所</legend>
          {candidates.map((c) => (
            <label key={c.path} className="storage-choice">
              <input type="radio" name={radioName} checked={place.selected === c.path} onChange={() => place.setChoice(c.path)} />
              <span>
                <span className="mono">{c.path}</span>
                {c.default && <> <span className="badge badge-green">おすすめ</span></>}
                <span className="text-sm text-weak storage-choice-note">
                  {c.drive} ドライブ{c.file_system ? `（${c.file_system}）` : ''}・空き {humanBytes(c.free_bytes)}
                </span>
              </span>
            </label>
          ))}
          <label className="storage-choice">
            <input type="radio" name={radioName} checked={place.selected === CUSTOM} onChange={() => place.setChoice(CUSTOM)} />
            <span>{customLabel}</span>
          </label>
          {place.selected === CUSTOM && (
            <TextField
              label="保存場所（フォルダ）" value={place.custom} onChange={place.setCustom}
              placeholder="例）D:\業務データ"
              hint={customHint}
            />
          )}
        </fieldset>
      )}
      <div className="btn-row">
        <button
          type="button" className="btn"
          disabled={!place.path || place.check.isPending}
          onClick={() => place.check.mutate(place.path, { onSuccess: (res) => onChecked?.(res) })}
        >
          {place.check.isPending ? '確かめています…' : 'この場所を確かめる'}
        </button>
      </div>
      <ErrorBox error={place.check.error} />
      {place.result && <StorageCheckList result={place.result.check} />}
    </>
  )
}
