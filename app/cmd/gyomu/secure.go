package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/config"
	"gyomu/app/internal/fsacl"
)

// secureFolder は、業務データか設定のフォルダの権限を、親の権限を引き継がないものにする
// （SYSTEM・Administrators はフル・アプリを動かす利用者は変更・Users には与えない）。
// できなくても業務は止めない（ログに残す。インストーラが作ったフォルダは、インストーラが絞る）。
func secureFolder(dir string) {
	r, err := fsacl.Secure(dir)
	switch {
	case err != nil:
		slog.Warn("フォルダの権限を絞れませんでした（業務は続けます。この親機にログオンできるほかの利用者が、中を見られるおそれがあります）",
			"dir", dir, "reason", err.Error())
	case r.Changed:
		slog.Info("フォルダの権限を、親の権限を引き継がないもの（SYSTEM・Administrators・アプリを動かす利用者だけ）にしました", "dir", dir)
	}
}

// secureDataFolders は、起動のときに、業務データの保存場所と設定のフォルダ（%ProgramData%\Gyomu）の権限を確かめて絞る
// （前の版で作ったフォルダも、ここで絞る。すでに絞ってあれば変えない）。
func secureDataFolders(cfg config.Config) {
	dirs := []string{config.ControlDir()}
	if managedDataLocation(cfg) {
		if p, err := newLocationStore().ReadPointer(); err == nil && p != nil {
			dirs = append(dirs, p.Root)
		}
	} else {
		dirs = append(dirs, cfg.Storage.DataDir)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		key := strings.ToLower(filepath.Clean(d))
		if d == "" || seen[key] {
			continue
		}
		seen[key] = true
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		secureFolder(d)
	}
}
