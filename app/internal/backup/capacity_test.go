package backup_test

// 容量の見積もり: 式・暦・いまの世代から測る入れ替わりの割合・決まりを変えたときに消える世代と空く見込み・
// 保存先の空きとの比べ・見積もりだけでは決まりを変えないこと。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/timeutil"
)

func removeFileT(p string) error { return os.Remove(p) }

func TestCapacityModelFormula(t *testing.T) {
	c := backup.CapacityParams{FileBytes: 1000, FileCount: 10, FileStoredRatio: 1, DatabaseBytes: 100, DatabaseStoredRatio: 0.5, ChangePerDay: 0.1}
	for _, tc := range []struct {
		ages []int
		want int64
	}{
		{[]int{0}, 1000 + 50},                    // ファイルと、縮めた DB が 1 つ
		{[]int{0, 1}, 1000 + 100 + 2*50},         // 1 日の間に入れ替わった 10% が増える
		{[]int{2, 0}, 1000 + 190 + 2*50},         // 2 日の間なら 1 − 0.9^2 = 19%（並びは問わない）
		{[]int{0, 1, 9}, 1000 + 100 + 570 + 150}, // 1 − 0.9^8 ≒ 57%
	} {
		if got := backup.ModelStoreBytes(c, tc.ages); got != tc.want {
			t.Errorf("古さ %v: %d（期待 %d）", tc.ages, got, tc.want)
		}
	}
	c0 := c
	c0.ChangePerDay = 0
	if got := backup.ModelStoreBytes(c0, []int{0, 1, 2}); got != 1050 {
		t.Errorf("入れ替わりが無いとき（DB も 1 つ）: %d", got)
	}
	c.BlobOverheadBytes, c.MetaBytesPerFile, c.MetaBytesPerGeneration = 12, 100, 1000
	if got := backup.ModelStoreBytes(c, []int{0}); got != 1000+10*12+50+(10*100+1000) {
		t.Errorf("見出し・内容の記録を足したとき: %d", got)
	}
	if got := backup.ModelLegacyBytes(c, 14); got != 14*(1000+50+10*150) {
		t.Errorf("前の形式: %d", got)
	}
	if _, n := backup.ModelAt(c, backup.DefaultRetention, 0, timeutil.JST); n != 1 {
		t.Errorf("はじめの日の世代: %d", n)
	}
	b90, n90 := backup.ModelAt(c, backup.DefaultRetention, 90, timeutil.JST)
	if n90 < 9 || n90 > 14 {
		t.Errorf("90 日目の世代: %d", n90)
	}
	peak, gens, oldest := backup.ModelSteady(c, backup.DefaultRetention, timeutil.JST)
	if gens < 9 || gens > 14 || oldest < 29 || oldest > 62 || peak < b90 {
		t.Errorf("落ち着いたあと: 大きさ %d（90 日目 %d）・世代 %d・いちばん古い %d 日", peak, b90, gens, oldest)
	}
}

func TestPredictCapacityUsesObservedChangeAndShowsWhatWouldBeDeleted(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	free := uint64(1 << 40)
	mgr := s.mgr(func(o *backup.Options) {
		o.FreeBytes = func(string) (uint64, error) { return free, nil }
		o.KeepGens = 14 // 比べる前の形式は、既定の 14 世代
	})
	pred0, err := mgr.PredictCapacity(ctx, backup.DefaultRetention)
	if err != nil || pred0.ChangeSource != "assumed" || pred0.Params.ChangePerDay != 0.01 || pred0.SteadyBytes <= 0 || len(pred0.Notes) == 0 {
		t.Fatalf("世代が無いときの見積もり: %+v %v", pred0, err)
	}
	// 20 個のファイル（各 32KiB）から、毎日 1 つ（5%）を入れ替えて、10 日作る
	var live []string
	for i := 0; i < 20; i++ {
		rel := fmt.Sprintf("x/f%02d.pdf", i)
		s.write(s.attachDir, rel, string(randomBytes(t, 32<<10)))
		live = append(live, rel)
	}
	for d := 0; d < 10; d++ {
		if d > 0 {
			s.nextDay()
			if err := os.Remove(filepath.Join(s.attachDir, filepath.FromSlash(live[0]))); err != nil {
				t.Fatal(err)
			}
			live = live[1:]
			rel := fmt.Sprintf("x/n%02d.pdf", d)
			s.write(s.attachDir, rel, string(randomBytes(t, 32<<10)))
			live = append(live, rel)
		}
		mustCreate(t, mgr, fmt.Sprint(d))
	}
	pred, err := mgr.PredictCapacity(ctx, backup.DefaultRetention)
	if err != nil || pred.ChangeSource != "observed" || pred.Params.ChangePerDay < 0.03 || pred.Params.ChangePerDay > 0.08 {
		t.Fatalf("入れ替わりの割合（5%% のはず）: %+v %v", pred, err)
	}
	if pred.SteadyGenerations < 9 || pred.SteadyBytes <= 0 || !pred.Fits || len(pred.WouldDelete) != 0 || pred.LegacyBytes <= pred.SteadyBytes ||
		pred.StoredBytes <= 0 || len(pred.At) != 4 || pred.At[0].Generations != 1 {
		t.Errorf("既定の決まりの見積もり: %+v", pred)
	}
	// いまは 7 世代（9/4〜9/10。9/1〜9/3 は既定の決まりで作るたびに片付いた）。毎日 3 だけにすると、次の片付けで 4 つが消え、空く見込みが出る
	if n := len(mustList(t, mgr)); n != 7 {
		t.Fatalf("前提: いまの世代 %d", n)
	}
	small, err := mgr.PredictCapacity(ctx, backup.RetentionPolicy{Daily: 3})
	if err != nil || len(small.WouldDelete) != 4 || small.ReclaimBytes <= 0 || small.SteadyBytes >= pred.SteadyBytes || small.OldestDays != 2 {
		t.Errorf("毎日 3 の見積もり: %+v %v", small, err)
	}
	for _, n := range small.WouldDelete {
		if n >= "backup-20260908" {
			t.Errorf("新しい 3 日の世代を消す見積もりです: %v", small.WouldDelete)
		}
	}
	// 見積もりだけで、決まりは変わらない
	if p, src := mgr.Retention(); p != backup.DefaultRetention || src != "default" {
		t.Errorf("見積もりで決まりが変わりました: %+v %s", p, src)
	}
	if _, err := mgr.PredictCapacity(ctx, backup.RetentionPolicy{Daily: 0}); kindOf(err) != backup.KindInvalid {
		t.Errorf("範囲の外の決まり: %v", err)
	}
	// 保存先の空きが足りなければ、足りないと示す
	free = 1 << 10
	if p, err := mgr.PredictCapacity(ctx, backup.RetentionPolicy{Daily: 30, Weekly: 8, Monthly: 12}); err != nil || p.Fits || p.NeedMoreBytes <= 0 || p.FreeBytes != 1<<10 {
		t.Errorf("空きの足りない保存先: %+v %v", p, err)
	}
	free = 1 << 40
	// 決まりを決めると、次の作成から、その決まりで片付ける
	if err := mgr.SetRetention(backup.RetentionPolicy{Daily: 3}); err != nil {
		t.Fatal(err)
	}
	if p, src := mgr.Retention(); p != (backup.RetentionPolicy{Daily: 3}) || src != "screen" {
		t.Errorf("決めたあとの決まり: %+v %s", p, src)
	}
	s.nextDay()
	mustCreate(t, mgr, "11")
	if n := len(mustList(t, mgr)); n != 3 {
		t.Errorf("毎日 3 にしたあとの世代: %d", n)
	}
}
