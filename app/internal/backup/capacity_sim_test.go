package backup_test

// 容量の見積もりの式を、実際の仕組みで確かめる。
//
// 業務のデータを縮めた量で作り、同じ入れ替わり方で毎日変えながら、この package の作成・片付け（世代を残す決まりは既定の
// 毎日 7・毎週 4・毎月 3）を毎日動かして、置き場の大きさを測る。測った値と式（capacity.go）の値を比べ、ずれが決めた幅に入ることを
// 確かめる。そのうえで、式に本当の大きさ（10・25・50 GB）を入れて表を作る。
//
//	ふだんの試験（go test）: 小さな量で 40 日（TestCapacityModelMatchesEngine）
//	表を作り直すとき: GYOMU_BACKUP_SIM_OUT=<フォルダ> を付けて TestCapacitySimulation を動かす（<フォルダ>/measurements.json と table.md を書く。
//	  例: go test ./internal/backup/ -run TestCapacitySimulation -count=1 -timeout 60m）
//
// 入れ替わり方（1 日に割合 c）:
//	ファイル: でたらめに選んだ c × 数 のファイルを消し、同じ数の新しいファイル（中身は乱数。写真・PDF のような、縮まないもの）を足す
//	データベース: でたらめに選んだ c × 行数 の行の本文を、新しい文に書き換える（1 行およそ 300 バイトの日本語の文。行数は変えない）

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// simStart は、試しに動かす暦の起点（見積もりの式の暦と同じ。capacity.go の capacityStart）。
var simStart = time.Date(2026, 1, 5, 22, 0, 0, 0, timeutil.JST)

type simScenario struct {
	Name          string  `json:"name"`
	Label         string  `json:"label"`
	FileCount     int     `json:"file_count"`
	FileBytesEach int     `json:"file_bytes_each"`
	Rows          int     `json:"rows"`
	Change        float64 `json:"change_per_day"`
	Days          int     `json:"days"`
	LegacyDays    int     `json:"legacy_days"`
	Seed          int64   `json:"seed"`
}

type simPoint struct {
	Day              int   `json:"day"`
	Generations      int   `json:"generations"`
	Ages             []int `json:"ages"`
	StoreBytes       int64 `json:"store_bytes"`
	ModelBytes       int64 `json:"model_bytes"`
	LegacyBytes      int64 `json:"legacy_bytes,omitempty"`
	ModelLegacyBytes int64 `json:"model_legacy_bytes,omitempty"`
}

type simResult struct {
	Scenario simScenario           `json:"scenario"`
	Params   backup.CapacityParams `json:"params"`
	Points   []simPoint            `json:"points"`
	// MaxError・LegacyMaxError は、7 日目からの |式 − 測った値| ÷ 測った値 のいちばん大きいもの
	MaxError       float64 `json:"max_error"`
	LegacyMaxError float64 `json:"legacy_max_error"`
	Seconds        float64 `json:"seconds"`
}

var simWords = []string{"見積", "請求", "納品", "受注", "お客様", "工事", "部品", "点検", "修理", "打ち合わせ", "日程", "確認", "変更", "承認",
	"申請", "経費", "交通費", "備品", "在庫", "出荷", "入金", "支払", "締め", "月末", "担当", "営業", "製造", "品質", "検査", "報告",
	"株式会社", "有限会社", "様", "件", "円", "個", "台", "式", "東京", "大阪", "名古屋", "福岡", "札幌", "午前", "午後", "よろしくお願いします"}

// simText は、およそ n バイトの業務の文（言葉と数字）を作る。
func simText(rng *rand.Rand, n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(simWords[rng.Intn(len(simWords))])
		if rng.Intn(3) == 0 {
			fmt.Fprintf(&b, "%d", rng.Intn(100000))
		}
		b.WriteString(" ")
	}
	return b.String()
}

// dirBytes は、フォルダの中のファイルの大きさの合計。
func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

type simCommit struct {
	FileCount           int   `json:"file_count"`
	FileBytes           int64 `json:"file_bytes"`
	DatabaseBytes       int64 `json:"database_bytes"`
	DatabaseStoredBytes int64 `json:"database_stored_bytes"`
	ManifestBytes       int64 `json:"manifest_bytes"`
}

func relErr(model, measured int64) float64 {
	if measured == 0 {
		return 0
	}
	return math.Abs(float64(model-measured)) / float64(measured)
}

// runCapacitySim は、縮めたデータで実際の作成・片付けを毎日動かし、置き場の大きさを測って、式の値と並べる。
func runCapacitySim(t *testing.T, sc simScenario) simResult {
	t.Helper()
	started := time.Now()
	ctx := context.Background()
	p := crashLayout(t.TempDir())
	legacyDir := filepath.Join(p.data, "legacy-backups")
	for _, d := range []string{p.attach, p.shared, p.mail, p.backups, legacyDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db := openMigrated(t, p.db)
	t.Cleanup(func() { _ = db.Close() })
	testfixture.Company(t, db, "容量の試験の会社")
	clock := timeutil.NewManualClock(simStart)
	t.Cleanup(timeutil.Use(clock))
	rng := rand.New(rand.NewSource(sc.Seed))

	var live []string
	seq := 0
	newFile := func() {
		seq++
		rel := fmt.Sprintf("%07d.bin", seq)
		buf := make([]byte, sc.FileBytesEach)
		_, _ = rng.Read(buf)
		if err := os.WriteFile(filepath.Join(p.attach, rel), buf, 0o600); err != nil {
			t.Fatal(err)
		}
		live = append(live, rel)
	}
	for i := 0; i < sc.FileCount; i++ {
		newFile()
	}
	if _, err := db.Write().ExecContext(ctx, `CREATE TABLE sim_record (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	writeRows := func(ids []int) {
		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sim_record (id, body) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET body = excluded.body`,
				id, simText(rng, 300)); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	all := make([]int, sc.Rows)
	for i := range all {
		all[i] = i + 1
	}
	writeRows(all)

	big := func(string) (uint64, error) { return 1 << 50, nil }
	opts := backup.Options{DB: db, DataDir: p.data, DatabasePath: p.db, AttachmentDir: p.attach, SharedDocumentDir: p.shared,
		MailAttachmentDir: p.mail, BackupDir: p.backups, AppVersion: "sim", Format: backup.FormatStore, FreeBytes: big}
	mgr := backup.NewManager(opts)
	lo := opts
	lo.BackupDir, lo.Format, lo.KeepGens = legacyDir, backup.FormatArchive, 14
	legacy := backup.NewManager(lo)

	nFiles := int(math.Round(sc.Change * float64(sc.FileCount)))
	nRows := int(math.Round(sc.Change * float64(sc.Rows)))
	res := simResult{Scenario: sc}
	var dbBytes, dbStored int64
	var last simCommit
	var lastName string
	for day := 0; day < sc.Days; day++ {
		if day > 0 {
			clock.Set(simStart.AddDate(0, 0, day))
			for i := 0; i < nFiles; i++ {
				j := rng.Intn(len(live))
				if err := os.Remove(filepath.Join(p.attach, live[j])); err != nil {
					t.Fatal(err)
				}
				live[j] = live[len(live)-1]
				live = live[:len(live)-1]
			}
			for i := 0; i < nFiles; i++ {
				newFile()
			}
			ids := make([]int, nRows)
			for i := range ids {
				ids[i] = rng.Intn(sc.Rows) + 1
			}
			writeRows(ids)
		}
		a, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true})
		if err != nil {
			t.Fatalf("%d 日目の作成: %v", day, err)
		}
		pt := simPoint{Day: day, StoreBytes: dirBytes(filepath.Join(p.backups, backup.StoreDirName)),
			Ages: backup.KeptAgesForTest(backup.DefaultRetention, simStart, day, timeutil.JST)}
		list, err := mgr.List()
		if err != nil {
			t.Fatal(err)
		}
		pt.Generations = len(list)
		if day < sc.LegacyDays {
			if _, err := legacy.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil {
				t.Fatalf("%d 日目の前の形式の作成: %v", day, err)
			}
			pt.LegacyBytes = dirBytes(legacyDir)
		}
		raw, err := os.ReadFile(filepath.Join(genDir(p.backups, a.Name), "COMMIT.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &last); err != nil {
			t.Fatal(err)
		}
		lastName = a.Name
		dbBytes += last.DatabaseBytes
		dbStored += last.DatabaseStoredBytes
		res.Points = append(res.Points, pt)
	}
	// 測った値から、式の材料を決める（DB は全世代の平均、内容の記録と REFS は最後の世代から）
	gd := genDir(p.backups, lastName)
	refs, _ := os.Stat(filepath.Join(gd, "REFS"))
	perFileMeta := float64(last.ManifestBytes + refs.Size())
	c := backup.CapacityParams{
		FileBytes: last.FileBytes, FileCount: int64(last.FileCount), FileStoredRatio: 1, BlobOverheadBytes: 12,
		DatabaseBytes: dbBytes / int64(sc.Days), DatabaseStoredRatio: float64(dbStored) / float64(dbBytes),
		ChangePerDay: float64(nFiles) / float64(sc.FileCount), MetaBytesPerFile: perFileMeta / float64(last.FileCount),
		MetaBytesPerGeneration: dirBytes(gd) - last.ManifestBytes - refs.Size(),
	}
	res.Params = c
	for i := range res.Points {
		pt := &res.Points[i]
		pt.ModelBytes = backup.ModelStoreBytes(c, pt.Ages)
		if pt.LegacyBytes > 0 {
			pt.ModelLegacyBytes = backup.ModelLegacyBytes(c, min(pt.Day+1, 14))
		}
		if pt.Day >= 7 {
			res.MaxError = math.Max(res.MaxError, relErr(pt.ModelBytes, pt.StoreBytes))
			if pt.LegacyBytes > 0 {
				res.LegacyMaxError = math.Max(res.LegacyMaxError, relErr(pt.ModelLegacyBytes, pt.LegacyBytes))
			}
		}
	}
	res.Seconds = time.Since(started).Seconds()
	return res
}

// checkSim は、仕組みの残した世代の数が式の暦と同じで、式のずれが幅に入ることを確かめる。
func checkSim(t *testing.T, res simResult, tol float64) {
	t.Helper()
	for _, pt := range res.Points {
		if pt.Generations != len(pt.Ages) {
			t.Errorf("%s %d 日目: 仕組みが残した世代 %d・式の暦 %d（%v）", res.Scenario.Name, pt.Day, pt.Generations, len(pt.Ages), pt.Ages)
		}
	}
	if res.MaxError > tol || res.LegacyMaxError > tol {
		for _, pt := range res.Points {
			t.Logf("%d 日目: 世代 %d・測った %d・式 %d（前の形式 測った %d・式 %d）", pt.Day, pt.Generations, pt.StoreBytes, pt.ModelBytes, pt.LegacyBytes, pt.ModelLegacyBytes)
		}
		t.Errorf("%s: 式のずれ %.1f%%・前の形式 %.1f%%（幅 %.0f%%）", res.Scenario.Name, res.MaxError*100, res.LegacyMaxError*100, tol*100)
	}
}

// 小さな量で 40 日動かし、式が実際の仕組みと合うこと（ふだんの試験）。
func TestCapacityModelMatchesEngine(t *testing.T) {
	res := runCapacitySim(t, simScenario{Name: "ci", FileCount: 200, FileBytesEach: 8 << 10, Rows: 1500, Change: 0.05, Days: 40, LegacyDays: 16, Seed: 1})
	checkSim(t, res, 0.10)
}

// 表を作り直すときだけ動かす（縮めた量で 91 日。数分かかる）。
func TestCapacitySimulation(t *testing.T) {
	out := os.Getenv("GYOMU_BACKUP_SIM_OUT")
	if out == "" {
		t.Skip("表を作り直すときだけ（GYOMU_BACKUP_SIM_OUT=<フォルダ>）")
	}
	scenarios := []simScenario{
		{Name: "a-1", Label: "（a）添付が中心・1%/日", FileCount: 900, FileBytesEach: 20 << 10, Rows: 6000, Change: 0.01, Days: 91, LegacyDays: 16, Seed: 11},
		{Name: "a-5", Label: "（a）添付が中心・5%/日", FileCount: 900, FileBytesEach: 20 << 10, Rows: 6000, Change: 0.05, Days: 91, LegacyDays: 16, Seed: 12},
		{Name: "b-1", Label: "（b）小さな記録が多い・1%/日", FileCount: 100, FileBytesEach: 20 << 10, Rows: 54000, Change: 0.01, Days: 91, LegacyDays: 16, Seed: 13},
		{Name: "b-5", Label: "（b）小さな記録が多い・5%/日", FileCount: 100, FileBytesEach: 20 << 10, Rows: 54000, Change: 0.05, Days: 91, LegacyDays: 16, Seed: 14},
	}
	var results []simResult
	for _, sc := range scenarios {
		res := runCapacitySim(t, sc)
		checkSim(t, res, 0.10)
		t.Logf("%s: %.0f 秒・式のずれ %.2f%%・前の形式 %.2f%%", sc.Name, res.Seconds, res.MaxError*100, res.LegacyMaxError*100)
		results = append(results, res)
	}
	doc := simDoc{GeneratedAt: time.Now().UTC().Format(time.RFC3339), GoVersion: runtime.Version(), OS: runtime.GOOS + "/" + runtime.GOARCH,
		Policy: backup.DefaultRetention, Start: simStart.Format(time.RFC3339), Results: results}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "measurements.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "table.md"), []byte(capacityTable(results)), 0o644); err != nil {
		t.Fatal(err)
	}
}

type simDoc struct {
	GeneratedAt string                 `json:"generated_at"`
	GoVersion   string                 `json:"go_version"`
	OS          string                 `json:"os"`
	Policy      backup.RetentionPolicy `json:"policy"`
	Start       string                 `json:"start"`
	Results     []simResult            `json:"results"`
}

// fullScale は、本当の大きさの材料（縮めて測った比を使い、大きさだけを本当の値にする）。
func fullScale(measured backup.CapacityParams, totalGB float64, fileShare float64, fileBytesEach float64, change float64) backup.CapacityParams {
	total := totalGB * 1e9
	c := measured
	c.FileBytes = int64(total * fileShare)
	c.FileCount = int64(math.Round(total * fileShare / fileBytesEach))
	c.DatabaseBytes = int64(total * (1 - fileShare))
	c.ChangePerDay = change
	return c
}

// capacityTable は、測った比から、本当の大きさ（10・25・50 GB）の表を作る（GB は 10 億バイト。かっこの中は、残っている世代・書庫の数）。
func capacityTable(results []simResult) string {
	byName := map[string]simResult{}
	for _, r := range results {
		byName[r.Scenario.Name] = r
	}
	gb := func(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }
	types := []struct {
		key, label string
		share      float64
		each       float64
	}{{"a", "（a）添付が中心", 0.9, 1e6}, {"b", "（b）小さな記録が多い", 0.1, 64e3}}
	changes := []struct {
		key   string
		value float64
	}{{"1", 0.01}, {"5", 0.05}}
	days := []int{0, 7, 30, 90}
	var b strings.Builder
	b.WriteString("世代の置き場（既定の決まり 毎日 7・毎週 4・毎月 3。かっこの中は、残っている世代の数）\n\n")
	b.WriteString("| 業務データ | 型 | 入れ替わり | はじめ | 7 日目 | 30 日目 | 90 日目 |\n")
	b.WriteString("|---|---|---|---|---|---|---|\n")
	for _, size := range []float64{10, 25, 50} {
		for _, typ := range types {
			for _, ch := range changes {
				r, ok := byName[typ.key+"-"+ch.key]
				if !ok {
					continue
				}
				c := fullScale(r.Params, size, typ.share, typ.each, ch.value)
				var cells []string
				for _, day := range days {
					bytes, gens := backup.ModelAt(c, backup.DefaultRetention, day, timeutil.JST)
					cells = append(cells, fmt.Sprintf("%s（%d）", gb(bytes), gens))
				}
				fmt.Fprintf(&b, "| %.0f GB | %s | %.0f%%/日 | %s |\n", size, typ.label, ch.value*100, strings.Join(cells, " | "))
			}
		}
	}
	b.WriteString("\n前の形式（毎回すべてを 1 つの書庫にし、新しいものから 14 個を残す。入れ替わりの割合には依らない。かっこの中は、残っている書庫の数）\n\n")
	b.WriteString("| 業務データ | 型 | はじめ | 7 日目 | 30 日目 | 90 日目 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, size := range []float64{10, 25, 50} {
		for _, typ := range types {
			r, ok := byName[typ.key+"-1"]
			if !ok {
				continue
			}
			c := fullScale(r.Params, size, typ.share, typ.each, 0.01)
			var cells []string
			for _, day := range days {
				kept := min(day+1, 14)
				cells = append(cells, fmt.Sprintf("%s（%d）", gb(backup.ModelLegacyBytes(c, kept)), kept))
			}
			fmt.Fprintf(&b, "| %.0f GB | %s | %s |\n", size, typ.label, strings.Join(cells, " | "))
		}
	}
	return b.String()
}
