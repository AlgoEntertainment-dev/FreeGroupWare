package backup

// 次の担当（保存先のフォルダを選ぶ画面・復元の案内・新しい PC への復元）が使う口。
//
// 世代の置き場（形式 store）の世代:
//   - 一覧（論理の大きさ・増えた大きさ）: Manager.List（この PC の記録つき）・ListGenerationsAt（外付けの媒体など。記録とは照らさない）
//   - 世代ごとの実際の大きさ（その世代だけが使う大きさ）: Manager.StoreStats・StoreStatsAt
//   - 確かめ: Manager.VerifyGeneration（deep ならすべての塊の中身まで）・VerifyGenerationAt（DB を開く前・別の PC）
//   - 容量の見積もり: Manager.PredictCapacity（capacity.go）
//   - 復元: Manager.PrepareRestore（世代の名前をそのまま渡す）・PrepareStartFromBackup（ArchivePath に <フォルダ>\<世代の名前>）
//     → 次の起動の ApplyPendingRestoreDirs（前の形式と同じ流れ）
//   - 別の保存先へ写す（足りない塊だけ）: Manager.CopyGeneration（CopyTo と同じ）
//   - 消す: Manager.DeleteGeneration（塊は、どの世代も使わなくなったものだけを掃除で消す）
// 前の形式の書庫（.zip・.zip.enc）は、これまでの口（List・Verify・TestRestore・PrepareRestore・CopyTo・ListDir・InspectFile）で扱える。

import (
	"context"
	"path/filepath"
)

// Format は、いまの形式（FormatStore・FormatArchive）を返す。
func (m *Manager) Format() string { return m.format }

// StoreStats は、いまの保存先の世代の置き場の大きさ（論理の大きさ・実際に使っている大きさ・世代ごとの、その世代だけが使う大きさ）を返す。
func (m *Manager) StoreStats() (StoreStats, error) { return storeStats(m.BackupDir()) }

// ListGenerationsAt は、保存先 dir の世代を新しい順に返す（書き終えた印のあるものだけ。この PC の記録とは照らさない）。
func ListGenerationsAt(dir string) ([]Archive, error) {
	list := scanGens(filepath.Clean(dir))
	sortArchives(list)
	for i := range list {
		if list[i].broken != "" {
			list[i].State, list[i].StateMessage = StateBroken, list[i].broken
		}
	}
	return list, nil
}

// VerifyGenerationAt は、保存先 dir の世代を確かめる（deep なら、すべての塊を開いて中身の SHA-256 まで。この PC の鍵は使わないため、
// 暗号化していない世代の真正性は「確かめられない」）。何も書かない（書けない媒体では、作業の印も置かない）。
func VerifyGenerationAt(ctx context.Context, dir, name, passphrase string, deep bool) (*VerifyResult, error) {
	g, err := openGen(ctx, openStore(filepath.Clean(dir)), name, genOpen{passphrase: passphrase, maxExtract: defaultMaxExtract,
		maxSchema: latestSchema(), deep: deep, keys: newKeyCache()})
	if err != nil {
		return nil, err
	}
	g.Close()
	return g.res, nil
}

// VerifyGeneration は、いまの保存先の世代を確かめる。deep ならすべての塊の中身まで確かめて、この PC の記録に残す（Verify と同じ）。
// deep でなければ、書き終えた印・内容の記録・REFS と、塊があること・大きさだけを確かめる（速い。記録には残さない）。
func (m *Manager) VerifyGeneration(ctx context.Context, name, passphrase string, deep bool) (*VerifyResult, error) {
	if !isGenName(name) {
		return nil, &Error{Kind: KindInvalid, Message: "世代の名前ではありません: " + name}
	}
	if deep {
		return m.Verify(ctx, name, passphrase)
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	g, err := m.openGenByName(ctx, name, passphrase, false)
	if err != nil {
		return nil, err
	}
	g.Close()
	return g.res, nil
}
