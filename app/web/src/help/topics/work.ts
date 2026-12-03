/**
 * ヘルプ「全機能の操作方法」の項目を、上のメニューの順（販売・勤怠と休暇・予定と掲示板・ものづくりと管理・組織）にまとめる。
 * 業務ごとのファイル（work-*.ts）に書く。何人かで同時に書いても重ならないように、ファイルごとに受け持つ。
 */
import type { HelpTopic } from '../helpTypes'
import { WORK_SALES_TOPICS } from './work-sales'
// 業務のつながり（連携）
import { WORK_BIZLINK_TOPICS } from './work-bizlink'
// 資金繰り（売る側と買う側をまとめて見る）
import { WORK_CASHFLOW_TOPICS } from './work-cashflow'
// 販売のうち 2026-09-25 に足したもの（営業日報・定期請求）
import { WORK_SALES2_TOPICS } from './work-sales2'
// 買う側（仕入先・発注・入荷検収・仕入・買掛・支払）
import { WORK_PURCHASE_TOPICS } from './work-purchase'
import { WORK_PEOPLE_TOPICS } from './work-people'
import { WORK_SCHEDULE_TOPICS } from './work-schedule'
import { WORK_SCHEDULE_DELEGATION_TOPICS } from './work-schedule-delegation'
import { WORK_MAIL_TOPICS } from './work-mail'
import { WORK_OPS_TOPICS } from './work-ops'
import { WORK_ASSET_TOPICS } from './work-assets'
import { WORK_ORG_TOPICS } from './work-org'
import { WORK_ADMIN_TOPICS } from './work-admin'
import { WORK_LIBRARY_TOPICS } from './work-library'
import { WORK_ETRANS_TOPICS } from './work-etrans'
import { WORK_INTEGRATION_TOPICS } from './work-integration'
import { WORK_OUTBOUND_TOPICS } from './work-outbound'

export const WORK_TOPICS: HelpTopic[] = [
  ...WORK_SALES_TOPICS, ...WORK_SALES2_TOPICS, ...WORK_PURCHASE_TOPICS,
  ...WORK_PEOPLE_TOPICS, ...WORK_SCHEDULE_TOPICS, ...WORK_SCHEDULE_DELEGATION_TOPICS, ...WORK_MAIL_TOPICS,
  ...WORK_OPS_TOPICS, ...WORK_ASSET_TOPICS,
  ...WORK_ORG_TOPICS, ...WORK_ADMIN_TOPICS, ...WORK_LIBRARY_TOPICS, ...WORK_ETRANS_TOPICS,
  ...WORK_INTEGRATION_TOPICS, ...WORK_OUTBOUND_TOPICS, ...WORK_BIZLINK_TOPICS, ...WORK_CASHFLOW_TOPICS,
]
