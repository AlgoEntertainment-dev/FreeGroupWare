import { describe, expect, it } from 'vitest'
import { emptyRouteDraft, routeRequestBody } from './ApprovalRouteEditor'

// サーバーの createRouteRequest / routeStepPayload と同じ項目。
// サーバーは未知の項目を拒否する（綴り違いに気づくため）ので、ここがずれると保存できなくなる。
const ROUTE_FIELDS = ['condition_json', 'is_active', 'name', 'priority', 'steps', 'target_type']
const STEP_FIELDS = [
  'allow_self_approve', 'approver_department_id', 'approver_kind', 'approver_role_id',
  'approver_user_id', 'name', 'required_approvals',
]

describe('承認ルートの送信内容', () => {
  it('作成のときはサーバーが受け付ける項目だけを送る（version を含めない）', () => {
    const d = emptyRouteDraft('quote_confirm')
    d.name = '見積の確定'
    const body = routeRequestBody(d)
    expect(Object.keys(body).sort()).toEqual(ROUTE_FIELDS)
    expect(Object.keys(body.steps[0] ?? {}).sort()).toEqual(STEP_FIELDS)
  })

  it('決まった人を選んだときは、承認者の ID を数値で送り、ほかの指定は空にする', () => {
    const d = emptyRouteDraft('quote_confirm')
    const step = d.steps[0]
    if (!step) throw new Error('段階がありません')
    step.approverKind = 'user'
    step.approverUserId = '3'
    step.approverRoleId = '2'
    const sent = routeRequestBody(d).steps[0]
    expect(sent?.approver_user_id).toBe(3)
    expect(sent?.approver_role_id).toBeNull()
    expect(sent?.approver_department_id).toBeNull()
  })

  it('金額の条件は JSON の条件式にして送る', () => {
    const d = emptyRouteDraft('expense_request')
    d.amountMode = 'between'
    d.amountFrom = '50000'
    d.amountTo = '100000'
    expect(JSON.parse(routeRequestBody(d).condition_json)).toEqual({
      all: [
        { field: 'amount', op: '>=', value: 50000 },
        { field: 'amount', op: '<', value: 100000 },
      ],
    })
  })
})
