import { DEMO_DOWNLOAD_URL } from './demoMode'

/** お試し版の画面のいちばん上に出す帯（見本であること・保存できないこと・入手先）。 */
export function DemoBanner() {
  return (
    <div className="demo-banner" role="note">
      <strong>お試し版</strong>
      <span>見本のデータで画面を触れます。保存・変更はできません（ログインも要りません）。</span>
      <a href={DEMO_DOWNLOAD_URL} target="_blank" rel="noopener noreferrer">インストール版（無料）を入手する →</a>
    </div>
  )
}
