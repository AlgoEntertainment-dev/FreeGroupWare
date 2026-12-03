/** サーバーの応答に対応する型。 */

export interface Branding {
  display_name: string
  short_name: string
  tagline: string
  copyright: string
  support_url: string
  theme_color: string
  version: string
}

export interface CurrentUser {
  id: number
  login_id: string
  display_name: string
  employee_id: number | null
  department_id: number | null
  roles: string[]
  is_admin: boolean
  /** パスワードの変更を求められている間 true（パスワードの変更の画面だけを出す。サーバーもほかの操作を断る） */
  must_change_password?: boolean
}

export interface Bootstrap {
  setup_completed: boolean
  /** はじめての起動で、業務データの保存場所がまだ決まっていない（親機はまだデータベースを開いていない） */
  storage_required?: boolean
  authenticated: boolean
  branding: Pick<Branding, 'display_name' | 'short_name' | 'theme_color' | 'tagline'>
  version: string
  user?: CurrentUser
  permissions?: Record<string, string>
  enabled_modules?: string[]
  unread_notifications?: number
  pending_approvals?: number
  /** 未読の社内メールの数（社内メールを使っていて、見る権限がある人だけ。お知らせの数とは別） */
  unread_mail?: number
  /** 会社のデータの全消去を予約している（ほかの操作は親機が断る） */
  erase_scheduled?: boolean
  /** バックアップから戻す準備をしている（登録・変更を止めている。親機のアプリを起動し直すと戻す） */
  restore_pending?: RestorePendingInfo
  /** 全消去のあとの、はじめての起動の画面に出す結果 */
  erase_result?: import('./erase').EraseResult
  /** 権限・会社で使う機能の印（API の応答の X-Gyomu-Access と比べ、変わったら読み直す） */
  access_stamp?: string
  /** 上のメニューの大分類の並び（本人が並べ替えた順。空なら決まった順） */
  nav_order?: string[]
  /** 親機の時刻（ミリ秒まで。画面はパソコンの時計とのずれを求め、「今日」を親機の時計で決める。api/clock.ts） */
  server_time?: string
  /** 親機の時計での、日本時間の今日（YYYY-MM-DD） */
  server_today?: string
  /** 記録と表示に使う時間帯（日本時間に固定） */
  time_zone?: string
}

/** 手続きごとの「承認が要るか・使える承認ルートがあるか」（申請の画面の近くの「承認する人が未設定です」に使う）。 */
export interface ApprovalReadinessItem {
  code: string
  name: string
  required: boolean
  has_route: boolean
  /** 承認が必要なのに、使える承認ルートが無い（このままでは申請すると断られる） */
  needs_route: boolean
}

export interface ApprovalReadiness {
  items: ApprovalReadinessItem[]
  /** 承認設定の画面で承認ルートを作れる（承認設定へのリンクを出す） */
  can_configure: boolean
}

export interface ListResponse<T> {
  items: T[]
  total: number
  page?: number
  per_page?: number
}

export interface Department {
  id: number
  code: string
  name: string
  parent_id: number | null
  sort_order: number
  version: number
  employee_count: number
}

export interface Employee {
  id: number
  employee_no: string
  last_name: string
  first_name: string
  last_name_kana: string
  first_name_kana: string
  department_id: number | null
  department_name?: string
  position: string
  phone: string
  mobile: string
  email: string
  hired_on: string
  retired_on: string
  employment_type: string
  status: string
  version: number
  /** 管理者限定項目。権限が無い場合はそもそも返らない。 */
  birth_date?: string
  emergency_contact_name?: string
  emergency_contact_relation?: string
  emergency_contact_phone?: string
  note?: string
}

export interface User {
  id: number
  login_id: string
  display_name: string
  employee_id: number | null
  employee_name?: string
  is_active: boolean
  last_login_at: string
  roles: string[]
  version: number
  is_locked: boolean
  /** 使える機能の決め方（role = 役割の設定を引き継ぐ / individual = この人だけ個別に設定する） */
  access_mode?: 'role' | 'individual'
}

export interface Role {
  id: number
  code: string
  name: string
  description: string
  is_system: boolean
  permissions: Record<string, string>
  user_count: number
  version: number
}

export interface PermissionDef {
  key: string
  description: string
}

export interface Company {
  id: number
  name: string
  name_kana: string
  postal_code: string
  address1: string
  address2: string
  phone: string
  fax: string
  email: string
  representative: string
  invoice_registration_number: string
  fiscal_year_start_month: number
  closing_day: number
  timezone: string
  tax_rounding: string
  /** 請求書に載せる振込先（自由記入）。 */
  bank_account?: string
  version: number
}

export interface Module {
  id: string
  name: string
  description: string
  phase: number
  is_core: boolean
  enabled: boolean
  is_obsolete: boolean
  depends_on: string[]
  required_by: string[]
  /** 使う機能の選択では止められない機能 */
  always_on?: boolean
}

export interface AuditLog {
  id: number
  occurred_at: string
  actor_user_id: number | null
  actor_login_id: string
  action: string
  action_label: string
  target_type: string
  target_id: number | null
  summary: string
  detail_json: string
  ip: string
  request_id: string
}

export interface Notification {
  id: number
  kind: string
  severity: 'info' | 'warn' | 'critical'
  title: string
  body: string
  link_path: string
  source_module: string
  source_type: string
  source_id: number | null
  created_at: string
  read_at: string
  is_read: boolean
}

export interface ApprovalStep {
  step_no: number
  name: string
  status: string
  required_approvals: number
  approvals_done: number
  activated_at: string
  completed_at: string
  assignee_names: string[]
}

export interface ApprovalAction {
  id: number
  step_no: number
  action: string
  action_label: string
  actor_name: string
  on_behalf_name: string
  comment: string
  acted_at: string
}

export interface ApprovalRequest {
  id: number
  target_type: string
  target_type_name: string
  target_id: number
  route_id: number | null
  title: string
  amount: number
  status: string
  status_label: string
  current_step_no: number
  requester_user_id: number
  requester_name: string
  requester_dept_id: number | null
  requested_at: string
  decided_at: string
  previous_approved_at: string
  revision: number
  version: number
  steps: ApprovalStep[]
  actions: ApprovalAction[]
  /** 「自分の承認待ち」で、代理として届いているものの本来の承認者の名前 */
  delegated_from?: string[]
  /** 詳細を見ている人ができること（申請の詳細の API だけが返す） */
  viewer?: { can_act: boolean; on_behalf_of: string[] }
}

export interface ApprovalTarget {
  code: string
  module_id: string
  module_name: string
  name: string
  description: string
  enabled: boolean
  /** 承認ルートの数（止めているルートを含む） */
  route_count: number
  /** 使っている（止めていない）承認ルートの数 */
  active_route_count: number
  /** 承認が必要な設定なのに、使える承認ルートが無い（このままでは申請できない。承認を勝手に不要にはしない） */
  needs_route: boolean
  /** 関係する機能を使っているか */
  module_enabled: boolean
  version: number
}

export interface ApprovalRouteStep {
  id: number
  route_id: number
  step_no: number
  name: string
  approver_kind: 'user' | 'role' | 'department' | 'manager'
  approver_user_id: number | null
  approver_role_id: number | null
  approver_department_id: number | null
  required_approvals: number
  allow_self_approve: boolean
}

export interface ApprovalRoute {
  id: number
  target_type: string
  name: string
  priority: number
  condition_json: string
  is_active: boolean
  version: number
  steps: ApprovalRouteStep[]
}

export interface NetworkInterface {
  name: string
  ip: string
  cidr: string
  url: string
}

export interface NetworkInfo {
  expose: 'localhost' | 'lan'
  port: number
  restrict_to_local_subnet: boolean
  local_url: string
  lan_urls: NetworkInterface[]
  /** 社内 LAN の待ち受けが、いま HTTPS か（暗号化しているときの URL・注意書きの出し分けに使う）。 */
  lan_https?: boolean
  firewall_configured: boolean
  firewall_rule_name: string
  manual_firewall_command: string
  is_elevated: boolean
  platform: string
  warnings: string[]

  // ---- 社外・別拠点から VPN 経由で使う----
  /** 画面で保存した公開範囲（空はまだ保存していない。起動のときに使う） */
  expose_saved?: '' | 'localhost' | 'lan'
  /** 動いている公開範囲をどこで決めたか（環境変数 ＞ 画面 ＞ config.yaml ＞ 既定） */
  expose_source?: 'default' | 'config' | 'admin' | 'env'
  /** 公開を止めたため、いまは親機自身からの接続だけを受け付けている */
  lan_off_now?: boolean
  /** 保存した公開範囲を使うには、親機のアプリを起動し直す */
  restart_required?: boolean
  /** この画面を開いている端末の接続元と、その種類 */
  client_ip?: string
  client_kind?: '' | 'loopback' | 'local' | 'vpn' | 'any'
  allowed_ranges?: NetworkRange[]
  vpn_sources?: NetworkSource[]
  vpn_sources_rev?: number
  allowed_hosts?: NetworkHost[]
  allowed_hosts_rev?: number
  /** 登録しなくても使える親機の名前 */
  machine_names?: string[]
  /** 親機そのものが VPN（Tailscale など）に入っているときの、VPN の中から開くアドレス */
  vpn_urls?: NetworkInterface[]
  recent_rejections?: NetworkRejection[]
  firewall_remote_ips?: string
  /** 規則にいま入っている受け付ける接続元（Windows から読めたとき。読めなければ、アプリが最後に設定した値） */
  firewall_remote_applied?: string
  firewall_remote_read?: boolean
  firewall_needs_update?: boolean
  manual_firewall_remove_command?: string
  limits?: { max_sources: number; min_ipv4_bits: number; min_ipv6_bits: number; max_hosts: number; max_label: number }
}

/** いま受け付けている範囲の 1 行 */
export interface NetworkRange {
  cidr: string
  kind: 'loopback' | 'local' | 'vpn' | 'any'
  label: string
}

/** 管理者が許可した VPN の接続元の範囲 */
export interface NetworkSource {
  cidr: string
  label: string
  /** 社内 LAN の範囲と重なる（重なる部分は、登録しなくても受け付けている） */
  overlaps_lan?: boolean
}

/** 使ってよい名前（VPN の名前など） */
export interface NetworkHost {
  name: string
  label: string
}

/** 最近断った接続（親機のアプリを起動し直すと消える） */
export interface NetworkRejection {
  ip: string
  reason: string
  host?: string
  path: string
  count: number
  first_at: string
  last_at: string
}

/** Windows ファイアウォールの規則を作った・直した・消した結果 */
export interface FirewallResult {
  applied: boolean
  updated?: boolean
  removed?: boolean
  rule_name: string
  remote_ips?: string
  manual_command: string
  message: string
}

export interface AutostartInfo {
  enabled: boolean
  method: string
  name: string
  supported: boolean
}

/* ------------------------------------------------------------ バックアップ */

/**
 * 真正性。verified: この PC の署名・記録と一致／passphrase: パスフレーズの暗号で守られている／
 * unverifiable: 確かめられない（別の PC・前の版で作った。中身の SHA-256 は書庫の記録と一致）／tampered: 書き換えられている
 */
export type BackupAuthenticity = 'verified' | 'passphrase' | 'unverifiable' | 'tampered'

/** 一覧の状態（ok: 記録と一致を確かめた／unchecked: まだ確かめていない／broken: 壊れている・書き換えられている）。 */
export type BackupState = 'ok' | 'unchecked' | 'broken'

/** ドライブの種類（fixed 内蔵・removable 取り外せる・remote ネットワーク・cdrom・ramdisk・unknown）。 */
export type BackupDriveKind = 'fixed' | 'removable' | 'remote' | 'cdrom' | 'ramdisk' | 'unknown'

/** 試しの復元の結果の要点。 */
export interface BackupTestRestoreSummary {
  at: string
  ok: boolean
  message: string
}

export interface BackupArchive {
  name: string
  created_at: string
  size_bytes: number
  encrypted: boolean
  note: string
  readable: boolean
  schema_version: number
  /** 復元の前にとった退避（世代の削除では消さない） */
  pre_restore: boolean
  sha256?: string
  /** この PC の記録（作った・確かめた）があること */
  recorded: boolean
  state: BackupState
  /** 状態の理由（壊れているときの理由など） */
  state_message?: string
  checked_at?: string
  /** 最後に確かめた真正性（まだなら無い） */
  authenticity?: BackupAuthenticity
  /** 最後の試しの復元（無ければ、まだ試していない） */
  test_restore?: BackupTestRestoreSummary
  /** 記録と一致し、試しの復元で戻せることを確かめてあること（画面の「復元できます」系の文は、これが true のときだけ） */
  restorable: boolean
  /** データベースだけのバックアップ */
  database_only: boolean
  /** 作ったときの注意（古い世代を消せなかったなど） */
  warnings?: string[]
  /** 形式（store: 世代の置き場の世代・archive: 1 つのファイルにまとめた前の形式） */
  format?: 'store' | 'archive'
  /** 世代の種類（auto・manual・pre_restore・update） */
  kind?: string
  /** 世代を作ったときに保存先に増えた大きさ（変わっていないファイルは前の世代と共有する。size_bytes は戻すと出てくる大きさ） */
  stored_bytes?: number
  /** 世代を残す決まりで残している理由（daily・weekly・monthly・pre_restore・restorable・manual。無ければ次の片付けで消える） */
  kept_for?: string[]
}

/** バックアップの保存先の状態（書き込めるかどうか）。 */
export interface BackupHealth {
  ok: boolean
  dir: string
  kind?: string
  problem: string
  remedy: string
  checked_at: string
}

/** ある場所があるドライブ（ボリューム）。 */
export interface BackupVolumeInfo {
  path: string
  /** ボリュームの根（例 E:\） */
  root: string
  label: string
  /** ボリュームのシリアル（媒体を見分ける目安） */
  serial: string
  file_system: string
  kind: BackupDriveKind
  /** USB などで外付けした（取り外せる）媒体 */
  external: boolean
  /** 載っている物理ディスクの番号（取れないときは無い） */
  disks?: number[]
  problem?: string
}

/** バックアップの保存先と業務データの位置の関係。 */
export interface BackupPlacement {
  data: BackupVolumeInfo
  backup: BackupVolumeInfo
  /** 同じ物理ディスクにある（パソコンの故障・ランサムウェアで一緒に失われる） */
  same_disk: boolean
  /** 判断の根拠（disk 物理ディスクの番号・volume 同じボリューム・drive 同じドライブの文字・unknown 分からない） */
  how: 'disk' | 'volume' | 'drive' | 'unknown'
  warning?: string
}

/** バックアップの暗号化の状態（パスフレーズそのものは返らない）。 */
export interface BackupProtection {
  /** 自動のバックアップ（と、復元の前の退避）を暗号化するか */
  encrypt: boolean
  /** encrypt をどこで決めたか（screen 画面・config 設定ファイル） */
  source: 'screen' | 'config'
  has_passphrase: boolean
  /** false なら、保存したパスフレーズをこの PC では開けない（別の PC から移した・Windows を入れ直した） */
  passphrase_readable: boolean
  passphrase_set_at?: string
  key_id?: string
  /** 決めどおりに作れる（暗号化しない・パスフレーズが使える） */
  ready: boolean
  problem?: string
  remedy?: string
}

/** 最後にバックアップを作った結果（自動・手動）。 */
export interface BackupRunRecord {
  at: string
  kind: 'auto' | 'manual'
  ok: boolean
  name?: string
  error_kind?: string
  problem?: string
  remedy?: string
  warnings?: string[]
  /** 作った直後の試しの復元の結果（しなかったときは無い） */
  test_restore_ok?: boolean
  test_restore_message?: string
}

/** 最後の復元の結果（起動のときに置いた結果）。 */
export interface BackupRestoreResult {
  at: string
  archive: string
  sha256?: string
  ok: boolean
  /** 確かめに通らなかった・起動できなかったため、復元の前のデータに戻したこと */
  rolled_back: boolean
  message: string
  problems?: string[]
  steps?: string[]
  safety_backup?: string
  aside_suffix?: string
  source_data_dir?: string
  other_place: boolean
  start_from_backup?: boolean
  database_only?: boolean
  authenticity?: BackupAuthenticity
  counts?: Record<string, number>
  /** 置いたあとに記録と比べて一致したもの（件数・ファイルの数。確かめに通ったときだけ） */
  compared?: {
    tables: number
    rows: number
    attachments: number
    shared_documents: number
    mail_attachments: number
    replaced: string[]
  }
  /** 復元の案内の手順のどこで通らなかったか（restore: 置く・compare: 比べる・start_check: 起動の確かめ） */
  failed_step?: 'restore' | 'compare' | 'start_check'
  /** 戻したデータで、ふつうに起動できることを確かめた */
  start_confirmed?: boolean
}

/** バックアップから戻す準備をしているあいだの、登録・変更の止め（画面の上の案内）。 */
export interface RestorePendingInfo {
  archive: string
  since: string
  by?: string
}

/** 準備した復元（次の起動で置く）。 */
export interface BackupPendingRestore {
  archive: string
  sha256?: string
  prepared_at?: string
  authenticity?: BackupAuthenticity
  safety_backup?: string
  source_data_dir?: string
  format_version?: number
  schema_version?: number
  /** データベースだけを戻す（添付ファイル・共有資料はいまのまま） */
  database_only?: boolean
  replace_attachments: boolean
  replace_shared: boolean
  counts?: Record<string, number>
  attachment_count: number
  shared_document_count: number
  start_from_backup?: boolean
}

/** 1 つの媒体（ボリューム）へ最後に書いた記録。 */
export interface BackupMediumUse {
  serial: string
  label: string
  kind: string
  external: boolean
  /** 書いたときに、業務データと同じ物理ディスクだった */
  same_disk: boolean
  last_at: string
  last_name: string
  last_dir: string
  writes: number
}

/** ホームと「保存・バックアップ設定」に出すバックアップの注意。 */
export interface BackupWarning {
  kind: string
  tone: 'warn' | 'danger'
  title: string
  message: string
  remedy?: string
}

/** 復旧の合言葉が台の外に保管されているか（**合言葉そのものは入らない**） */
export interface BackupEscrow {
  encrypted: boolean
  /** 台の外に保管する必要があるか（＝暗号化しているか） */
  required: boolean
  exported: boolean
  at?: string
  by?: string
  where?: string
  passphrase_set_at?: string
  /** このままでは、台を丸ごと失ったときに戻せない */
  at_risk: boolean
  state: 'not_required' | 'missing' | 'stale' | 'unreadable' | 'ok'
  label: string
  message?: string
  remedy?: string
}

/** 取り出した合言葉（**この応答の 1 か所だけが、合言葉そのものを持つ**。画面に控えを残さない） */
export interface BackupSecretExport {
  ok: boolean
  passphrase: string
  note: string
  record: {
    kind: string
    at: string
    by: string
    reason?: string
    where?: string
  }
  escrow: BackupEscrow
}

export interface BackupListResponse {
  items: BackupArchive[]
  total: number
  backup_dir: string
  health?: BackupHealth
  restore_pending: boolean
  pending_restore: BackupPendingRestore | null
  keep_generations: number
  auto_enabled: boolean
  auto_time: string
  placement: BackupPlacement
  protection: BackupProtection
  /** 復旧の合言葉が台の外にあるか */
  escrow?: BackupEscrow
  last_run: BackupRunRecord | null
  last_restore: BackupRestoreResult | null
  last_offline: BackupMediumUse | null
  media: BackupMediumUse[]
  warnings: BackupWarning[]
  /** パスフレーズの最短の文字数 */
  min_passphrase_length: number
  /** 形式（store: 世代の置き場・archive: 前の形式） */
  store_format?: 'store' | 'archive'
  /** 世代を残す決まり */
  retention?: BackupRetention
}

/** 世代を残す決まり（毎日・毎週・毎月にいくつ残すか）。 */
export interface BackupRetentionPolicy {
  daily: number
  weekly: number
  monthly: number
}

/** 世代を残す決まりと、決めた場所（screen 画面・config 設定ファイル・default 既定）。 */
export interface BackupRetention {
  policy: BackupRetentionPolicy
  source: 'screen' | 'config' | 'default'
}

/** 決まりを変える前の、要る容量の見積もり（POST /api/backups/retention/preview）。 */
export interface BackupCapacityPrediction {
  policy: BackupRetentionPolicy
  current: BackupRetentionPolicy
  /** 1 日に入れ替わる割合をどう決めたか（observed: いまの世代から・assumed: 世代が少ないため 1%/日と置いた） */
  change_source: 'observed' | 'assumed'
  params: { change_per_day: number; file_bytes: number; database_bytes: number }
  /** 毎日作り続けたときの、置き場がいちばん大きいときの大きさ・世代の数・いちばん古い世代の古さ（日） */
  steady_bytes: number
  steady_generations: number
  oldest_days: number
  current_policy_bytes: number
  at: { day: number; bytes: number; generations: number }[]
  stored_bytes: number
  /** この決まりにすると、次の片付けで消える世代と、空く見込み */
  would_delete: string[]
  reclaim_bytes: number
  /** 保存先の空き（分からなければ -1）と、いちばん大きいときまでに、いまより要る大きさ */
  free_bytes: number
  need_more_bytes: number
  fits: boolean
  /** 比べるため: 前の形式（毎回すべてを 1 つのファイルにする）なら要った大きさ */
  legacy_bytes: number
  notes: string[]
}

/** 決まりを決めた結果（PUT /api/backups/retention）。 */
export interface BackupRetentionUpdated {
  ok: boolean
  retention: BackupRetention
  prediction: BackupCapacityPrediction
  message: string
}

/** バックアップの内容の記録（manifest.json の要点）。 */
export interface BackupManifest {
  format_version?: number
  created_at: string
  app_version: string
  schema_version: number
  database_bytes: number
  attachment_count: number
  attachment_bytes: number
  /** 共有資料のファイル（すべての版）。前の版で作ったバックアップには無い */
  shared_document_count?: number
  shared_document_bytes?: number
  note: string
  database_only?: boolean
  counts?: Record<string, number>
  source_data_dir?: string
}

/** 中身を確かめた結果（POST /api/backups/{name}/verify・POST /api/storage/restore/inspect）。 */
export interface VerifyResult {
  ok: boolean
  manifest: BackupManifest
  /** 見つかった問題（無ければ空か null） */
  problems: string[] | null
  schema_too_new: boolean
  name: string
  sha256: string
  size_bytes: number
  encrypted: boolean
  authenticity: BackupAuthenticity
  authenticity_message: string
  key_id?: string
  /** 別の PC・別の業務データの場所で作ったこと */
  other_place: boolean
  /** この PC で最後に試しの復元をした結果（無ければ無い） */
  test_restore?: BackupTestRestoreSummary
  /** 試しの復元で戻せることを確かめてあること（画面の「復元できます」系の文は、これが true のときだけ） */
  restorable: boolean
  message: string
  entry_bytes: number
}

/** 試しの復元の結果（POST /api/backups/{name}/test-restore）。 */
export interface BackupTestRestoreResult {
  name: string
  at: string
  ok: boolean
  message: string
  sha256: string
  authenticity: BackupAuthenticity
  /** 書庫の DB の版と、このアプリの版まで移した結果の版 */
  schema_version: number
  migrated_to: number
  counts?: Record<string, number>
  attachments: number
  shared_documents: number
  database_only?: boolean
  steps: string[] | null
  problems?: string[] | null
}

/** 別の媒体へ写した結果（POST /api/backups/{name}/copy）。 */
export interface BackupCopyResult {
  name: string
  dir: string
  sha256: string
  size_bytes: number
  volume: BackupVolumeInfo
  same_disk: boolean
  warning?: string
  message: string
}

/** 暗号化の決めを変えた結果（PUT /api/backups/protection）。 */
export interface BackupProtectionUpdated {
  ok: boolean
  protection: BackupProtection
  message: string
}

/** はじめての起動の「バックアップから始める」で、フォルダのバックアップを並べた結果（記録とは照らさない）。 */
export interface StorageRestoreListResponse {
  items: BackupArchive[]
  dir: string
}

/** はじめての起動の「バックアップから始める」を受け付けた結果（このあと親機がいつもの起動へ進む）。 */
export interface StorageRestoreStartResponse {
  ok: boolean
  root: string
  reconnected: boolean
  restored: boolean
  restarting: boolean
  authenticity: BackupAuthenticity
  message: string
}

export interface Dashboard {
  unread_notifications: number
  pending_approvals: number
  my_open_requests: number
  recent_notifications: Notification[]
  approval_queue: ApprovalRequest[]
  /** 自分の対応の「未読の社内メール」（社内メールを使っていて、見る権限がある人だけ） */
  unread_mail?: number
  backup_count?: number
  last_backup_at?: string
  restore_pending?: boolean
  backup_health?: BackupHealth
  /** バックアップの注意（暗号化の決め・同じディスク・最後の実行・復元の結果・別の媒体へ取った日。バックアップを見られる人だけ） */
  backup_warnings?: BackupWarning[]
  lan_exposed?: boolean
  /** 販売の「次にやること」の件数（見られる権限・使っている機能の分だけ返る）。 */
  sales?: SalesSummary
  /** 勤怠・休暇の要点（見られる権限・使っている機能の分だけ返る）。 */
  people?: PeopleSummary
  /** 案件・在庫・経費・備品・クレーム・期限の要点（見られる権限・使っている機能の分だけ返る）。 */
  operations?: import('./ops').OperationsSummary
}

export interface PeopleSummary {
  attendance?: boolean
  attendance_unlinked?: boolean
  team_total?: number
  team_working?: number
  team_warnings?: number
  team_incomplete_days?: number
  /** 勤怠の時間外などを計算しているか（未対応の労働時間制なら false。確認が必要な人の数は出せない） */
  team_calc_supported?: boolean
  leave?: boolean
  leave_remaining_milli?: number
  leave_pending_milli?: number
  leave_next_expiry_on?: string
  leave_next_expiry_milli?: number
  leave_proposals?: number
  leave_mandatory_alerts?: number
  board_unread?: number
  board_latest?: { id: number; title: string; read: boolean; published_at: string; pinned: boolean; status: string }[]
  schedule_today?: { id: number; title: string; time_text: string; room_name: string; masked: boolean }[]
}

export interface SalesSummary {
  quotes_draft?: number
  quotes_pending?: number
  quotes_to_order?: number
  orders_open?: number
  deliveries_uninvoiced?: number
  invoices_draft?: number
  invoices_unpaid?: number
  unpaid_amount?: number
  invoices_overdue?: number
}
