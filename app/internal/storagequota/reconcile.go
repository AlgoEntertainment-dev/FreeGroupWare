package storagequota

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"gyomu/app/internal/filestore"
	"gyomu/app/internal/timeutil"
)

// ReconcileItem は、照らし合わせで合わなかったファイル 1 つ。
type ReconcileItem struct {
	// Key は置き場の鍵（運用のコマンドだけで出す。画面・API には出さない）
	Key          string `json:"-"`
	Category     string `json:"category"`
	Month        string `json:"month"`
	FileID       string `json:"file_id"`
	RecordedSize int64  `json:"recorded_size"`
	ActualSize   int64  `json:"actual_size"`
	OwnerKind    string `json:"owner_kind,omitempty"`
	OwnerID      int64  `json:"owner_id,omitempty"`
}

// ReconcileReport は、置き場の一覧と記録（stored_file）の照らし合わせの結果（報告だけ。自動では消さない）。
type ReconcileReport struct {
	CheckedAt string `json:"checked_at"`
	StoreKind string `json:"store_kind"`
	// Records は確かめた記録（完全に消していないもの）の数、Objects は置き場にあったファイルの数
	Records int `json:"records"`
	Objects int `json:"objects"`
	// Missing は記録があるのに置き場に無いもの、Orphans は置き場にあるのに記録が無い（完全に消した）もの、
	// SizeMismatch は大きさが記録と違うもの（それぞれ最大 limit 件。数は *Count）
	Missing           []ReconcileItem `json:"missing"`
	Orphans           []ReconcileItem `json:"orphans"`
	SizeMismatch      []ReconcileItem `json:"size_mismatch"`
	MissingCount      int             `json:"missing_count"`
	OrphanCount       int             `json:"orphan_count"`
	SizeMismatchCount int             `json:"size_mismatch_count"`
}

// OK は、合わないものが無いかを返す。
func (r *ReconcileReport) OK() bool {
	return r.MissingCount == 0 && r.OrphanCount == 0 && r.SizeMismatchCount == 0
}

// describeKey は、鍵（{種類}/{年月}/{ID}.{拡張子}）から種類・年月・ファイル ID を取り出す。
func describeKey(key string) (category, month, fileID string) {
	parts := strings.Split(key, "/")
	if len(parts) >= 2 {
		rest := strings.Join(parts[1:], "/")
		if len(parts) >= 3 {
			month = parts[1]
		}
		return parts[0], month, FileIDFromStoredName(rest)
	}
	return "", "", key
}

// Reconcile は、置き場の一覧と記録を比べる（limit は種類ごとに並べる最大の数。0 なら 200）。何も消さない・直さない。
func (s *Service) Reconcile(ctx context.Context, limit int) (*ReconcileReport, error) {
	if limit <= 0 {
		limit = 200
	}
	if s.db == nil || s.st == nil {
		return nil, fmt.Errorf("照らし合わせに要る記録・置き場が組み立てられていません")
	}
	rep := &ReconcileReport{CheckedAt: timeutil.NowString(), StoreKind: s.st.Kind(),
		Missing: []ReconcileItem{}, Orphans: []ReconcileItem{}, SizeMismatch: []ReconcileItem{}}
	type rec struct {
		item   ReconcileItem
		purged bool
		seen   bool
	}
	byKey := map[string]*rec{}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT storage_key, category, file_id, stored_name, size_bytes, owner_kind, owner_id, purged_at IS NOT NULL
        FROM stored_file WHERE tenant_id = ?`, LocalTenant)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r rec
		var stored string
		if err := rows.Scan(&r.item.Key, &r.item.Category, &r.item.FileID, &stored, &r.item.RecordedSize, &r.item.OwnerKind,
			&r.item.OwnerID, &r.purged); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if i := strings.IndexByte(stored, '/'); i > 0 {
			r.item.Month = stored[:i]
		}
		rr := r
		byKey[r.item.Key] = &rr
		if !r.purged {
			rep.Records++
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	add := func(list *[]ReconcileItem, count *int, it ReconcileItem) {
		*count++
		if len(*list) < limit {
			*list = append(*list, it)
		}
	}
	err = s.st.List(ctx, "", func(info filestore.Info) error {
		rep.Objects++
		r, ok := byKey[info.Key]
		if !ok || r.purged {
			it := ReconcileItem{Key: info.Key, ActualSize: info.Size}
			it.Category, it.Month, it.FileID = describeKey(info.Key)
			if ok {
				it.RecordedSize, it.OwnerKind, it.OwnerID = r.item.RecordedSize, r.item.OwnerKind, r.item.OwnerID
			}
			add(&rep.Orphans, &rep.OrphanCount, it)
			return nil
		}
		r.seen = true
		if info.Size != r.item.RecordedSize {
			it := r.item
			it.ActualSize = info.Size
			add(&rep.SizeMismatch, &rep.SizeMismatchCount, it)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := byKey[k]
		if r.purged || r.seen {
			continue
		}
		add(&rep.Missing, &rep.MissingCount, r.item)
	}
	return rep, nil
}

// ExportWalk は、全データの書き出しに入れる種類 category のファイルを 1 つずつ渡す（name は保存名 {年月}/{ID}{拡張子}。
// open で置き場から読む）。完全に消したものは入れない。
func (s *Service) ExportWalk(ctx context.Context, category string, fn func(name string, open func() (io.ReadCloser, error)) error) error {
	if s.db == nil {
		return nil
	}
	type item struct{ stored, key string }
	var list []item
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT stored_name, storage_key FROM stored_file
        WHERE tenant_id = ? AND category = ? AND purged_at IS NULL ORDER BY stored_name`, LocalTenant, category)
	if err != nil {
		return err
	}
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.stored, &it.key); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, it)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, it := range list {
		key := it.key
		if err := fn(it.stored, func() (io.ReadCloser, error) {
			obj, err := s.st.Open(ctx, key, nil)
			if err != nil {
				return nil, err
			}
			return obj.Body, nil
		}); err != nil {
			return err
		}
	}
	return nil
}
