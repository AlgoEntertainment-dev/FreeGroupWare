package erase

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/datalocation"
)

// ExecOptions は、全消去の実行の依存。
type ExecOptions struct {
	Store datalocation.Store
	Env   Env
	// FailAfter は、試験で、n 個を消したところで止める（停電・強制終了の代わり。0 以下は使わない）
	FailAfter int
	Now       func() time.Time
	// RetryWait は、消せなかったときに待ってからもう一度試す間（0 なら 500 ミリ秒）
	RetryWait time.Duration
}

// ErrNotStarted は、消し始める前に止めたこと（何も消していない。いつもどおり起動してよい。画面で理由を出し、取りやめられる）。
var ErrNotStarted = errors.New("会社のデータの全消去を始められませんでした（何も消していません）")

// errStopped は、試験で起こす途中の停止。
var errStopped = errors.New("試験のための途中の停止")

// maxTries は、消せないものを、起動をまたいで試す回数（超えたら「消せなかったもの」として結果に出し、残りを仕上げる）。
const maxTries = 3

// Execute は、予約した全消去を行う（保存場所を確かめる前・DB を開く前の起動の段階で呼ぶ。予約が無ければ nil, nil）。
//   - 消し始める前に、場所（記録・目印・製品・消してよい場所の決まり）と、DB をほかのプログラムが開いていないことを確かめ直す。
//     通らなければ ErrNotStarted（何も消さない。記録に理由を残す）
//   - 1 つ消すたびに手順の記録を書き直す（途中で止まったら、次の起動で続きから消す）
//   - リンク（ジャンクション・シンボリックリンク）になっているもの・決まった名前でないものは、たどらず・消さずに残して結果に出す
//   - 消せなかったもの（ほかのプログラムが開いている など）は、次の起動でもう一度試す（3 回まで。超えたら結果に出して仕上げる）
//   - 消し終えたら目印と保存場所の記録を消し（次の起動は、はじめての起動の画面）、結果を記録の置き場に書いて、手順の記録を片付ける
func Execute(o ExecOptions) (*Result, error) {
	controlDir := o.Store.ControlDir
	j, err := Pending(controlDir)
	if err != nil {
		return nil, fmt.Errorf("全消去の手順の記録（%s）を読めません。何も消していません: %w", JournalPath(controlDir), err)
	}
	if j == nil {
		return nil, nil
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	wait := o.RetryWait
	if wait <= 0 {
		wait = 500 * time.Millisecond
	}
	save := func() error { return writeJSONAtomic(JournalPath(controlDir), j) }
	stop := func(err error) (*Result, error) {
		if j.State == StateScheduled {
			j.LastError = err.Error()
			_ = save()
			return nil, fmt.Errorf("%w: %v", ErrNotStarted, err)
		}
		return nil, fmt.Errorf("会社のデータの全消去を止めました（消し終えたものは消えたままです。直してから起動し直すと、続きから消します）: %w", err)
	}

	if !j.MarkerRemoved {
		// 消し始める前と、続きから消す前に、同じ場所か（記録・目印・製品・消してよい場所）を確かめ直す
		m, err := verifyRoot(j.Root, j.Layout, Options{Store: o.Store, Env: o.Env})
		if err != nil {
			return stop(err)
		}
		if m.ID != j.MarkerID {
			return stop(errors.New("目印が予約したときと違います（別の場所の可能性があるため、消しません）"))
		}
		// 開いている DB は消さない（アプリの窓がもう 1 つ開いている など）
		if db := datalocation.PathsFor(j.Root, j.Layout, o.Store.DBFile).Database; inUse(db) {
			return stop(fmt.Errorf("データベース（%s）を、ほかのプログラムが開いています。アプリの窓がほかに開いていれば閉じてから、起動し直してください", db))
		}
	}
	if j.State != StateErasing {
		j.State = StateErasing
		j.StartedAt = now().UTC().Format(time.RFC3339)
		j.LastError = ""
		if err := save(); err != nil {
			return nil, fmt.Errorf("%w: 全消去の手順の記録を書けません: %v", ErrNotStarted, err)
		}
	}
	if j.Failed == nil {
		j.Failed = map[string]string{}
	}
	if j.Tries == nil {
		j.Tries = map[string]int{}
	}
	if j.Skipped == nil {
		j.Skipped = map[string]string{}
	}
	done := map[string]bool{}
	for _, d := range j.Done {
		done[d] = true
	}
	removed := 0
	for _, t := range j.Targets {
		if done[t.Rel] || j.Skipped[t.Rel] != "" {
			continue
		}
		if o.FailAfter > 0 && removed >= o.FailAfter {
			return nil, errStopped
		}
		abs, _, err := checkTarget(j.Root, j.Layout, o.Store.DBFile, t.Rel)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// もう無い（前の起動で消し終えていた）
		case err != nil:
			// リンクになっている・決まった名前でない: たどらず、消さずに残す（結果に出す）
			j.Skipped[t.Rel] = err.Error()
			delete(j.Failed, t.Rel)
			if err := save(); err != nil {
				return nil, err
			}
			continue
		default:
			if err := removeWithRetry(abs, wait); err != nil {
				j.Tries[t.Rel]++
				if j.Tries[t.Rel] >= maxTries {
					j.Skipped[t.Rel] = fmt.Sprintf("%d 回の起動で試しましたが、消せませんでした（%v）", j.Tries[t.Rel], err)
					delete(j.Failed, t.Rel)
				} else {
					j.Failed[t.Rel] = err.Error()
				}
				if err := save(); err != nil {
					return nil, err
				}
				continue
			}
		}
		j.Done = append(j.Done, t.Rel)
		done[t.Rel] = true
		delete(j.Failed, t.Rel)
		removed++
		if err := save(); err != nil {
			return nil, fmt.Errorf("全消去の手順の記録を書けません: %w", err)
		}
	}
	if len(j.Failed) > 0 {
		names := make([]string, 0, len(j.Failed))
		for rel, msg := range j.Failed {
			names = append(names, rel+"（"+msg+"）")
		}
		sort.Strings(names)
		return nil, fmt.Errorf("消せなかったものがあります: %s（ほかのプログラムが開いている可能性があります。閉じてください）。"+
			"起動し直すと、続きから消します", strings.Join(names, "・"))
	}
	// 前の版の並び: 空になった data のフォルダを片付ける（中に残っているものがあれば、そのまま）
	if j.Layout == datalocation.LayoutLegacy {
		_ = os.Remove(filepath.Join(j.Root, "data"))
	}
	if !j.MarkerRemoved {
		if err := o.Store.ForgetErased(j.Root, j.MarkerID); err != nil {
			return nil, fmt.Errorf("消し終えましたが、保存場所の記録と目印を片付けられませんでした: %w", err)
		}
		j.MarkerRemoved = true
		if err := save(); err != nil {
			return nil, err
		}
	}
	res := &Result{
		At: now().UTC().Format(time.RFC3339), Root: j.Root, Erased: []Target{}, NotErased: []Target{}, Kept: j.Kept,
		BackupDirs: j.BackupDirs,
	}
	for _, t := range j.Targets {
		if reason := j.Skipped[t.Rel]; reason != "" {
			t.Reason = reason
			res.NotErased = append(res.NotErased, t)
			continue
		}
		res.Erased = append(res.Erased, t)
	}
	// 消せなかったものがあれば「完了していない」（すべて消したとは言わない）
	res.Incomplete = len(res.NotErased) > 0
	res.Message = resultMessage(res)
	if err := writeJSONAtomic(filepath.Join(controlDir, resultFile), res); err != nil {
		return nil, fmt.Errorf("消し終えましたが、結果を書けませんでした: %w", err)
	}
	if err := os.Remove(JournalPath(controlDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, fmt.Errorf("消し終えましたが、手順の記録を片付けられませんでした: %w", err)
	}
	return res, nil
}

// removeWithRetry は、消せなかったら少し待って、あと 2 回試す（検査のソフトが一時的に開いている など）。
func removeWithRetry(p string, wait time.Duration) error {
	var err error
	for i := 0; i < 3; i++ {
		if err = removeTree(p); err == nil {
			return nil
		}
		if i < 2 {
			time.Sleep(wait)
		}
	}
	return err
}

// removeTree は、ファイル・フォルダを消す。リンク（ジャンクション・シンボリックリンク）はたどらず、リンクそのものだけを外す
// （リンクの先のファイルは消さない）。
func removeTree(p string) error {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if isReparse(fi) {
		return os.Remove(p)
	}
	if !fi.IsDir() {
		return removeFile(p, fi)
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return err
	}
	var errs []string
	for _, e := range entries {
		if err := removeTree(filepath.Join(p, e.Name())); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "・"))
	}
	return os.Remove(p)
}

// removeFile は、ファイルを消す（読み取り専用なら、書き込めるようにしてから消す）。
func removeFile(p string, fi os.FileInfo) error {
	err := os.Remove(p)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if fi.Mode().Perm()&0o200 == 0 {
		if cerr := os.Chmod(p, fi.Mode().Perm()|0o200); cerr == nil {
			return os.Remove(p)
		}
	}
	return err
}

// resultMessage は、結果の画面に出す説明。
func resultMessage(res *Result) string {
	if !res.Incomplete {
		return "会社のデータを消しました。バックアップの世代は消していません（場所は下のとおり）。"
	}
	return "会社のデータの全消去は、完了していません。消せなかったものがあります（下のとおり。中身を確かめて、手作業で消してください）。" +
		"バックアップの世代は消していません。"
}
