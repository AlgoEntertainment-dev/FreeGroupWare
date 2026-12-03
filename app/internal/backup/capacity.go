package backup

// 世代の置き場の大きさの見積もり。
//
// 式は、実際の仕組み（この package の作成・片付け）を縮めた量のデータで毎日動かした結果と照らしてある
// （capacity_sim_test.go）。
//
//   ファイル: いまのファイル F に、残っている世代どうしの間に入れ替わった分を足す。1 日に割合 c が入れ替わり（新しいファイルが入り、
//     同じだけ古いものが消える。消えるものは、どれとも決まらない）、残っている世代の古さを新しいほうから 0 = a0 < a1 < … とすると、
//     a(i) 日前の世代にあって a(i−1) 日前の世代に無いファイルは F × (1 − (1 − c)^(a(i) − a(i−1)))。
//     置き場のファイルの塊 = F × 置いたときの比 × (1 + Σ (1 − (1 − c)^(a(i) − a(i−1))))
//   データベース: 世代ごとに別の写しを縮めて置く（入れ替わりがあれば毎日違う）。残っている世代の数 × 縮めた大きさ
//   内容の記録・REFS: 残っている世代の数 × （ファイルの数 × 1 つあたり ＋ 1 世代あたり）
//   前の形式（比べるため）: 毎回すべてを 1 つの書庫にまとめ、新しいものから keep 個（既定 14）を残す。keep × （ファイル ＋ 縮めた DB）

import (
	"context"
	"errors"
	"math"
	"os"
	"sort"
	"time"

	"gyomu/app/internal/timeutil"
)

// CapacityParams は、見積もりの材料。
type CapacityParams struct {
	// FileBytes・FileCount は、生きているファイル（添付・共有資料〔すべての版〕・社内メールの添付）の元の大きさと数
	FileBytes int64 `json:"file_bytes"`
	FileCount int64 `json:"file_count"`
	// FileStoredRatio は、ファイルを置き場に置いたときの大きさの比（写真・PDF など、もう縮めてあるものは 1）
	FileStoredRatio float64 `json:"file_stored_ratio"`
	// DatabaseBytes・DatabaseStoredRatio は、データベースの写しの大きさと、縮めて置いたときの比
	DatabaseBytes       int64   `json:"database_bytes"`
	DatabaseStoredRatio float64 `json:"database_stored_ratio"`
	// ChangePerDay は、1 日に入れ替わる割合（0.01 = 1%）
	ChangePerDay float64 `json:"change_per_day"`
	// MetaBytesPerFile・MetaBytesPerGeneration は、世代ごとの内容の記録・REFS の、ファイル 1 つあたりと 1 世代あたりの大きさ
	MetaBytesPerFile       float64 `json:"meta_bytes_per_file"`
	MetaBytesPerGeneration int64   `json:"meta_bytes_per_generation"`
	// BlobOverheadBytes は、塊 1 つあたりの見出しの大きさ（暗号化しないとき 12・するとき 52）
	BlobOverheadBytes int64 `json:"blob_overhead_bytes"`
}

// ModelStoreBytes は、残っている世代の古さ（日）から、置き場の大きさを見積もる（上の式）。
func ModelStoreBytes(c CapacityParams, ages []int) int64 {
	if len(ages) == 0 {
		return 0
	}
	sorted := append([]int(nil), ages...)
	sort.Ints(sorted)
	union := 1.0
	for i := 1; i < len(sorted); i++ {
		union += 1 - math.Pow(1-c.ChangePerDay, float64(sorted[i]-sorted[i-1]))
	}
	files := float64(c.FileBytes)*c.FileStoredRatio*union + float64(c.FileCount)*union*float64(c.BlobOverheadBytes)
	dbs := float64(len(sorted))
	if c.ChangePerDay <= 0 {
		dbs = 1
	}
	db := dbs * float64(c.DatabaseBytes) * c.DatabaseStoredRatio
	meta := float64(len(sorted)) * (float64(c.FileCount)*c.MetaBytesPerFile + float64(c.MetaBytesPerGeneration))
	return int64(math.Round(files + db + meta))
}

// ModelLegacyBytes は、前の形式（毎回すべてを 1 つの書庫にまとめ、新しいものから kept 個を残す）の大きさを見積もる。
func ModelLegacyBytes(c CapacityParams, kept int) int64 {
	// 書庫の中の 1 ファイルあたりの見出し（zip のローカル・中央の見出しと名前）はおよそ 150 バイト
	per := float64(c.FileBytes)*c.FileStoredRatio + float64(c.DatabaseBytes)*c.DatabaseStoredRatio + float64(c.FileCount)*150
	return int64(math.Round(per * float64(kept)))
}

// capacityStart は、見積もりの暦の起点（日・週・月の境目の当たり方で数が変わるため、決まった日から数える）。
var capacityStart = time.Date(2026, 1, 5, 22, 0, 0, 0, timeutil.JST)

// ModelAt は、毎日 1 回作り続けて day 日目（はじめが 0 日目）の置き場の大きさと、残っている世代の数を見積もる。
func ModelAt(c CapacityParams, p RetentionPolicy, day int, loc *time.Location) (int64, int) {
	ages := keptAgesAfter(p, capacityStart.In(locOr(loc)), day, loc)
	return ModelStoreBytes(c, ages), len(ages)
}

// ModelSteady は、決まりどおりに作り続けて落ち着いたあと（1 年分の暦）の、置き場の大きさのいちばん大きいときと、そのときの世代の数・
// 残っている世代のいちばん古いものの古さ（日。1 年のうちでいちばん古いとき）。
func ModelSteady(c CapacityParams, p RetentionPolicy, loc *time.Location) (int64, int, int) {
	horizon := p.Daily + p.Weekly*7 + p.Monthly*31 + 31
	var peak int64
	gens, oldest := 0, 0
	for d := horizon; d < horizon+372; d++ {
		ages := keptAgesAfter(p, capacityStart.In(locOr(loc)), d, loc)
		if b := ModelStoreBytes(c, ages); b > peak {
			peak, gens = b, len(ages)
		}
		if a := ages[len(ages)-1]; a > oldest {
			oldest = a
		}
	}
	return peak, gens, oldest
}

func locOr(loc *time.Location) *time.Location {
	if loc == nil {
		return timeutil.JST
	}
	return loc
}

// CapacityPoint は、はじめから day 日目の見積もり。
type CapacityPoint struct {
	Day         int   `json:"day"`
	Bytes       int64 `json:"bytes"`
	Generations int   `json:"generations"`
}

// CapacityPrediction は、世代を残す決まりを変える前に出す、要る容量の見積もり。
type CapacityPrediction struct {
	Policy  RetentionPolicy `json:"policy"`
	Current RetentionPolicy `json:"current"`
	Params  CapacityParams  `json:"params"`
	// ChangeSource は、1 日に入れ替わる割合をどう決めたか（observed: いまの世代から・assumed: 世代が少ないため 1%/日と置いた）
	ChangeSource string `json:"change_source"`
	// SteadyBytes・SteadyGenerations は、決まりどおりに毎日作り続けたときの、置き場がいちばん大きいときの大きさと世代の数
	SteadyBytes       int64 `json:"steady_bytes"`
	SteadyGenerations int   `json:"steady_generations"`
	// OldestDays は、残っている世代のいちばん古いものが、何日前のものになるか（1 年のうちで、いちばん古いとき）
	OldestDays int `json:"oldest_days"`
	// CurrentPolicyBytes は、いまの決まりのままのときの同じ見積もり（比べるため）
	CurrentPolicyBytes int64 `json:"current_policy_bytes"`
	// At は、はじめから 0・7・30・90 日目の見積もり
	At []CapacityPoint `json:"at"`
	// StoredBytes は、いま保存先で使っている大きさ（世代の置き場と前の形式の書庫）
	StoredBytes int64 `json:"stored_bytes"`
	// WouldDelete・ReclaimBytes は、この決まりにすると次の片付けで消える世代と、空く見込みの大きさ
	WouldDelete  []string `json:"would_delete"`
	ReclaimBytes int64    `json:"reclaim_bytes"`
	// FreeBytes は保存先の空き（分からなければ -1）。NeedMoreBytes は、いちばん大きいときまでに、いまより要る大きさ
	FreeBytes     int64 `json:"free_bytes"`
	NeedMoreBytes int64 `json:"need_more_bytes"`
	// Fits は、いちばん大きいときまで保存先の空きが足りる見込み
	Fits bool `json:"fits"`
	// LegacyBytes は、前の形式（1 つのファイルを keep_generations 個）なら要った大きさ（比べるため）
	LegacyBytes int64    `json:"legacy_bytes"`
	Notes       []string `json:"notes"`
}

// defaultChangePerDay は、世代が少なくて入れ替わりの割合を測れないときに置く値（1%/日）。
const defaultChangePerDay = 0.01

// capacityParams は、いまの世代（無ければ、いまの業務データ）から、見積もりの材料を決める。
func (m *Manager) capacityParams() (CapacityParams, string) {
	c := CapacityParams{FileStoredRatio: 1, DatabaseStoredRatio: 0.4, ChangePerDay: defaultChangePerDay,
		MetaBytesPerFile: 140, MetaBytesPerGeneration: 16 << 10, BlobOverheadBytes: blobHeadLen}
	st := openStore(m.BackupDir())
	var commits []genCommit
	if gens, err := st.listGens(); err == nil {
		for _, g := range gens {
			if !g.Incomplete && g.Problem == "" && g.Commit.Kind != GenKindPreRestore {
				commits = append(commits, g.Commit)
			}
		}
	}
	sort.Slice(commits, func(i, j int) bool { return commits[i].CreatedAt > commits[j].CreatedAt })
	if len(commits) == 0 {
		for _, a := range m.fileAreas() {
			c.FileBytes += treeSize(a.dir)
			c.FileCount += int64(countFiles(a.dir))
		}
		c.DatabaseBytes = fileSize(m.dbPath) + fileSize(m.dbPath+"-wal")
		if m.ProtectionStatus().Encrypt {
			c.BlobOverheadBytes = blobHeadLen + blobKeyIDLen + blobSaltLen
		}
		return c, "assumed"
	}
	n := commits[0]
	c.FileBytes, c.FileCount, c.DatabaseBytes = n.FileBytes, int64(n.FileCount), n.DatabaseBytes
	if n.DatabaseBytes > 0 && n.DatabaseStoredBytes > 0 {
		c.DatabaseStoredRatio = float64(n.DatabaseStoredBytes) / float64(n.DatabaseBytes)
	}
	if n.Encrypted {
		c.BlobOverheadBytes = blobHeadLen + blobKeyIDLen + blobSaltLen
	}
	// 世代ごとの内容の記録・REFS・署名・書き終えた印の大きさは、いちばん新しい世代のものを測る
	var genBytes, refsBytes int64
	if entries, err := os.ReadDir(st.genDir(n.Name)); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && !e.IsDir() {
				genBytes += info.Size()
				if e.Name() == refsName {
					refsBytes = info.Size()
				}
			}
		}
	}
	switch {
	case n.FileCount > 0 && genBytes > 0:
		c.MetaBytesPerFile = float64(n.ManifestBytes+refsBytes) / float64(n.FileCount)
		c.MetaBytesPerGeneration = genBytes - n.ManifestBytes - refsBytes
	case genBytes > 0:
		c.MetaBytesPerFile, c.MetaBytesPerGeneration = 0, genBytes
	}
	// 1 日に入れ替わる割合: 続いた世代で新しく置いたファイルの元の大きさ ÷ ファイルの大きさ ÷ 間の日数（新しい 8 世代まで。
	// ほとんどすべてを置き直した世代〔はじめ・パスフレーズを決め直したあと〕は除く）
	var rates []float64
	for i := 0; i+1 < len(commits) && len(rates) < 8; i++ {
		a, b := commits[i], commits[i+1]
		ta, tb := timeutil.ParseOrZero(a.CreatedAt), timeutil.ParseOrZero(b.CreatedAt)
		days := ta.Sub(tb).Hours() / 24
		if a.FileBytes <= 0 || days < 0.5 || float64(a.NewFileBytes) > 0.5*float64(a.FileBytes) {
			continue
		}
		rates = append(rates, float64(a.NewFileBytes)/float64(a.FileBytes)/days)
	}
	if len(rates) < 2 {
		return c, "assumed"
	}
	sort.Float64s(rates)
	c.ChangePerDay = math.Min(math.Max(rates[len(rates)/2], 0.001), 0.5)
	return c, "observed"
}

// PredictCapacity は、世代を残す決まりを p にしたときの、要る容量を見積もる（決まりは変えない）。
func (m *Manager) PredictCapacity(ctx context.Context, p RetentionPolicy) (*CapacityPrediction, error) {
	return m.predictCapacityAt(ctx, m.BackupDir(), p)
}

// predictCapacityAt は、保存先を dir にしたときの、要る容量の見積もり（保存先を選ぶときに、選んだ場所の空き・いまある大きさで見積もる）。
// 見積もりの材料（業務のデータの大きさ・入れ替わりの割合）は、いまの保存先の世代から取る（業務のデータは保存先によらない）。
func (m *Manager) predictCapacityAt(ctx context.Context, dir string, p RetentionPolicy) (*CapacityPrediction, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	current, _ := m.Retention()
	c, source := m.capacityParams()
	out := &CapacityPrediction{Policy: p, Current: current, Params: c, ChangeSource: source, FreeBytes: -1, WouldDelete: []string{}}
	out.SteadyBytes, out.SteadyGenerations, out.OldestDays = ModelSteady(c, p, m.loc)
	out.CurrentPolicyBytes, _, _ = ModelSteady(c, current, m.loc)
	for _, d := range []int{0, 7, 30, 90} {
		b, n := ModelAt(c, p, d, m.loc)
		out.At = append(out.At, CapacityPoint{Day: d, Bytes: b, Generations: n})
	}
	out.LegacyBytes = ModelLegacyBytes(c, m.keepGens)
	stats, err := storeStats(dir)
	if err != nil && !errors.Is(err, context.Canceled) {
		out.Notes = append(out.Notes, "保存先の大きさを数えられませんでした: "+err.Error())
	}
	out.StoredBytes = stats.StoredBytes + stats.ArchiveBytes
	out.WouldDelete, out.ReclaimBytes = m.reclaimFor(ctx, dir, p)
	need := out.SteadyBytes - (out.StoredBytes - out.ReclaimBytes)
	if need < 0 {
		need = 0
	}
	out.NeedMoreBytes = need
	if free, err := m.freeBytes(dir); err == nil {
		out.FreeBytes = int64(free)
		out.Fits = free >= uint64(need+destReserve)
	} else {
		out.Fits = true
		out.Notes = append(out.Notes, "保存先の空きを調べられませんでした（媒体がつながっているかを確かめてください）。")
	}
	if source == "assumed" {
		out.Notes = append(out.Notes, "まだ世代が少ないため、1 日に入れ替わる割合を 1% と置いて見積もりました（世代がたまると、実際の割合で見積もります）。")
	} else {
		out.Notes = append(out.Notes, "1 日に入れ替わる割合は、いまの世代から測った値です。")
	}
	out.Notes = append(out.Notes,
		"変わっていないファイルは世代どうしで共有し、データベースは世代ごとに縮めて置く、として見積もりました（毎日 1 回作るとき）。",
		"業務のデータが増えると、見積もりも大きくなります。空きに余裕を持たせてください。")
	return out, nil
}

// reclaimFor は、決まりを p にしたとき、次の片付けで消える世代と、空く見込みの大きさ（その世代だけが使っている塊と書庫の大きさ）。
func (m *Manager) reclaimFor(ctx context.Context, dir string, p RetentionPolicy) ([]string, int64) {
	items, targets := m.retentionItems(ctx, dir, true)
	dec := SelectRetention(items, p, m.loc)
	if len(dec.Delete) == 0 {
		return []string{}, 0
	}
	del := map[string]bool{}
	var freed int64
	for _, n := range dec.Delete {
		del[n] = true
		if t := targets[n]; !t.gen {
			freed += fileSize(t.path)
		}
	}
	st := openStore(dir)
	gens, _ := st.listGens()
	keepRefs := map[string]bool{}
	delRefs := map[string]int64{}
	for _, g := range gens {
		if g.Incomplete {
			continue
		}
		refs, err := st.readRefs(g.Name, g.Commit)
		if err != nil {
			// 読めない世代の塊は、消さないものとして数える（空く見込みを大きく見せない）
			if rr, rerr := st.readRefsUnchecked(g.Name); rerr == nil {
				for _, r := range rr {
					keepRefs[r.Name] = true
				}
			}
			continue
		}
		for _, r := range refs {
			if del[g.Name] {
				delRefs[r.Name] = r.StoredBytes
			} else {
				keepRefs[r.Name] = true
			}
		}
	}
	for n, size := range delRefs {
		if !keepRefs[n] {
			freed += size
		}
	}
	return dec.Delete, freed
}
