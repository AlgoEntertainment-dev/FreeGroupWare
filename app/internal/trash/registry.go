package trash

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// Class は、削除の扱い。
type Class string

const (
	// ClassTrash は、ごみ箱に入れる（論理削除。戻せる。期限のあとに完全に消す）
	ClassTrash Class = "trash"
	// ClassCancel は、削除せずに業務の手続き（取消・無効化・逆の処理・訂正版・取下げ）で扱う
	ClassCancel Class = "cancel"
	// ClassKeep は、削除できない（法令・監査・整合のために残す記録）
	ClassKeep Class = "keep"
)

// Label は、表と画面に出す名前。
func (c Class) Label() string {
	switch c {
	case ClassTrash:
		return "ごみ箱"
	case ClassCancel:
		return "取消・無効化"
	default:
		return "削除不可"
	}
}

// Alternative は、削除の代わりの手続き（例: 請求書を取り消す）。
type Alternative struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// Path は、手続きをする画面（記録の ID を入れたもの）
	Path string `json:"path,omitempty"`
}

// 関連データの影響。
const (
	// EffectTogether は、一緒にごみ箱へ入る（一覧から見えなくなる。戻すと一緒に戻る）
	EffectTogether = "together"
	// EffectRemain は、そのまま残る（関係は残る）
	EffectRemain = "remain"
	// EffectBlocks は、削除（または完全削除）を止める
	EffectBlocks = "blocks"
	// EffectPurged は、完全削除で一緒に消える
	EffectPurged = "purged"
)

// Related は、影響する関連データ（種類・件数・例）。
type Related struct {
	Label    string   `json:"label"`
	Count    int      `json:"count"`
	Examples []string `json:"examples,omitempty"`
	Effect   string   `json:"effect"`
	Note     string   `json:"note,omitempty"`
}

// Refusal は、削除できない理由と代わりの手続き。
type Refusal struct {
	Reason       string        `json:"reason"`
	Remedy       string        `json:"remedy,omitempty"`
	Alternatives []Alternative `json:"alternatives,omitempty"`
}

// Blocked は、完全削除を止める理由（関連データが残る・消せない記録がある）。取引は巻き戻し、ごみ箱に残す。
type Blocked struct{ Reason string }

func (b *Blocked) Error() string { return b.Reason }

// FileRef は、取引のあとに消すファイル（業務データの場所の attachments・shared-documents からの相対の保存名）。
type FileRef struct {
	Area string
	Rel  string
}

// ファイルの置き場。
const (
	AreaAttachments     = "attachments"
	AreaSharedDocuments = "shared-documents"
)

// Hooks は、ほかの機能の決まりを使う確かめ（ごみ箱の包みから、その機能を直接呼ばないため。呼ぶ側が差し込む）。
type Hooks struct {
	// WorkLogDay は、作業の記録をその日に足してよいか（締めた月・勤怠の労働時間を超えない）
	WorkLogDay func(ctx context.Context, tx *sql.Tx, employeeID int64, date string, minutes int) error
	// ScheduleConflicts は、戻す予定（くり返しの回を含む）が、部屋・車のほかの予約と重ならないか
	ScheduleConflicts func(ctx context.Context, tx *sql.Tx, eventID int64) error
}

// Env は、戻す・完全削除の取引の中で、種類ごとの決まりに渡すもの。
type Env struct {
	Actor biz.Actor
	Now   string
	Hooks Hooks
	JobID string

	files    []FileRef
	together []childRef
}

type childRef struct {
	kind string
	ids  []int64
}

// AddFile は、取引のあとに消すファイルを加える（ほかの記録が同じファイルを使っていれば、消さない）。
func (e *Env) AddFile(area, rel string) {
	if rel == "" {
		return
	}
	e.files = append(e.files, FileRef{Area: area, Rel: rel})
}

// PurgedTogether は、一緒に消した子の記録（例: 案件と一緒に消した工程）のごみ箱の記録も「完全に削除した」にする。
func (e *Env) PurgedTogether(kind string, ids ...int64) {
	if len(ids) > 0 {
		e.together = append(e.together, childRef{kind: kind, ids: ids})
	}
}

// Doc は、種類の決まりと食い違ってはいけない列（inventory_test.go が確かめる）。
// 検索できる項目・関連データ・法令や監査で消せない情報・添付の実体の説明は、表のほうに書く。
type Doc struct {
	// Search は横断検索の対象か（○・×）
	Search string
	// Restore は、ごみ箱から戻せるか（○・×）、Purge は完全削除できるか（○・×・条件つき）
	Restore string
	Purge   string
}

// Kind は、1 つの種類の削除の決まり。
type Kind struct {
	Key   string
	Label string
	Class Class
	// Table は元の表（ごみ箱の種類だけ）
	Table string
	// Module は、その種類の機能（止めている会社では、ごみ箱にも出さない）
	Module string
	// ReadPerm は見る権限、DeletePerm は削除（ごみ箱に入れる）権限（削除の経路と同じ）
	ReadPerm   string
	DeletePerm string
	// ListPath は元の場所（一覧の画面）、RecordPath は記録の画面（%d に ID）
	ListPath   string
	RecordPath string
	// Origin は、元の場所の既定の文
	Origin string
	// Note は、取消・削除不可の理由（種類として）
	Note string
	// Alternatives は、削除の代わりの手続き（種類として）
	Alternatives []Alternative
	// Finalized は、記録ごとの削除できない理由（確定済み・連携済みなど。nil ならいつも Note と Alternatives）
	Finalized func(ctx context.Context, q store.Queryer, id int64) (*Refusal, error)
	// Related は、削除の前に出す関連データ
	Related func(ctx context.Context, q store.Queryer, id int64) ([]Related, error)
	// Restore は、戻す前の確かめと、戻す（deleted_at を消す）処理
	Restore func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error
	// Purge は、完全削除（行と、持ち物の子の行を物理的に消す。持ち物でない関連データが残るときは *Blocked）
	Purge func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error
	// PurgeOrder は、まとめて消すときの順（小さいほど先。子 → 親）
	PurgeOrder int
	// AttachmentOwner は、添付の持ち主の種類（完全削除で、その記録の添付の行とファイルも消す）
	AttachmentOwner string
	// NotificationSource は、お知らせの元の種類（完全削除で、その記録へのお知らせも消す）
	NotificationSource string
	// DeadlineSources は、期限通知の連携元（完全削除で、その記録の期限の項目も消す）
	DeadlineSources []string
	Doc             Doc
}

// Registry は、種類の一覧。
type Registry struct {
	list  []*Kind
	byKey map[string]*Kind
}

// NewRegistry は、種類の一覧を作る（鍵の重なりは誤り）。
func NewRegistry(kinds ...*Kind) (*Registry, error) {
	r := &Registry{byKey: map[string]*Kind{}}
	for _, k := range kinds {
		if k.Key == "" || k.Label == "" {
			return nil, fmt.Errorf("種類の鍵か名前がありません: %+v", k)
		}
		if _, dup := r.byKey[k.Key]; dup {
			return nil, fmt.Errorf("種類の鍵が重なっています: %s", k.Key)
		}
		if k.Class == ClassTrash && (k.Table == "" || k.Restore == nil || k.Purge == nil || k.ReadPerm == "" || k.DeletePerm == "") {
			return nil, fmt.Errorf("ごみ箱の種類 %s の決まりが足りません", k.Key)
		}
		r.byKey[k.Key] = k
		r.list = append(r.list, k)
	}
	return r, nil
}

// Get は種類を返す。
func (r *Registry) Get(key string) (*Kind, bool) {
	k, ok := r.byKey[key]
	return k, ok
}

// All は、すべての種類（表の順）。
func (r *Registry) All() []*Kind { return append([]*Kind{}, r.list...) }

// OfClass は、その扱いの種類。
func (r *Registry) OfClass(c Class) []*Kind {
	var out []*Kind
	for _, k := range r.list {
		if k.Class == c {
			out = append(out, k)
		}
	}
	return out
}

// SortForPurge は、まとめて消す順（子 → 親、同じなら ID の順）に並べる。
func (r *Registry) SortForPurge(items []*Item) {
	order := func(kind string) int {
		if k, ok := r.byKey[kind]; ok {
			return k.PurgeOrder
		}
		return 1 << 20
	}
	sort.SliceStable(items, func(i, j int) bool {
		oi, oj := order(items[i].Kind), order(items[j].Kind)
		if oi != oj {
			return oi < oj
		}
		return items[i].ID < items[j].ID
	})
}

var (
	defaultOnce sync.Once
	defaultReg  *Registry
)

// Default は、この製品の種類の一覧。
func Default() *Registry {
	defaultOnce.Do(func() {
		reg, err := NewRegistry(allKinds()...)
		if err != nil {
			panic(err)
		}
		defaultReg = reg
	})
	return defaultReg
}

// pathFor は、記録の画面の場所（%d に ID）。
func pathFor(format string, id int64) string {
	if format == "" || !strings.Contains(format, "%d") {
		return format
	}
	return fmt.Sprintf(format, id)
}

// RefusalFor は、取消・削除不可の種類、または削除を断った記録について、理由と代わりの手続きを返す。
func (k *Kind) RefusalFor(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	if k.Finalized != nil {
		ref, err := k.Finalized(ctx, q, id)
		if err != nil || ref != nil {
			return ref, err
		}
	}
	if k.Class == ClassTrash {
		return nil, nil
	}
	alts := make([]Alternative, 0, len(k.Alternatives))
	for _, a := range k.Alternatives {
		a.Path = pathFor(a.Path, id)
		alts = append(alts, a)
	}
	return &Refusal{Reason: k.Note, Alternatives: alts}, nil
}
