package backup

// 世代を残す決まりの読み書きと、当てはめ。
//
// 決まりは、画面で決めたら業務データの場所の backup-protection.json に置く（暗号化の決めと同じファイル。DB には置かない。
// 前の時点の DB へ戻しても決まりが戻らず、世代を消しすぎないように）。画面で決めていなければ、設定ファイル（backup.retention）か既定。
// 決めのファイルを読めないときは、古い世代を 1 つも消さない（安全の側）。

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"gyomu/app/internal/timeutil"
)

// Retention は、いまの世代を残す決まりと、決めた場所（screen 画面・config 設定ファイル・default 既定）を返す。
func (m *Manager) Retention() (RetentionPolicy, string) {
	m.protMu.Lock()
	p, err := readProtection(m.dataDir)
	m.protMu.Unlock()
	if err == nil && p.Retention != nil && p.Retention.Validate() == nil {
		return *p.Retention, "screen"
	}
	return m.retention, m.retentionSource
}

// SetRetention は、世代を残す決まりを決める（backup-protection.json に置く）。決めのファイルを読めないときは決めない。
func (m *Manager) SetRetention(p RetentionPolicy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	m.protMu.Lock()
	defer m.protMu.Unlock()
	pf, err := readProtection(m.dataDir)
	if err != nil {
		return &Error{Kind: KindOther, Err: err,
			Message: "バックアップの決めのファイル（" + ProtectionFileName + "）を読めないため、世代を残す決まりを保存できません。",
			Remedy:  "先に「バックアップの暗号化」で決め直してください。"}
	}
	pf.Retention = &p
	if err := writeProtection(m.dataDir, pf); err != nil {
		return fmt.Errorf("世代を残す決まりを保存できません: %w", err)
	}
	return nil
}

// retentionForPrune は、古い世代を消すときの決まり（決めのファイルを読めなければ false。そのときは消さない）。
func (m *Manager) retentionForPrune() (RetentionPolicy, bool) {
	m.protMu.Lock()
	p, err := readProtection(m.dataDir)
	m.protMu.Unlock()
	if err != nil {
		return RetentionPolicy{}, false
	}
	if p.Retention != nil && p.Retention.Validate() == nil {
		return *p.Retention, true
	}
	return m.retention, true
}

// pruneTarget は、消すものの形（世代・前の形式の書庫）。
type pruneTarget struct {
	gen  bool
	path string
}

// retentionItems は、保存先の世代（と、includeLegacy なら前の形式の書庫 backup-*・pre-restore-*）を、決まりに照らす形にする。
// 壊れているもの・作った日時の分からないものは入れない（消さない）。
func (m *Manager) retentionItems(ctx context.Context, dir string, includeLegacy bool) ([]RetentionItem, map[string]pruneTarget) {
	recs := m.recordsByName(ctx)
	targets := map[string]pruneTarget{}
	var items []RetentionItem
	okRestore := func(r *archiveRecord) bool {
		return r != nil && r.VerifyOK.Valid && r.VerifyOK.Bool && r.TestRestoreOK.Valid && r.TestRestoreOK.Bool
	}
	for _, a := range scanGens(dir) {
		t := timeutil.ParseOrZero(a.CreatedAt)
		if a.broken != "" || t.IsZero() {
			continue
		}
		items = append(items, RetentionItem{Name: a.Name, At: t, Protected: a.PreRestore, Restorable: okRestore(recordBySHA(recs[a.Name], a.SHA256)),
			Manual: a.Kind == GenKindManual || a.Kind == GenKindUpdate})
		targets[a.Name] = pruneTarget{gen: true}
	}
	if includeLegacy {
		list, _ := scanDir(dir)
		for _, a := range list {
			t := timeutil.ParseOrZero(a.CreatedAt)
			if a.broken != "" || t.IsZero() || (!a.PreRestore && !strings.HasPrefix(a.Name, autoPrefix+"-")) {
				continue
			}
			r, _ := pickRecord(recs[a.Name], a.SizeBytes)
			items = append(items, RetentionItem{Name: a.Name, At: t, Protected: a.PreRestore, Restorable: okRestore(r)})
			targets[a.Name] = pruneTarget{path: a.Path}
		}
	}
	return items, targets
}

// pruneLocked は、いまの保存先で、決まりに照らして古い世代（前の形式の書庫も）を消し、使っていない塊を片付ける（opMu を持って呼ぶ）。
// 消せなかったものは注意として返す（作成は成功のまま）。
func (m *Manager) pruneLocked(ctx context.Context, dir string) []string {
	return m.pruneStore(ctx, dir, true)
}

// pruneStore は、dir で決まりに照らして古い世代を消し、掃除をする（includeLegacy なら前の形式の書庫も。写す先の媒体では、書庫には触らない）。
func (m *Manager) pruneStore(ctx context.Context, dir string, includeLegacy bool) []string {
	policy, ok := m.retentionForPrune()
	if !ok {
		return []string{"世代を残す決まり（" + ProtectionFileName + "）を読めないため、古い世代を消しませんでした。「バックアップの暗号化」で決め直してください。"}
	}
	items, targets := m.retentionItems(ctx, dir, includeLegacy)
	dec := SelectRetention(items, policy, m.loc)
	var warnings []string
	st := openStore(dir)
	for _, name := range dec.Delete {
		t := targets[name]
		var err error
		if t.gen {
			err = st.deleteGen(name)
		} else {
			err = removeFile(t.path)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("古い世代（%s）を消せませんでした（%v）。このままでは保存先の空きが減っていきます。", name, err))
			continue
		}
		slog.Info("世代を残す決まりに照らして、古い世代を消しました", "name", name, "policy", policy.String())
	}
	if st.present() {
		res, err := st.sweep(ctx, true)
		switch {
		case err != nil:
			warnings = append(warnings, "使っていない塊を片付けられませんでした（"+err.Error()+"）。次のバックアップのときに、もう一度片付けます。")
		case res.Deferred:
			slog.Info("ほかの作業が同じ保存先で動いていたため、使っていない塊の片付けは次の回にします", "dir", dir)
		default:
			warnings = append(warnings, res.Problems...)
			if res.RemovedBlobs > 0 || res.RemovedGens > 0 {
				slog.Info("使っていない塊・止まった作業の残りを片付けました", "blobs", res.RemovedBlobs, "bytes", res.FreedBytes, "generations", res.RemovedGens)
			}
		}
	}
	return warnings
}

// Prune は、いまの保存先で、世代を残す決まりに照らして古い世代を消し、使っていない塊を片付ける（消せなかったものの注意を返す）。
func (m *Manager) Prune(ctx context.Context) []string {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.format == FormatArchive {
		return m.rotate(m.BackupDir())
	}
	return m.pruneLocked(ctx, m.BackupDir())
}

// labelRetention は、一覧の世代に、残している理由を付ける（前の形式だけで作っているときは付けない）。
func (m *Manager) labelRetention(list []Archive) {
	if m.format == FormatArchive {
		return
	}
	policy, ok := m.retentionForPrune()
	if !ok {
		return
	}
	var items []RetentionItem
	for _, a := range list {
		t := timeutil.ParseOrZero(a.CreatedAt)
		if a.broken != "" || t.IsZero() || (a.Format != FormatStore && !a.PreRestore && !strings.HasPrefix(a.Name, autoPrefix+"-")) {
			continue
		}
		items = append(items, RetentionItem{Name: a.Name, At: t, Protected: a.PreRestore, Restorable: a.Restorable,
			Manual: a.Kind == GenKindManual || a.Kind == GenKindUpdate})
	}
	dec := SelectRetention(items, policy, m.loc)
	for i := range list {
		list[i].KeptFor = dec.Keep[list[i].Name]
	}
}

// recordBySHA は、名前の記録のうち、内容の記録の SHA-256 が同じもの（世代の記録）を返す（無ければ nil）。
func recordBySHA(recs []archiveRecord, sum string) *archiveRecord {
	if sum == "" {
		return nil
	}
	for i := range recs {
		if recs[i].SHA256 == sum {
			return &recs[i]
		}
	}
	return nil
}
