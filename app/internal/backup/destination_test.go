package backup_test

// バックアップの保存先を確かめる・変える・状態・つながり直しの作り直し。
//
// 本物の媒体を抜き差しする代わりに、保存先の確かめ（SetProbeDestForTest）を差し替えて「媒体が外れた」「つなぎ直した」を模し、
// 保存先のフォルダの名前を変えて「媒体ごと無くなった」ことにする。使っていないドライブの文字での本物の「見つからない」は、
// failure_test.go の TestMissingDestinationIsExplained で確かめている。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/datalocation"
)

// destSys は、置けない場所を決める環境の差し替え（環境変数だけを決める。試験の一時フォルダを保存先に選べるように）。
type destSys map[string]string

func (destSys) DriveType(string) (datalocation.DriveKind, error) { return datalocation.DriveFixed, nil }
func (destSys) ExternalBus(string) (bool, error)                 { return false, nil }
func (destSys) FileSystem(string) (string, error)                { return "NTFS", nil }
func (destSys) FreeBytes(string) (uint64, error)                 { return 100 << 30, nil }
func (destSys) SharedFolders() ([]string, error)                 { return nil, nil }
func (s destSys) Env(k string) string                            { return s[k] }

// destManager は、世代の置き場（いまの既定の形式）で作る Manager。
func (e *testEnv) destManager(adjust ...func(*backup.Options)) *backup.Manager {
	return e.manager(append([]func(*backup.Options){func(o *backup.Options) { o.Format = backup.FormatStore }}, adjust...)...)
}

// destLevel は、確かめ key の段階（無ければ空）と、その文。
func destLevel(c backup.DestinationCheck, key string) string {
	for _, it := range c.Items {
		if it.Key == key {
			return it.Level
		}
	}
	return ""
}

func destMessage(c backup.DestinationCheck, key string) string {
	for _, it := range c.Items {
		if it.Key == key {
			return it.Message
		}
	}
	return ""
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func genNamesIn(t *testing.T, dir string) []string {
	t.Helper()
	list, err := backup.ListGenerationsAt(dir)
	if err != nil {
		t.Fatalf("世代を読めません（%s）: %v", dir, err)
	}
	var out []string
	for _, a := range list {
		out = append(out, a.Name)
	}
	return out
}

// 選んだ場所に、書き込み・読み戻し・一時ファイル・上書きしない名前の付け替えを試す。確かめるだけでは何も残さない（作ったフォルダも片付ける）。
func TestCheckDestinationTriesTheStoreAndLeavesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.destManager()
	parent := filepath.Join(t.TempDir(), "USBメモリ")
	dir := filepath.Join(parent, "バックアップ")
	chk := m.CheckDestination(ctx, dir, backup.DestinationOptions{System: destSys{}})
	if !chk.OK || !chk.Tested || chk.Path != dir || chk.Adjusted {
		t.Fatalf("確かめの結果: %+v", chk)
	}
	for _, k := range []string{"place", "forbidden", "media", "space", "temp", "write", "read", "rename"} {
		if lv := destLevel(chk, k); lv != backup.CheckOK {
			t.Errorf("確かめ %s: %q（%s）", k, lv, destMessage(chk, k))
		}
	}
	// 業務データと同じディスク（試験の一時フォルダ）は、使えるが注意として出す
	if lv := destLevel(chk, "same_disk"); lv != backup.CheckWarn || !chk.SameDisk {
		t.Errorf("同じディスクの注意: %q %v", lv, chk.SameDisk)
	}
	if chk.FreeBytes <= 0 || chk.NeedFirstBytes <= 0 || chk.Media != backup.MediaInternal || chk.MediaLabel == "" {
		t.Errorf("空き・要る容量・媒体: %+v", chk)
	}
	if pathExists(parent) {
		t.Errorf("確かめのために作ったフォルダが残っています: %s", parent)
	}
	if m.BackupDir() != e.backupDir {
		t.Error("確かめただけで保存先が変わりました")
	}
}

// 置けない場所・形の違う場所・使えない媒体・空きの足りない媒体・許可していない NAS は、確かめで断る（そのときは何も書かない）。
func TestCheckDestinationRefusesUnusablePlaces(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	oneDrive := filepath.Join(t.TempDir(), "OneDrive")
	sys := destSys{"OneDrive": oneDrive}
	m := e.destManager()
	for _, c := range []struct{ name, path, key string }{
		{"空", "", "place"},
		{"ドライブ名の無い場所", `バックアップ`, "place"},
		{`\\?\ の形`, `\\?\C:\バックアップ`, "place"},
		{"共有の名前の無い NAS", `\\nas01`, "place"},
		{"業務データのフォルダの中", filepath.Join(e.attachDir, "バックアップ"), "forbidden"},
		{"OneDrive の中", filepath.Join(oneDrive, "バックアップ"), "forbidden"},
	} {
		chk := m.CheckDestination(ctx, c.path, backup.DestinationOptions{System: sys})
		if chk.OK || chk.Tested || destLevel(chk, c.key) != backup.CheckNG {
			t.Errorf("%s: %+v", c.name, chk)
		}
	}
	if pathExists(filepath.Join(e.attachDir, "バックアップ")) {
		t.Error("断った場所にフォルダを作りました")
	}

	// CD・DVD のドライブは使えない
	cd := e.destManager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			return backup.VolumeInfo{Path: p, Root: `E:\`, Kind: "cdrom"}, nil
		}
	})
	if chk := cd.CheckDestination(ctx, filepath.Join(t.TempDir(), "x"), backup.DestinationOptions{System: sys}); chk.OK || destLevel(chk, "media") != backup.CheckNG {
		t.Errorf("CD・DVD: %+v", chk)
	}

	// 空きが足りなければ使えない（はじめのバックアップに要る見込みより少ない）
	tiny := e.destManager(func(o *backup.Options) { o.FreeBytes = func(string) (uint64, error) { return 1 << 10, nil } })
	if chk := tiny.CheckDestination(ctx, filepath.Join(t.TempDir(), "小さい媒体"), backup.DestinationOptions{System: sys}); chk.OK ||
		destLevel(chk, "space") != backup.CheckNG {
		t.Errorf("空きの足りない媒体: %+v", chk)
	}

	// ドライブの直下を選んだら、その下のフォルダにする（何も書かない確かめで試す）
	root := filepath.VolumeName(e.dataDir) + `\`
	if chk := m.CheckDestination(ctx, root, backup.DestinationOptions{System: sys, FolderName: "試験のバックアップ", SkipTests: true}); !chk.Adjusted ||
		chk.Path != filepath.Join(root, "試験のバックアップ") || chk.Tested {
		t.Errorf("ドライブの直下: %+v", chk)
	}

	// USB メモリ・SD カード（取り外せる媒体）は使える
	usb := e.destManager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			return backup.VolumeInfo{Path: p, Root: filepath.VolumeName(p) + `\`, Kind: "removable", Label: "USB-A", Serial: "1234-ABCD"}, nil
		}
	})
	if chk := usb.CheckDestination(ctx, filepath.Join(t.TempDir(), "USB"), backup.DestinationOptions{System: sys}); !chk.OK ||
		chk.Media != backup.MediaExternal || !strings.Contains(chk.MediaLabel, "取り外せる") {
		t.Errorf("取り外せる媒体: %+v", chk)
	}

	// NAS は、設定ファイルの backup.allowed_network_paths に書いた場所（とその下）だけ。ネットワークドライブは、つないだ先で決める
	nas := e.destManager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			return backup.VolumeInfo{Path: p, Root: filepath.VolumeName(p) + `\`, Kind: "remote"}, nil
		}
		o.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	})
	unc := `\\nas.invalid\backup\バックアップ`
	if chk := nas.CheckDestination(ctx, unc, backup.DestinationOptions{System: sys, SkipTests: true}); chk.OK || destLevel(chk, "media") != backup.CheckNG ||
		!strings.Contains(destMessage(chk, "media"), "allowed_network_paths") {
		t.Errorf("許可していない NAS: %+v", chk)
	}
	allowed := backup.DestinationOptions{System: sys, SkipTests: true, AllowedNetwork: []string{`\\nas.invalid\backup`}}
	if chk := nas.CheckDestination(ctx, unc, allowed); destLevel(chk, "media") != backup.CheckOK || chk.Media != backup.MediaNetwork {
		t.Errorf("許可した NAS: %+v", chk)
	}
	mapped := allowed
	mapped.NetworkTarget = func(drive string) (string, bool) {
		if strings.EqualFold(drive, "Z:") {
			return `\\nas.invalid\backup`, true
		}
		return "", false
	}
	if chk := nas.CheckDestination(ctx, `Z:\バックアップ`, mapped); destLevel(chk, "media") != backup.CheckOK ||
		chk.NetworkTarget != `\\nas.invalid\backup\バックアップ` {
		t.Errorf("許可した NAS につないだネットワークドライブ: %+v", chk)
	}
	mapped.NetworkTarget = func(string) (string, bool) { return `\\other.invalid\share`, true }
	if chk := nas.CheckDestination(ctx, `Z:\バックアップ`, mapped); chk.OK || destLevel(chk, "media") != backup.CheckNG {
		t.Errorf("許可していない NAS につないだネットワークドライブ: %+v", chk)
	}
}

// 保存先を変えても、前の保存先のバックアップは消さない。前の保存先へ戻すときは、そこにあるバックアップを消さずに、そのまま使う。
// 使えない場所へは変えない（いまの保存先のまま）。
func TestSetDestinationKeepsOldBackupsAndReusesExistingOnes(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.destManager()
	opts := backup.DestinationOptions{System: destSys{}}
	first, err := m.Create(ctx, backup.CreateOptions{Note: "前の保存先"})
	if err != nil {
		t.Fatal(err)
	}
	oldDir := e.backupDir
	newDir := filepath.Join(t.TempDir(), "外付け", "バックアップ")
	if _, err := m.SetDestination(ctx, newDir, opts); err != nil || m.BackupDir() != newDir {
		t.Fatalf("保存先を変えられません: %v（%s）", err, m.BackupDir())
	}
	if gens := genNamesIn(t, oldDir); len(gens) != 1 || gens[0] != first.Name {
		t.Fatalf("前の保存先のバックアップ: %v", gens)
	}
	second, err := m.Create(ctx, backup.CreateOptions{Note: "新しい保存先"})
	if err != nil {
		t.Fatal(err)
	}
	if gens := genNamesIn(t, newDir); len(gens) != 1 || gens[0] != second.Name {
		t.Fatalf("新しい保存先のバックアップ: %v", gens)
	}

	chk := m.CheckDestination(ctx, oldDir, opts)
	if !chk.OK || chk.ExistingGenerations != 1 || !strings.Contains(destMessage(chk, "existing"), "消さずに") {
		t.Errorf("前の保存先の確かめ: %+v", chk)
	}
	if _, err := m.SetDestination(ctx, oldDir, opts); err != nil {
		t.Fatal(err)
	}
	list, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	// 戻した保存先には、前に作った世代だけがある（同じ秒に作った世代は、置き場が違えば同じ名前になることがあるため、数と名前で見る）
	if len(list) != 1 || list[0].Name != first.Name || list[0].Note != first.Note {
		t.Errorf("戻した保存先の一覧: %+v（%s）", list, first.Name)
	}
	if gens := genNamesIn(t, newDir); len(gens) != 1 {
		t.Errorf("戻したあとも、新しい保存先のバックアップは残すこと: %v", gens)
	}
	if _, err := m.SetDestination(ctx, filepath.Join(e.attachDir, "x"), opts); err == nil || m.BackupDir() != oldDir {
		t.Errorf("使えない場所へ変えました: %v（%s）", err, m.BackupDir())
	}
}

// 状態: 正常（最後に作れた日時・次の予定・使っている大きさ・空き・最後の試しの復元・戻せる世代）・保存中・容量不足・書き込み不可・接続されていない。
func TestDestinationStatusShowsEachState(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	sched := backup.ScheduleInfo{Enabled: true, DailyAt: "22:00", Location: time.UTC}
	m := e.destManager()

	st := m.DestinationStatus(ctx, sched)
	if st.State != backup.DestOK || !st.Connected || st.Generations != 0 || st.LastSuccess != nil || st.NextRunAt == "" {
		t.Errorf("まだ作っていないとき: %+v", st)
	}
	a, err := m.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	if tr, err := m.TestRestore(ctx, a.Name, ""); err != nil || !tr.OK {
		t.Fatalf("試しの復元: %+v %v", tr, err)
	}
	st = m.DestinationStatus(ctx, sched)
	if st.State != backup.DestOK || st.Generations != 1 || st.UsedBytes <= 0 || st.FreeBytes <= 0 || st.LastSuccess == nil ||
		st.LastSuccess.Name != a.Name || st.LastTestRestore == nil || !st.LastTestRestore.OK || st.LastTestRestoreName != a.Name ||
		st.NewestName != a.Name || !st.Restorable || st.LatestRestorable != a.Name {
		t.Errorf("作ったあと: %+v", st)
	}

	// 保存中（作っているあいだ）
	e.write(e.attachDir, "2026/09/保存中.txt", "新しい添付ファイル")
	entered, release := make(chan struct{}, 1), make(chan struct{})
	undo := backup.SetGenHooksForTest(func(int, string) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	}, nil)
	done := make(chan error, 1)
	go func() {
		_, err := m.Create(ctx, backup.CreateOptions{Note: "保存中の試験"})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(60 * time.Second):
		t.Fatal("バックアップを作り始めません")
	}
	if st := m.DestinationStatus(ctx, sched); st.State != backup.DestRunning || st.Activity == nil || st.StateLabel != "保存中" {
		t.Errorf("作っているあいだ: %+v", st)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	undo()

	// 容量不足（次のバックアップに要る見込みより、空きが少ない）
	full := e.destManager(func(o *backup.Options) { o.FreeBytes = func(string) (uint64, error) { return 1 << 10, nil } })
	if st := full.DestinationStatus(ctx, sched); st.State != backup.DestNoSpace || st.StateLabel != "容量不足" || !strings.Contains(st.Message, "空き") {
		t.Errorf("容量不足: %+v", st)
	}

	// 書き込み不可（書き込み禁止のスイッチ・権限）: 自動のバックアップは失敗し、書けるようになったら作り直す待ち
	undoProbe := backup.SetProbeDestForTest(func(dir string, _ func(string) backup.Health) backup.Health {
		return backup.Health{Dir: dir, Kind: backup.KindDenied, Problem: "保存先に書き込む権限がありません（書き込み禁止の媒体）。", Remedy: "書き込み禁止のスイッチを戻してください。"}
	})
	m.RunScheduledForTest(ctx, nil)
	if st := m.DestinationStatus(ctx, sched); st.State != backup.DestNotWritable || st.StateLabel != "書き込み不可" || !st.RetryWhenConnected {
		t.Errorf("書き込み不可: %+v", st)
	}
	undoProbe()

	// 接続されていない（外付けの媒体を外した）: 業務は続けられる。つなぐと、失敗した自動のバックアップを作り直す
	aside := e.backupDir + "-外した媒体"
	if err := os.Rename(e.backupDir, aside); err != nil {
		t.Fatal(err)
	}
	undoProbe = backup.SetProbeDestForTest(func(dir string, _ func(string) backup.Health) backup.Health {
		return backup.Health{Dir: dir, Kind: backup.KindMissing, Problem: "保存先が見つかりません。", Remedy: "媒体をつなぎ直してください。"}
	})
	m.RunScheduledForTest(ctx, nil)
	st = m.DestinationStatus(ctx, sched)
	if st.State != backup.DestDisconnected || st.StateLabel != "接続されていない" || st.Connected || !st.RetryWhenConnected ||
		!strings.Contains(st.Message, "業務はそのまま") || !strings.Contains(st.Remedy, "自動で作り直します") || st.LastSuccess == nil {
		t.Errorf("接続されていない: %+v", st)
	}
	undoProbe()
	if err := os.Rename(aside, e.backupDir); err != nil {
		t.Fatal(err)
	}
}

// 外付けの媒体を抜いたあいだに自動のバックアップが失敗したら、つなぎ直したときに自動で作り直す（1 回だけ）。
// 抜いたまま・保存先のフォルダの無い別の媒体では作り直さない（勝手にフォルダを作らない）。作り直しにも失敗したら、
// つながったままでは試し直さず、次につなぎ直したときに試す。
func TestReconnectRetriesFailedAutoBackupOncePerReconnect(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.destManager()
	var plugged atomic.Bool
	plugged.Store(true)
	defer backup.SetProbeDestForTest(func(dir string, real func(string) backup.Health) backup.Health {
		if !plugged.Load() {
			return backup.Health{Dir: dir, Kind: backup.KindMissing, Problem: "保存先が見つかりません（外付けの媒体が外れています）。", Remedy: "媒体をつなぎ直してください。"}
		}
		return real(dir)
	})()
	aside := e.backupDir + "-抜いた媒体"
	unplug := func() {
		t.Helper()
		plugged.Store(false)
		if err := os.Rename(e.backupDir, aside); err != nil {
			t.Fatal(err)
		}
	}
	plugIn := func() {
		t.Helper()
		if err := os.Rename(aside, e.backupDir); err != nil {
			t.Fatal(err)
		}
		plugged.Store(true)
	}

	if _, err := m.Create(ctx, backup.CreateOptions{Note: "抜く前"}); err != nil {
		t.Fatal(err)
	}
	unplug()
	var runErr error
	m.RunScheduledForTest(ctx, func(_ *backup.Archive, err error) { runErr = err })
	if !backup.RetryableWhenReconnected(runErr) {
		t.Fatalf("抜いたあいだの自動のバックアップの失敗: %v", runErr)
	}
	if be := backup.AsError(runErr); be == nil || be.Kind != backup.KindMissing {
		t.Fatalf("失敗の種類: %v", runErr)
	}

	var mu sync.Mutex
	var results []error
	var archives []*backup.Archive
	tick := m.ReconnectWatcherForTest(backup.ReconnectOptions{OnResult: func(a *backup.Archive, err error) {
		mu.Lock()
		defer mu.Unlock()
		results, archives = append(results, err), append(archives, a)
	}})
	for i := 0; i < 3; i++ {
		if tick(ctx) {
			t.Fatal("抜いたままなのに作り直しました")
		}
	}
	// 同じドライブの文字の別の媒体（保存先のフォルダが無い）: 作り直さない・フォルダを作らない
	plugged.Store(true)
	if tick(ctx) || pathExists(e.backupDir) {
		t.Fatal("保存先のフォルダの無い媒体に作り直しました")
	}
	plugged.Store(false)
	tick(ctx)

	// つなぎ直した: 1 回だけ作り直す
	plugIn()
	if !tick(ctx) {
		t.Fatal("つなぎ直しても作り直しません")
	}
	mu.Lock()
	if len(results) != 1 || results[0] != nil || archives[0] == nil || !strings.Contains(archives[0].Note, "作り直し") {
		t.Errorf("作り直しの結果: %v %+v", results, archives)
	}
	mu.Unlock()
	if lr := m.LastRun(ctx); lr == nil || !lr.OK {
		t.Errorf("作り直したあとの最後の実行: %+v", lr)
	}
	if tick(ctx) || tick(ctx) {
		t.Error("作り直せたあとも、また作り直しました")
	}
	if lr := m.LastRun(ctx); len(archives) == 1 && archives[0] != nil && (lr == nil || lr.Name != archives[0].Name || lr.Kind != "auto") {
		t.Errorf("作り直した世代の記録: %+v（%s）", lr, archives[0].Name)
	}

	// 作り直しの途中で、また失敗した（途中で抜いた）: つながったままでは試し直さない。次につなぎ直したら試す
	unplug()
	m.RunScheduledForTest(ctx, nil)
	plugIn()
	e.write(e.attachDir, "2026/09/つなぎ直し.txt", "新しい添付ファイル")
	// 保存先に書いている途中で媒体を抜いた（Windows の ERROR_DEVICE_REMOVED。書き込みの誤りとして分けられる）
	undoHook := backup.SetWriteHooksForTest(func(string) error { return backup.DeviceRemovedErrorForTest() }, nil)
	if !tick(ctx) {
		t.Fatal("つなぎ直しても作り直しません（2 回め）")
	}
	undoHook()
	if lr := m.LastRun(ctx); lr == nil || lr.OK || lr.ErrorKind != backup.KindMedia {
		t.Errorf("途中で失敗した作り直しの記録: %+v", lr)
	}
	if tick(ctx) || tick(ctx) {
		t.Error("つながったまま、失敗した作り直しを試し直しました")
	}
	unplug()
	tick(ctx)
	plugIn()
	if !tick(ctx) {
		t.Fatal("もう一度つなぎ直しても作り直しません")
	}
	if lr := m.LastRun(ctx); lr == nil || !lr.OK {
		t.Errorf("もう一度つなぎ直したあとの最後の実行: %+v", lr)
	}
}

// 見張りは背景で動き、つなぎ直したら作り直す（間隔ごとに確かめる）。
func TestStartReconnectWatchRetriesInBackground(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.destManager()
	var plugged atomic.Bool
	defer backup.SetProbeDestForTest(func(dir string, real func(string) backup.Health) backup.Health {
		if !plugged.Load() {
			return backup.Health{Dir: dir, Kind: backup.KindMissing, Problem: "保存先が見つかりません。", Remedy: "媒体をつなぎ直してください。"}
		}
		return real(dir)
	})()
	if err := os.RemoveAll(e.backupDir); err != nil {
		t.Fatal(err)
	}
	m.RunScheduledForTest(ctx, nil)
	if lr := m.LastRun(ctx); lr == nil || lr.OK || lr.ErrorKind != backup.KindMissing {
		t.Fatalf("抜いたあいだの自動のバックアップ: %+v", lr)
	}
	done := make(chan *backup.Archive, 1)
	var mu sync.Mutex
	var failures []string
	stop := m.StartReconnectWatch(ctx, backup.ReconnectOptions{Interval: 10 * time.Millisecond, OnResult: func(a *backup.Archive, err error) {
		if err != nil {
			mu.Lock()
			failures = append(failures, err.Error())
			mu.Unlock()
			return
		}
		select {
		case done <- a:
		default:
		}
	}})
	defer stop()
	if err := os.MkdirAll(e.backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	plugged.Store(true)
	select {
	case a := <-done:
		if a == nil || !strings.Contains(a.Note, "作り直し") {
			t.Errorf("作り直した世代: %+v", a)
		}
	case <-time.After(20 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("つなぎ直しても、背景の見張りが作り直しません（作り直しの失敗: %v・最後の実行: %+v）", failures, m.LastRun(ctx))
	}
}
