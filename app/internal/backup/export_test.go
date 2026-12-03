package backup

// 試験だけで使う口（backup_test から使う）。

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// SetProbeDestForTest は、保存先の確かめ（媒体がつながっているか・書けるか）を差し替える（real は本物の確かめ）。戻す関数を返す。
func SetProbeDestForTest(f func(dir string, real func(string) Health) Health) func() {
	old := probeDest
	probeDest = func(dir string) Health { return f(dir, old) }
	return func() { probeDest = old }
}

// DOSTargetNetworkForTest は、DOS デバイスの行き先の名前から、ネットワークの場所かを決める。
func DOSTargetNetworkForTest(t string) (string, bool, string) { return dosTargetNetwork(t) }

// NetworkDriveTargetForTest は、この PC のドライブがネットワークの場所につないだものかを、この PC の中の情報だけで調べる。
func NetworkDriveTargetForTest(drive string) (string, bool) { return networkDriveTarget(drive) }

// SetDestinationAccessHookForTest は、保存先の確かめが選んだ場所に触れ始める直前に呼ぶ関数を差し替える。戻す関数を返す。
func SetDestinationAccessHookForTest(f func(path string)) func() {
	old := onDestinationAccess
	onDestinationAccess = f
	return func() { onDestinationAccess = old }
}

// ReconnectWatcherForTest は、つながり直しの見張りの 1 回分を呼ぶ関数を返す（覚えていることは呼ぶたびに引き継ぐ。間隔を待たない）。
func (m *Manager) ReconnectWatcherForTest(o ReconnectOptions) func(ctx context.Context) bool {
	st := &reconnectState{}
	return func(ctx context.Context) bool { return m.reconnectTick(ctx, st, o) }
}

// RunScheduledForTest は、自動のバックアップを 1 回だけ動かす（予約の時刻を待たない）。
func (m *Manager) RunScheduledForTest(ctx context.Context, onResult func(*Archive, error)) {
	m.runScheduled(ctx, SchedulerOptions{Enabled: true, OnResult: onResult})
}

// SetWriteHooksForTest は、保存先へ書く途中の口を差し替える。戻す関数を返す。
func SetWriteHooksForTest(afterWrite func(partial string) error, beforePlace func(final string)) func() {
	a, b := hookAfterWrite, hookBeforePlace
	hookAfterWrite, hookBeforePlace = afterWrite, beforePlace
	return func() { hookAfterWrite, hookBeforePlace = a, b }
}

// SetRemoveFileForTest は、古い世代を消す関数を差し替える。戻す関数を返す。
func SetRemoveFileForTest(f func(string) error) func() {
	old := removeFile
	removeFile = f
	return func() { removeFile = old }
}

// RenameNoReplaceForTest は、上書きしない名前の付け替え。
func RenameNoReplaceForTest(from, to string) error { return renameNoReplace(from, to) }

// DeviceRemovedErrorForTest は、書き込みの途中で媒体を抜いたときの誤り（Windows は ERROR_DEVICE_REMOVED）。
func DeviceRemovedErrorForTest() error {
	if runtime.GOOS == "windows" {
		return syscall.Errno(1617)
	}
	return syscall.EIO
}

// SetGenHooksForTest は、世代を書く途中の口（新しい塊を置いた直後・書き終えた印の直前）を差し替える。戻す関数を返す。
func SetGenHooksForTest(afterBlob func(n int, path string) error, beforeCommit func(genDir string) error) func() {
	a, b := hookAfterBlob, hookBeforeCommit
	hookAfterBlob, hookBeforeCommit = afterBlob, beforeCommit
	return func() { hookAfterBlob, hookBeforeCommit = a, b }
}

// StoreDirName は、保存先の中の世代の置き場のフォルダの名前。
const StoreDirName = storeDirName

// SweepForTest は、別のプロセスの代わりに、保存先 dir の世代の置き場を掃除する（Manager の opMu を通さない）。
// 消した塊の数と、ほかの作業が動いていて次の回に回したかを返す。
func SweepForTest(ctx context.Context, dir string) (removed int, deferred bool, err error) {
	res, err := openStore(dir).sweep(ctx, true)
	return res.RemovedBlobs, res.Deferred, err
}

// DeleteGenerationForTest は、別のプロセスの代わりに、保存先 dir の世代を消す（塊は消さない）。
func DeleteGenerationForTest(dir, name string) error { return openStore(dir).deleteGen(name) }

// KeptAgesForTest は、毎日 1 回作ったとき day 日目に残っている世代の古さ（日）。
func KeptAgesForTest(p RetentionPolicy, start time.Time, day int, loc *time.Location) []int {
	return keptAgesAfter(p, start, day, loc)
}

// SamePhysicalDiskForTest は、2 つの場所が同じ物理ディスクにあるかの判断。
func SamePhysicalDiskForTest(a, b VolumeInfo) (bool, string) { return samePhysicalDisk(a, b) }

// ProbeVolumeForTest は、この PC のドライブを調べる。
func ProbeVolumeForTest(path string) (VolumeInfo, error) { return probeVolume(path) }

// RewriteArchiveForTest は、暗号化していない前の形式の書庫 src を、前の版で作ったものに似せて dst へ写す
// （drop が真を返す中身は入れない・内容の記録〔manifest.json〕は mutate で書き換える・署名〔manifest.sig〕は入れない）。
// 前の版のクラウド版・AI の変更の直前の写しが作った書庫を、いまのアプリが読めるかを確かめるために使う。
func RewriteArchiveForTest(src, dst string, drop func(name string) bool, mutate func(mf map[string]any)) error {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	for _, f := range zr.File {
		switch {
		case f.Name == signatureName:
			continue
		case f.Name == manifestName:
			r, err := f.Open()
			if err != nil {
				return errors.Join(err, out.Close())
			}
			raw, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil {
				return errors.Join(err, out.Close())
			}
			var mf map[string]any
			if err := json.Unmarshal(raw, &mf); err != nil {
				return errors.Join(err, out.Close())
			}
			mutate(mf)
			if raw, err = json.MarshalIndent(mf, "", "  "); err != nil {
				return errors.Join(err, out.Close())
			}
			w, err := zw.Create(manifestName)
			if err != nil {
				return errors.Join(err, out.Close())
			}
			if _, err := w.Write(raw); err != nil {
				return errors.Join(err, out.Close())
			}
		case drop != nil && drop(f.Name):
			continue
		default:
			if err := zw.Copy(f); err != nil {
				return errors.Join(err, out.Close())
			}
		}
	}
	if err := zw.Close(); err != nil {
		return errors.Join(err, out.Close())
	}
	return out.Close()
}

// RewriteGenerationForTest は、保存先 dir の暗号化していない世代 name の内容の記録（manifest.gyb）と書き終えた印（COMMIT.json）を
// mutate で書き換えて置き直す（前の版で作った世代に似せる）。内容の記録の SHA-256・大きさは書き終えた印に合わせ、
// 署名（manifest.sig）は消す（前の版・別の PC で作ったものと同じく、真正性は「確かめられない」になる）。
func RewriteGenerationForTest(dir, name string, mutate func(manifest, commit map[string]any)) error {
	st := openStore(dir)
	mraw, err := st.readGenFile(name, genManifestName, maxGenManifestBytes)
	if err != nil {
		return err
	}
	var plain bytes.Buffer
	if _, _, err := decodeBlob(&plain, bytes.NewReader(mraw), nil, manifestAAD(name)); err != nil {
		return err
	}
	craw, err := st.readGenFile(name, commitName, maxCommitBytes)
	if err != nil {
		return err
	}
	var gm, c map[string]any
	if err := json.Unmarshal(plain.Bytes(), &gm); err != nil {
		return err
	}
	if err := json.Unmarshal(craw, &c); err != nil {
		return err
	}
	mutate(gm, c)
	raw, err := json.Marshal(gm)
	if err != nil {
		return err
	}
	var enc bytes.Buffer
	if _, err := encodeBlob(&enc, bytes.NewReader(raw), nil, manifestAAD(name), compressAlways, nil); err != nil {
		return err
	}
	sum := sha256.Sum256(enc.Bytes())
	c["manifest_sha256"], c["manifest_bytes"] = hex.EncodeToString(sum[:]), enc.Len()
	if craw, err = json.MarshalIndent(c, "", "  "); err != nil {
		return err
	}
	gdir := st.genDir(name)
	if err := os.WriteFile(filepath.Join(gdir, genManifestName), enc.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(gdir, commitName), craw, 0o600); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(gdir, genSigName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
