/** ヘルプ「全機能の操作方法」の、社員名簿・部署の項目。項目の ID は work-employee・work-department で始める。 */
import type { HelpTopic } from '../helpTypes'
import { need } from '../helpTypes'

export const WORK_ORG_TOPICS: HelpTopic[] = [
  {
    id: 'work-employee', section: 'work', title: '社員名簿（登録・検索・添付ファイル）',
    keywords: ['社員名簿', '社員の登録', '退職', '異動', '添付ファイル', '緊急連絡先', '検索', '並べ替え', '雇用区分'],
    purpose: '社員の基本情報を登録・検索し、異動や退職を反映します。管理者は緊急連絡先などの限定項目も扱えます。',
    // core.department:read は既定でだれでも持つため、この項目の出し分けは employee モジュールで行う（部署のみ使う会社にも一貫させるため）
    need: need('employee', 'core.employee:read'),
    prereq: [
      { text: '登録・変更・削除は「社員を管理する」権限（既定では管理者）が必要です。それ以外の人は、見てよい範囲を見るだけです。' },
    ],
    steps: [
      { text: '「組織」→「社員名簿」を開きます。', link: { to: '/employees', label: '社員名簿を開く' } },
      { text: '「氏名・カナ・社員番号・メールで探す」で検索し、「在籍状態」で在籍・休職・退職を絞り込みます。見出しを押すと並べ替えられます。' },
      { text: '「＋ 社員を登録する」で、社員番号・部署・氏名・雇用区分・在籍状態・入社日などを入れて登録します。', need: need('employee', 'core.employee:create') },
      { text: '管理者は「緊急連絡先などを入力する（管理者のみ）」を開き、生年月日・緊急連絡先を入れられます。', need: { permission: 'core.employee.confidential:read' } },
      { text: '退職した社員は削除せず、「編集」で在籍状態を「退職」にし、退職日を入れます。', need: need('employee', 'core.employee:update') },
      { text: '添付ファイル（登録済みの社員のみ）で、雇用契約書などのファイルを登録・ダウンロード・削除できます。', need: { permission: 'attachment.file:read' } },
    ],
    fields: [
      { name: '社員番号', meaning: '社員ごとの番号。他の社員と重複できません。', example: 'S001' },
      { name: '雇用区分', meaning: '正社員・契約社員・パート・アルバイト・派遣・役員から選びます。年次有給休暇の比例付与にも関わります。' },
      { name: '在籍状態', meaning: '在籍・休職・退職。退職にすると、その社員にはお知らせが届かなくなります。' },
      { name: '入社日', meaning: '年次有給休暇の付与日の計算に使います。無いと付与の提案ができません。', example: '2020-04-01' },
      { name: '緊急連絡先（氏名・続柄・電話番号）', meaning: '管理者限定の項目です。権限のある人だけが見られます。' },
    ],
    effects: [
      { text: '部署を変えると、その社員の休暇などの承認する人（上長）が変わることがあります。' },
      { text: '在籍状態を「退職」にすると、お知らせが届かなくなります。ログインの利用も止めたいときは、別途「ユーザー」でも無効にします。', need: { permission: 'core.user:update' } },
    ],
    fixes: [
      { text: '登録した内容を直すときは「編集」を押し、内容を確認のポップアップで保存します。' },
    ],
    cannot: [
      { text: '社員番号が重複していると登録できません。別の番号を入力してください。' },
      {
        text: 'ログインユーザーがひも付いている社員は削除できません。先に「ユーザー」でひも付けを解除するか、ユーザーを削除してください。',
        link: { to: '/settings/users', label: 'ユーザーを開く', need: { permission: 'core.user:read' } }, need: { permission: 'core.user:read' },
      },
      { text: '所属している社員がいる部署は削除できません（部署側の制限）。詳しくは「部署」を見てください。', link: { to: '/help/work-department', label: '部署（登録・階層・削除）' } },
    ],
    next: [
      { text: '部署を先に整えるときは「部署」を開きます。', link: { to: '/departments', label: '部署を開く' } },
      { text: 'ログインできるようにするには「ユーザー」で社員とひも付けます。', link: { to: '/settings/users', label: 'ユーザーを開く', need: { permission: 'core.user:read' } }, need: { permission: 'core.user:read' } },
    ],
  },
  {
    id: 'work-department', section: 'work', title: '部署（登録・階層・削除）',
    keywords: ['部署', '組織図', '上位部署', '部署コード', '異動', '階層'],
    purpose: '会社の部署を登録し、上位部署を指定して組織の階層を作ります。部署名は誰でも見られます。',
    need: need('employee', 'core.department:read'),
    prereq: [
      { text: '登録・変更・削除は「部署を管理する」権限（既定では管理者）が必要です。部署名を見るだけなら誰でもできます。' },
    ],
    steps: [
      { text: '「組織」→「部署」を開きます。', link: { to: '/departments', label: '部署を開く' } },
      { text: '「＋ 部署を登録する」で「部署コード」「部署名」、配下の部署なら「上位部署」を選んで登録します。', need: { permission: 'core.department:create' } },
      { text: '「編集」で部署名や上位部署を直せます。上位部署を変えると、承認する人（上長）が変わることがあります。', need: { permission: 'core.department:update' } },
      { text: '所属する社員がいない部署だけ「削除」できます。所属がいる部署は、先に社員を別の部署へ移動します。', need: { permission: 'core.department:delete' } },
    ],
    fields: [
      { name: '部署コード', meaning: '社内で重複しない短い記号。', example: 'SALES' },
      { name: '部署名', meaning: '一覧やメニューに表示される名前。', example: '営業部' },
      { name: '上位部署', meaning: 'この部署が属す、より上の部署。指定すると階層になります。指定しないと最上位になります。' },
    ],
    effects: [
      { text: '上位部署を変えると、「申請した人の上長が承認する」きまりで、休暇などの承認する人も変わることがあります。' },
      { text: '削除してもデータは記録として残りますが、一覧や選択肢には出なくなります。' },
    ],
    fixes: [
      { text: '部署コードが重複しているときは、別のコードに変えてください。' },
    ],
    cannot: [
      { text: '配下の部署を上位部署にする（循環する組み合わせにする）ことはできません。' },
      {
        text: '所属している社員がいる部署は削除できません。先に社員名簿でその社員たちの部署を変更してください。',
        link: { to: '/employees', label: '社員名簿を開く', need: need('employee', 'core.employee:update') }, need: need('employee', 'core.employee:update'),
      },
    ],
    next: [
      { text: '部署を整えたら、社員をその部署に登録・異動します。', link: { to: '/employees', label: '社員名簿を開く' } },
    ],
  },
]
