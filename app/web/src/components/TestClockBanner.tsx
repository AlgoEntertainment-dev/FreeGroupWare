/**
 * 開発・検証用の「テスト用の時計」（gyomu -test-clock）で動いているときだけ、画面の上に案内を出す。
 *
 * - サーバーの bootstrap の test_clock が true のときだけ出す。ふだんの起動では出ない
 *   （テスト用の時計は起動の引数が要り、本番のデータの置き場所ではサーバーが起動を断る）
 * - 業務の時刻（サーバーの時計。打刻・締め・採番・休暇・期限はこの時刻で決まる）を日本時間で添える
 * - セッションの情報には手を入れず、bootstrap をここで読む（ログインの後の画面を開いたとき）
 */
import { useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import { formatBusinessTime } from './testClockTime'
import { Notice } from './ui'

interface TestClockBoot {
  test_clock?: boolean
  test_clock_now?: string
}

export function TestClockBanner() {
  const boot = useQuery({
    queryKey: ['bootstrap', 'test-clock'],
    queryFn: () => api.get<TestClockBoot>('/api/bootstrap'),
    staleTime: 5 * 60_000,
  })
  if (!boot.data?.test_clock) return null
  return (
    <Notice tone="warn" title="テスト用の時計で動いています">
      <p className="mb-0">
        業務の日時が実際の日時とずれています（画面を開いたときの業務の時刻: {formatBusinessTime(boot.data.test_clock_now)}）。
        打刻・締め・採番・休暇・期限の日時はこの時刻で決まります。開発・検証用のため、本番のデータでは使わないでください。
      </p>
    </Notice>
  )
}
