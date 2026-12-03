-- =============================================================================
-- 0024: 広告なしプランの権利の証書（docs/adr/0025-ad-free-plan-signed-entitlement.md）
--   ・広告を消すかどうかは、クラウドが署名した権利の証書だけで決める。親機は実行ファイルに埋め込んだ公開鍵で
--     署名を確かめてから使う（使うたびに確かめ直す）。ここに残すのは、証書と、確かめた中身の控え（表示用）だけ
--   ・期限の判断には「これまでに見た最も新しい時刻」を使う（PC の時計を戻しても延ばせないように、ここに残す）
-- =============================================================================

-- 最後に受け取って確かめた証書（クラウドの署名つき。書き換えても、署名が合わなければ広告は消えない）
ALTER TABLE cloud_link ADD COLUMN entitlement_token TEXT NOT NULL DEFAULT '';

-- 確かめた証書の中身の控え（表示・調べ物用。広告を消すかどうかの判断には使わない）
ALTER TABLE cloud_link ADD COLUMN entitlement_claims_json TEXT NOT NULL DEFAULT '';

-- 最後に受け取った証書を使えなかった理由（管理者に見せる。使えたら空）
ALTER TABLE cloud_link ADD COLUMN entitlement_problem TEXT NOT NULL DEFAULT '';

-- これまでに見た最も新しい時刻（証書の発行の時刻・ライセンスの確認の時刻・PC の時刻の最大。RFC3339・UTC）
ALTER TABLE cloud_link ADD COLUMN clock_high_water_at TEXT NOT NULL DEFAULT '';
