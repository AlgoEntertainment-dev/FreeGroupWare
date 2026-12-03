/**
 * ファイルの使用量と、置き場と記録の照らし合わせの型と、表示のための小さな関数。
 *
 * - 添付ファイル・共有資料・社内メールの添付を置いている容量を出す（容量の上限は無い）
 * - 容量は 10 進（1 GB = 10^9 バイト）で表す（サーバーの storagequota.HumanBytes と同じ形）
 */

/** GET /api/file-storage の応答。 */
export interface FileStorageUsage {
  used_bytes: number
  file_count: number
  /** local（業務データの場所のディスク） */
  store_kind: string
  can_reconcile: boolean
}

/** 照らし合わせで見つかった、合わないファイル。 */
export interface ReconcileItem {
  category: string
  month: string
  file_id: string
  recorded_size: number
  actual_size: number
  owner_kind?: string
  owner_id?: number
}

/** POST /api/file-storage/reconcile の応答（報告だけ。何も消さない・直さない）。 */
export interface ReconcileReport {
  checked_at: string
  store_kind: string
  records: number
  objects: number
  missing: ReconcileItem[] | null
  orphans: ReconcileItem[] | null
  size_mismatch: ReconcileItem[] | null
  missing_count: number
  orphan_count: number
  size_mismatch_count: number
}

/** バイト数を 10 進の単位（1 KB = 1,000 バイト）で表す。 */
export function humanBytes(n: number): string {
  const units: Array<[number, string]> = [[1e12, 'TB'], [1e9, 'GB'], [1e6, 'MB'], [1e3, 'KB']]
  for (const [size, name] of units) {
    if (n >= size) {
      const v = n / size
      if (Number.isInteger(v) || v >= 100) return `${Math.round(v)} ${name}`
      return `${Math.round(v * 10) / 10} ${name}`
    }
  }
  return `${Math.max(0, Math.trunc(n))} バイト`
}

/** ファイルの置き場の名前。 */
export function storeKindLabel(kind: string): string {
  if (kind === 'local') return 'この PC の業務データの場所'
  return kind || '—'
}

/** 照らし合わせの結果の見出し。 */
export function reconcileSummary(r: ReconcileReport): { ok: boolean; text: string } {
  const bad = r.missing_count + r.orphan_count + r.size_mismatch_count
  const head = `記録 ${r.records.toLocaleString('ja-JP')} 件・置き場 ${r.objects.toLocaleString('ja-JP')} 件を照らし合わせました。`
  if (bad === 0) return { ok: true, text: `${head}合わないものはありません。` }
  return {
    ok: false,
    text: `${head}置き場に無いファイル ${r.missing_count} 件・記録の無いファイル ${r.orphan_count} 件・大きさが記録と違うファイル ${r.size_mismatch_count} 件があります（自動では消しません・直しません）。`,
  }
}

/** ファイルの種類の名前。 */
export function categoryLabel(c: string): string {
  if (c === 'attachments') return '添付ファイル'
  if (c === 'shared-documents') return '共有資料'
  if (c === 'mail-attachments') return '社内メールの添付'
  return c
}
