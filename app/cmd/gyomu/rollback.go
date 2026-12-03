package main

// -rollback-db: アプリの更新のあと、新しい版でうまく動かないときに、
// データベースを、更新の前（移す前）に取った写し（pre-migrate-*.db）へ戻す。データベースは開かない（移行を走らせない）。
//
//	1. アプリを止める（アプリの窓を閉じる）
//	2. 新しい版の gyomu.exe で -rollback-db を実行する（戻す前に、いまのデータベースを退避する。消さない）
//	3. 前の版のインストーラで入れ直す（前の版は、新しい版で移したデータベースでは起動を断るため、この順番にする）
//	4. アプリを起動して、データを確かめる
//
// 戻したあとに新しい版のまま起動すると、写しをもう一度移す（更新をやり直したのと同じ）。

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/config"
	"gyomu/app/internal/store"
)

// rollbackPlan は、戻す内容（実行の前に画面に出して確かめてもらう）。
type rollbackPlan struct {
	DBPath     string
	Copy       string
	CopySchema int
	// CurrentSchema は、いまのデータベースの版（読めなければ -1。壊れているときなど）
	CurrentSchema int
	// Aside は、いまのデータベースの退避先（-wal・-shm も同じ名前に付けて退避する）
	Aside string
}

// preMigrateCopies は、更新の前の写し（pre-migrate-*.db の普通のファイル）を、新しいものから並べる。
func preMigrateCopies(dirs []string) []string {
	type item struct {
		path string
		mod  time.Time
	}
	var list []item
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() || !strings.HasPrefix(n, "pre-migrate-") || !strings.HasSuffix(n, ".db") {
				continue
			}
			p := filepath.Join(dir, n)
			fi, err := os.Lstat(p)
			if err != nil || !fi.Mode().IsRegular() || seen[p] {
				continue
			}
			seen[p] = true
			list = append(list, item{p, fi.ModTime()})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].mod.After(list[j].mod) })
	out := make([]string, len(list))
	for i, it := range list {
		out[i] = it.path
	}
	return out
}

// currentSchema は、いまのデータベースの版を、読むだけで開いて読む（WAL の中身も含める）。読めなければ -1。
func currentSchema(ctx context.Context, path string) int {
	c, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		return -1
	}
	defer func() { _ = c.Close() }()
	var v int
	if err := c.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migration`).Scan(&v); err != nil {
		return -1
	}
	return v
}

// planRollback は、戻す写しを選んで確かめる（何も変えない）。pick が空なら、いちばん新しい写し。
func planRollback(ctx context.Context, dbPath string, dirs []string, pick string, now time.Time) (rollbackPlan, error) {
	p := rollbackPlan{DBPath: dbPath, CurrentSchema: -1}
	if fi, err := os.Stat(dbPath); err != nil || fi.IsDir() {
		return p, fmt.Errorf("データベース（%s）がありません", dbPath)
	}
	copies := preMigrateCopies(dirs)
	if len(copies) == 0 {
		return p, fmt.Errorf("更新の前の写し（pre-migrate-*.db）が見つかりません（探した場所: %s）", strings.Join(dirs, "・"))
	}
	p.Copy = copies[0]
	if pick != "" {
		p.Copy = ""
		var names []string
		for _, c := range copies {
			names = append(names, filepath.Base(c))
			if filepath.Base(c) == pick {
				p.Copy = c
			}
		}
		if p.Copy == "" {
			return p, fmt.Errorf("写し %s が見つかりません（ある写し: %s）", pick, strings.Join(names, "・"))
		}
	}
	info, err := store.VerifyCopy(ctx, p.Copy)
	if err != nil {
		return p, fmt.Errorf("写し %s を確かめられません: %w", filepath.Base(p.Copy), err)
	}
	p.CopySchema = info.SchemaVersion
	p.CurrentSchema = currentSchema(ctx, dbPath)
	if p.CurrentSchema >= 0 && p.CurrentSchema <= p.CopySchema {
		return p, fmt.Errorf("いまのデータベース（版 %d）は、写し（版 %d）より新しくありません。データベースを戻す必要はありません"+
			"（戻すと、写しのあとの登録が消えます。前の版のインストーラで入れ直すだけで足ります）", p.CurrentSchema, p.CopySchema)
	}
	p.Aside = dbPath + ".before-rollback-" + now.UTC().Format("20060102T150405Z")
	for _, suf := range []string{"", "-wal", "-shm"} {
		if _, err := os.Lstat(p.Aside + suf); err == nil {
			return p, fmt.Errorf("退避の名前 %s がすでにあります（少し待ってから、もう一度実行してください）", p.Aside+suf)
		}
	}
	return p, nil
}

// applyRollback は、いまのデータベースを退避してから、写しを置き、置いたものを確かめる。
// うまくいかなければ、退避したデータベースを元の名前に戻す。
func applyRollback(ctx context.Context, p rollbackPlan) error {
	var moved []string
	undo := func() {
		_ = os.Remove(p.DBPath)
		for _, suf := range moved {
			_ = os.Rename(p.Aside+suf, p.DBPath+suf)
		}
	}
	for _, suf := range []string{"", "-wal", "-shm"} {
		src := p.DBPath + suf
		if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.Rename(src, p.Aside+suf); err != nil {
			for _, m := range moved {
				_ = os.Rename(p.Aside+m, p.DBPath+m)
			}
			return fmt.Errorf("いまのデータベース %s を退避できません（アプリが止まっているか確かめてください）: %w", src, err)
		}
		moved = append(moved, suf)
	}
	// 写しを置く（途中のファイルは使わない）
	tmp := p.DBPath + ".rollback-partial"
	_ = os.Remove(tmp)
	if err := copyFileSync(p.Copy, tmp); err != nil {
		_ = os.Remove(tmp)
		undo()
		return fmt.Errorf("写しを置けません（元のデータベースに戻しました）: %w", err)
	}
	if err := os.Rename(tmp, p.DBPath); err != nil {
		_ = os.Remove(tmp)
		undo()
		return fmt.Errorf("写しを置けません（元のデータベースに戻しました）: %w", err)
	}
	info, err := store.VerifyCopy(ctx, p.DBPath)
	if err != nil || info.SchemaVersion != p.CopySchema {
		undo()
		return fmt.Errorf("置いた写しを確かめられないため、元のデータベースに戻しました: %v", err)
	}
	return nil
}

func copyFileSync(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// appRunning は、アプリが待ち受けているか（動いているあいだは戻さない）。
func appRunning(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// confirmRollback は、画面で「はい」（か yes）と入れたときだけ進める。
func confirmRollback(in io.Reader) bool {
	line, _ := bufio.NewReader(in).ReadString('\n')
	a := strings.TrimSpace(line)
	return a == "はい" || strings.EqualFold(a, "yes")
}

// runRollbackDB は -rollback-db の本体。
func runRollbackDB(ctx context.Context, configPath, pick string, yes bool, in io.Reader, out io.Writer, now time.Time) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if _, err := resolveDataPlace(ctx, &cfg, true); err != nil {
		return err
	}
	if appRunning(cfg.Network.Port) {
		return fmt.Errorf("アプリが動いています（http://localhost:%d）。アプリの窓を閉じて止めてから、もう一度実行してください", cfg.Network.Port)
	}
	// DB は開かない（決めの控えは読まない）。暗号化の決めが分からないときも、写しの置き場所の候補（保存先・DB の隣）をどちらも探す
	p, err := planRollback(ctx, cfg.DatabasePath(), preMigrateDirs(ctx, cfg, nil), pick, now)
	if err != nil {
		return err
	}
	cur := "読めません"
	if p.CurrentSchema >= 0 {
		cur = fmt.Sprintf("版 %d", p.CurrentSchema)
	}
	fmt.Fprintf(out, "データベースを、新しい版にする前の写しへ戻します（データベースは開きません）。\n"+
		"  データベース:             %s（%s）\n  戻す写し:                 %s（版 %d）\n  いまのデータベースの退避先: %s（消しません）\n",
		p.DBPath, cur, p.Copy, p.CopySchema, p.Aside)
	if !yes {
		fmt.Fprint(out, "\n戻してよければ「はい」と入れて Enter を押してください: ")
		if !confirmRollback(in) {
			return errors.New("取りやめました（何も変えていません）")
		}
	}
	if err := applyRollback(ctx, p); err != nil {
		return err
	}
	fmt.Fprintf(out, "\n戻しました。いまのデータベースは %s に退避してあります。\n"+
		"次に、前の版のインストーラで入れ直してから、アプリを起動してください。\n"+
		"（新しい版のまま起動すると、データベースをもう一度移します。）\n", p.Aside)
	return nil
}
