/**
 * ヘルプ「全機能の操作方法」の、販売のうち 2026-09-25 に足したもの（営業日報・定期請求）。
 * 項目の ID は work-sales で始める（work-sales.ts が大きくなったため、ファイルだけ分ける）。
 */
import type { HelpTopic } from '../helpTypes'
import { need } from '../helpTypes'

const REPORT_READ = need('sales_report', 'sales.dailyreport:read')
const REPORT_WRITE = need('sales_report', 'sales.dailyreport:write')
const REPORT_REVIEW = need('sales_report', 'sales.dailyreport:review')
const RECURRING_READ = need('recurring_invoice', 'sales.recurring:read')
const RECURRING_WRITE = need('recurring_invoice', 'sales.recurring:write')
const RECURRING_RUN = need('recurring_invoice', 'sales.recurring:run')

export const WORK_SALES2_TOPICS: HelpTopic[] = [
  {
    id: 'work-sales-dailyreport', section: 'work', title: '営業日報を書いて出す',
    keywords: ['営業日報', '日報', '訪問', '活動記録', '提出', '上長', '差戻し', '次の対応'],
    purpose: '1 日の訪問・連絡と、その結果・次の対応を記録して上長に出します。顧客の活動記録と二重に入れずに済みます。',
    need: REPORT_READ,
    steps: [
      {
        text: '上のメニューの「販売」→「営業日報」を開き、「日報を書く」を押します。',
        link: { to: '/sales-reports/new', label: '日報を書く' }, need: REPORT_WRITE,
      },
      { text: '「日付」を選びます。1 人 1 日に 1 つです（同じ日の日報は 2 つ作れません）。' },
      {
        text: '行ごとに「お客様」「種類（訪問・電話・メール・打合せ）」「内容」「結果」「次の対応」「次の対応の日」を入れます。'
          + 'お客様を選ばない行（社内の作業など）も書けます。',
      },
      { text: '書きかけで止めるときは、そのまま「保存する」を押します（下書きとして残ります）。' },
      { text: '書き終わったら「提出する」を押します。上長が確認して、コメントを付けられます。', need: REPORT_WRITE },
      {
        text: '上長は、日報の画面で「確認した」または「差し戻す」を押し、コメントを書きます。',
        link: { to: '/sales-reports', label: '営業日報を開く' }, need: REPORT_REVIEW,
      },
    ],
    fields: [
      { name: '種類', meaning: '訪問・電話・メール・打合せ・その他', example: '訪問' },
      { name: '内容', meaning: '何をしたか', example: '見積の説明に訪問' },
      { name: '結果', meaning: '相手の反応・決まったこと', example: '前向き。来週返事' },
      { name: '次の対応', meaning: 'つぎに何をするか', example: '見積を送る' },
      { name: '次の対応の日', meaning: 'いつまでにするか', example: '2026-09-26' },
    ],
    effects: [
      {
        text: '**二重入力になりません。**お客様を選んだ行は、そのお客様の「活動記録」としても残ります。'
          + 'お客様の画面から入れた活動を、日報へ取り込むこともできます。',
      },
      { text: '提出したあとに書き直すと、書き直す前の姿が丸ごと履歴に残ります。' },
    ],
    fixes: [
      { text: '下書きのうちは、いつでも「直す」で直せます。' },
      { text: '提出したあとも直せますが、**直す前の内容が履歴に残ります**（上長が見た内容と変わったことが分かるようにするため）。' },
      { text: '差し戻されたら、直してからもう一度「提出する」を押します。' },
    ],
    cannot: [
      { text: '他人の日報の中身は書き換えられません。ほかの人ができるのは、確認のコメントと状態を変えることだけです。' },
      { text: '同じ日の日報を 2 つ作ることはできません。すでにある日報を開いて足してください。' },
      {
        text: '見られる範囲は、部署と権限の設定に従います。自分の日報だけの人、部署のぶんまで見られる人、'
          + '全社を見られる人があります。見てよくないものは、あるかどうかも分かりません。',
      },
    ],
    next: [
      { text: 'お客様の画面でも、その会社への活動がまとめて見られます。', link: { to: '/customers', label: 'お客様を開く' }, need: need('customer', 'sales.customer:read') },
    ],
    notes: [
      { text: 'この画面は、日々の報告と次の対応までです。営業パイプラインや売上予測はありません。' },
    ],
  },
  {
    id: 'work-sales-recurring', section: 'work', title: '定期請求（毎月同じ請求を自動で作る）',
    keywords: ['定期請求', '毎月', '保守契約', '顧問料', '家賃', '自動', '月末', 'ひな型'],
    purpose: '保守契約・顧問料・家賃など、毎月同じ内容の請求書の下書きを自動で作ります。',
    need: RECURRING_READ,
    prereq: [
      { text: 'お客様を登録しておきます。', link: { to: '/customers', label: 'お客様を開く' }, need: need('customer', 'sales.customer:read') },
    ],
    steps: [
      {
        text: '「販売」→「定期請求」の「定期請求を作る」を押します。',
        link: { to: '/recurring-invoices/new', label: '定期請求を作る' }, need: RECURRING_WRITE,
      },
      { text: '「名前」「お客様」「はじめる日」「発行日（毎月何日か）」を入れます。' },
      {
        text: '発行日に 31 を選ぶと「月末」になります。30 や 31 のように、その月に無い日を選んだときの扱いは'
          + '「その月の末日にする」「その月は作らない」から選びます。',
      },
      { text: '請求する内容（品名・数量・単価・税区分）を入れて「保存する」を押します。' },
      { text: '画面に「次の発行日」と「そのとき作られる中身」が出ます。確かめてください。' },
    ],
    fields: [
      { name: '発行日', meaning: '毎月何日に請求書を作るか。31 は月末', example: '31' },
      { name: 'その月に無い日のとき', meaning: '「その月の末日にする」か「その月は作らない」', example: 'その月の末日にする' },
      { name: '支払期日', meaning: '発行日から何か月後の何日か', example: '翌月末' },
      { name: 'おわる日', meaning: '契約の終わり。空なら、止めるまで続きます', example: '2027-03-31' },
    ],
    effects: [
      {
        text: '**作られるのは、いつもの請求書の下書きです。**別の請求書の仕組みは作りません。'
          + '発行・承認・取消は、これまでどおり請求書の画面で行います。',
      },
      { text: '**勝手にメールを送ったり、口座から引き落としたりはしません。**' },
      { text: '同じ月ぶんの請求書が二重に作られることはありません（作った記録が残り、二重に作れないようにしてあります）。' },
      {
        text: '親機を止めていたあいだのぶんも、次に起きたときに拾います。'
          + '一覧の上に「まだ作っていない請求」が出るので、対象の期間を確かめて「まとめて作る」を押します。',
        need: RECURRING_RUN,
      },
    ],
    fixes: [
      { text: '内容を直すと「新しい版」になります。「いつから使うか」の月を選べます。' },
      { text: '**すでに発行した請求書は、ひな型を直しても変わりません。**出した内容と手元の記録がずれないようにするためです。' },
      { text: 'しばらく止めるときは「一時停止」、終わったときは「終了」にします。' },
    ],
    cannot: [
      { text: '同じ定期請求から、同じ月ぶんの請求書を 2 通作ることはできません。' },
      { text: 'この画面から請求書を発行することはできません。請求書の画面で発行の手続きをしてください。' },
    ],
    next: [
      { text: 'できた請求書は「請求書」の画面で発行します。', link: { to: '/invoices', label: '請求書を開く' }, need: need('invoice', 'sales.invoice:read') },
    ],
  },
]
