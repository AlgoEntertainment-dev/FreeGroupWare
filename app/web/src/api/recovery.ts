/**
 * 新しい PC への復旧の結果。
 *
 *   GET  /api/recovery   最後に戻したあとに行ったこと（作り直した・この PC のままにした・片付けた・バックアップに入らないもの）
 */
import { api } from './client'

export interface RecoveryItem {
  key: string
  label: string
  detail: string
}

export interface RecoveryReport {
  at: string
  archive: string
  /** 新しい PC（元の PC の封を開けない）へ戻した */
  new_pc: boolean
  how: string
  reissued: RecoveryItem[]
  kept: RecoveryItem[]
  cleared: RecoveryItem[]
  not_in_backup: RecoveryItem[]
}

export interface RecoveryView {
  report: RecoveryReport | null
}

export const recoveryApi = {
  status: () => api.get<RecoveryView>('/api/recovery'),
}

/** 「新しい PC への復旧」の欄を出すか（戻したあとの記録があるときだけ）。 */
export function showRecoveryCard(v: Pick<RecoveryView, 'report'> | undefined): boolean {
  return Boolean(v?.report)
}
