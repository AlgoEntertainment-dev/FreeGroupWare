/** ウイルス検査（受け取るファイルの共通の口）の状態の型と、表示のための小さな関数。 */

export interface FileScanScanner {
  name: string
  /** defender・command・unavailable（試験では test） */
  kind: string
  /** 検査器が見つかって、検査を頼める状態か（実際に検査できるかは probe で分かる） */
  ready: boolean
  /** 使えない理由（管理者向け） */
  detail?: string
  engine_version?: string
  signature_version?: string
  signature_updated?: string
}

export interface FileScanProbe {
  ok: boolean
  checked_at: string
  duration_ms: number
  verdict?: string
  message?: string
}

export interface FileScanPolicy {
  allowed_ext: string[]
  /** 設定の許可リストにあっても受け付けない拡張子（危険な形式・中身を確かめられない形式） */
  ignored_ext: string[]
  allowed_text: string
  max_bytes: number
}

export interface FileScanRow {
  id: number
  file_id: string
  channel: string
  channel_label: string
  file_name: string
  ext: string
  format: string
  size_bytes: number
  sha256: string
  verdict: string
  verdict_label: string
  scanner: string
  engine_version: string
  signature_version: string
  threats: string
  reason: string
  scanned_at: string
  duration_ms: number
  actor_login_id: string
  actor_name: string
  target_type: string | null
  target_id: number | null
}

export interface FileScanStatus {
  scanner: FileScanScanner
  probe: FileScanProbe | null
  timeout_seconds: number
  /** 検査できないときの扱い（いつも reject＝受け付けない） */
  when_unavailable: string
  attachment: FileScanPolicy
  documents: FileScanPolicy
  summary: { since: string; counts: Record<string, number>; last_scanned_at: string }
  recent: FileScanRow[]
}

export interface ScannerHealth {
  tone: 'green' | 'orange' | 'red'
  label: string
  description: string
}

/** 検査器の状態の見出し。検査器が見つからない・試しの検査に失敗したときは「受け付けていない」と伝える。 */
export function scannerHealth(st: Pick<FileScanStatus, 'scanner' | 'probe'>): ScannerHealth {
  if (!st.scanner.ready) {
    return {
      tone: 'red', label: '使えません',
      description: 'ウイルスの検査器を使えないため、添付ファイル・共有資料を受け付けていません（検査を省いて受け付けることはしません）。',
    }
  }
  if (!st.probe) {
    return { tone: 'orange', label: 'まだ確かめていません', description: '「いま確かめる」で、検査器が実際に検査できるかを確かめてください。' }
  }
  if (!st.probe.ok) {
    return {
      tone: 'red', label: '検査できません',
      description: '害の無い小さなファイルで試した検査に失敗しました。直るまで、添付ファイル・共有資料を受け付けません。',
    }
  }
  return {
    tone: 'green', label: '使えます',
    description: '受け取ったファイルは、隔離の場所で形式を確かめ、この検査器で検査してから保存しています。',
  }
}

/** 判定の色（安全は緑、ウイルスを検出は赤、ほかの受け付けなかったものは橙）。 */
export function verdictTone(verdict: string): 'green' | 'orange' | 'red' {
  if (verdict === 'clean') return 'green'
  if (verdict === 'infected') return 'red'
  return 'orange'
}

/** 検査できなかった件数（検査器を使えない・時間切れ・検査の失敗）。 */
export function unscannableCount(counts: Record<string, number>): number {
  return (counts.unavailable ?? 0) + (counts.timeout ?? 0) + (counts.error ?? 0)
}
