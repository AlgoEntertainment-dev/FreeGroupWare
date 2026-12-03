/**
 * ヘルプ「全機能の操作方法」の、備品・車両・クレーム・期限通知の項目。
 * 項目の ID は work-equipment・work-vehicle・work-claim・work-deadline で始める（機能をまたぐ流れは flow-assets-…）。
 */
import type { HelpTopic } from '../helpTypes'
import { need } from '../helpTypes'

export const WORK_ASSET_TOPICS: HelpTopic[] = [
  {
    id: 'work-equipment', section: 'work', title: '備品の登録・貸し借り・点検',
    keywords: ['備品', '貸出', '借りる', '返す', '点検', '工具', '測定器', 'プロジェクター', '廃棄', '備品コード'],
    purpose: 'プロジェクター・工具・測定器などの備品を台帳に登録し、貸し借りと点検の記録を残します。',
    need: need('equipment', 'equipment.item:read'),
    steps: [
      {
        text: '「ものづくり・管理」→「備品」で、名前・備品コード・分類・置き場所で探せます。「状態で絞り込む」「自分が借りているものだけ」でも絞れます。',
        link: { to: '/equipment', label: '備品を開く' },
      },
      { text: '備品を管理する人は「＋ 備品を登録する」で「名前」などを入れます。「備品コード」を空にすると自動で付きます。', need: need('equipment', 'equipment.item:manage') },
      {
        text: '借りるときは備品の行（または詳細画面）の「借りる・貸す」を押し、「返す予定の日」「使う目的」（どちらも任意）を入れて「きょう借りたことを記録する」を押します。備品を管理する人はほかの人に貸すこともできます。',
        need: need('equipment', 'equipment.loan:create'),
      },
      { text: '返すときは「返す」を押し、「返した日」（きょうより先は選べません）を入れて「返したことを記録する」を押します。', need: need('equipment', 'equipment.loan:create') },
      {
        text: '備品を管理する人は「点検を記録する」で「点検した日」「結果」（問題なし／不具合あり）「次の点検の期限」を入れます。「不具合あり」にすると「修理・点検中」になり、借りられなくなります。',
        need: need('equipment', 'equipment.item:manage'),
      },
      {
        text: '詳細画面の「変更」で内容を直せます（確認のポップアップ）。状態を「廃棄済み」にすると、ふだんの一覧に出なくなり、貸出・点検・期限通知の対象から外れます。',
        need: need('equipment', 'equipment.item:manage'),
      },
      { text: '貸出中でない備品は「この備品を削除する」で削除できます（確認のポップアップ。貸出・点検の記録は残ります）。', need: need('equipment', 'equipment.item:manage') },
      { text: '一覧の「保存・印刷」で、いまの絞り込みのまま Excel・CSV に保存したり、期間を選んで貸出の記録を保存したり、印刷したりできます。' },
    ],
    fields: [
      { name: '名前', meaning: '備品の名前', example: 'プロジェクター' },
      { name: '備品コード', meaning: '空にすると自動で付く。同じコードは登録できない', example: 'LZ-01' },
      { name: '分類（任意）', meaning: '備品の種類', example: '電子機器・工具' },
      { name: '置き場所（任意）', meaning: '置いてある場所', example: '会議室の棚' },
      { name: '次の点検の期限（任意）', meaning: '過ぎそうになると期限通知でお知らせする日（既定 30 日前から。設定で変更可）' },
    ],
    effects: [
      { text: '点検を「不具合あり」にすると、次の点検の期限を過ぎていなくても借りられなくなります。', need: need('equipment', 'equipment.item:manage') },
      { text: '次の点検の期限が近づくと、期限通知の一覧にも出ます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
    fixes: [
      { text: '同じ備品コードでは登録できません（すでに使われています、と出ます）。別のコードにするか、空のまま自動で付けます。', need: need('equipment', 'equipment.item:manage') },
    ],
    cannot: [
      { text: '借りる・貸す／返す／点検の記録／変更／削除は、備品を管理する権限か貸し借りの権限が要ります（閲覧専用の人にはボタンが出ません）。' },
      { text: 'ほかの人が借りている備品は、備品を管理する人でないと「返す」を押せません。' },
    ],
    next: [
      { text: '点検・返却の期限は「期限通知」でもまとめて確かめられます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
  },
  {
    id: 'work-vehicle', section: 'work', title: '車両の登録・予約・運転の記録',
    keywords: ['車両', '社用車', '予約', '運転の記録', '走行距離', '車検', '保険', 'ナンバー', 'メーター'],
    purpose: '社用車を台帳に登録し、予定と同じ仕組みで予約し、運転した記録（走った距離）を残します。',
    need: need('vehicle', 'vehicle.vehicle:read'),
    steps: [
      {
        text: '「ものづくり・管理」→「車両」で、車ごとの車検・保険の期限、走行距離、これからの予約の件数を見ます。',
        link: { to: '/vehicles', label: '車両を開く' },
      },
      {
        text: '車両を管理する人は「＋ 車を登録する」で「車の名前」「ナンバー」「乗車定員」「車検・保険の期限」「いまの走行距離」を入れます。',
        need: need('vehicle', 'vehicle.vehicle:manage'),
      },
      {
        text: '予約は、車の詳細画面の「＋ 予約する」（車があらかじめ選ばれます）か、予定を入れるときの「車」の欄で行います。同じ車・同じ時間はほかの予約と重ねて登録できません。',
        need: need('vehicle', 'vehicle.use:create'),
      },
      {
        text: '運転したら詳細画面の「運転を記録する」を押し、「運転した日」「出発時のメーター（km）」「到着時のメーター（km）」「行き先・目的」を入れます。走った距離が車の走行距離に加わります。',
        need: need('vehicle', 'vehicle.use:create'),
      },
      { text: '自分の予約は開いて「変更」できます（確認のポップアップ）。ほかの人の予約は「見る」だけです。', need: need('vehicle', 'vehicle.use:create') },
      {
        text: '車を管理する人は詳細画面の「変更」で内容を直せます。「使う車」のチェックを外すと予約できなくなります（確認のポップアップの説明が変わります）。',
        need: need('vehicle', 'vehicle.vehicle:manage'),
      },
      {
        text: 'これからの予約が無い車は「この車を削除する」で削除できます（確認のポップアップ）。運転の記録は、車を管理する人が行の「削除」で消せます。',
        need: need('vehicle', 'vehicle.vehicle:manage'),
      },
      { text: '一覧・車ごとの運転の記録は「保存・印刷」で Excel・CSV に保存できます。' },
    ],
    fields: [
      { name: '車の名前', meaning: '社用車の名前', example: '営業車 1 号' },
      { name: 'ナンバー（任意）', meaning: '車のナンバー', example: '品川 500 あ 12-34' },
      { name: '車検の期限', meaning: '過ぎそうになると期限通知でお知らせする日（既定 60 日前から。設定で変更可）' },
      { name: 'いまの走行距離（km）', meaning: '運転の記録をつけると自動で進む数値' },
    ],
    effects: [
      { text: '車の予約は「予定」の画面にも「車：〇〇」つきで表示されます。', link: { to: '/schedule', label: '予定を開く' }, need: need('schedule', 'schedule.event:read') },
      { text: '車検・保険の期限が近づくと、期限通知の一覧にも出ます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
    cannot: [
      { text: '車を予約できるのは、予定を入れる権限がある人だけです。権限が無い人には「＋ 予約する」の代わりに理由が表示されます。' },
      { text: '運転の記録の削除・車の登録・変更・削除は、車両を管理する権限が要ります。' },
    ],
    next: [
      { text: '予約した予定は「予定」の画面でも確かめられます。', link: { to: '/schedule', label: '予定を開く' }, need: need('schedule', 'schedule.event:read') },
      { text: '車検・保険の期限は「期限通知」でもまとめて確かめられます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
  },
  {
    id: 'work-claim', section: 'work', title: 'クレームの受付・対応・解決',
    keywords: ['クレーム', '苦情', '不具合', '対応', '再発防止', '担当', 'お客様からの連絡'],
    purpose: 'お客様からの苦情・不具合の連絡を受け付け、対応の経過・原因・再発防止策まで記録します。',
    need: need('claim', 'claim.claim:read'),
    steps: [
      {
        text: '「ものづくり・管理」→「クレーム」を開きます。既定は対応が終わっていないものだけ表示します。番号・件名・お客様で探せ、「自分が担当のものだけ」でも絞れます。',
        link: { to: '/claims', label: 'クレームを開く' },
      },
      {
        text: '「＋ クレームを受け付ける」で「お客様」（台帳に無ければ名前を直接入力）「受け付けた日」「受け付けた方法」「重さ」「件名」「内容」を入れます。',
        link: { to: '/claims/new', label: 'クレームを受け付ける' }, need: need('claim', 'claim.claim:create'),
      },
      { text: '「担当する人」「対応期限（任意）」「関係する案件（任意）」を入れて「受け付ける」を押します。対応期限が近づくと担当者に知らせます。', need: need('claim', 'claim.claim:create') },
      { text: '対応したら詳細画面で「対応した日」「対応の種類」「対応した内容」を入れて「記録する」を押します。記録すると状態が「対応中」になります。', need: need('claim', 'claim.claim:update') },
      {
        text: '「直す・状態を変える」で内容や状態を直せます（確認のポップアップ）。「解決」「完了」にするには、対応内容（再発防止策）を書く必要があります。',
        need: need('claim', 'claim.claim:update'),
      },
      { text: '「完了」にすると、それ以上経過を記録できません（記録するには、いったん状態を「対応中」に戻します）。', need: need('claim', 'claim.claim:update') },
      { text: '対応をまだ始めていない（経過が無い）クレームは「このクレームを削除する」で削除できます（確認のポップアップ）。', need: need('claim', 'claim.claim:delete') },
      { text: '一覧の「保存・印刷」で、いまの絞り込みのまま CSV・Excel に保存できます。' },
    ],
    fields: [
      { name: 'お客様', meaning: '台帳から選ぶか、台帳に無ければ名前を直接入力', example: '架空工業株式会社' },
      { name: '受け付けた方法', meaning: '電話・メールなどの区分' },
      { name: '重さ', meaning: '軽い・普通・重大のどれか' },
      { name: '対応期限（任意）', meaning: '受け付けた日と同じか、それより後の日' },
    ],
    effects: [
      { text: '対応期限は期限通知の一覧にも出ます。解決にすると「解決した日」が記録されます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
    fixes: [
      { text: '対応期限は、受け付けた日より前の日にはできません（理由が表示されます）。' },
    ],
    cannot: [
      { text: '受け付ける・経過を記録する・直すボタンは、その権限が無い人（閲覧専用など）には出ません。' },
      { text: '削除は別の強い権限が要り、対応を始めた（経過がある）クレームは削除できません。', need: need('claim', 'claim.claim:delete') },
    ],
    next: [
      { text: '対応期限は「期限通知」でもまとめて確かめられます。', link: { to: '/deadlines', label: '期限通知を開く' }, need: need('deadline', 'deadline.item:read') },
    ],
  },
  {
    id: 'work-deadline', section: 'work', title: '期限通知の確認と知らせ方の設定',
    keywords: ['期限通知', '車検', '点検', '納期', '入金予定日', '対応期限', '延ばす', '完了にする', 'お知らせ'],
    purpose: '車検・点検・納期・入金予定日・クレームの対応期限など、近づいた期限をまとめて確かめ、完了・延期を記録します。',
    need: need('deadline', 'deadline.item:read'),
    steps: [
      {
        text: '「ものづくり・管理」→「期限通知」を開くと、車検・保険・備品の点検・受注の納期・入金予定日・クレームの対応期限・工程の終了予定のうち、あなたが見られるものが期限の近い順に並びます。',
        link: { to: '/deadlines', label: '期限通知を開く' },
      },
      { text: 'この画面では期限を作りません。備品・車両・クレームなどそれぞれの画面で日付を入れると、見回りで自動的にここへ集まります。' },
      { text: '担当の人・期限通知を管理する人は「完了にする」を押せます（確認のポップアップ）。「完了したもの」タブで完了済みを確かめられます。' },
      { text: '「延ばす」を押すと「この日まで延ばす」日を選べます（あすから 90 日後まで）。延ばすと「延期中」になり、その日にまた知らせます。' },
      { text: '完了・延期にしたものは「未対応に戻す」で戻せます（確認のポップアップ）。' },
      {
        text: '期限通知を管理する人は「今すぐ期限を確かめる」でその場で見回れます（ふだんは 1 時間ごとに自動）。「知らせ方の設定」で、種類ごとに「何日前から」「知らせ直す間隔」「知らせる相手」を保存できます（確認のポップアップ）。',
        need: need('deadline', 'deadline.rule:manage'),
      },
      { text: '「自分が担当のものだけ」で絞り込めます。件名を押すと、車両や備品など元の記録の画面が開きます。' },
      { text: '「保存・印刷」で、いまの一覧を CSV・Excel に保存できます。' },
    ],
    fields: [
      { name: 'この日まで延ばす', meaning: '通知を止める日（あすから 90 日後まで選べる）' },
      { name: '何日前から', meaning: '期限の何日前から知らせるか（0〜365）', need: need('deadline', 'deadline.rule:manage') },
      { name: '知らせ直す間隔（日）', meaning: '同じ期限を何日おきに知らせ直すか（0〜30。0 だと期限前に 1 回・当日に 1 回だけ）', need: need('deadline', 'deadline.rule:manage') },
    ],
    effects: [
      { text: '車検の期限などの元の記録を変えると、古い期限は次の見回りで自動的に完了になり、二重には知らせません。' },
      { text: '「知らせる」のチェックを外しても一覧には出続けます。お知らせだけしなくなります。', need: need('deadline', 'deadline.rule:manage') },
    ],
    cannot: [
      { text: '完了にする・延ばす・未対応に戻すは、担当者かこの機能を管理する人だけができます。' },
      { text: '知らせ方の設定・「今すぐ期限を確かめる」は、期限通知を管理する権限が要ります（閲覧専用や担当でない人にはボタンが出ません）。' },
    ],
    next: [
      { text: '備品・車両・クレームの期限が届くまでの流れは、まとめた説明にあります。', link: { to: '/help/flow-assets-deadlines', label: '備品・車両・クレームの期限が届くまでの流れ' } },
    ],
  },
  {
    id: 'flow-assets-deadlines', section: 'flows', title: '備品・車両・クレームの期限が届くまでの流れ',
    keywords: ['期限の流れ', '車検切れ', '点検切れ', '対応期限が近づく', '期限通知の仕組み'],
    purpose: '備品・車両・クレームの画面に入れた日付が、期限通知に集まってお知らせになり、完了・延期にするまでの流れです。',
    need: [
      need('deadline', 'deadline.item:read'), need('equipment', 'equipment.item:read'), need('vehicle', 'vehicle.vehicle:read'), need('claim', 'claim.claim:read'),
    ],
    steps: [
      {
        text: '備品の画面で「次の点検の期限」、車両の画面で「車検の期限」「保険の期限」、クレームの画面で「対応期限」を、登録・変更するときに入れます。',
      },
      { text: '期限通知は 1 時間ごとに自動で見回ります。管理する人は「今すぐ期限を確かめる」でその場で確かめられます。', need: need('deadline', 'deadline.rule:manage') },
      { text: '期限の何日前から知らせるか・知らせ直す間隔は、期限通知の「知らせ方の設定」で種類ごとに決めます（既定は備品の点検 30 日前、車両 60 日前など）。', need: need('deadline', 'deadline.rule:manage') },
      { text: '期限が近づくと、担当者や管理者にお知らせが届き、期限通知の一覧にも並びます。' },
      { text: '担当者か期限通知を管理する人が「完了にする」（対応が終わったとき）か「延ばす」（まだ先でよいとき）を押します。' },
      { text: '元の記録（車検の期限や対応期限そのもの）を変えると、古い期限は次の見回りで自動的に完了になり、二重にはお知らせしません。' },
    ],
    next: [
      { text: '期限通知の画面の操作は「期限通知の確認と知らせ方の設定」にあります。', link: { to: '/help/work-deadline', label: '期限通知の確認と知らせ方の設定' } },
      { text: '備品の操作は「備品の登録・貸し借り・点検」にあります。', link: { to: '/help/work-equipment', label: '備品の登録・貸し借り・点検' }, need: need('equipment', 'equipment.item:read') },
      { text: '車両の操作は「車両の登録・予約・運転の記録」にあります。', link: { to: '/help/work-vehicle', label: '車両の登録・予約・運転の記録' }, need: need('vehicle', 'vehicle.vehicle:read') },
      { text: 'クレームの操作は「クレームの受付・対応・解決」にあります。', link: { to: '/help/work-claim', label: 'クレームの受付・対応・解決' }, need: need('claim', 'claim.claim:read') },
    ],
  },
]
