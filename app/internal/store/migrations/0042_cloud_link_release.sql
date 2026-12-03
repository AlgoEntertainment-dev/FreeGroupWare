-- gyomu:change=transforming
-- =============================================================================
-- 0042 親機のライセンスの解除（R-26・docs/adr/0046）
--
--   * cloud_link.released_at・release_reason: この親機のライセンスを、契約・ライセンス用の管理クラウドで解除した時刻と理由
--     （erase＝会社のデータの全消去・transfer＝親機の入れ替え）。解除したら接続の秘密と証書を捨てる（cloudlink.Release）。
--     インストールトークンで有効にし直すと空に戻す
--   * 既存の表・データには触らない（列を足すだけ）
-- =============================================================================

ALTER TABLE cloud_link ADD COLUMN released_at TEXT NOT NULL DEFAULT '';
ALTER TABLE cloud_link ADD COLUMN release_reason TEXT NOT NULL DEFAULT '' CHECK (release_reason IN ('', 'erase', 'transfer'));
