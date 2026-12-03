/**
 * 業務のつながり（連携）の設定。2026-09-25 の持ち主の指示。
 *
 * **会社によって仕事の進め方が違います。**連携は選べるようにし、
 * 連携しなくても、それぞれの機能は単独で使えます。
 *
 * ここで「使う」にしていない連携は、作成・編集の画面に**選択肢自体を出しません**。
 * 連携しない人に、追加の入力を求めないためです。
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { bizLinkApi } from '../../api/bizlink'
import { Badge, EmptyState, ErrorBox, Loading, Notice } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'

export function BizLinkPage() {
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [actionError, setActionError] = useState<unknown>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['bizlinks'],
    queryFn: () => bizLinkApi.list(),
  })
  const save = useMutation({
    mutationFn: (v: { code: string; enabled: boolean; default_on: boolean }) =>
      bizLinkApi.update(v.code, { enabled: v.enabled, default_on: v.default_on }),
    onSuccess: (_res, v) => {
      setActionError(null)
      void qc.invalidateQueries({ queryKey: ['bizlinks'] })
      // ほかの画面は「使える連携の一覧」を見ているので、そちらも読み直させる
      void qc.invalidateQueries({ queryKey: ['bizlinks-active'] })
      feedback.succeed(v.enabled ? '使う設定にしました。' : '使わない設定にしました。')
    },
    onError: setActionError,
  })

  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>業務のつながり</h1>
      </header>

      <Notice tone="info" title="使う連携だけを選べます">
        <p>
          会社によって仕事の進め方は違います。使わない連携は「使わない」のままにしてください。
          <strong>連携しなくても、それぞれの機能はこれまでどおり単独で使えます。</strong>
        </p>
        <p>
          「使う」にすると、関係する画面に短い選択肢（例：「期限通知にも登録」）が出ます。
          <strong>これまでに入れた記録に、さかのぼって予定や通知を作ることはしません。</strong>
        </p>
        <p className="mb-0">
          <strong>「使わない」に戻すと、止まるのは「これから新しく結ぶ・作る」ことだけです。</strong>
          すでに結んだもの・すでに作った記録は、そのまま見られますし、直したり取り消したりもできます。
          1 件ずつ外したいときは、それぞれの画面の「結びを外す」「予定から外す」から行ってください。
        </p>
      </Notice>

      <ErrorBox error={error} />
      <ErrorBox error={actionError} />
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      {isLoading && <Loading />}

      {!isLoading && items.length === 0 && (
        <EmptyState title="使える連携がありません" hint="機能を増やすと、ここに連携が出ます。" />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>つながり</th><th>何ができるか</th><th>状態</th><th>最初のチェック</th><th></th>
              </tr>
            </thead>
            <tbody>
              {items.map((t) => (
                <tr key={t.code}>
                  <td>{t.name}</td>
                  <td>
                    <div className="text-sm">{t.description}</div>
                    {!t.available && (
                      <div className="text-sm" style={{ color: 'var(--danger)' }}>{t.unavailable_reason}</div>
                    )}
                  </td>
                  <td>
                    {t.enabled
                      ? <Badge tone="green">使う</Badge>
                      : <span className="text-weak">使わない</span>}
                  </td>
                  <td>
                    {t.enabled
                      ? (t.default_on
                          ? <span>はじめから入れる</span>
                          : <span className="text-weak">入れない</span>)
                      : <span className="text-weak">—</span>}
                  </td>
                  <td className="nowrap">
                    {t.enabled ? (
                      <>
                        <button
                          type="button" className="btn btn-sm" disabled={save.isPending}
                          onClick={() => save.mutate({ code: t.code, enabled: true, default_on: !t.default_on })}
                        >
                          {t.default_on ? 'はじめのチェックをやめる' : 'はじめからチェックを入れる'}
                        </button>{' '}
                        <button
                          type="button" className="btn btn-sm" disabled={save.isPending}
                          onClick={() => save.mutate({ code: t.code, enabled: false, default_on: false })}
                        >
                          使わない
                        </button>
                      </>
                    ) : (
                      <button
                        type="button" className="btn btn-sm btn-save"
                        disabled={save.isPending || !t.available}
                        onClick={() => save.mutate({ code: t.code, enabled: true, default_on: false })}
                      >
                        使う
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
