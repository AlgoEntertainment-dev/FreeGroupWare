/**
 * 承認ルートの作成・編集。
 *
 * 「誰が承認するか」を、IDの手入力なしに決められるようにする。
 * 条件（金額の範囲）も、JSONではなく数値の入力欄で指定する。
 */
import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { useSubmitKey } from '../api/submit'
import type { ApprovalRoute, ApprovalTarget, Department } from '../api/types'
import { ErrorBox, Notice, TextField, fieldError } from '../components/ui'
import { SaveButton, SearchSelect } from '../components/form'
import type { SearchOption } from '../components/form'
import { useConfirmPopup } from '../components/ConfirmPopup'

/** 承認者の決め方。画面では平易な言い方にする。 */
const APPROVER_KINDS = [
  {
    value: 'user',
    label: '決まった人が承認する',
    help: '「経理の田中さん」のように、特定の人を指名します。',
  },
  {
    value: 'manager',
    label: '申請した人の上長が承認する',
    help: '申請者の部署から上へたどって、承認できる人を自動で探します。異動があっても設定を直さずに済みます。',
  },
  {
    value: 'role',
    label: '役割を持つ人なら誰でも承認できる',
    help: '「承認者」の役割がある人なら、誰が承認してもかまいません。',
  },
  {
    value: 'department',
    label: '特定の部署の人が承認する',
    help: '「管理部の誰か」のように、部署で指定します。',
  },
]

/** 金額条件の指定方法。JSON を書かせない。 */
type AmountMode = 'none' | 'less' | 'atLeast' | 'between'

interface StepDraft {
  key: string
  name: string
  approverKind: string
  approverUserId: string
  approverRoleId: string
  approverDepartmentId: string
  requiredApprovals: number
  allowSelfApprove: boolean
}

export interface RouteDraft {
  id: number
  targetType: string
  name: string
  priority: number
  amountMode: AmountMode
  amountFrom: string
  amountTo: string
  isActive: boolean
  version: number
  steps: StepDraft[]
}

let stepKeySeq = 0
function newStep(): StepDraft {
  stepKeySeq += 1
  return {
    key: `s${stepKeySeq}`,
    name: '',
    approverKind: 'manager',
    approverUserId: '',
    approverRoleId: '',
    approverDepartmentId: '',
    requiredApprovals: 1,
    allowSelfApprove: false,
  }
}

export function emptyRouteDraft(targetType: string): RouteDraft {
  return {
    id: 0,
    targetType,
    name: '',
    priority: 100,
    amountMode: 'none',
    amountFrom: '',
    amountTo: '',
    isActive: true,
    version: 0,
    steps: [newStep()],
  }
}

/** 保存済みのルートを編集用の形へ直す。 */
export function toRouteDraft(route: ApprovalRoute): RouteDraft {
  const draft = emptyRouteDraft(route.target_type)
  draft.id = route.id
  draft.name = route.name
  draft.priority = route.priority
  draft.isActive = route.is_active
  draft.version = route.version

  // 条件式を金額の範囲へ読み戻す
  const parsed = parseAmountCondition(route.condition_json)
  draft.amountMode = parsed.mode
  draft.amountFrom = parsed.from
  draft.amountTo = parsed.to

  draft.steps = route.steps.map((s) => {
    const st = newStep()
    st.name = s.name
    st.approverKind = s.approver_kind
    st.approverUserId = s.approver_user_id ? String(s.approver_user_id) : ''
    st.approverRoleId = s.approver_role_id ? String(s.approver_role_id) : ''
    st.approverDepartmentId = s.approver_department_id ? String(s.approver_department_id) : ''
    st.requiredApprovals = s.required_approvals
    st.allowSelfApprove = s.allow_self_approve
    return st
  })
  if (draft.steps.length === 0) draft.steps = [newStep()]
  return draft
}

interface Predicate {
  field: string
  op: string
  value: number
}

function parseAmountCondition(json: string): { mode: AmountMode; from: string; to: string } {
  if (!json.trim()) return { mode: 'none', from: '', to: '' }
  try {
    const parsed = JSON.parse(json) as { all?: Predicate[] }
    const all = parsed.all ?? []
    const lower = all.find((p) => p.field === 'amount' && p.op === '>=')
    const upper = all.find((p) => p.field === 'amount' && p.op === '<')

    if (lower && upper) return { mode: 'between', from: String(lower.value), to: String(upper.value) }
    if (lower) return { mode: 'atLeast', from: String(lower.value), to: '' }
    if (upper) return { mode: 'less', from: '', to: String(upper.value) }
  } catch {
    // 読めない条件は「条件なし」として扱い、保存し直せるようにする
  }
  return { mode: 'none', from: '', to: '' }
}

function buildAmountCondition(d: RouteDraft): string {
  const all: Predicate[] = []
  const from = Number(d.amountFrom)
  const to = Number(d.amountTo)

  if (d.amountMode === 'atLeast' && d.amountFrom !== '') {
    all.push({ field: 'amount', op: '>=', value: from })
  }
  if (d.amountMode === 'less' && d.amountTo !== '') {
    all.push({ field: 'amount', op: '<', value: to })
  }
  if (d.amountMode === 'between') {
    if (d.amountFrom !== '') all.push({ field: 'amount', op: '>=', value: from })
    if (d.amountTo !== '') all.push({ field: 'amount', op: '<', value: to })
  }
  if (all.length === 0) return ''
  return JSON.stringify({ all })
}

/** 保存の送信内容（作成と更新で共通の部分）。サーバーの createRouteRequest と項目を合わせる。 */
export interface RouteRequestBody {
  target_type: string
  name: string
  priority: number
  condition_json: string
  is_active: boolean
  steps: {
    name: string
    approver_kind: string
    approver_user_id: number | null
    approver_role_id: number | null
    approver_department_id: number | null
    required_approvals: number
    allow_self_approve: boolean
  }[]
}

export function routeRequestBody(d: RouteDraft): RouteRequestBody {
  return {
    target_type: d.targetType,
    name: d.name,
    priority: d.priority,
    condition_json: buildAmountCondition(d),
    is_active: d.isActive,
    steps: d.steps.map((s) => ({
      name: s.name,
      approver_kind: s.approverKind,
      approver_user_id: s.approverKind === 'user' && s.approverUserId ? Number(s.approverUserId) : null,
      approver_role_id: s.approverKind === 'role' && s.approverRoleId ? Number(s.approverRoleId) : null,
      approver_department_id:
        s.approverKind === 'department' && s.approverDepartmentId ? Number(s.approverDepartmentId) : null,
      required_approvals: s.requiredApprovals,
      allow_self_approve: s.allowSelfApprove,
    })),
  }
}

interface ApproverOptions {
  users: {
    id: number
    login_id: string
    display_name: string
    department_name: string
    can_approve: boolean
  }[]
  roles: { id: number; code: string; name: string }[]
}

interface Props {
  draft: RouteDraft
  targets: ApprovalTarget[]
  departments: Department[]
  approvers: ApproverOptions | undefined
  onClose: () => void
  onSaved: (message: string) => void
}

export function ApprovalRouteEditor({
  draft: initial, targets, departments, approvers, onClose, onSaved,
}: Props) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [draft, setDraft] = useState<RouteDraft>(initial)

  useEffect(() => setDraft(initial), [initial])

  // 作成の送信の識別子（api/submit.ts の決まり。押し直しても同じルートを二重に作らない）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = routeRequestBody(draft)
      // 版（version）は更新のときだけ送る。作成の API は未知の項目を拒否するため
      return draft.id
        ? api.put(`/api/approval-routes/${draft.id}`, { ...body, version: draft.version })
        : createKey.run((key) => api.post('/api/approval-routes', { ...body, request_key: key }))
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['approval-routes'] })
      await queryClient.invalidateQueries({ queryKey: ['approval-targets'] })
      await queryClient.invalidateQueries({ queryKey: ['approval-readiness'] })
      onSaved(draft.id ? '承認ルートを保存しました。' : '承認ルートを作成しました。')
    },
  })

  const userOptions: SearchOption[] = (approvers?.users ?? []).map((u) => ({
    value: String(u.id),
    label: u.display_name,
    hint: u.department_name,
    disabledReason: u.can_approve ? undefined : '承認の権限がありません',
  }))

  const updateStep = (key: string, patch: Partial<StepDraft>) => {
    setDraft((d) => ({
      ...d,
      steps: d.steps.map((s) => (s.key === key ? { ...s, ...patch } : s)),
    }))
  }

  const moveStep = (index: number, delta: number) => {
    setDraft((d) => {
      const next = [...d.steps]
      const target = index + delta
      if (target < 0 || target >= next.length) return d
      const a = next[index]
      const b = next[target]
      if (!a || !b) return d
      next[index] = b
      next[target] = a
      return { ...d, steps: next }
    })
  }

  const targetName = targets.find((t) => t.code === draft.targetType)?.name ?? draft.targetType

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" style={{ maxWidth: 780 }} onClick={(e) => e.stopPropagation()}>
        <h2>{draft.id ? '承認のしかたを変える' : '承認のしかたを決める'}</h2>
        <p className="text-sm text-weak">
          対象：<strong>{targetName}</strong>
        </p>

        <ErrorBox error={save.error} />

        <form
          onSubmit={(e) => {
            e.preventDefault()
            void (async () => {
              // 登録済みのきまりを変えるときは、保存の前に確かめる（新しく作るときは、そのまま保存する）
              if (draft.id > 0 && !(await confirm({
                title: 'この内容で承認のきまりを保存しますか？',
                message: initial.isActive && !draft.isActive
                  ? <p>「このきまりを使う」のチェックを外したため、保存すると、きまり「{draft.name}」は使われなくなります（消さずに止めます）。</p>
                  : <p>きまり「{draft.name}」の変更（使うとき・承認する人など）を保存します。</p>,
                confirmLabel: '変更を保存する', variant: 'save',
              }))) return
              save.mutate()
            })()
          }}
        >
          {!draft.id && (
            <div className="field">
              <label htmlFor="route-target">
                どの手続きの承認ですか？<span className="required">必須</span>
              </label>
              <select
                id="route-target"
                value={draft.targetType}
                onChange={(e) => setDraft({ ...draft, targetType: e.target.value })}
              >
                {targets.map((t) => (
                  <option key={t.code} value={t.code}>
                    {t.name}
                  </option>
                ))}
              </select>
            </div>
          )}

          <TextField
            label="このきまりの名前"
            required
            value={draft.name}
            onChange={(v) => setDraft({ ...draft, name: v })}
            hint="あとで見て分かる名前を付けてください。例）経費 5万円未満"
            placeholder="例）経費 5万円未満"
            error={fieldError(save.error, 'name')}
          />

          {/* ------------------------------------------- 金額の条件 */}
          <div className="field">
            <label htmlFor="amount-mode">どんなときに、このきまりを使いますか？</label>
            <select
              id="amount-mode"
              value={draft.amountMode}
              onChange={(e) => setDraft({ ...draft, amountMode: e.target.value as AmountMode })}
            >
              <option value="none">いつも（金額に関係なく）</option>
              <option value="less">金額が「○○円より少ない」とき</option>
              <option value="atLeast">金額が「○○円以上」のとき</option>
              <option value="between">金額が「○○円以上 ○○円未満」のとき</option>
            </select>
            <div className="hint">
              金額でしくみを分けたいときに使います。
              たとえば「5万円未満は課長まで、5万円以上は部長まで」といった設定ができます。
            </div>
          </div>

          {draft.amountMode !== 'none' && (
            <div className="form-grid">
              {(draft.amountMode === 'atLeast' || draft.amountMode === 'between') && (
                <TextField
                  label="いくら以上から"
                  type="number"
                  value={draft.amountFrom}
                  onChange={(v) => setDraft({ ...draft, amountFrom: v })}
                  hint="円。この金額を含みます。"
                  placeholder="50000"
                />
              )}
              {(draft.amountMode === 'less' || draft.amountMode === 'between') && (
                <TextField
                  label="いくら未満まで"
                  type="number"
                  value={draft.amountTo}
                  onChange={(v) => setDraft({ ...draft, amountTo: v })}
                  hint="円。この金額は含みません。"
                  placeholder="50000"
                />
              )}
            </div>
          )}

          {draft.amountMode !== 'none' && (
            <Notice tone="info">
              <p className="mb-0">
                きまりが複数あるときは、<strong>上に表示されているものから順に</strong>
                当てはまるかどうかを調べ、最初に当てはまったものを使います。
                「金額が大きいときのきまり」を上に置いてください。
              </p>
            </Notice>
          )}

          {/* --------------------------------------------- 承認の段階 */}
          <h3>承認する人（上から順に確認します）</h3>

          {draft.steps.map((step, index) => {
            const kind = APPROVER_KINDS.find((k) => k.value === step.approverKind)
            return (
              <div className="route-step-card" key={step.key}>
                <div className="route-step-head">
                  <span className="step-no">{index + 1}</span>
                  <strong>{index + 1} 人目（段階 {index + 1}）</strong>
                  <span className="spacer" />
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => moveStep(index, -1)}
                    disabled={index === 0}
                    aria-label="上へ移動"
                  >
                    ↑
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => moveStep(index, 1)}
                    disabled={index === draft.steps.length - 1}
                    aria-label="下へ移動"
                  >
                    ↓
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm btn-outline-danger"
                    onClick={() =>
                      setDraft({ ...draft, steps: draft.steps.filter((s) => s.key !== step.key) })
                    }
                    disabled={draft.steps.length <= 1}
                  >
                    この段階を消す
                  </button>
                </div>

                <div className="field">
                  <label htmlFor={`kind-${step.key}`}>承認する人の決め方</label>
                  <select
                    id={`kind-${step.key}`}
                    value={step.approverKind}
                    onChange={(e) => updateStep(step.key, { approverKind: e.target.value })}
                  >
                    {APPROVER_KINDS.map((k) => (
                      <option key={k.value} value={k.value}>
                        {k.label}
                      </option>
                    ))}
                  </select>
                  {kind && <div className="hint">{kind.help}</div>}
                </div>

                {step.approverKind === 'user' && (
                  <SearchSelect
                    label="承認する人"
                    required
                    value={step.approverUserId}
                    onChange={(v) => updateStep(step.key, { approverUserId: v })}
                    options={userOptions}
                    emptyLabel="選んでください"
                    hint="名前を入力すると絞り込めます。"
                    error={fieldError(save.error, `steps[${index}]`)}
                  />
                )}

                {step.approverKind === 'role' && (
                  <div className="field">
                    <label htmlFor={`role-${step.key}`}>
                      役割<span className="required">必須</span>
                    </label>
                    <select
                      id={`role-${step.key}`}
                      value={step.approverRoleId}
                      onChange={(e) => updateStep(step.key, { approverRoleId: e.target.value })}
                    >
                      <option value="">選んでください</option>
                      {(approvers?.roles ?? []).map((r) => (
                        <option key={r.id} value={String(r.id)}>
                          {r.name}
                        </option>
                      ))}
                    </select>
                  </div>
                )}

                {step.approverKind === 'department' && (
                  <div className="field">
                    <label htmlFor={`dept-${step.key}`}>
                      部署<span className="required">必須</span>
                    </label>
                    <select
                      id={`dept-${step.key}`}
                      value={step.approverDepartmentId}
                      onChange={(e) => updateStep(step.key, { approverDepartmentId: e.target.value })}
                    >
                      <option value="">選んでください</option>
                      {departments.map((d) => (
                        <option key={d.id} value={String(d.id)}>
                          {d.name}
                        </option>
                      ))}
                    </select>
                  </div>
                )}

                <TextField
                  label="この段階の呼び名"
                  value={step.name}
                  onChange={(v) => updateStep(step.key, { name: v })}
                  hint="空欄でもかまいません。例）課長の確認"
                  placeholder={`${index + 1} 段目の承認`}
                />

                {(step.approverKind === 'role' || step.approverKind === 'department') && (
                  <TextField
                    label="何人の承認が必要ですか？"
                    type="number"
                    value={String(step.requiredApprovals)}
                    onChange={(v) =>
                      updateStep(step.key, { requiredApprovals: Math.max(1, Number(v) || 1) })
                    }
                    hint="1 なら、対象者のうち誰か1人が承認すれば次へ進みます。"
                  />
                )}
              </div>
            )
          })}

          <div className="btn-row">
            <button
              type="button"
              className="btn"
              onClick={() => setDraft({ ...draft, steps: [...draft.steps, newStep()] })}
            >
              ＋ 承認する人を増やす
            </button>
          </div>

          <Notice tone="warn">
            <p className="mb-0">
              申請した本人は、自分の申請を承認できません。
              承認できる人が誰も居なくなる設定では、申請そのものができなくなります。
            </p>
          </Notice>

          {draft.id > 0 && (
            <div className="checkbox-row">
              <input
                type="checkbox"
                id="route-active"
                checked={draft.isActive}
                onChange={(e) => setDraft({ ...draft, isActive: e.target.checked })}
              />
              <label htmlFor="route-active" style={{ fontWeight: 400, marginBottom: 0 }}>
                このきまりを使う
                <span className="text-sm text-weak" style={{ display: 'block' }}>
                  チェックを外すと、このきまりは使われなくなります（消さずに一時的に止められます）。
                </span>
              </label>
            </div>
          )}

          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>
              キャンセル
            </button>
            <SaveButton busy={save.isPending}>
              {draft.id ? '変更を保存する' : 'このきまりを作る'}
            </SaveButton>
          </div>
        </form>
      </div>
    </div>
  )
}
