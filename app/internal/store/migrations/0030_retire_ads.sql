-- =============================================================================
-- 0030: 広告の廃止（docs/adr/0026-monthly-plan-trial-and-write-stop.md）
--   ・広告の匿名の利用者 ID を作る鍵（install_secret。平文の 16 進だった）と、広告のパーソナライズの設定（ads_personalized）を消す。
--     業務のデータ（社員・お客様・伝票・勤怠など）には触らない
--   ・「使う機能の選択」で広告を止めていた会社への知らせの印（ads.module_reenabled）を消す
--   ・広告のモジュール（ads）の行は、起動のときの同期で「使わなくなったモジュール」になる（行は消さない。modules.Sync）
--   ・権利の証書の列（entitlement_*・clock_high_water_at）は、月額の契約の証書（登録・変更ができる期限）に使い続ける。
--     前の広告なしプランの証書（ent1）はもう受け付けないため、控えを空にする（次のライセンスの確認で新しい証書を受け取る）
--   ・広告の表示の記録のファイル（adqueue.db）は、業務の DB とは別のファイルのため、起動のときに片付ける（cmd/gyomu）
-- =============================================================================

ALTER TABLE cloud_link DROP COLUMN install_secret;
ALTER TABLE cloud_link DROP COLUMN ads_personalized;

UPDATE cloud_link SET entitlement_token = '', entitlement_claims_json = '', entitlement_problem = ''
 WHERE entitlement_token LIKE 'ent1.%';

DELETE FROM app_setting WHERE key = 'ads.module_reenabled';
