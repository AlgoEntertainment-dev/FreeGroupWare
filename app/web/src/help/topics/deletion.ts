/** ヘルプ「削除の決まり」（ごみ箱・取消・完全削除・会社のデータの全消去）の項目。 */
import type { AccessNeed } from '../../components/navMenu'
import type { HelpTopic } from '../helpTypes'

/** 何かを削除できる人（ごみ箱を見る権限か、削除の権限のどれか）。 */
const CAN_DELETE: AccessNeed[] = [
  { permission: 'trash.item:read' },
  { permission: 'sales.customer:delete', module: 'customer' },
  { permission: 'core.employee:delete', module: 'employee' },
  { permission: 'core.department:delete' },
  { permission: 'project.project:delete', module: 'project' },
  { permission: 'process.task:update', module: 'process' },
  { permission: 'documents.file:delete', module: 'documents' },
  { permission: 'links.link:manage', module: 'links' },
  { permission: 'equipment.item:manage', module: 'equipment' },
  { permission: 'vehicle.vehicle:manage', module: 'vehicle' },
  { permission: 'claim.claim:delete', module: 'claim' },
  { permission: 'board.post:create', module: 'board' },
  { permission: 'expense.claim:create', module: 'expense' },
  { permission: 'room.master:manage', module: 'room' },
  { permission: 'schedule.event:create', module: 'schedule' },
]

/** 確定・連携した伝票・記録を扱う人。 */
const FINALIZED: AccessNeed[] = [
  { permission: 'sales.invoice:read', module: 'invoice' },
  { permission: 'sales.quote:read', module: 'quote' },
  { permission: 'sales.order:read', module: 'order' },
  { permission: 'expense.claim:read', module: 'expense' },
  { permission: 'inventory.item:read', module: 'inventory' },
  { permission: 'attendance.month:close', module: 'attendance' },
]

export const DELETION_TOPICS: HelpTopic[] = [
  {
    id: 'work-trash-delete', section: 'work', title: '通常の削除と完全削除',
    keywords: ['削除', 'ごみ箱', '消す', '間違えて消した', '完全削除', '理由', '元に戻す'],
    purpose: '削除したものは、まず「ごみ箱」に入り、決めた日数（はじめは 30 日）のあいだ戻せます。完全に消すのは、専用の権限の人だけです。',
    need: CAN_DELETE,
    steps: [
      { text: '記録の画面や一覧で「削除」を押します。削除できるかと、影響するもの（関連データの種類・件数）が出ます。' },
      { text: '必要なら「削除の理由」を入れて、「ごみ箱に入れる」を押します。一覧と検索から見えなくなります。' },
      { text: '間違えたときは、出てきた画面の「元に戻す」を押します。あとからは、ごみ箱から戻せます。' },
      { text: 'ごみ箱の中のものは、戻せる期間を過ぎると、毎日の片付けで完全に消えます（ほかのデータが使っているものは、理由を出して残します）。' },
      {
        text: '期間の前に完全に消すときは、「完全削除」の権限の人が、「管理」→「ごみ箱」で、会社名とパスワードを入れて行います。',
        link: { to: '/settings/trash', label: 'ごみ箱を開く', need: { permission: 'trash.item:read' }, otherwise: '（管理者に依頼してください）' },
      },
      {
        text: '「承認の設定」で「ごみ箱からの完全削除」を有効にしている会社では、ボタンが「完全削除の承認を申請する」に変わります。理由を書いて申請し、承認が下りてから消えます。',
        link: { to: '/help/work-trash-purge-approval', label: '完全削除に承認をつける' },
      },
    ],
    effects: [
      { text: '一緒に消える子の記録（案件の工程など）は、一緒にごみ箱へ入り、戻すと一緒に戻ります。' },
      { text: '操作履歴・承認の記録・請求書の発行の記録などは、完全に削除しても消えません。' },
    ],
    cannot: [
      { text: '確定・発行した伝票や、締めた勤怠などは削除できません。代わりの手続きが出ます。', link: { to: '/help/work-trash-finalized', label: '削除できない理由と代わりの手続き' } },
    ],
    next: [
      { text: 'ごみ箱から戻す手順です。', link: { to: '/help/work-trash-restore', label: 'ごみ箱から戻す' } },
    ],
    notes: [
      { text: 'バックアップの中には、削除する前のデータが残ります。', link: { to: '/help/install-backup-retention', label: 'バックアップに削除前のデータが残る期間' } },
    ],
  },
  {
    id: 'work-trash-finalized', section: 'work', title: '確定済みの伝票を削除できない理由（代わりの手続き）',
    keywords: ['削除できない', '確定', '発行済み', '取消', '取り消す', '訂正', '赤伝', '逆の記録', '締め'],
    purpose: '番号・金額・在庫・原価・請求・承認の整合を守るため、確定・連携した記録は削除せず、取消・無効化・逆の処理で扱います。',
    need: FINALIZED,
    steps: [
      { text: '削除できない記録で「削除」を押すと、理由と「代わりの手続き」が出ます。手続きの名前を押すと、その画面へ移ります。' },
      { text: '請求書（発行済み）: 「請求書を取り消す」で取り消し、正しい内容で作り直します。取消は承認が要ることがあります。' },
      { text: '見積（確定）: 内容を直すときは「改訂版を作る」、受注にならなかったときは「失注にする」を使います。' },
      { text: '受注・納品・入金: それぞれ「取り消す」で取り消します。納品済みの受注は、先に納品を取り消します。' },
      { text: '経費（精算済み）: 精算の権限の人が「精算を取り消す」を行います。' },
      { text: '在庫の出し入れ・棚卸の調整: 取り消すと、逆の記録を足して在庫を戻します（元の記録は残ります）。' },
      { text: '勤怠（締めた月）: 締めを解除してから、修正の申請・直接修正で直し、締め直します。' },
    ],
    next: [
      { text: 'ふつうの記録の削除とごみ箱の決まりです。', link: { to: '/help/work-trash-delete', label: '通常の削除と完全削除' } },
    ],
    notes: [
      { text: '取り消した伝票も、番号の使用の記録として残ります（伝票番号は使い回しません）。' },
    ],
  },
  {
    id: 'work-trash-restore', section: 'work', title: 'ごみ箱から戻す',
    keywords: ['ごみ箱', '戻す', '復元', '元に戻す', '間違えて削除', '戻せる期間'],
    purpose: '削除したもの（ごみ箱の中のもの）を、元の場所に戻します。戻せる期間を過ぎても、完全に消えるまでは戻せます。',
    need: CAN_DELETE,
    steps: [
      { text: '削除した直後なら、削除の画面に出た「元に戻す」を押します。' },
      {
        text: 'あとから戻すときは、上のメニューの「管理」→「ごみ箱」を開きます。',
        link: { to: '/settings/trash', label: 'ごみ箱を開く', need: { permission: 'trash.item:read' }, otherwise: '（ごみ箱は管理者が開きます。戻したいものを管理者に伝えてください）' },
      },
      { text: '「種類」「削除した日」「言葉で探す」で絞り込み、戻したいものの「元に戻す」を押します。' },
      { text: '戻すと、元の一覧と検索に出るようになります。' },
    ],
    cannot: [
      { text: '親の記録（お客様・案件など）がごみ箱にあるときは、先に親を戻します。' },
      { text: '同じコード・番号が、ほかの記録で使われているときは戻せません。ほかの記録のコードを直してから戻します。' },
      { text: '予定は、戻すと部屋・車の予約が重なるときは戻せません。' },
    ],
    next: [
      { text: '削除とごみ箱の決まりです。', link: { to: '/help/work-trash-delete', label: '通常の削除と完全削除' } },
    ],
    notes: [
      { text: '戻せる期間（1〜365 日）は、管理者が「ごみ箱」の画面の下で変えられます。変えたことは操作履歴に残ります。' },
    ],
  },
  {
    id: 'install-company-erase', section: 'install', title: '使うのをやめるときの全データの削除',
    keywords: ['全消去', '全データの削除', '使うのをやめる', 'データを消す', '廃棄'],
    purpose: 'このアプリを使うのをやめるときに、親機の業務データ（データベース・添付・共有資料・社内メール・検索の索引・一時ファイル）を消します。元に戻せません。',
    need: [{ permission: 'company.data:erase' }, { permission: 'core.role:update' }],
    steps: [
      {
        text: '全消去の権限（強い操作）は、管理者にも初期ではありません。「設定」→「役割と権限」で、行う人だけに付けます（付けたことは操作履歴に残ります）。',
        link: { to: '/settings/roles', label: '役割と権限を開く', need: { permission: 'core.role:read' } },
      },
      {
        text: '「管理」→「会社のデータの全消去」を開き、再認証・会社名の入力・保存先の確かめ・バックアップ・消すものの一覧・確認の順に進めます。',
        link: { to: '/settings/erase', label: '会社のデータの全消去を開く', need: { permission: 'company.data:erase' } },
      },
      { text: '「全消去を予約する」を押すと、親機はほかの操作をすべて断ります（まだ消していないので、取りやめられます）。' },
      { text: '親機のアプリを起動し直します（通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」）。起動のとき、データベースを開く前に消します。途中で止まっても、次の起動で続きから消します。' },
      { text: '消し終えると、親機のブラウザに、はじめての起動の画面が出て、結果（消したもの・残したもの・バックアップの場所）を出します。' },
    ],
    effects: [
      { text: '消すのは、業務データの場所の中の、この製品が作ったものだけです。ほかのファイル・フォルダ・ほかの製品のデータには触りません。' },
      { text: 'バックアップの世代は消しません（場所を出します）。要らなくなったら、保存先のファイルを手作業で消します。' },
    ],
    next: [
      { text: 'バックアップに残るデータについてです。', link: { to: '/help/install-backup-retention', label: 'バックアップに削除前のデータが残る期間' } },
    ],
  },
  {
    id: 'work-trash-purge-approval', section: 'work', title: '完全削除に承認をつける',
    keywords: ['完全削除', '承認', '申請', '承認待ち', '差し戻し', '却下', 'ごみ箱', '消す前に確かめる'],
    purpose: '「完全削除」は元に戻せません。会社の決まりで、消す前にもう 1 人の承認を通すようにできます。',
    need: [{ permission: 'trash.item:purge' }, { permission: 'approval.route:read' }],
    steps: [
      {
        text: '「設定」→「承認設定」で、「ごみ箱からの完全削除」を「承認する」にします（はじめは「承認は要りません」です）。',
        link: { to: '/settings/approval', label: '承認の設定を開く', need: { permission: 'approval.route:read' }, otherwise: '（管理者に依頼してください）' },
      },
      { text: '同じ画面で、誰が承認するか（承認ルート）を決めます。ルートが無いと申請できません。' },
      { text: '有効にすると、「管理」→「ごみ箱」の完全削除のボタンが「完全削除の承認を申請する」に変わります。' },
      { text: '選んで、会社名・パスワード・「完全に削除する理由」を入れて申請します。理由は、承認する方が読みます。' },
      {
        text: '承認する方は「承認」の画面で内容を見て、承認・差し戻し・却下をします。',
        link: { to: '/approvals', label: '承認を開く', need: { permission: 'approval.request:read' } },
      },
      { text: '承認が下りると、そのまま完全削除が始まります。ごみ箱の一覧では「承認待ち」と出ているあいだは、まだ消えていません。' },
    ],
    effects: [
      { text: '差し戻し・却下・取り下げでは消えません。ごみ箱に入ったまま残ります。' },
      { text: '申請中のものは、ごみ箱の一覧で選べなくなります（同じものを 2 回申請しないため）。' },
      { text: '「戻せる期限」を過ぎたものの毎日の片付けは、承認の対象になりません。決まった日数で消える動きは変わりません。' },
    ],
    cannot: [
      { text: '「完全削除」の権限が無い方は、申請もできません。管理者に依頼してください。' },
    ],
    next: [
      { text: '削除とごみ箱の決まりです。', link: { to: '/help/work-trash-delete', label: '通常の削除と完全削除' } },
    ],
    notes: [
      { text: '承認が下りたあとは元に戻せません。バックアップの世代の中には残ります。', link: { to: '/help/install-backup-retention', label: 'バックアップに削除前のデータが残る期間' } },
    ],
  },
  {
    id: 'install-backup-retention', section: 'install', title: 'バックアップに削除前のデータが残る期間',
    keywords: ['バックアップ', '世代', '保持', '完全削除', '復元', '削除したデータが戻る'],
    purpose: '完全に削除したデータも、消す前に作ったバックアップの世代の中には残ります。いつまで残るか・どう扱うかを説明します。',
    need: [{ permission: 'backup.archive:read' }, { permission: 'trash.item:purge' }],
    steps: [
      { text: 'バックアップは、決めた世代の数だけ残ります。新しい世代ができると、古い世代から順に消えます（復元の前の退避は残ります）。' },
      { text: 'そのため、完全に削除したデータも、消す前の世代がすべて入れ替わるまでは、バックアップの中に残ります。' },
      { text: 'その世代から復元すると、消したデータも戻ります。復元の前に、戻る日時の内容を確かめてください。' },
      {
        text: 'すぐに残さないようにしたいときは、「保存・バックアップ設定」で保存先を確かめ、消す前の世代のファイルを手作業で消します（外付けの媒体に写したものも）。',
        link: { to: '/settings/backup', label: '保存・バックアップ設定を開く', need: { permission: 'backup.archive:read' } },
      },
    ],
    next: [
      { text: '削除とごみ箱の決まりです。', link: { to: '/help/work-trash-delete', label: '通常の削除と完全削除' } },
    ],
    notes: [
      { text: '法令で保存が要る記録（帳簿・請求など）は、消す前にバックアップを会社の外に保管してください。' },
    ],
  },
]
