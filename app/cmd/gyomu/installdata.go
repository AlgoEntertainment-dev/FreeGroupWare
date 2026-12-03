package main

// インストーラの「会社のデータの保存場所」の画面が使う指示。
//
//   - -check-data-dir <場所> -result <ファイル>: 選んだ場所を、はじめての起動の画面と同じ決まりで確かめる（何も残さない）
//   - -set-data-dir <場所> [-use-existing] -result <ファイル>: 確かめて、保存場所に決める（フォルダ・目印・記録を作る）。
//     インストーラは、アプリを動かす利用者（昇格する前の利用者）の権限で呼ぶ（作ったフォルダの権限を、その利用者に合わせるため）
//
// 結果のファイル（UTF-8・BOM つき）: 1 行目に整えた場所、2 行目からに、利用者に見せる文。
// 終わりの番号: 0 使える（新しく作る・決めた）・10 前に使っていた業務データがある（引き継げる）・
// 11 保存場所がもう決まっている（入れ替え）・1 使えない・2 結果を書けない。

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/config"
	"gyomu/app/internal/datalocation"
)

const (
	exitDataDirOK       = 0
	exitDataDirBad      = 1
	exitDataDirIO       = 2
	exitDataDirExisting = 10
	exitDataDirDecided  = 11
)

// dataDirVerdict は、選んだ場所を確かめた結果。
type dataDirVerdict struct {
	code    int
	path    string
	message string
}

// checkDataDir は、選んだ場所を、はじめての起動の画面と同じ決まりで確かめる（ls は記録の置き場。sys が nil ならこの PC）。
func checkDataDir(ls datalocation.Store, raw string, sys datalocation.System) dataDirVerdict {
	path := strings.TrimSpace(raw)
	ex := ls.Inspect(path)
	if ex.Found && !ex.Usable {
		msg := ex.Message
		if msg == "" {
			msg = "このフォルダの業務データは使えません。"
		}
		return dataDirVerdict{code: exitDataDirBad, path: path, message: msg + "\n別のフォルダを選んでください。"}
	}
	chk := datalocation.Check(path, datalocation.Options{System: sys, Existing: ex.Usable})
	if !chk.OK {
		return dataDirVerdict{code: exitDataDirBad, path: chk.Path, message: strings.Join(chk.Problems(), "\n")}
	}
	if ex.Usable {
		return dataDirVerdict{code: exitDataDirExisting, path: chk.Path, message: ex.Message}
	}
	return dataDirVerdict{code: exitDataDirOK, path: chk.Path, message: "使えます。"}
}

// setDataDir は、選んだ場所を確かめて、保存場所に決める。useExisting は、前に使っていた業務データを引き継ぐこと。
// もう保存場所が決まっている（前の版・入れ直す前の記録がある）ときは、変えない。
func setDataDir(ls datalocation.Store, legacyRoot, raw string, useExisting bool, sys datalocation.System) dataDirVerdict {
	switch loc, err := ls.Resolve(legacyRoot); {
	case err == nil:
		if strings.EqualFold(filepath.Clean(loc.Root), filepath.Clean(strings.TrimSpace(raw))) {
			return dataDirVerdict{code: exitDataDirOK, path: loc.Root, message: "この場所に決まっています。"}
		}
		return dataDirVerdict{code: exitDataDirDecided, path: loc.Root,
			message: "会社のデータの保存場所は、もう決まっています（" + loc.Root + "）。変えるときは、アプリの「設定」の「保存・バックアップ設定」から移します。"}
	case !errors.Is(err, datalocation.ErrNotChosen):
		return dataDirVerdict{code: exitDataDirDecided, path: strings.TrimSpace(raw),
			message: "会社のデータの保存場所の記録があります（" + err.Error() + "）。アプリを起動して、案内を確かめてください。"}
	}
	v := checkDataDir(ls, raw, sys)
	switch {
	case v.code == exitDataDirBad:
		return v
	case v.code == exitDataDirExisting && !useExisting:
		return dataDirVerdict{code: exitDataDirBad, path: v.path,
			message: "選んだフォルダには、前に使っていた業務データがあります。引き継いで使うか、別の空のフォルダを選んでください。"}
	case v.code == exitDataDirOK && useExisting:
		return dataDirVerdict{code: exitDataDirBad, path: v.path,
			message: "選んだフォルダに、引き継げる業務データがありません。"}
	}
	var err error
	if useExisting {
		_, err = ls.Reconnect(v.path)
	} else {
		_, err = ls.Initialize(v.path)
	}
	if err != nil {
		return dataDirVerdict{code: exitDataDirBad, path: v.path, message: err.Error() + "\n別の場所を選ぶか、フォルダの権限を確かめてください。"}
	}
	if useExisting {
		return dataDirVerdict{code: exitDataDirOK, path: v.path, message: "前に使っていた業務データを引き継ぎます。"}
	}
	return dataDirVerdict{code: exitDataDirOK, path: v.path, message: "保存場所に決めました。"}
}

// runInstallerDataDir は、インストーラの指示を行い、結果をファイルに書いて、終わりの番号を返す。
func runInstallerDataDir(check, set string, useExisting bool, result string) int {
	var v dataDirVerdict
	if set != "" {
		v = setDataDir(newLocationStore(), config.ControlDir(), set, useExisting, nil)
	} else {
		v = checkDataDir(newLocationStore(), check, nil)
	}
	if result != "" {
		if err := writeDataDirResult(result, v); err != nil {
			return exitDataDirIO
		}
	}
	return v.code
}

// writeDataDirResult は、結果をファイルに書く（UTF-8・BOM つき・CRLF。インストーラの LoadStringsFromFile で読む）。
func writeDataDirResult(file string, v dataDirVerdict) error {
	text := string(rune(0xFEFF)) + v.path + "\r\n" + strings.ReplaceAll(v.message, "\n", "\r\n") + "\r\n"
	return os.WriteFile(file, []byte(text), 0o600)
}
