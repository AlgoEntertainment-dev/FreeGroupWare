/**
 * ヘルプ「複数の機能をまたぐ業務の流れ」の項目。
 * いくつかの画面をまたいで、伝票・数量・金額・承認がどうつながるかを順に書く（1 つの画面の細かい操作は「全機能の操作方法」）。
 */
import type { HelpTopic } from '../helpTypes'
import { need } from '../helpTypes'

export const FLOW_TOPICS: HelpTopic[] = [
  {
    id: 'flow-sales', section: 'flows', title: '見積から入金までの流れ',
    keywords: ['見積から入金', '流れ', '伝票のつながり', '分納', '合算請求', '一部入金', '売上の基準'],
    purpose: 'お客様への見積から入金までを、前の伝票から次の伝票を作ってつなげます。売上をどの日で数えるかも選べます。',
    need: [need('quote', 'sales.quote:read'), need('order', 'sales.order:read'), need('invoice', 'sales.invoice:read')],
    steps: [
      { text: '見積を作って確定します（確定に承認が要る設定では、承認されると確定します）。', link: { to: '/quotes', label: '見積を開く' }, need: need('quote', 'sales.quote:read') },
      { text: '確定した見積の「受注にする」で受注を作ります。見積の明細がそのまま写ります。', need: need('order', 'sales.order:create') },
      { text: '受注の「納品を登録する」で、納めた数量を記録します。分けて納めると、受注の残りの数量が減っていきます。', need: need('delivery', 'sales.delivery:create') },
      { text: '「請求書を作る」でお客様と期間を選び、まだ請求していない納品をまとめて 1 枚の請求書にします（合算請求）。発行すると番号が決まります。', need: need('invoice', 'sales.invoice:create') },
      { text: '入金を登録し、どの請求書への入金かを割り当てます。一部だけの入金も記録でき、残りの金額が請求書に出ます。', need: need('invoice', 'sales.payment:create') },
    ],
    effects: [
      { text: '納品を取り消すと、受注の残りの数量が元に戻ります。請求書に入れた納品は、先に請求書を取り消さないと取り消せません。', need: need('delivery', 'sales.delivery:create') },
      { text: '売上集計では、受注日・納品日・入金日のどれで数えるかを選べます。同じ取引でも、選んだ日によって入る月が変わります。', need: need('sales', 'sales.report:read') },
    ],
    fixes: [
      { text: '発行した請求書は、入金が無ければ取り消せます（取消に承認が要る設定では、取消の承認を申請します）。入金があるときは、先に入金を取り消します。', need: need('invoice', 'sales.invoice:cancel') },
    ],
    next: [
      { text: '1 つずつの画面の操作は「見積 → 受注 → 納品 → 請求 → 入金」にあります。', link: { to: '/help/work-sales', label: '見積 → 受注 → 納品 → 請求 → 入金' } },
      { text: '売上は「売上集計」で確かめます。', link: { to: '/sales/report', label: '売上集計を開く' }, need: need('sales', 'sales.report:read') },
    ],
  },
  {
    id: 'flow-attendance-month', section: 'flows', title: '打刻から月の締めまでの流れ',
    keywords: ['月の締め', '勤怠の締め', '打刻の修正', '承認', '勤務表'],
    purpose: '毎日の打刻から、打刻の直し・承認を経て、月の勤怠を締めるまでの流れです。',
    need: need('attendance', 'attendance.record:read'),
    steps: [
      { text: '社員は毎日「出勤」「退勤」を押します（休憩は「休憩」「休憩終わり」）。時刻は親機の時計で記録します。', need: need('attendance', 'attendance.punch:create') },
      { text: '打刻を忘れた日は、本人が勤務表のその日の「修正を申請」で申請します。承認されると勤務表に反映されます。', need: need('attendance', 'attendance.correction:create') },
      {
        text: '管理する人は「勤怠の一覧」で、記録の無い日や承認待ちの修正が無いかを確かめます。',
        link: { to: '/attendance/team', label: '勤怠の一覧を開く' }, need: { module: 'attendance', permission: 'attendance.record:read', wideScope: true },
      },
      {
        text: '月が終わったら「月の締め」で締めます。締めた月の勤務表は直せなくなります（直すときは、締めを解除してから）。',
        link: { to: '/attendance/close', label: '月の締めを開く' }, need: need('attendance', 'attendance.month:close'),
      },
    ],
    effects: [
      { text: '承認された修正は、その日の労働時間・時間外などの集計にすぐ反映されます。締めた月の時間は、あとで勤怠の設定を変えても計算し直しません。' },
    ],
    next: [
      { text: '打刻と修正の申請の画面の操作は「打刻と勤怠の修正の申請」にあります。', link: { to: '/help/work-attendance', label: '打刻と勤怠の修正の申請' } },
    ],
  },
  {
    id: 'flow-leave', section: 'flows', title: '休暇の付与から予定への反映までの流れ',
    keywords: ['有給の付与', '休暇の流れ', '予定に出る', '休暇の取消'],
    purpose: '年次有給休暇の付与から、申請・承認を経て、予定の画面に出るまでの流れです。',
    need: need('leave', 'leave.request:read'),
    steps: [
      {
        text: '管理する人が「休暇の管理」の「確かめて付与する」で年次有給休暇を付与します（自動では付与しません）。',
        link: { to: '/leave/admin', label: '休暇の管理を開く', need: need('leave', 'leave.grant:manage') }, need: need('leave', 'leave.grant:manage'),
      },
      { text: '社員が「休暇」で申請します。残りの日数を超える申請はできません。', need: need('leave', 'leave.request:create') },
      { text: '承認する人が承認すると休暇が決まり、残りの日数から引かれます。' },
      { text: '決まった休暇は予定の画面にも出ます。ほかの人には、休暇であることと午前・午後だけが出ます（種類と理由は出しません）。', need: need('schedule', 'schedule.event:read') },
    ],
    effects: [
      { text: '承認された休暇を取り消すと、日数が残りに戻り、予定の画面からも消えます。' },
    ],
    next: [
      { text: '申請の画面の操作は「休暇を申請する」にあります。', link: { to: '/help/work-leave', label: '休暇を申請する' }, need: need('leave', 'leave.request:create') },
    ],
  },
]
