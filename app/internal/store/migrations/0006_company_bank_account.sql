-- 0006: 請求書に載せる振込先
--
-- 請求書には振込先の口座を書くのが一般的なため、会社情報に自由記入の欄を設ける。
-- 口座番号は業務データとして親機のローカル DB にだけ保存する（クラウドへは送らない）。
ALTER TABLE company ADD COLUMN bank_account TEXT NOT NULL DEFAULT '';
