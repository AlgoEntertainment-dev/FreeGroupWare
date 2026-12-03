package backup_test

// 世代の置き場: 変わっていないファイルを写し直さない・同じ中身は塊 1 つを共有する・使っていない塊だけを片付ける・
// 作っている途中の片付けで要る塊を消さない・塊が無い／壊れていれば、いまのデータに触る前に復元をやめる・保存先の失敗・
// 別の媒体へ足りない塊だけを写す。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/timeutil"
)

// storeEnv は、世代の置き場で作る試験の場所（社内メールの添付の場所と、手で進める時計を持つ）。
type storeEnv struct {
	*testEnv
	mailDir string
	clock   *timeutil.ManualClock
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	e := newEnv(t)
	s := &storeEnv{testEnv: e, mailDir: filepath.Join(e.dataDir, "mail-attachments"),
		clock: timeutil.NewManualClock(time.Date(2026, 9, 1, 22, 0, 0, 0, timeutil.JST))}
	if err := os.MkdirAll(s.mailDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(timeutil.Use(s.clock))
	return s
}

// mgr は、世代の置き場（いまの既定）で作る Manager。
func (s *storeEnv) mgr(adjust ...func(*backup.Options)) *backup.Manager {
	o := s.options()
	o.Format = backup.FormatStore
	o.MailAttachmentDir = s.mailDir
	for _, f := range adjust {
		f(&o)
	}
	return backup.NewManager(o)
}

// nextDay は、時計を 1 日進める（世代を残す決まりでは、日ごとに数える）。
func (s *storeEnv) nextDay() { s.clock.Advance(24 * time.Hour) }

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// blobFiles は、保存先の世代の置き場の塊（名前 → 場所）。
func blobFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(filepath.Join(dir, backup.StoreDirName, "blobs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[d.Name()] = p
		}
		return nil
	})
	return out
}

func genDir(dir, name string) string { return filepath.Join(dir, backup.StoreDirName, "gens", name) }

func mustCreate(t *testing.T, mgr *backup.Manager, note string) *backup.Archive {
	t.Helper()
	a, err := mgr.Create(context.Background(), backup.CreateOptions{Note: note, Auto: true})
	if err != nil {
		t.Fatalf("世代を作れません: %v", err)
	}
	if a.Format != backup.FormatStore || !strings.HasSuffix(a.Name, ".gen") {
		t.Fatalf("世代になっていません: %+v", a)
	}
	return a
}

func mustVerify(t *testing.T, mgr *backup.Manager, name string) *backup.VerifyResult {
	t.Helper()
	res, err := mgr.Verify(context.Background(), name, "")
	if err != nil || !res.OK {
		t.Fatalf("確かめ（%s）: %+v %v", name, res, err)
	}
	return res
}

func mustList(t *testing.T, mgr *backup.Manager) []backup.Archive {
	t.Helper()
	list, err := mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// flipByte は、ファイルの at バイトめを変える（大きさはそのまま）。
func flipByte(t *testing.T, path string, at int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, at); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0xff
	if _, err := f.WriteAt(b, at); err != nil {
		t.Fatal(err)
	}
}

// 変わっていないファイルは写し直さず（前の世代と同じ塊を使う）、同じ中身の 2 つのファイルは塊 1 つを共有すること。
func TestStoreDedupDoesNotCopyUnchangedFilesAgain(t *testing.T) {
	s := newStoreEnv(t)
	mgr := s.mgr()
	pdf := randomBytes(t, 200<<10)
	text := bytes.Repeat([]byte("見積の明細 0123456789 "), 20000)
	mail := randomBytes(t, 50<<10)
	s.write(s.attachDir, "2026/09/a.pdf", string(pdf))
	s.write(s.attachDir, "2026/09/b.txt", string(text))
	s.write(s.attachDir, "2026/09/b-copy.txt", string(text))
	s.write(s.mailDir, "202609/m1.pdf", string(mail))

	g1 := mustCreate(t, mgr, "1")
	blobs1 := blobFiles(t, s.backupDir)
	// 暗号化しないときの塊の名前は、中身の SHA-256
	for _, body := range [][]byte{pdf, text, mail, []byte("添付ファイルの中身"), []byte("%PDF 第 1 版")} {
		if _, ok := blobs1[shaOf(body)]; !ok {
			t.Errorf("中身の塊がありません: %s", shaOf(body)[:12])
		}
	}
	// 中身 5 つ（同じ中身の 2 つのファイルは 1 つ）と、データベースの写し 1 つ
	if len(blobs1) != 6 {
		t.Fatalf("塊の数: %d（6 のはず）", len(blobs1))
	}
	// 縮む中身は縮めて置き、もう縮めてある中身（写真・PDF など）はそのまま置く
	if st, _ := os.Stat(blobs1[shaOf(text)]); st == nil || st.Size() > int64(len(text))/4 {
		t.Errorf("縮む中身を縮めていません: %v", st)
	}
	if st, _ := os.Stat(blobs1[shaOf(pdf)]); st == nil || st.Size() < int64(len(pdf)) || st.Size() > int64(len(pdf))+64 {
		t.Errorf("縮まない中身の大きさ: %v", st)
	}
	before := map[string]os.FileInfo{}
	for n, p := range blobs1 {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		before[n] = st
	}

	// 次の日: ファイルを 1 つ足し、データベースを変える
	s.nextDay()
	c := randomBytes(t, 100<<10)
	s.write(s.attachDir, "2026/09/c.pdf", string(c))
	s.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.day2', 'x', '2026-09-02T13:00:00Z')`)
	g2 := mustCreate(t, mgr, "2")
	blobs2 := blobFiles(t, s.backupDir)
	var added []string
	for n := range blobs2 {
		if _, ok := blobs1[n]; !ok {
			added = append(added, n)
		}
	}
	// 新しく置いたのは、足したファイルと、データベースの写しの 2 つだけ
	if len(added) != 2 {
		t.Fatalf("新しく置いた塊: %d 個（2 のはず）", len(added))
	}
	if _, ok := blobs2[shaOf(c)]; !ok {
		t.Error("足したファイルの塊がありません")
	}
	// 変わっていない塊は、書き直していない（同じファイルのまま）
	for n, st := range before {
		now, err := os.Stat(blobs2[n])
		if err != nil || !os.SameFile(st, now) {
			t.Errorf("変わっていない塊を書き直しました: %s", n[:12])
		}
	}
	// 増えた大きさは、新しく置いた塊（足したファイルとデータベースの写し）と内容の記録だけで、
	// 変わっていない a.pdf〔200KiB〕は入らない。論理の大きさより、ずっと小さい。
	// データベースの写しは表が増えるほど大きくなるので、固定の値ではなく、実際に新しく置いた塊の合計と比べる
	var addedBytes int64
	for _, n := range added {
		st, err := os.Stat(blobs2[n])
		if err != nil {
			t.Fatal(err)
		}
		addedBytes += st.Size()
	}
	if g2.SizeBytes <= g1.SizeBytes || g2.StoredBytes < int64(len(c)) || g2.StoredBytes < addedBytes ||
		g2.StoredBytes > addedBytes+(64<<10) || g2.StoredBytes >= g2.SizeBytes/5 {
		t.Errorf("大きさ: 1 つめ 論理 %d・増えた %d／2 つめ 論理 %d・増えた %d（新しく置いた塊の合計 %d）",
			g1.SizeBytes, g1.StoredBytes, g2.SizeBytes, g2.StoredBytes, addedBytes)
	}
	r1, r2 := mustVerify(t, mgr, g1.Name), mustVerify(t, mgr, g2.Name)
	if r1.Blobs != 6 || r2.Blobs != 7 {
		t.Errorf("世代が使う塊の数: %d・%d（6・7 のはず）", r1.Blobs, r2.Blobs)
	}
	if m := r2.Manifest; m.AttachmentCount != 5 || m.MailAttachmentCount != 1 || m.SharedDocumentCount != 1 || m.Counts["company"] != 1 {
		t.Errorf("2 つめの内容の記録: 添付 %d・社内メール %d・共有資料 %d・会社 %d", m.AttachmentCount, m.MailAttachmentCount, m.SharedDocumentCount, m.Counts["company"])
	}
	list := mustList(t, s.mgr())
	if len(list) != 2 || list[0].Name != g2.Name || list[0].StoredBytes != g2.StoredBytes || list[0].SizeBytes != g2.SizeBytes ||
		len(list[0].KeptFor) == 0 || list[1].Format != backup.FormatStore || list[1].State != backup.StateOK {
		t.Errorf("一覧: %+v", list)
	}
	noWorkLeft(t, s.dataDir)
}

// 掃除は、どの世代も使わない塊だけを消すこと（共有している塊は、ほかの世代が使う限り残す）。
func TestStoreSweepRemovesOnlyBlobsNoGenerationUses(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	mgr := s.mgr()
	keep, gone := randomBytes(t, 64<<10), randomBytes(t, 64<<10)
	s.write(s.attachDir, "x/keep.pdf", string(keep))
	s.write(s.attachDir, "x/gone.pdf", string(gone))
	g1 := mustCreate(t, mgr, "1")
	s.nextDay()
	if err := os.Remove(filepath.Join(s.attachDir, "x", "gone.pdf")); err != nil {
		t.Fatal(err)
	}
	fresh := randomBytes(t, 64<<10)
	s.write(s.attachDir, "x/new.pdf", string(fresh))
	g2 := mustCreate(t, mgr, "2")
	if _, ok := blobFiles(t, s.backupDir)[shaOf(gone)]; !ok {
		t.Fatal("1 つめの世代がまだ使う塊を消しました")
	}
	// 1 つめの世代を消して掃除する: 1 つめだけが使っていた塊（gone.pdf と 1 つめの DB の写し）だけが消える
	if err := backup.DeleteGenerationForTest(s.backupDir, g1.Name); err != nil {
		t.Fatal(err)
	}
	removed, deferred, err := backup.SweepForTest(ctx, s.backupDir)
	if err != nil || deferred || removed != 2 {
		t.Fatalf("掃除: 消した %d・次の回 %v・%v", removed, deferred, err)
	}
	blobs := blobFiles(t, s.backupDir)
	if _, ok := blobs[shaOf(gone)]; ok {
		t.Error("どの世代も使わない塊が残っています")
	}
	for _, b := range [][]byte{keep, fresh} {
		if _, ok := blobs[shaOf(b)]; !ok {
			t.Error("2 つめの世代が使う塊を消しました")
		}
	}
	res := mustVerify(t, mgr, g2.Name)
	if len(blobs) != res.Blobs {
		t.Errorf("塊が %d 個（2 つめの世代が使う %d 個だけのはず）", len(blobs), res.Blobs)
	}
	if tr, err := mgr.TestRestore(ctx, g2.Name, ""); err != nil || !tr.OK {
		t.Errorf("試しの復元: %+v %v", tr, err)
	}
	if list := mustList(t, mgr); len(list) != 1 || list[0].Name != g2.Name {
		t.Errorf("一覧: %+v", list)
	}
}

// 作っている途中（書き終えた印の前）に、別のプロセスが古い世代を消して掃除しようとしても、作っている世代が使う塊を消さないこと
// （掃除は次の回に回る）。作り終えたあとの掃除では、どの世代も使わない塊だけが片付く。
func TestStorePruneDuringBackupDeletesNothingTheBackupNeeds(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	mgr := s.mgr()
	shared := randomBytes(t, 128<<10)
	s.write(s.attachDir, "x/shared.pdf", string(shared))
	g1 := mustCreate(t, mgr, "1")
	s.nextDay()
	reached, release := make(chan struct{}), make(chan struct{})
	released := false
	unblock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer backup.SetGenHooksForTest(nil, func(string) error { close(reached); <-release; return nil })()
	done := make(chan struct{})
	var g2 *backup.Archive
	var err2 error
	go func() {
		defer close(done)
		g2, err2 = mgr.Create(ctx, backup.CreateOptions{Note: "2", Auto: true})
	}()
	defer func() { unblock(); <-done }()
	select {
	case <-reached:
	case <-time.After(2 * time.Minute):
		t.Fatal("作成が、書き終えた印の前まで進みません")
	}
	// 別のプロセス（別の Manager）が、同じ保存先で、2 つめだけが使うことになる塊を持つ 1 つめの世代を消し、掃除しようとする
	if err := backup.DeleteGenerationForTest(s.backupDir, g1.Name); err != nil {
		t.Fatal(err)
	}
	removed, deferred, err := backup.SweepForTest(ctx, s.backupDir)
	if err != nil || !deferred || removed != 0 {
		t.Fatalf("作っている間の掃除: 消した %d・次の回 %v・%v", removed, deferred, err)
	}
	if w := s.mgr().Prune(ctx); len(w) != 0 {
		t.Errorf("別の Manager の片付けの注意: %v", w)
	}
	if _, ok := blobFiles(t, s.backupDir)[shaOf(shared)]; !ok {
		t.Fatal("作っている世代が使う塊を消しました")
	}
	unblock()
	<-done
	if err2 != nil {
		t.Fatalf("作成: %v", err2)
	}
	res := mustVerify(t, mgr, g2.Name)
	if tr, err := mgr.TestRestore(ctx, g2.Name, ""); err != nil || !tr.OK {
		t.Errorf("試しの復元: %+v %v", tr, err)
	}
	if _, _, err := backup.SweepForTest(ctx, s.backupDir); err != nil {
		t.Fatal(err)
	}
	if n := len(blobFiles(t, s.backupDir)); n != res.Blobs {
		t.Errorf("塊が %d 個（2 つめの世代が使う %d 個だけのはず）", n, res.Blobs)
	}
}

// 塊が無い・壊れている・内容の記録や塊の一覧が書き換えられている世代からは、いまのデータに触る前（退避を作る前）に復元をやめること。
// 壊れた塊は、わきへどけ、次に作るときに、いまのファイル（同じ中身）から置き直す（同じ中身を使う前の世代も、また戻せる）。
func TestStoreRestoreRefusesMissingOrCorruptBlobBeforeTouchingData(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	mgr := s.mgr()
	doc := randomBytes(t, 64<<10)
	s.write(s.attachDir, "x/doc.pdf", string(doc))
	g := mustCreate(t, mgr, "1")
	s.write(s.attachDir, "x/after.pdf", "あとから")
	live := hashTree(t, s.attachDir)
	blob := blobFiles(t, s.backupDir)[shaOf(doc)]
	refused := func(label, name string) {
		t.Helper()
		_, err := mgr.PrepareRestore(ctx, name, backup.RestoreOptions{})
		if kindOf(err) != backup.KindBroken {
			t.Fatalf("%s: 復元を止めません: %v", label, err)
		}
		if mgr.HasPendingRestore() {
			t.Fatalf("%s: 復元の準備が残っています", label)
		}
		for _, a := range mustList(t, mgr) {
			if a.PreRestore {
				t.Fatalf("%s: 確かめる前に、復元の前の退避を作りました: %s", label, a.Name)
			}
		}
		if !sameMap(hashTree(t, s.attachDir), live) {
			t.Fatalf("%s: いまのデータが変わりました", label)
		}
	}

	// 1) 塊が無い
	if err := os.Rename(blob, blob+".moved"); err != nil {
		t.Fatal(err)
	}
	refused("塊が無い", g.Name)
	if res, err := mgr.Verify(ctx, g.Name, ""); err != nil || res.OK || res.MissingBlobs != 1 || !hasProblem(res, "保存先にありません") {
		t.Errorf("塊が無いときの確かめ: %+v %v", res, err)
	}
	if tr, err := mgr.TestRestore(ctx, g.Name, ""); err != nil || tr.OK {
		t.Errorf("塊が無いのに、試しの復元が通りました: %+v %v", tr, err)
	}
	if err := os.Rename(blob+".moved", blob); err != nil {
		t.Fatal(err)
	}
	mustVerify(t, mgr, g.Name)

	// 2) 塊の中身が壊れた（大きさはそのまま）
	flipByte(t, blob, 1000)
	refused("塊が壊れた", g.Name)
	if _, err := os.Stat(blob); err == nil {
		t.Error("壊れた塊を、わきへどけていません")
	}

	// 3) 次に作ると、いまのファイルから置き直し、前の世代もまた戻せる（同じ中身は、同じ名前・同じバイト列）
	s.nextDay()
	g2 := mustCreate(t, mgr, "2")
	mustVerify(t, mgr, g.Name)
	if tr, err := mgr.TestRestore(ctx, g.Name, ""); err != nil || !tr.OK {
		t.Errorf("置き直したあとの試しの復元: %+v %v", tr, err)
	}

	// 4) 内容の記録を書き換えた
	flipByte(t, filepath.Join(genDir(s.backupDir, g.Name), "manifest.gyb"), 20)
	refused("内容の記録の書き換え", g.Name)
	if res, _ := mgr.Verify(ctx, g.Name, ""); res == nil || res.OK || !hasProblem(res, "書き終えた印の記録（SHA-256）と違います") {
		t.Errorf("内容の記録の書き換えの確かめ: %+v", res)
	}

	// 5) 塊の一覧（REFS）を書き換えた
	refs := filepath.Join(genDir(s.backupDir, g2.Name), "REFS")
	raw, err := os.ReadFile(refs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refs, bytes.Replace(raw, []byte("\n"), []byte("\n\n"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("塊の一覧の書き換え", g2.Name)

	// 6) 書き終えた印が無い（作っている途中で止まったもの）: 一覧に出さず、戻さない
	if err := os.Remove(filepath.Join(genDir(s.backupDir, g2.Name), "COMMIT.json")); err != nil {
		t.Fatal(err)
	}
	for _, a := range mustList(t, mgr) {
		if a.Name == g2.Name {
			t.Error("書き終えていない世代が一覧に出ています")
		}
	}
	if _, err := mgr.PrepareRestore(ctx, g2.Name, backup.RestoreOptions{}); err == nil || mgr.HasPendingRestore() {
		t.Errorf("書き終えていない世代から復元を始めました: %v", err)
	}
}

// 保存先の空きが、置き場に無い塊の大きさに足りなければ、保存先には何も書かないこと。
func TestStoreCreateWritesNothingWhenDestinationIsFull(t *testing.T) {
	s := newStoreEnv(t)
	mgr := s.mgr(func(o *backup.Options) { o.FreeBytes = freeFor(s.backupDir, 1<<10, 1<<40) })
	_, err := mgr.Create(context.Background(), backup.CreateOptions{Note: "手動"})
	be := backup.AsError(err)
	if be == nil || be.Kind != backup.KindNoSpace || be.Remedy == "" || !strings.Contains(be.Message, "何も書いていません") {
		t.Fatalf("空き不足の扱い: %v", err)
	}
	if n := names(t, s.backupDir); len(n) != 0 {
		t.Errorf("空きが足りないのに保存先へ書きました: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindNoSpace {
		t.Errorf("保存先の状態: %+v", h)
	}
	noWorkLeft(t, s.dataDir)
}

// 書いている途中で媒体を抜いたら、書き終えていない世代・途中のファイルを残さず、つなぎ直せば作れること（前の世代は壊れない）。
func TestStoreMediaRemovedMidWriteLeavesNoGeneration(t *testing.T) {
	s := newStoreEnv(t)
	mgr := s.mgr()
	g1 := mustCreate(t, mgr, "1")
	s.nextDay()
	s.write(s.attachDir, "x/new1.pdf", string(randomBytes(t, 32<<10)))
	s.write(s.attachDir, "x/new2.pdf", string(randomBytes(t, 32<<10)))
	calls := 0
	restore := backup.SetWriteHooksForTest(func(string) error {
		calls++
		if calls == 2 {
			return backup.DeviceRemovedErrorForTest()
		}
		return nil
	}, nil)
	_, err := mgr.Create(context.Background(), backup.CreateOptions{Note: "2", Auto: true})
	restore()
	if be := backup.AsError(err); be == nil || be.Kind != backup.KindMedia || !strings.Contains(be.Message, "片付けました") {
		t.Fatalf("途中で媒体を抜いたときの扱い: %v", err)
	}
	store := filepath.Join(s.backupDir, backup.StoreDirName)
	if n := names(t, filepath.Join(store, "gens")); len(n) != 1 || n[0] != g1.Name {
		t.Errorf("書き終えていない世代が残っています: %v", n)
	}
	if n := names(t, filepath.Join(store, "tmp")); len(n) != 0 {
		t.Errorf("途中のファイルが残っています: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindMedia {
		t.Errorf("保存先の状態: %+v", h)
	}
	g2 := mustCreate(t, mgr, "3")
	if h := mgr.Health(); !h.OK {
		t.Errorf("作れたのに状態が戻りません: %+v", h)
	}
	mustVerify(t, mgr, g1.Name)
	mustVerify(t, mgr, g2.Name)
}

// 書いた塊を読み戻して内容が違えば、置かないこと。
func TestStoreReadBackMismatchIsNotPlaced(t *testing.T) {
	s := newStoreEnv(t)
	mgr := s.mgr()
	restore := backup.SetWriteHooksForTest(func(p string) error {
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = f.WriteAt([]byte("XX"), 5)
		return err
	}, nil)
	_, err := mgr.Create(context.Background(), backup.CreateOptions{Note: "手動"})
	restore()
	if kindOf(err) != backup.KindReadBack {
		t.Fatalf("読み戻しの不一致の扱い: %v", err)
	}
	if n := len(blobFiles(t, s.backupDir)); n != 0 {
		t.Errorf("読み戻せない塊を置きました: %d 個", n)
	}
	if n := names(t, filepath.Join(s.backupDir, backup.StoreDirName, "gens")); len(n) != 0 {
		t.Errorf("世代が残っています: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindReadBack {
		t.Errorf("保存先の状態: %+v", h)
	}
}

// 別の媒体へは、写す先に無い塊だけを写すこと（2 回めからは足した分だけ）。媒体の世代は、はじめての起動でも確かめられる。
// 写す元の塊が壊れていれば写さない。
func TestStoreCopyToMediumCopiesOnlyMissingBlobs(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	usb := filepath.Join(t.TempDir(), "USB-A", "バックアップ")
	mgr := s.mgr(func(o *backup.Options) { o.VolumeProbe = usbProbe(usb, "AAAA-0001", "BACKUP-A") })
	big := randomBytes(t, 256<<10)
	s.write(s.attachDir, "x/big.pdf", string(big))
	g1 := mustCreate(t, mgr, "1")
	r1, err := mgr.CopyTo(ctx, g1.Name, usb)
	v1 := mustVerify(t, mgr, g1.Name)
	if err != nil || r1.Format != backup.FormatStore || r1.CopiedBlobs != v1.Blobs || r1.SkippedBlobs != 0 || r1.SameDisk {
		t.Fatalf("1 回めの写し: %+v %v", r1, err)
	}
	s.nextDay()
	s.write(s.attachDir, "x/new.pdf", string(randomBytes(t, 64<<10)))
	g2 := mustCreate(t, mgr, "2")
	r2, err := mgr.CopyTo(ctx, g2.Name, usb)
	v2 := mustVerify(t, mgr, g2.Name)
	if err != nil || r2.CopiedBlobs != 2 || r2.SkippedBlobs != v2.Blobs-2 {
		t.Fatalf("2 回めの写し（足したファイルと DB の写しだけのはず）: %+v %v", r2, err)
	}
	if _, err := os.Stat(filepath.Join(usb, backup.StoreDirName, "blobs", shaOf(big)[:2], shaOf(big))); err != nil {
		t.Errorf("媒体に塊がありません: %v", err)
	}
	r3, err := mgr.CopyTo(ctx, g2.Name, usb)
	if err != nil || r3.CopiedBlobs != 0 || !strings.Contains(r3.Message, "すでに写してありました") {
		t.Errorf("同じ世代をもう一度写す: %+v %v", r3, err)
	}
	list, err := backup.ListDir(usb)
	if err != nil || len(list) != 2 || list[0].Name != g2.Name || list[1].Format != backup.FormatStore {
		t.Fatalf("媒体の一覧: %+v %v", list, err)
	}
	vr, err := backup.InspectFile(ctx, filepath.Join(usb, g2.Name), "", filepath.Join(t.TempDir(), "新しい PC"))
	if err != nil || !vr.OK || vr.Authenticity != backup.AuthUnverifiable || !vr.OtherPlace {
		t.Fatalf("はじめての起動での確かめ: %+v %v", vr, err)
	}
	if off := mgr.LastOffline(ctx); off == nil || off.Serial != "AAAA-0001" {
		t.Errorf("最後に別の媒体へ取った記録: %+v", off)
	}
	// 写す元の塊が壊れていれば、写さない（媒体に、その世代を書き終えない）
	s.nextDay()
	fresh := randomBytes(t, 64<<10)
	s.write(s.attachDir, "x/fresh.pdf", string(fresh))
	g3 := mustCreate(t, mgr, "3")
	flipByte(t, blobFiles(t, s.backupDir)[shaOf(fresh)], 100)
	if _, err := mgr.CopyTo(ctx, g3.Name, usb); kindOf(err) != backup.KindBroken {
		t.Errorf("壊れた世代を写しました: %v", err)
	}
	if _, err := os.Stat(filepath.Join(usb, backup.StoreDirName, "gens", g3.Name, "COMMIT.json")); err == nil {
		t.Error("壊れた世代を媒体に書き終えました")
	}
	noWorkLeft(t, usb)
}
