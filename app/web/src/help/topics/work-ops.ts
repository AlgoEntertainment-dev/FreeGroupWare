/**
 * ヘルプ「全機能の操作方法」の、案件・作業工程表・作業時間の記録・原価・在庫・経費の項目。
 * 項目の ID は work-project・work-process・work-worklog・work-cost・work-inventory・work-expense で始める。
 * 複数の画面をまたぐ流れは、同じファイルの末尾に section: 'flows' で書く（ID は flow-ops- で始める）。
 */
import type { HelpTopic } from '../helpTypes'
import { need } from '../helpTypes'

export const WORK_OPS_TOPICS: HelpTopic[] = [
  {
    id: 'work-project', section: 'work', title: '案件の登録と管理',
    keywords: ['案件', '工事', 'プロジェクト', '受注から作る', '進み具合', '中止', '削除'],
    purpose: '仕事を「案件」として登録し、状態・納期・進み具合・売上や原価の予定をひとまとめに管理します。',
    need: need('project', 'project.project:read'),
    prereq: [
      { text: '受注から作るときは、先に「販売」で受注を登録しておきます（受注が無くても案件だけ作れます）。', need: need('project', 'project.project:create') },
    ],
    steps: [
      { text: '「ものづくり・管理」→「案件」で、案件番号・状態・納期・進み具合の一覧を見ます。', link: { to: '/projects', label: '案件を開く' } },
      {
        text: '「＋ 案件を作る」を押し、「受注から作る（おすすめ）」か「受注なしで作る」を選びます。受注から作ると、お客様・売上（税抜）が受注の内容から自動で入ります。',
        need: need('project', 'project.project:create'),
      },
      { text: '案件名を押すと詳細が開きます。タブは「工程」「材料（在庫）」「作業時間」「原価・粗利」「基本情報」です（権限や使っている機能によって出るタブが変わります）。' },
      {
        text: '基本情報タブで、案件名・お客様・担当・状態・開始日・納期・完了日・売上（税抜）・予定の原価（材料費・労務費・経費・外注費）・メモを直し、「保存する」を押します。',
        need: need('project', 'project.project:update'),
      },
      {
        text: '仕事をやめるときは、状態を「中止」にします（削除ではありません）。中止にすると工程・材料・原価の追加ができなくなりますが、記録は残ります。',
        need: need('project', 'project.project:update'),
      },
      {
        text: 'この案件を削除できるのは、在庫・作業時間・経費などの記録が一つも無い案件だけです。記録がある案件は、削除ボタンを押しても断られます。',
        need: need('project', 'project.project:delete'),
      },
    ],
    fields: [
      { name: '状態', meaning: '準備中・進行中・保留・完了・中止のいずれか。', example: '進行中' },
      { name: '売上（税抜）', meaning: '受注から作った案件は自動で入ります。「原価・粗利」で比べる金額に使います。', example: '150000' },
      { name: '予定の原価', meaning: '材料費・労務費・経費・外注費ごとの見積り。実績と比べて予定超過を知らせます。', example: '10000' },
    ],
    effects: [
      { text: '売上や予定の原価を変えると、「原価・粗利」タブで比べる予定の金額も変わります（過去の実績は変わりません）。', need: need('cost', 'cost.report:read') },
    ],
    cannot: [
      { text: '「削除できません」と出るときは、在庫・作業時間・経費などの記録があります。状態を「中止」にしてください。', need: need('project', 'project.project:delete') },
      { text: '受注を見る権限が無い人には、お客様名・受注番号・売上が「受注から作成」に隠れて表示されます（見られないだけで、記録は残っています）。' },
    ],
    next: [
      { text: '工程の登録・進み具合の変更は、工程の手順を見てください。', link: { to: '/help/work-process', label: '工程と作業工程表' }, need: need('process', 'process.task:read') },
      { text: '材料を在庫から使うときは、在庫の手順を見てください。', link: { to: '/help/work-inventory', label: '在庫の入出庫・引当・棚卸' }, need: need('inventory', 'inventory.item:read') },
      { text: '案件ごとの原価と粗利は、原価・粗利の手順を見てください。', link: { to: '/help/work-cost', label: '原価・粗利の見方と入れ方' }, need: need('cost', 'cost.report:read') },
    ],
  },
  {
    id: 'work-process', section: 'work', title: '工程と作業工程表',
    keywords: ['工程', '工程表', 'ガント', 'スケジュール', '予定', '進み具合', '担当'],
    purpose: '案件の中の作業（工程）を登録し、予定と進み具合を管理します。複数案件は作業工程表でまとめて見られます。',
    need: need('process', 'process.task:read'),
    steps: [
      {
        text: '案件の詳細の「工程」タブで、その案件の工程が帯グラフ（ミニガント）で並びます。「＋ 工程を足す」で「工程の名前」「予定の開始日」「予定の終了日」「担当」を入れます。',
        need: need('process', 'process.task:update'),
      },
      {
        text: '進み具合を変えるときは、工程の「変更」を押してスライダーを動かし、「保存する」を押します。100% にすると状態が「完了」になり、実際に終えた日が今日になります。',
        need: need('process', 'process.task:update'),
      },
      { text: '要らなくなった工程は、変更の画面の「この工程を削除する」で消せます（元に戻せません）。', need: need('process', 'process.task:update') },
      {
        text: '複数の案件をまとめて見るときは「ものづくり・管理」→「作業工程表」を開きます。「← 4 週前」「4 週後 →」「今週から」で表示する期間を動かせます。',
        link: { to: '/process', label: '作業工程表を開く' },
      },
      { text: '「自分が担当の工程だけ」にチェックすると、自分が担当の工程だけに絞れます。' },
      {
        text: '作業工程表の「＋ 工程を足す」でも、案件を選んで工程を足せます（案件の画面の「工程」タブから足すのと同じ内容です）。',
        need: { allOf: ['process.task:update', 'project.project:read'], module: 'process' },
      },
    ],
    fields: [
      { name: '予定の開始日・終了日', meaning: '工程の予定期間。帯グラフの横幅になります。', example: '2026-09-13〜2026-10-13' },
      { name: '担当', meaning: '工程を受け持つ社員（任意）。「自分が担当の工程だけ」の絞り込みに使います。' },
    ],
    cannot: [
      {
        text: '作業工程表の工程の帯や工程名を押しても、案件の画面へは移りません。案件へ移るときは、帯の上にある「案件番号 案件名」の見出しを押してください。',
      },
      { text: '完了・中止にした案件には、作業工程表から工程を足せません。' },
    ],
    next: [
      { text: '案件全体の状態や売上は、案件の手順を見てください。', link: { to: '/help/work-project', label: '案件の登録と管理' } },
      { text: '工程にかかった時間は、作業時間の記録で入れます。', link: { to: '/help/work-worklog', label: '作業時間の記録' }, need: need('cost', 'cost.worklog:create') },
    ],
  },
  {
    id: 'work-worklog', section: 'work', title: '作業時間の記録',
    keywords: ['作業時間', '日報', '工数', '労務費', 'タイムシート'],
    purpose: '勤怠の労働時間のうち、どの案件に何時間使ったかを日ごとに記録します。案件の労務費（原価）はこの記録から計算します。',
    need: need('cost', 'cost.worklog:create'),
    steps: [
      { text: '「ものづくり・管理」→「作業時間の記録」を開くと、今日の勤怠の労働時間と、すでに記録した作業時間が出ます。', link: { to: '/work-logs', label: '作業時間の記録を開く' } },
      {
        text: '「作業を記録する」に「案件」「工程（任意）」「作業した時間」（例：1:30 は1時間30分、1.5でも同じ）「メモ（任意）」を入れ、「記録する」を押します。',
      },
      { text: '「← 前の日」「次の日 →」で日を移るか、「この週の記録」のマス目（曜日ごとの時間）を押すと、その日の記録に切り替わります。' },
      { text: '間違えた記録は、その記録の「取り消す」で取り消します（確認ポップアップのみで理由は不要。逆の記録は残りません、その場で無くなります）。' },
      {
        text: '見られる範囲が自分より広い人（管理者など）は、「だれの記録」で社員を選ぶと、その人の記録を見る・代わりに記録する・取り消すことができます。',
        need: { module: 'cost', permission: 'cost.worklog:create', wideScope: true },
      },
      {
        text: '「みんなの作業時間」で、見てよい範囲の社員全員分の、週の曜日ごとの合計を確かめられます。',
        need: { module: 'cost', permission: 'cost.worklog:create', wideScope: true },
      },
    ],
    fields: [
      { name: '作業した時間', meaning: '「時:分」（例 1:30）か、小数の時間（例 1.5）のどちらでも入れられます。', example: '1:30' },
      { name: '工程（任意）', meaning: '選んだ案件に登録済みの工程の一覧から選びます。工程を選ばなくても記録できます。' },
    ],
    effects: [
      { text: '記録した時間は、案件の「作業時間」タブと「原価・粗利」タブの労務費に集計されます。', need: need('cost', 'cost.report:read') },
    ],
    cannot: [
      { text: '退勤したあとは、その日の勤怠の労働時間より多くは記録できません。' },
      {
        text: '「日付を選ぶ」欄に数字を直接打っても日付が変わらないことがあります。日を移るときは「← 前の日」「次の日 →」か、「この週の記録」のマス目を使ってください。',
      },
    ],
    next: [
      { text: '記録した時間の労務費は「原価・粗利」で確かめます。', link: { to: '/help/work-cost', label: '原価・粗利の見方と入れ方' }, need: need('cost', 'cost.report:read') },
      { text: '案件の進み具合は、工程の手順を見てください。', link: { to: '/help/work-process', label: '工程と作業工程表' } },
    ],
  },
  {
    id: 'work-cost', section: 'work', title: '原価・粗利の見方と入れ方',
    keywords: ['原価', '粗利', '利益', '材料費', '労務費', '外注費', '単価', '消費税'],
    purpose: '案件ごとに材料費・労務費・経費・外注費を集めて原価を出し、売上と比べて粗利・粗利率を確かめます。',
    need: need('cost', 'cost.report:read'),
    steps: [
      {
        text: '「ものづくり・管理」→「原価・粗利」を開くと、案件ごとの売上・原価・粗利・粗利率・予定の原価が一覧で並びます。原価が予定を超えると「予定超過」の印が付きます。',
        link: { to: '/cost', label: '原価・粗利を開く' },
      },
      { text: '案件名を押すと、その案件の「原価・粗利」タブが開き、材料費・労務費・経費・外注費の内訳を確かめられます。' },
      {
        text: '材料費は在庫から使った分、労務費は作業時間の記録（時間×単価）、経費は承認された経費申請から自動で集まります。外注費などは「＋ 外注費などを追加する」で内容・区分・金額を入れて足します。',
        need: need('cost', 'cost.entry:create'),
      },
      { text: '追加した原価を間違えたときは、その行の「取り消す」で取り消せます（案件の原価から外れます）。', need: need('cost', 'cost.entry:create') },
      {
        text: '労務費の計算に使う単価は、原価を管理する人だけが「原価の設定」（標準の単価・経費の消費税の扱い）と「社員ごとの単価」（社員ごとの1時間あたりの単価）で決めます。',
        need: need('cost', 'cost.rate:manage'),
      },
    ],
    fields: [
      { name: '標準の単価', meaning: '社員ごとの単価が無い人の作業時間を計算するときの、1時間あたりの労務費。', example: '2000' },
      { name: '経費の消費税', meaning: '「除いて原価に入れる」（課税事業者向け）か「税込のまま原価に入れる」（免税事業者など）を選びます。' },
    ],
    effects: [
      { text: '標準の単価・経費の消費税の扱いを変えると、すべての案件の原価と粗利を計算し直します。', need: need('cost', 'cost.rate:manage') },
      { text: '社員ごとの単価は、新しい適用開始日を追加する形で変えます。過去の作業は、その日の単価で計算し直されます。', need: need('cost', 'cost.rate:manage') },
    ],
    cannot: [
      { text: '社員ごとの労務費の金額は、単価を管理する人にだけ表示します（ほかの人には合計だけ出ます）。' },
      { text: 'この画面自体に保存・印刷（Excel/CSV）はありませんが、同じ内訳（予定・実績の原価）は「案件」一覧の保存・印刷から出力できます。', link: { to: '/projects', label: '案件を開く' }, need: need('project', 'project.project:read') },
    ],
    next: [
      { text: '材料費のもとになる在庫の記録は、在庫の手順を見てください。', link: { to: '/help/work-inventory', label: '在庫の入出庫・引当・棚卸' }, need: need('inventory', 'inventory.item:read') },
      { text: '労務費のもとになる作業時間は、作業時間の記録で入れます。', link: { to: '/help/work-worklog', label: '作業時間の記録' }, need: need('cost', 'cost.worklog:create') },
      { text: '経費のもとになる経費申請は、経費の手順を見てください。', link: { to: '/help/work-expense', label: '経費の申請と承認' }, need: need('expense', 'expense.claim:read') },
    ],
  },
  {
    id: 'work-inventory', section: 'work', title: '在庫の入出庫・引当・棚卸',
    keywords: ['在庫', '入庫', '出庫', '引当', '棚卸', '品目', '材料', '発注点', '非活性化'],
    purpose: '材料や商品の数を記録し、案件のために取っておき（引当）、数えた数との差を直します（棚卸）。',
    need: need('inventory', 'inventory.item:read'),
    steps: [
      { text: '「ものづくり・管理」→「在庫」で、品目ごとの手元・引当済み・使える数量・在庫金額を見ます。', link: { to: '/inventory', label: '在庫を開く' } },
      { text: '新しい品目は「＋ 品目を登録する」で、「品名」「単位」「標準の単価（円・税抜）」「発注点（任意）」「置き場所（任意）」を入れて「保存する」を押します。', need: need('inventory', 'inventory.item:manage') },
      {
        text: '入庫・出庫：品目の行、または品目の詳細の「入庫・出庫」を押し、「何をしますか」（入庫・出庫・案件で使う）と「数量」「日付」を入れて「記録する」を押します。',
        need: need('inventory', 'inventory.stock:move'),
      },
      {
        text: '引当：案件の画面の「材料（在庫）」タブで「＋ 在庫を引当てる」を押し、「品目」と「数量」を入れます。使ったら、その行の「使う」で使った数量を記録し、余ったら「解除」でほかの用途に戻します。',
        need: { allOf: ['inventory.stock:move', 'project.project:read'], module: 'project' },
      },
      {
        text: '棚卸：「棚卸の調整の一覧」の「＋ 棚卸の調整を申請する」で品目を選ぶか、品目の詳細の「棚卸の調整」を押し、「数えた数量」「数えた日」「差が出た理由」を入れて「調整を申請する」を押します。',
        link: { to: '/inventory/adjustments', label: '棚卸の調整の一覧を開く' }, need: need('inventory', 'inventory.stock:adjust'),
      },
      { text: '調整は承認されるまで在庫に反映されません。承認されると、帳簿の数量が数えた数量に置き換わります（承認は「申請・承認」の画面で行います）。' },
      {
        text: '使わなくなった品目は、品目を変更する画面の「使う品目」を外します。一覧に出なくなりますが、記録は残ります（「使わない品目も出す」で見られます）。',
        need: need('inventory', 'inventory.item:manage'),
      },
    ],
    fields: [
      { name: '発注点', meaning: '使える数量がこれを下回ると、一覧とホーム画面で知らせます。空なら知らせません。', example: '10' },
      { name: '数えた数量', meaning: '実際に数えた在庫の数量。帳簿の数量との差が、そのまま調整の差になります。', example: '12' },
    ],
    fixes: [
      { text: '間違えた入庫・出庫・使用の記録は、その記録の「取り消す」で取り消します（逆向きの記録が足され、元の記録も残ります）。理由の入力が必要です。', need: need('inventory', 'inventory.stock:move') },
    ],
    cannot: [
      { text: '手元にある数量より多くは出せません。「使える数量」（手元から引当済みを除いた分）を超える出庫・使用は断られます。', need: need('inventory', 'inventory.stock:move') },
      { text: '品目の登録・変更・使う品目の切り替えができるのは、在庫を管理する人（多くは管理者）だけです。' },
    ],
    next: [
      { text: '引当てた材料は、案件の画面からも確かめられます。', link: { to: '/help/work-project', label: '案件の登録と管理' } },
      { text: '在庫から使った分は、案件の原価（材料費）に自動で入ります。', link: { to: '/help/work-cost', label: '原価・粗利の見方と入れ方' }, need: need('cost', 'cost.report:read') },
    ],
  },
  {
    id: 'work-expense', section: 'work', title: '経費の申請と承認',
    keywords: ['経費', '精算', '立替', '領収書', '交通費', '出張', '経費精算'],
    purpose: '立て替えた交通費や消耗品費などを申請し、承認されたら精算します。案件を選んだ分は原価にも入ります。',
    need: need('expense', 'expense.claim:read'),
    steps: [
      { text: '「ものづくり・管理」→「経費」の「自分の経費」で、申請した経費の状況（下書き・承認待ち・差戻し・承認済み・精算済みなど）を見ます。', link: { to: '/expenses', label: '経費を開く' } },
      {
        text: '「＋ 経費を申請する」で「件名」と明細（「使った日」「区分」「金額（税込・円）」「内容」、案件で使った経費なら「案件」）を入れます。行は「＋ 明細の行を足す」で増やせます。',
        link: { to: '/expenses/new', label: '経費を申請する' }, need: need('expense', 'expense.claim:create'),
      },
      { text: 'すぐ申請するなら「保存して申請する」、あとで直すなら「下書きとして保存する」を押します。', need: need('expense', 'expense.claim:create') },
      {
        text: '領収書は、保存したあとの経費の詳細画面の「領収書」で「ファイルを選ぶ」から付けます（写真・PDFなど、1つあたりの上限とサイズは画面に出ます）。',
        need: need('expense', 'expense.claim:create'),
      },
      { text: '申請すると「申請・承認の画面で経過を見る」リンクが出ます。承認する人は「申請・承認」の画面で内容と領収書を確かめてから承認します。' },
      { text: '差し戻されたら「直す」で内容を直し、もう一度申請します。承認待ちの間に取り下げたいときは「申請を取り下げる」を押します。', need: need('expense', 'expense.claim:create') },
      {
        text: '精算する人は、「経費」の「精算待ち（承認済み）」で経費を選び、「選んだ経費を精算済みにする」（または詳細画面の「精算済みにする」）で「支払った日」を入れます。',
        link: { to: '/expenses?view=settle', label: '精算待ちの経費を開く' }, need: need('expense', 'expense.claim:settle'),
      },
      { text: '月ごとの集計（区分・部署・社員ごと）は「月ごとの集計」で見られます。承認済み（精算待ち）と精算済みの経費だけを数えます。', link: { to: '/expenses/summary', label: '経費の月ごとの集計を開く' } },
    ],
    fields: [
      { name: '区分', meaning: '交通費・出張費・消耗品費・会議・食事代・通信費・接待交際費・その他から選びます。', example: '交通費' },
      { name: '案件', meaning: '選ぶと、承認されたときにその案件の原価（経費）に入ります。選ばなくても申請できます。' },
    ],
    fixes: [
      { text: '下書き・差戻し・取下げの経費は「削除する」で削除できます（操作の記録は残ります）。申請中・承認済み・精算済みは、直す前に取り下げが必要です。', need: need('expense', 'expense.claim:create') },
      { text: '精算を間違えたときは、詳細画面の「精算を取り消す」で精算待ちに戻せます（理由の入力が必要）。', need: need('expense', 'expense.claim:settle') },
      {
        text: '間違えた領収書を付けたときは、経費を直せるあいだ（下書き・差戻し・取下げ）なら、その領収書の「削除」で外せます（外せるのは自分で付けたファイルです）。',
        need: need('expense', 'expense.claim:create'),
      },
    ],
    cannot: [
      {
        text: '申請したあと（申請中・承認済み・精算済み）は、領収書を付けることも外すこともできません。ほかの人が付けたファイルも外せません。',
        need: need('expense', 'expense.claim:create'),
      },
      { text: '社員名簿とひも付いていないログインでは、経費を申請できません（申請の画面にも、ひも付いていないことの案内が出ます）。管理者に「ユーザー」の画面でのひも付けを依頼してください。' },
    ],
    next: [
      { text: '承認の状況は「申請・承認」の「自分の申請」でも見られます。', link: { to: '/approvals?view=mine', label: '自分の申請を開く' }, need: { permission: 'approval.request:read' } },
      { text: '案件を選んだ経費は、案件の原価（経費）に入ります。', link: { to: '/help/work-cost', label: '原価・粗利の見方と入れ方' }, need: need('cost', 'cost.report:read') },
    ],
    notes: [
      { text: '画面に「！ 承認する人が未設定です」と出るときは、「承認する人が未設定と出る」を見てください。', link: { to: '/help/trouble-approver', label: '承認する人が未設定と出る' } },
    ],
  },
  {
    id: 'flow-ops-project-cost', section: 'flows', title: '案件の登録から原価・粗利までの流れ',
    keywords: ['案件から原価', '流れ', '工程から労務費', '材料から原価', '経費から原価', '粗利の出し方'],
    purpose: '案件を作ってから、工程・材料・作業時間・経費がどうつながって原価・粗利になるかをまとめて説明します。',
    need: [need('project', 'project.project:read'), need('cost', 'cost.report:read')],
    steps: [
      { text: '案件を作ります。受注から作ると、お客様・売上（税抜）が受注の内容から自動で入ります。', link: { to: '/projects', label: '案件を開く' }, need: need('project', 'project.project:create') },
      { text: '工程を登録し、進んだら進み具合を直します。作業工程表で複数案件をまとめて確かめられます。', link: { to: '/help/work-process', label: '工程と作業工程表' } },
      { text: '材料は在庫から案件に引当てて使います。使った分の金額が、そのまま案件の材料費になります。', link: { to: '/help/work-inventory', label: '在庫の入出庫・引当・棚卸' }, need: need('inventory', 'inventory.item:read') },
      { text: '作業した時間を作業時間の記録に入れると、時間×単価で労務費が計算されます。', link: { to: '/help/work-worklog', label: '作業時間の記録' }, need: need('cost', 'cost.worklog:create') },
      { text: '立て替えた経費は経費で申請し、承認されると（案件を選んだ分だけ）案件の経費（原価）に入ります。', link: { to: '/help/work-expense', label: '経費の申請と承認' }, need: need('expense', 'expense.claim:read') },
      { text: '外注費など、ほかの画面から自動で集まらない原価は「原価・粗利」タブから直接追加します。', need: need('cost', 'cost.entry:create') },
      { text: '「原価・粗利」で、売上と原価の合計を比べ、粗利・粗利率・予定超過の有無を確かめます。', link: { to: '/help/work-cost', label: '原価・粗利の見方と入れ方' } },
    ],
    effects: [
      { text: '経費・棚卸の調整は、承認されるまで原価に入りません（申請中の分は含まれません）。', need: { permission: 'approval.request:read' } },
      { text: '案件の状態を「中止」にすると、工程・材料の引当・原価の追加ができなくなります（それまでの記録は原価に残ります）。' },
    ],
    next: [
      { text: '案件そのものの登録・状態の変え方は、案件の手順にあります。', link: { to: '/help/work-project', label: '案件の登録と管理' } },
      { text: '承認の状況は「申請・承認」でも確かめられます。', link: { to: '/approvals?view=mine', label: '自分の申請を開く' }, need: { permission: 'approval.request:read' } },
    ],
  },
]
