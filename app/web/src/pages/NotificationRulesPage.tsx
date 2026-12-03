/**
 * お知らせの宛先（open-issues P1-6 / P4-3 / P5-10）。
 *
 * お知らせの種類ごとに、いつも届く人（担当の人・管理者）に加えて、役割・部署・特定の人へ届けられるようにする。
 * 見る権限の無い人・ログインできない人・使っていない機能のお知らせは、サーバーが送るときに除く。
 */
import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { TARGET_KIND_LABELS, newTarget, notifyRulesApi, sameTarget, targetLabel } from '../api/notifyRules'
import type { NotifyCategory, NotifyOptions, NotifyTarget, TargetKind } from '../api/notifyRules'
import { Badge, ErrorBox, Loading, Notice } from '../components/ui'
import { SaveButton, SavedBanner, SearchSelect, useSaveFeedback } from '../components/form'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { GuardedLink } from '../components/GuardedLink'
import { menuLabelForPath } from '../components/navMenu'
import { Dialog } from './ops/common'

export function NotificationRulesPage() {
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const [editing, setEditing] = useState<NotifyCategory | null>(null)
  const rules = useQuery({ queryKey: ['notify-rules'], queryFn: () => notifyRulesApi.list() })

  // まとまり（期限の通知・バックアップとシステム）ごとに並べる
  const groups = useMemo(() => {
    const out: { name: string; items: NotifyCategory[] }[] = []
    for (const c of rules.data?.items ?? []) {
      const g = out.find((x) => x.name === c.group)
      if (g) g.items.push(c)
      else out.push({ name: c.group, items: [c] })
    }
    return out
  }, [rules.data])

  return (
    <>
      <div className="page-header">
        <div>
          <h1>お知らせの宛先</h1>
          <p className="page-description">
            どのお知らせを、だれに届けるかを決めます。いつも届く人に加えて、役割・部署・特定の人を追加できます。
          </p>
        </div>
      </div>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />

      <Notice tone="info" title="届け方の決まり">
        <ul>
          <li>
            <strong>見る権限の無い人には届きません。</strong>
            たとえば「受注の納期」は、受注を見る権限があり、その受注の担当部署を見られる人にだけ届きます。
          </li>
          <li>ログインできない（無効な）ユーザーと退職した社員には届きません。使っていない機能のお知らせも届きません。</li>
          <li>同じ人には 1 回だけ届きます（いつも届く人と重なっても 1 回です）。</li>
          <li>
            「いつも届く人」はここでは減らせません。期限の通知の担当の人・管理者は、
            <GuardedLink to="/deadlines">期限通知</GuardedLink>の画面の「知らせ方の設定」で変えられます。
          </li>
          <li>承認の依頼は、承認ルートで決まる人と、その人の代理の人に届きます（「承認設定」と「申請・承認」の画面で決めます）。</li>
        </ul>
      </Notice>

      <ErrorBox error={rules.error} />
      {rules.isLoading ? (
        <Loading />
      ) : (
        groups.map((g) => (
          <div className="card" key={g.name}>
            <h2>{g.name}</h2>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>お知らせ</th>
                    <th>いつも届く人</th>
                    <th>追加の宛先</th>
                    <th>受け取れる人</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {g.items.map((c) => (
                    <CategoryRow key={c.code} c={c} onEdit={() => setEditing(c)} />
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        ))
      )}

      {editing && rules.data && (
        <TargetsDialog
          category={editing}
          options={rules.data.options}
          max={rules.data.max_targets}
          onClose={() => setEditing(null)}
          onSaved={async (message) => {
            setEditing(null)
            feedback.succeed(message)
            await queryClient.invalidateQueries({ queryKey: ['notify-rules'] })
          }}
        />
      )}
    </>
  )
}

function CategoryRow({ c, onEdit }: { c: NotifyCategory; onEdit: () => void }) {
  return (
    <tr>
      <td>
        <strong>{c.label}</strong>
        <span className="text-sm text-weak" style={{ display: 'block' }}>{c.description}</span>
        {!c.module_enabled && (
          <Badge tone="gray">使っていない機能{c.module_names.length > 0 ? `（${c.module_names.join('・')}）` : ''}</Badge>
        )}{' '}
        {c.defaults.paused && <Badge tone="orange">「知らせない」設定</Badge>}
      </td>
      <td>
        {c.defaults.labels.length > 0
          ? c.defaults.labels.map((l) => <span key={l} style={{ display: 'block' }}>{l}</span>)
          : <span className="text-weak">（なし）</span>}
      </td>
      <td>
        {c.targets.length === 0 ? (
          <span className="text-weak">なし</span>
        ) : (
          c.targets.map((t, i) => (
            <span key={i} style={{ display: 'block' }}>
              {t.missing ? <Badge tone="red">{t.label}</Badge> : t.label}
            </span>
          ))
        )}
      </td>
      <td className="text-sm">
        {c.permission_label ? `「${c.permission_label}」の権限がある人` : 'ログインできる人'}
        {c.item_note && <span className="text-weak" style={{ display: 'block' }}>{c.item_note}</span>}
      </td>
      <td className="actions">
        <button type="button" className="btn btn-sm" onClick={onEdit}>宛先を変える</button>
      </td>
    </tr>
  )
}

function targetsKey(list: NotifyTarget[]): string {
  return JSON.stringify(list.map((t) => [t.kind, t.role_id, t.department_id, t.include_children, t.user_id]))
}

function TargetsDialog({ category, options, max, onClose, onSaved }: {
  category: NotifyCategory
  options: NotifyOptions
  max: number
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const confirm = useConfirmPopup()
  const [targets, setTargets] = useState<NotifyTarget[]>(category.targets)
  const [kind, setKind] = useState<TargetKind>('role')
  const [pick, setPick] = useState('')
  const [children, setChildren] = useState(true)

  const save = useMutation({
    mutationFn: () => notifyRulesApi.save(category.code, targets, category.version),
    onSuccess: (res) => onSaved(res.message),
  })
  const key = targetsKey(targets)
  const dirty = key !== targetsKey(category.targets)
  // 保存する前に、この設定で届く人・届かない人（理由つき）をサーバーで確かめる
  const preview = useQuery({
    queryKey: ['notify-preview', category.code, key],
    queryFn: () => notifyRulesApi.preview(category.code, targets),
    enabled: targets.length > 0,
  })

  const add = () => {
    const id = Number(pick)
    if (!id) return
    const t = newTarget(kind, id, children)
    setPick('')
    if (targets.some((x) => sameTarget(x, t))) return
    t.label = targetLabel(t, options)
    setTargets([...targets, t])
  }

  return (
    <Dialog
      title={`「${category.label}」の宛先`}
      wide
      onClose={onClose}
      busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <SaveButton
            type="button" busy={save.isPending} disabled={!dirty}
            onClick={async () => {
              const ok = await confirm({
                title: `この内容で「${category.label}」の宛先を保存しますか？`,
                message: targets.length === 0
                  ? <p>追加の宛先をすべて外します。これからのお知らせは、いつも届く人にだけ届きます。</p>
                  : <p>これから送るお知らせから、この追加の宛先（{targets.length} 件）にも届けます。見る権限の無い人には届きません。</p>,
                confirmLabel: '保存する', variant: 'save',
              })
              if (ok) save.mutate()
            }}
          >
            保存する
          </SaveButton>
        </>
      )}
    >
      <p className="text-sm text-weak">{category.description}</p>
      <ErrorBox error={save.error} />
      <div className="two-col">
        <div>
          <h3 className="mt-0">いつも届く人</h3>
          {category.defaults.labels.length > 0 ? (
            <p>{category.defaults.labels.join('・')}</p>
          ) : (
            <p className="text-weak">（なし）</p>
          )}
          <p className="text-sm text-weak">
            {category.defaults.note}
            {/* 行き先の名前はメニューから引く（行き先が変わっても名前がずれない）。開けない人にはリンクを出さない */}
            {category.defaults.link && (
              <> <GuardedLink to={category.defaults.link} fallback={null}>「{menuLabelForPath(category.defaults.link) ?? '設定'}」の画面へ</GuardedLink></>
            )}
          </p>

          <h3>追加の宛先</h3>
          {targets.length === 0 ? (
            <p className="text-weak">まだありません。下から追加できます。</p>
          ) : (
            <ul style={{ listStyle: 'none', padding: 0, margin: '0 0 12px' }}>
              {targets.map((t, i) => (
                <li key={targetsKey([t])} style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 6 }}>
                  <span style={{ flex: 1 }}>{t.missing ? <Badge tone="red">{t.label}</Badge> : t.label}</span>
                  <button
                    type="button" className="btn btn-sm btn-outline-danger"
                    onClick={() => setTargets(targets.filter((_, j) => j !== i))}
                  >
                    外す
                  </button>
                </li>
              ))}
            </ul>
          )}

          {targets.length < max ? (
            <div style={{ borderTop: '1px solid var(--border)', paddingTop: 12 }}>
              <div className="field">
                <label htmlFor="notify-target-kind">追加する宛先の種類</label>
                <select
                  id="notify-target-kind" value={kind}
                  onChange={(e) => { setKind(e.target.value as TargetKind); setPick('') }}
                >
                  {(['role', 'department', 'user'] as TargetKind[]).map((k) => (
                    <option key={k} value={k}>{TARGET_KIND_LABELS[k]}</option>
                  ))}
                </select>
              </div>
              {kind === 'user' ? (
                <SearchSelect
                  label="届ける人" value={pick} onChange={setPick}
                  options={options.users.map((u) => ({ value: String(u.id), label: u.name, hint: u.hint }))}
                />
              ) : (
                <div className="field">
                  <label htmlFor="notify-target-pick">{kind === 'role' ? '役割' : '部署'}</label>
                  <select id="notify-target-pick" value={pick} onChange={(e) => setPick(e.target.value)}>
                    <option value="">選んでください</option>
                    {kind === 'role'
                      ? options.roles.map((r) => <option key={r.id} value={r.id}>{r.name}</option>)
                      : options.departments.map((d) => (
                        <option key={d.id} value={d.id}>{'　'.repeat(d.depth)}{d.name}</option>
                      ))}
                  </select>
                </div>
              )}
              {kind === 'department' && (
                <div className="checkbox-row">
                  <input
                    type="checkbox" id="notify-target-children"
                    checked={children} onChange={(e) => setChildren(e.target.checked)}
                  />
                  <label htmlFor="notify-target-children" style={{ fontWeight: 400, marginBottom: 0 }}>
                    配下の部署の人にも届ける
                  </label>
                </div>
              )}
              <button type="button" className="btn btn-sm" disabled={!pick} onClick={add}>追加する</button>
            </div>
          ) : (
            <p className="text-sm text-weak">追加の宛先は {max} 件までです。</p>
          )}
        </div>

        <div>
          <h3 className="mt-0">この設定で届く人（追加の宛先の分）</h3>
          {targets.length === 0 ? (
            <p className="text-weak">追加の宛先がありません。いつも届く人にだけ届きます。</p>
          ) : preview.isLoading ? (
            <Loading label="確かめています…" />
          ) : preview.error ? (
            <ErrorBox error={preview.error} />
          ) : preview.data ? (
            <div style={{ maxHeight: 360, overflowY: 'auto' }}>
              {preview.data.module_off && (
                <Notice tone="warn">
                  <p className="mb-0">この機能を使っていないため、いまはだれにも届きません（使い始めると、下の人に届きます）。</p>
                </Notice>
              )}
              <p className="mb-0"><strong>届く人: {preview.data.recipients.length} 人</strong></p>
              <ul>
                {preview.data.recipients.map((p) => (
                  <li key={p.user_id}>
                    {p.name}{p.department && <span className="text-sm text-weak">（{p.department}）</span>}
                  </li>
                ))}
              </ul>
              {preview.data.skipped.length > 0 && (
                <>
                  <p className="mb-0">
                    <strong>届かない人: {preview.data.skipped.length} 人</strong>
                    <span className="text-sm text-weak">（見る権限の無い人には届きません）</span>
                  </p>
                  <ul>
                    {preview.data.skipped.map((p) => (
                      <li key={p.user_id}>
                        {p.name} — <span className="text-sm">{p.reason}</span>
                      </li>
                    ))}
                  </ul>
                </>
              )}
              {preview.data.item_note && <p className="text-sm text-weak">{preview.data.item_note}</p>}
            </div>
          ) : null}
        </div>
      </div>
    </Dialog>
  )
}
