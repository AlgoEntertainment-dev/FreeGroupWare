/**
 * 勤怠の設定: 会社の設定（始業・休日・締日・36協定）と、法令上の基準（読み取り専用）、会社カレンダー。
 *
 * 会社の設定と法令上の基準を分けて見せる。
 */
import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import { serverToday } from '../../api/clock'
import type { AttendanceSettings, CalendarEntry, HolidayList, RoundingOverview, SettingsMigration, SettingsView } from '../../api/people'
import { WEEKDAYS, hoursText } from '../../api/people'
import { Badge, ConfirmDialog, DataCards, ErrorBox, Loading, Notice, SelectField, TextField, fieldError, formatDate } from '../../components/ui'
import { SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { NOT_COMPUTED, workSystemChoices } from './attendanceCalc'

const KIND_LABELS: Record<string, string> = { holiday: '会社の休日', legal_holiday: '法定休日', workday: '出勤日（休日の振替など）' }

/** 分（null あり）を時間の入力欄の文字にする。 */
function toHours(m: number | null): string {
  if (m === null) return ''
  return String(Math.round((m / 60) * 100) / 100)
}

/** 時間の入力（「45」「42.5」）を分にする。空なら null。 */
function fromHours(t: string): number | null {
  const s = t.trim().replace(/[０-９．]/g, (c) => (c === '．' ? '.' : String.fromCharCode(c.charCodeAt(0) - 0xfee0)))
  if (s === '') return null
  const v = Number(s)
  return Number.isFinite(v) ? Math.round(v * 60) : null
}

type AgreementMode = 'unset' | 'none' | 'yes'

interface FormState {
  s: AttendanceSettings
  agreement: AgreementMode
  monthH: string
  yearH: string
  spMonthH: string
  spYearH: string
  spCount: string
}

function toForm(s: AttendanceSettings): FormState {
  return {
    s,
    agreement: s.agreement_enabled === null ? 'unset' : s.agreement_enabled ? 'yes' : 'none',
    monthH: toHours(s.agreement_month_minutes), yearH: toHours(s.agreement_year_minutes),
    spMonthH: toHours(s.special_month_minutes), spYearH: toHours(s.special_year_minutes),
    spCount: s.special_months === null ? '' : String(s.special_months),
  }
}

function toBody(f: FormState): AttendanceSettings {
  const yes = f.agreement === 'yes'
  return {
    ...f.s,
    agreement_enabled: f.agreement === 'unset' ? null : yes,
    agreement_month_minutes: yes ? fromHours(f.monthH) : null,
    agreement_year_minutes: yes ? fromHours(f.yearH) : null,
    special_clause: yes && f.s.special_clause,
    special_month_minutes: yes && f.s.special_clause ? fromHours(f.spMonthH) : null,
    special_year_minutes: yes && f.s.special_clause ? fromHours(f.spYearH) : null,
    special_months: yes && f.s.special_clause && f.spCount.trim() !== '' ? Number(f.spCount) : null,
  }
}

export function AttendanceSettingsPage() {
  // 保存すると版が変わり入力欄を作り直すため、「保存しました」の表示はこの外側で持つ
  const saved = useSaveFeedback()
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-settings'],
    queryFn: () => api.get<{ view: SettingsView; can_edit: boolean }>('/api/attendance/settings'),
  })
  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null
  return (
    <>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <SettingsBody key={data.view.settings.version} view={data.view} canEdit={data.can_edit} onSaved={saved.succeed} />
    </>
  )
}

function SettingsBody({ view, canEdit, onSaved }: { view: SettingsView; canEdit: boolean; onSaved: (message: string) => void }) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<FormState>(() => toForm(view.settings))
  const [dirty, setDirty] = useState(false)
  const blocker = useUnsavedGuard(dirty)
  const confirm = useConfirmPopup()

  const set = (patch: Partial<AttendanceSettings>) => {
    setForm((f) => ({ ...f, s: { ...f.s, ...patch } }))
    setDirty(true)
  }
  const setF = (patch: Partial<FormState>) => {
    setForm((f) => ({ ...f, ...patch }))
    setDirty(true)
  }

  const save = useMutation({
    mutationFn: () => api.put<{ view: SettingsView; message: string }>('/api/attendance/settings', toBody(form)),
    onSuccess: async (res) => {
      setDirty(false)
      onSaved(res.message)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['attendance-settings'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-team'] }),
      ])
    },
  })

  const s = form.s
  const caps = view.legal_caps
  const fe = (name: string) => fieldError(save.error, name)
  const cautions = view.cautions ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>勤怠の設定</h1>
          <p className="page-description">
            会社の決まり（始業・休日・締日・36協定）を設定します。法令上の基準は下に表示しています（変更できません）。
          </p>
        </div>
      </div>

      <Notice tone="info" title="この機能について">
        <p className="mb-0">{view.disclaimer}</p>
      </Notice>
      {!view.calculation.supported && (
        // 以前の版で保存された未対応の労働時間制。黙って変えず、管理者に選び直してもらう（閉じられない知らせ）
        <Notice tone="danger" title="労働時間制を選び直してください（いまは時間外などを計算していません）">
          <p>{view.calculation.message}</p>
          <ul>
            <li>
              <strong>通常の労働時間制（1日8時間・週40時間）で運用している場合：</strong>
              下の「労働時間制」で「通常の労働時間制」を選んで保存してください。締めていない月の時間外・休日・深夜などを計算して表示します。
            </li>
            <li>
              <strong>「{view.calculation.system_label}」で運用している場合：</strong>
              このままでも打刻と労働時間の記録は使えます。勤務表・一覧・月の締め・出力では、時間外などを「{NOT_COMPUTED}」と表示します。
              時間外の計算は、社労士など専門家の確認のうえ別に行ってください。
            </li>
          </ul>
          {!canEdit ? (
            <p className="mb-0">設定を変える権限がないため、管理者に確認してください。</p>
          ) : s.irregular_system === 'none' ? (
            <p className="mb-0"><strong>「通常の労働時間制」を選びました。下の「設定を保存する」を押すと切り替わります。</strong></p>
          ) : (
            <button type="button" className="btn" onClick={() => set({ irregular_system: 'none' })}>
              「通常の労働時間制」を選ぶ
            </button>
          )}
        </Notice>
      )}
      {cautions.length > 0 && (
        <Notice tone="warn" title="設定について確認してほしいこと">
          <ul>{cautions.map((c) => <li key={c}>{c}</li>)}</ul>
        </Notice>
      )}

      <div className="card">
        <h2>会社の設定</h2>
        {!canEdit && <p className="text-sm text-weak">設定を変更する権限がないため、見るだけです。</p>}
        <fieldset disabled={!canEdit} className="plain-fieldset">
          <h3>勤務時間・休日（「勤務の型」へ移りました）</h3>
          <p className="text-sm">
            始業・終業・休憩・出勤の曜日・法定休日は、この画面ではなく「勤務の型」の<strong>会社の標準</strong>で決めます。
            いつから使うかを選んで変えるので、過去の勤怠が黙って変わりません。
            社員・雇用区分・部署ごとに別の型を割り当てると、その人はそちらの型になります（パート・時短・夜勤など）。
          </p>
          {view.company_standard && (
            <p className="mb-0">
              いまの会社の標準：<strong>{view.company_standard.pattern_name}</strong>　{view.company_standard.summary}
            </p>
          )}
          <div className="btn-row">
            <Link to="/attendance/patterns" className="btn">勤務の型を開く</Link>
          </div>
          {fe('work_start') && (
            <Notice tone="warn" title="この項目は「勤務の型」で変えます">
              <p className="mb-0">{fe('work_start')}</p>
            </Notice>
          )}

          <h3>週と締めの区切り</h3>
          <div className="form-grid">
            <SelectField
              label="週の始まり" value={String(s.week_start)} onChange={(v) => set({ week_start: Number(v) })}
              options={WEEKDAYS.map((w, i) => ({ value: String(i), label: `${w}曜日` }))}
              hint="週40時間を数える区切りです。"
            />
            <SelectField
              label="締日" value={String(s.closing_day)} error={fe('closing_day')}
              disabled={view.has_closed_months}
              onChange={(v) => set({ closing_day: Number(v) })}
              options={[
                ...Array.from({ length: 28 }, (_, i) => ({ value: String(i + 1), label: `${i + 1}日` })),
                { value: '31', label: '月末' },
              ]}
              hint={view.has_closed_months ? '締め済みの月があるため、締日は変更できません。' : '勤務表の1か月の区切りです（例: 20日締めなら 21日〜翌月20日）。'}
            />
          </div>

          <h3>労働時間制</h3>
          <div className="seg" role="radiogroup" aria-label="労働時間制">
            {workSystemChoices(view.work_systems ?? [], view.settings.irregular_system).map((c) => (
              <label
                key={c.code} className={`seg-item${s.irregular_system === c.code ? ' active' : ''}`}
                style={c.selectable ? undefined : { opacity: 0.55, cursor: 'not-allowed' }}
              >
                <input
                  type="radio" name="work-system" className="sr-only" value={c.code}
                  checked={s.irregular_system === c.code} disabled={!c.selectable}
                  onChange={() => set({ irregular_system: c.code })}
                />
                <strong>{c.label}</strong>
                {c.supported ? (
                  <span className="text-sm text-weak">{c.note}</span>
                ) : (
                  <span>
                    {c.saved
                      ? <Badge tone="red">いまの設定・対応していません</Badge>
                      : <Badge tone="gray">対応していません（選べません）</Badge>}
                  </span>
                )}
              </label>
            ))}
          </div>
          {fe('irregular_system') && <div className="field-error">{fe('irregular_system')}</div>}
          <p className="text-sm text-weak">
            時間外・休日・深夜などを計算できるのは「通常の労働時間制」だけです。
            ほかの制度の会社は、時間外の計算を社労士など専門家の確認のうえ別に行ってください。
          </p>
          <div className="checkbox-row">
            <input type="checkbox" id="special44" checked={s.special_44h} onChange={(e) => set({ special_44h: e.target.checked })} />
            <label htmlFor="special44">
              週44時間の特例を使う
              <span className="hint" style={{ display: 'block' }}>
                商業・映画演劇業（映画の製作を除く）・保健衛生業・接客娯楽業で、常時10人未満の労働者を使用する事業場だけが対象です。
              </span>
            </label>
          </div>

          <h3>36協定（時間外・休日労働に関する協定）</h3>
          <div className="seg" role="radiogroup" aria-label="36協定">
            {([
              ['unset', '未設定', '上限のお知らせを出しません（「未設定のため確認できません」と表示）'],
              ['none', '結んでいない', '時間外・休日労働があると「ご確認ください」と表示します'],
              ['yes', '結んでいる', '協定の時間に近づいたら・超えたらお知らせします'],
            ] as const).map(([v, label, desc]) => (
              <label key={v} className={`seg-item${form.agreement === v ? ' active' : ''}`}>
                <input type="radio" name="agreement" className="sr-only" checked={form.agreement === v} onChange={() => setF({ agreement: v })} />
                <strong>{label}</strong>
                <span className="text-sm text-weak">{desc}</span>
              </label>
            ))}
          </div>
          {form.agreement === 'yes' && (
            <>
              <div className="form-grid" style={{ marginTop: 12 }}>
                <SelectField
                  label="協定の起算月" value={String(s.agreement_start_month)}
                  onChange={(v) => set({ agreement_start_month: Number(v) })}
                  options={Array.from({ length: 12 }, (_, i) => ({ value: String(i + 1), label: `${i + 1}月` }))}
                />
                <TextField label="1か月の時間（時間）" value={form.monthH} onChange={(v) => setF({ monthH: v })}
                  error={fe('agreement_month_minutes')} hint={`法令上の上限: ${hoursText(caps.agreement_month)}`} />
                <TextField label="1年の時間（時間）" value={form.yearH} onChange={(v) => setF({ yearH: v })}
                  error={fe('agreement_year_minutes')} hint={`法令上の上限: ${hoursText(caps.agreement_year)}`} />
              </div>
              <div className="checkbox-row">
                <input type="checkbox" id="special-clause" checked={s.special_clause} onChange={(e) => set({ special_clause: e.target.checked })} />
                <label htmlFor="special-clause">特別条項がある</label>
              </div>
              {s.special_clause && (
                <div className="form-grid">
                  <TextField label="特別条項の1か月の時間（時間外＋休日・時間）" value={form.spMonthH} onChange={(v) => setF({ spMonthH: v })}
                    error={fe('special_month_minutes')} hint={`法令上: ${hoursText(caps.special_month)} 未満`} />
                  <TextField label="特別条項の1年の時間（時間外・時間）" value={form.spYearH} onChange={(v) => setF({ spYearH: v })}
                    error={fe('special_year_minutes')} hint={`法令上の上限: ${hoursText(caps.special_year)}`} />
                  <TextField label="協定の時間を超えられる回数（年）" value={form.spCount} onChange={(v) => setF({ spCount: v })}
                    error={fe('special_months')} hint={`法令上の上限: ${caps.special_months} 回`} />
                </div>
              )}
              <p className="text-sm text-weak">
                時間外労働と休日労働の合計の「月{hoursText(caps.special_month)}未満」「2〜6か月平均{hoursText(caps.special_average)}以内」は、協定の内容にかかわらず確認します。
              </p>
            </>
          )}
          <div className="form-grid">
            <TextField label="お知らせを出す割合（%）" type="number" value={String(s.warn_percent)}
              onChange={(v) => set({ warn_percent: Number(v) || 0 })} error={fe('warn_percent')}
              hint="上限のこの割合に達したら「近づいています」と表示します（例: 80）。" />
          </div>

          <h3>GPS打刻（打刻したときの位置）</h3>
          <p className="text-sm text-weak">
            既定では使いません。使うと、打刻を押した時点の位置（緯度・経度・精度・端末が取った時刻）だけを記録します。
            常に位置を追うことはしません。位置を見るには「打刻の位置情報を見る」権限が必要で、CSV やほかの出力には入りません。
            端末の設定やアプリによって実際とは違う位置が返ることがあり、このシステムでは位置の偽りを見分けたり完全に防いだりはできません。
          </p>
          <div className="checkbox-row">
            <input type="checkbox" id="gps-enabled" checked={s.gps.enabled}
              onChange={(e) => set({ gps: { ...s.gps, enabled: e.target.checked, required: e.target.checked && s.gps.required } })} />
            <label htmlFor="gps-enabled">GPS打刻を使う</label>
          </div>
          {s.gps.enabled && (
            <>
              <div className="checkbox-row">
                <input type="checkbox" id="gps-required" checked={s.gps.required}
                  onChange={(e) => set({ gps: { ...s.gps, required: e.target.checked } })} />
                <label htmlFor="gps-required">
                  位置情報を許可しないと打刻できないようにする
                  <span className="hint" style={{ display: 'block' }}>
                    外しておくと、許可しなくても打刻でき、「許可されませんでした」とだけ記録します。
                  </span>
                </label>
              </div>
              <div className="form-grid">
                <TextField label="位置情報を取る目的（従業員の画面に出します）" required value={s.gps.purpose}
                  onChange={(v) => set({ gps: { ...s.gps, purpose: v } })} error={fe('gps_purpose')}
                  placeholder="例）現場の勤務の確認のため"
                  hint="個人情報の保護に関する法律 第17条第1項で、利用目的をできる限り特定することが求められています。" />
                <TextField label="位置情報を残す日数" type="number" value={String(s.gps.retention_days)}
                  onChange={(v) => set({ gps: { ...s.gps, retention_days: Number(v) || 0 } })} error={fe('gps_retention_days')}
                  hint="この日数を過ぎた位置は自動的に消します（打刻の記録そのものは残ります）。必要な期間だけにしてください。" />
              </div>
            </>
          )}
        </fieldset>
        <ErrorBox error={save.error} />
        {canEdit && (
          <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
            <SaveButton
              type="button" busy={save.isPending} disabled={!dirty}
              onClick={async () => {
                const ok = await confirm({
                  title: 'この内容で勤怠の設定を保存しますか？',
                  message: (
                    <p>
                      記録のある過去の日の計算は、ここでは変えません（週の起算などを変えたときは、「勤務の型」の画面の
                      「設定の変更を反映」で、変わる前と後を確かめてから反映します）。締め済みの月は変わりません。
                    </p>
                  ),
                  confirmLabel: '設定を保存する', variant: 'save',
                })
                if (ok) save.mutate()
              }}
            >
              設定を保存する
            </SaveButton>
          </div>
        )}
      </div>

      <MigrationCard m={view.migration} />
      <RoundingCard r={view.rounding} />
      <LegalCard view={view} />
      <CalendarCard canEdit={canEdit} />
      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/** 前の版の勤怠の設定から自動で作った「会社の標準」の勤務の型の、移行の前と後。 */
function MigrationCard({ m }: { m: SettingsMigration | null }) {
  if (!m) return null
  return (
    <div className="card">
      <h2>勤務時間・休日の移行（前 → 後）</h2>
      <p className="text-sm">{m.note}</p>
      {!m.done ? (
        <Notice tone="warn" title="自動で作った「会社の標準」の型が見つかりません">
          <p className="mb-0">
            「<Link to={m.where}>{m.where_label}</Link>」で、会社の標準の勤務の型を作って会社に割り当ててください。
          </p>
        </Notice>
      ) : (
        <>
          <p>
            移行で作った型：<strong>{m.pattern_name}</strong>
            <span className="text-sm text-weak">（{m.effective_from <= '0001-01-01' ? 'はじめから' : formatDate(m.effective_from)}）</span>
          </p>
          <DataCards>
            <table className="data cards">
              <thead><tr><th>項目</th><th>前（勤怠の設定）</th><th>後（勤務の型）</th></tr></thead>
              <tbody>
                {m.rows.map((row) => (
                  <tr key={row.label}>
                    <td className="cell-main" data-label="項目">{row.label}</td>
                    <td data-label="前（勤怠の設定）">{row.before}</td>
                    <td data-label="後（勤務の型）">
                      {row.after}
                      {!row.same && <> <Badge tone="orange">変わりました</Badge></>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
          {m.changed && m.current && (
            <p className="text-sm">
              いまの会社の標準は <strong>{m.current.pattern_name}</strong>（{m.current.summary}）です。
              移行のあとに中身を変えているため、上の「後」とは違います。
            </p>
          )}
          <details>
            <summary>「{m.pattern_name}」のこれまでの中身（{m.versions.length} 件）</summary>
            <DataCards>
              <table className="data cards">
                <thead><tr><th>いつから</th><th>中身</th><th>入れた人</th></tr></thead>
                <tbody>
                  {[...m.versions].reverse().map((v) => (
                    <tr key={v.id}>
                      <td className="cell-main nowrap" data-label="いつから">
                        {v.effective_from <= '0001-01-01' ? 'はじめから' : formatDate(v.effective_from)}
                      </td>
                      <td data-label="中身">
                        {v.summary}
                        {v.note && <div className="text-sm text-weak">{v.note}</div>}
                      </td>
                      <td className="text-sm" data-label="入れた人">{v.created_by}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </DataCards>
          </details>
          <p className="text-sm text-weak mb-0">
            {m.closed_note}
            {m.closed_months > 0 && `（いま締め済みの月は ${m.closed_months} 件です）`}
          </p>
        </>
      )}
    </div>
  )
}

/** 会社で使っている打刻の丸めの一覧と履歴（適用期間・理由・だれが）。 */
function RoundingCard({ r }: { r: RoundingOverview | null }) {
  if (!r) return null
  return (
    <div className="card">
      <h2>打刻の丸め</h2>
      {r.rules.length === 0 ? (
        <p>丸めは使っていません（既定です）。打刻した時刻のまま労働時間を数えます。</p>
      ) : (
        <>
          <p className="text-sm">
            丸めは「勤務の型」の版ごとに決めます。版は追記だけなので、下の一覧がそのまま丸めの履歴になります。
          </p>
          <DataCards>
            <table className="data cards">
              <thead>
                <tr><th>勤務の型</th><th>いつからいつまで</th><th>給与計算の丸め</th><th>表示だけの丸め</th><th>理由</th></tr>
              </thead>
              <tbody>
                {r.rules.map((x) => (
                  <tr key={x.version_id}>
                    <td className="cell-main" data-label="勤務の型">
                      {x.pattern_name}
                      {x.current && <> <Badge tone="blue">いま使っています</Badge></>}
                    </td>
                    <td className="nowrap" data-label="いつからいつまで">
                      {x.effective_from <= '0001-01-01' ? 'はじめから' : formatDate(x.effective_from)}
                      {' 〜 '}
                      {x.effective_to ? formatDate(x.effective_to) : '（いまも）'}
                    </td>
                    <td data-label="給与計算の丸め">
                      {x.payroll_text}
                      {x.one_sided && <> <Badge tone="red">一方的に不利</Badge></>}
                    </td>
                    <td data-label="表示だけの丸め">{x.display_text}</td>
                    <td className="text-sm" data-label="理由">
                      {x.reason || <span className="text-weak">（理由なし。古い設定）</span>}
                      <div className="text-weak">{x.created_by}</div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
          {r.rules.some((x) => x.one_sided && x.current) && (
            <Notice tone="danger" title="労働者に一方的に不利な丸めを使っています">
              <p className="mb-0">{r.one_sided_caution}</p>
            </Notice>
          )}
        </>
      )}
      <p className="text-sm text-weak">{r.caution}</p>
      <p className="text-sm text-weak">{r.display_note}</p>
      <p className="text-sm text-weak">{r.not_added}</p>
      <div className="btn-row mb-0">
        <Link to={r.where} className="btn">{r.where_label}を開く</Link>
      </div>
    </div>
  )
}

function LegalCard({ view }: { view: SettingsView }) {
  const l = view.legal
  return (
    <div className="card">
      <h2>法令上の基準（変更できません）</h2>
      <p className="text-sm">
        {l.name}（{l.effective_from} から適用・<strong>{l.confirmed_on} に確認</strong>）
      </p>
      <p className="text-sm text-weak">
        出典：{l.source_title}　<a href={l.source_url} target="_blank" rel="noreferrer">{l.source_url}</a>
      </p>
      {l.note && <p className="text-sm text-weak">{l.note}</p>}
      <div className="table-wrap">
        <table className="data">
          <thead><tr><th>項目</th><th>基準</th><th>根拠</th></tr></thead>
          <tbody>
            {l.values.map((v) => (
              <tr key={v.key}><td>{v.label}</td><td className="nowrap">{v.display}</td><td className="text-sm">{v.basis}</td></tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function CalendarCard({ canEdit }: { canEdit: boolean }) {
  const queryClient = useQueryClient()
  // 親機の時計・日本時間の今年（パソコンの時計がずれていても）
  const thisYear = Number(serverToday().slice(0, 4))
  const [year, setYear] = useState(thisYear)
  const [day, setDay] = useState('')
  const [kind, setKind] = useState<CalendarEntry['kind']>('holiday')
  const [name, setName] = useState('')
  const [importing, setImporting] = useState<HolidayList | null>(null)
  const [message, setMessage] = useState('')
  const confirm = useConfirmPopup()

  const cal = useQuery({
    queryKey: ['attendance-calendar', year],
    queryFn: () => api.get<{ items: CalendarEntry[] }>(`/api/attendance/calendar?from=${year}-01-01&to=${year}-12-31`),
  })
  const holidays = useQuery({
    queryKey: ['national-holidays', year],
    queryFn: () => api.get<HolidayList>(`/api/attendance/holidays?year=${year}`),
    enabled: canEdit,
  })

  const saveCal = useMutation({
    mutationFn: (body: { set: CalendarEntry[]; remove: string[] }) => api.put<{ message: string }>('/api/attendance/calendar', body),
    onSuccess: async (res) => {
      setMessage(res.message)
      setImporting(null)
      setDay('')
      setName('')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['attendance-calendar'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
      ])
    },
  })

  useEffect(() => setMessage(''), [year])
  const items = cal.data?.items ?? []
  const hol = holidays.data

  return (
    <div className="card">
      <h2>会社カレンダー</h2>
      <p className="text-sm text-weak">
        祝日や会社の休日（年末年始・夏季休業など）、休日の振替で出勤する日を登録します。曜日の設定より優先します。
      </p>
      <div className="btn-row" style={{ marginBottom: 12 }}>
        <button type="button" className="btn" onClick={() => setYear(year - 1)}>← {year - 1}年</button>
        <strong>{year}年</strong>
        <button type="button" className="btn" onClick={() => setYear(year + 1)}>{year + 1}年 →</button>
        {canEdit && hol && hol.items.length > 0 && (
          <button type="button" className="btn btn-save" onClick={() => setImporting(hol)}>
            {year}年の国民の祝日をまとめて入れる
          </button>
        )}
        {canEdit && hol && hol.items.length === 0 && (
          <span className="text-sm text-weak">{year}年の祝日は収録していません（収録: {(hol.years ?? []).join('・')}年）。</span>
        )}
      </div>
      {message && <p className="punch-message" role="status">✓ {message}</p>}
      <ErrorBox error={cal.error} />
      <ErrorBox error={saveCal.error} />

      {canEdit && (
        <div className="form-grid">
          <TextField label="日付" type="date" value={day} onChange={setDay} error={fieldError(saveCal.error, 'set[0]')} />
          <SelectField label="種類" value={kind} onChange={(v) => setKind(v as CalendarEntry['kind'])}
            options={Object.entries(KIND_LABELS).map(([value, label]) => ({ value, label }))} />
          <TextField label="名前（任意）" value={name} onChange={setName} placeholder="例）夏季休業" />
          <div className="field" style={{ alignSelf: 'end' }}>
            <button type="button" className="btn btn-save" disabled={!day || saveCal.isPending}
              onClick={async () => {
                // 同じ日にもう登録があれば、置き換える前に確かめる（表示中の年と違う日付もあるので、その日の登録を読み直す）
                let existing = items.find((c) => c.day === day)
                try {
                  existing = (await api.get<{ items: CalendarEntry[] }>(`/api/attendance/calendar?from=${day}&to=${day}`)).items.find((c) => c.day === day)
                } catch {
                  // 読めないときは、表示中の年の登録で判断する
                }
                // 名前の欄が空のまま置き換えるときは、前の名前を残す（種類だけ変えたいときに、名前が黙って消えないように）
                const keepName = name.trim() ? '' : (existing?.name ?? '')
                const nextName = name.trim() ? name : keepName
                if (existing) {
                  const ok = await confirm({
                    title: `${formatDate(day)} の登録を置き換えますか？`,
                    message: (
                      <p>
                        {formatDate(day)} は、すでに「{KIND_LABELS[existing.kind]}」{existing.name && `（${existing.name}）`}で登録されています。
                        「{KIND_LABELS[kind]}」{nextName && `（${nextName}）`}に置き換えます。
                        {keepName && `名前の欄が空なので、名前「${keepName}」はそのまま残します。`}
                      </p>
                    ),
                    confirmLabel: '置き換える', variant: 'save',
                  })
                  if (!ok) return
                }
                saveCal.mutate({ set: [{ day, kind, name: nextName }], remove: [] })
              }}>
              登録する
            </button>
          </div>
        </div>
      )}

      {cal.isLoading ? <Loading /> : items.length === 0 ? (
        <p className="text-weak">{year}年の登録はありません。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>日付</th><th>種類</th><th>名前</th><th></th></tr></thead>
            <tbody>
              {items.map((c) => (
                <tr key={c.day}>
                  <td className="nowrap">{formatDate(c.day)}（{WEEKDAYS[new Date(`${c.day}T00:00:00`).getDay()] ?? ''}）</td>
                  <td><Badge tone={c.kind === 'workday' ? 'blue' : c.kind === 'legal_holiday' ? 'red' : 'orange'}>{KIND_LABELS[c.kind]}</Badge></td>
                  <td>{c.name}</td>
                  <td className="actions">
                    {canEdit && (
                      <button type="button" className="btn btn-sm btn-outline-danger" disabled={saveCal.isPending}
                        onClick={async () => {
                          const ok = await confirm({
                            title: `${formatDate(c.day)} の会社カレンダーの登録を削除しますか？`,
                            message: <p>{formatDate(c.day)} の「{KIND_LABELS[c.kind]}」{c.name && `（${c.name}）`}の登録を削除します。この日は、曜日の設定どおりの扱いに戻ります。</p>,
                            confirmLabel: '削除する',
                          })
                          if (ok) saveCal.mutate({ set: [], remove: [c.day] })
                        }}>
                        削除
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {importing && (
        <ConfirmDialog
          title={`${importing.year}年の国民の祝日を会社の休日として入れますか？`}
          message={
            <>
              <p>次の {importing.items.length} 日を「会社の休日」として登録します（すでに登録した日は上書きします）。</p>
              <ul className="compact-list">
                {importing.items.map((h) => <li key={h.day}>{formatDate(h.day)} {h.name}</li>)}
              </ul>
              <p className="text-sm text-weak">出典：{importing.source}</p>
            </>
          }
          confirmLabel="祝日を入れる" variant="save" busy={saveCal.isPending} error={saveCal.error}
          onCancel={() => setImporting(null)}
          onConfirm={() => saveCal.mutate({ set: importing.items.map((h) => ({ day: h.day, kind: 'holiday', name: h.name })), remove: [] })}
        />
      )}
    </div>
  )
}
