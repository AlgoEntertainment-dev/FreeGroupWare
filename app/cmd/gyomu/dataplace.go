package main

// 業務データの保存場所。
//
// 保存場所は、技術の識別子の場所（%ProgramData%\Gyomu。製品名が変わっても動かない）に記録（storage.json）で持つ。
// 保存場所には目印（data-location.json）を置き、記録と目印が合わなければ、空のデータベースを作らずに起動を止める。
//   - インストーラの「会社のデータの保存場所」で決める（installdata.go）。決めなかったとき（「バックアップから始める」・
//     サイレントのインストール・全消去のあと）は、はじめての起動で、この端末のブラウザで保存場所を決めてもらう（既定は %ProgramData%\<会社>\<製品>\data。ほかの内蔵ドライブも選べる。
//     OneDrive・ネットワーク・共有フォルダ・USB などの取り外せるドライブ・一時フォルダ・システムのフォルダは断る）。
//     Windows を入れ直したときなどは、前の業務データのフォルダを選んで引き継げる
//   - 前の版からの更新: 前の版の場所（%ProgramData%\Gyomu\data\gyomu.db）をそのまま記録して使う（データは動かさない）
//   - 移す: 管理画面で予約し、次の起動でデータベースを開く前に移す（datalocation.PerformMove: 確かめる → 止めた状態で写す →
//     件数と SHA-256 で確かめる → 切り替える）。新しい場所で起動できれば元の場所に「移した」と書き、できなければ記録を元に戻して元の場所で起動する
//   - 設定ファイル・環境変数（GYOMU_DATA_DIR）で置き場を決めているとき（開発・試験）は使わない

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
)

// dataPlace は、保存場所を記録で持つときの状態。nil なら、設定ファイル・環境変数で置き場を決めている。
type dataPlace struct {
	store datalocation.Store
	loc   datalocation.Location
	// sys はドライブ・フォルダを調べる機能（nil ならこの PC。試験で差し替える）
	sys datalocation.System
	// chosen は、この起動で保存場所を決めたこと（はじめての起動）。reconnected は、前の業務データを引き継いだこと。
	// restored は、バックアップから始めたこと
	chosen      bool
	reconnected bool
	restored    bool
	// recovered は、保存場所を確かめる前に、前の起動で途中で止まっていた復元を、置く前のデータに戻した結果（起動のあとで知らせる）
	recovered *backup.RestoreResult
}

// managedDataLocation は、保存場所を記録で持つかを返す。
func managedDataLocation(cfg config.Config) bool {
	return !cfg.Storage.DataDirExplicit
}

func newLocationStore() datalocation.Store {
	// 作った保存場所と記録の置き場の権限を絞る（secure.go）
	return datalocation.Store{ControlDir: config.ControlDir(), DBFile: branding.DatabaseFileName, Product: branding.TechnicalID, Secure: secureFolder}
}

// chooseFunc は、はじめての起動で保存場所を決めてもらう手段（試験で差し替える）。
type chooseFunc func(ctx context.Context, cfg config.Config, ls datalocation.Store) (server.StorageChoice, error)

// resolveDataPlace は、業務データの保存場所を決めて確かめ、cfg をその場所に向ける（データベースを開く前に呼ぶ）。
func resolveDataPlace(ctx context.Context, cfg *config.Config, checkOnly bool) (*dataPlace, error) {
	if !managedDataLocation(*cfg) {
		return nil, nil
	}
	return resolveDataPlaceWith(ctx, cfg, newLocationStore(), config.ControlDir(), nil, checkOnly, chooseDataLocation)
}

func resolveDataPlaceWith(ctx context.Context, cfg *config.Config, ls datalocation.Store, legacyRoot string,
	sys datalocation.System, checkOnly bool, choose chooseFunc) (*dataPlace, error) {
	p := &dataPlace{store: ls, sys: sys}
	loc, err := ls.Resolve(legacyRoot)
	if errors.Is(err, datalocation.ErrMissing) {
		// 復元の途中で止まっていた（DB の名前を変えて残したところで停電した など）なら、DB が無いのは途中だから。
		// 空の DB を作らずに止める前に、手順の記録から置く前のデータに戻して、もう一度確かめる
		rec, rerr := recoverRestoreBeforeResolve(ls, *cfg, checkOnly)
		if rerr != nil {
			return nil, rerr
		}
		if rec != nil {
			p.recovered = rec
			loc, err = ls.Resolve(legacyRoot)
		}
	}
	switch {
	case errors.Is(err, datalocation.ErrNotChosen):
		if checkOnly {
			return nil, errors.New("業務データの保存場所がまだ決まっていません（はじめての起動）。アプリを起動して、この端末のブラウザで決めてください")
		}
		choice, err := choose(ctx, *cfg, ls)
		if err != nil {
			return nil, err
		}
		loc, p.chosen, p.reconnected, p.restored = choice.Location, true, choice.Reconnected, choice.Restored
	case errors.Is(err, datalocation.ErrMissing):
		return nil, fmt.Errorf("%w\n\n"+
			"  データを守るため、空のデータベースは作らずに起動を止めました。\n"+
			"  - 保存場所のドライブがつながっているか、フォルダの名前が変わっていないかを確かめて、起動し直してください。\n"+
			"  - 保存場所の記録: %s", err, ls.PointerPath())
	case err != nil:
		return nil, err
	}
	if loc.Adopted && !p.chosen {
		slog.Info("前の版の保存場所を、そのまま使います（場所を記録しました）", "root", loc.Root)
	}
	// インストーラの「会社のデータの保存場所」で決めて、はじめて起動した（まだデータベースを作っていない）。決めたことを操作履歴に残す
	if loc.Fresh && !p.chosen {
		p.chosen = true
	}
	p.loc = loc
	cfg.UseLocation(loc.Root, loc.Layout)
	return p, nil
}

// recoverRestoreBeforeResolve は、記録した保存場所に、途中で止まった復元の手順の記録があれば、置く前のデータに戻す（無ければ nil, nil）。
func recoverRestoreBeforeResolve(ls datalocation.Store, cfg config.Config, checkOnly bool) (*backup.RestoreResult, error) {
	ptr, err := ls.ReadPointer()
	if err != nil || ptr == nil {
		return nil, nil
	}
	cfg.UseLocation(ptr.Root, ptr.Layout)
	dataDir := cfg.Storage.DataDir
	if !backup.HasInterruptedRestoreAt(dataDir) {
		return nil, nil
	}
	if checkOnly {
		return nil, fmt.Errorf("前の起動で、バックアップからの復元の途中で止まっています（%s）。-check を付けずに起動すると、復元の前のデータに戻します",
			filepath.Join(dataDir, "restore-journal.json"))
	}
	return backup.RecoverInterruptedRestore(dataDir)
}

// chooseDataLocation は、はじめての起動で、この端末のブラウザから業務データの保存場所を決めてもらう（データベースを開く前）。
// この端末（127.0.0.1）だけで待ち受け、決まったら止めて、いつもの起動を続ける。
func chooseDataLocation(ctx context.Context, cfg config.Config, ls datalocation.Store) (server.StorageChoice, error) {
	// 「バックアップから始める」で戻すファイル（添付ファイル・共有資料）も、受け取りと同じ決まり（形式・ウイルスの検査）で確かめる
	// （DB を開く前なので、受け付けなかったものの記録はログにだけ残す）
	scanner, scanTimeout := filescan.FromConfig(cfg.FileScan)
	restoreCheck := filescan.New(filescan.Options{Scanner: scanner, Timeout: scanTimeout})
	setup := server.NewStorageSetup(server.StorageSetupOptions{
		Store:            ls,
		Brand:            cfg.Brand,
		Version:          version,
		DefaultRoot:      config.DefaultNewDataRoot(cfg.Brand),
		Suffix:           config.NewDataRootSuffix(cfg.Brand),
		ProgramDir:       programDir(),
		RestoreFileCheck: restoreCheck.CheckRestored,
		// この端末の画面に Windows のフォルダを選ぶ窓を出す（業務データの場所・バックアップを保管したフォルダ）
		FolderPicker:          folderpick.Native(),
		FolderPickerAvailable: folderpick.Available,
	})
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Network.Port)
	hs := &http.Server{Addr: addr, Handler: setup.Handler(), ReadHeaderTimeout: 15 * time.Second}
	// 待ち受けの口を開いてから、ブラウザで開く
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return server.StorageChoice{}, fmt.Errorf("待ち受けを開始できません (%s): %w", addr, err)
	}
	errCh := make(chan error, 1)
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("待ち受けを続けられません (%s): %w", addr, err)
		}
	}()

	line := strings.Repeat("=", 60)
	fmt.Printf("\n%s\n  %s  (version %s)\n%s\n", line, cfg.Brand.DisplayName, version, line)
	fmt.Printf("\n  はじめての起動です。まず、業務データの保存場所を決めてください。\n")
	fmt.Printf("  この端末のブラウザで  %s  を開いてください。\n", appURL(cfg))
	fmt.Printf("  （保存場所を決めるまでは、この端末からだけ開けます）\n")
	fmt.Printf("\n  終了するには Ctrl+C を押してください。\n\n%s\n\n", line)
	slog.Info("はじめての起動です。この端末のブラウザで、業務データの保存場所を決めてください", "url", appURL(cfg))
	if desktop {
		// 窓を出さずに動くとき（desktop.go）は、ブラウザで開いて案内する
		openBrowser(appURL(cfg))
		notifyDesktop("はじめての起動です。ブラウザで、会社のデータの保存場所を決めてください（" + appURL(cfg) + "）。")
	}

	var choice server.StorageChoice
	select {
	case choice = <-setup.Chosen():
	case err := <-errCh:
		return choice, err
	case <-stopCh:
		_ = hs.Close()
		return choice, errStoppedBeforeChoice
	case <-ctx.Done():
		_ = hs.Close()
		return choice, ctx.Err()
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil {
		_ = hs.Close()
	}
	slog.Info("業務データの保存場所を決めました", "root", choice.Location.Root, "reconnected", choice.Reconnected)
	return choice, nil
}

// openBusinessData は、保存場所を移す予約があれば移し、データベースを開く（-check のときは移さない）。
// 新しい場所で開けなければ（起動の確かめに失敗）、記録を元の場所に戻して、元の場所で開き直す（元のデータには触っていない）。
// cfg は、最後に使う保存場所に向け直す。
func openBusinessData(ctx context.Context, cfg *config.Config, place *dataPlace, checkOnly bool) (*store.DB, error) {
	moved := place.performPendingMove(ctx, checkOnly)
	if moved != nil {
		cfg.UseLocation(moved.To.Root, moved.To.Layout)
	}
	db, err := openDatabase(ctx, *cfg)
	if err != nil && moved != nil {
		slog.Error("新しい保存場所で起動できませんでした。元の保存場所に戻します", "to", moved.To.Root, "error", err)
		if rerr := moved.Rollback(err.Error()); rerr != nil {
			return nil, fmt.Errorf("%w\n  元の保存場所に戻す記録も書けませんでした: %v", err, rerr)
		}
		cfg.UseLocation(moved.From.Root, moved.From.Layout)
		place.loc = moved.From
		moved = nil
		db, err = openDatabase(ctx, *cfg)
	}
	if err != nil {
		return nil, err
	}
	// 新しい保存場所で起動できた（データベースを開く・整合性・マイグレーション・機能の定義）。元の場所に「移した」と書く
	if moved != nil {
		moved.Finish()
		forgetBackupDirInside(ctx, db, moved.From.Root)
	}
	place.afterDatabaseReady(ctx, db, checkOnly)
	return db, nil
}

// performPendingMove は、移す予約があれば移す（復元のあと・データベースを開く前）。移せたら *Moved を返す。
// 移せなかったら、元の保存場所のまま続ける（理由は結果に残し、起動のあとで管理者へ知らせる）。
func (p *dataPlace) performPendingMove(ctx context.Context, checkOnly bool) *datalocation.Moved {
	if p == nil || checkOnly {
		return nil
	}
	req, err := p.store.PendingMove()
	if err != nil {
		slog.Error("保存場所を移す予約を読めません。予約を取り消し、元の保存場所のまま使います", "error", err)
		_ = p.store.CancelMove()
		return nil
	}
	if req == nil {
		return nil
	}
	fmt.Printf("\n  業務データの保存場所を移しています（%s → %s）。終わるまでお待ちください…\n\n", p.loc.Root, req.To)
	moved, res := p.store.PerformMove(ctx, p.loc, *req, datalocation.MoveOptions{
		System: p.sys,
		// 採番の控え（発行済みの番号。復元で DB が戻っても番号を使い回さないためのもの）と、
		// バックアップの暗号化の決め・封をした鍵も一緒に移す
		Extra: []string{filepath.Base(numbering.DefaultWatermarkPath(p.loc.Root)), backup.ProtectionFileName},
	})
	if moved == nil {
		slog.Error("業務データの保存場所を移せませんでした。元の保存場所のまま使います", "to", req.To, "reason", res.Message)
		return nil
	}
	slog.Info("業務データを写して確かめました。新しい保存場所で起動を確かめます",
		"from", res.From, "to", res.To, "files", res.Files, "tables", res.Tables, "rows", res.Rows)
	p.loc = moved.To
	return moved
}

// afterDatabaseReady は、データベースを開けたあとに、保存場所の記録を仕上げ（次の起動から、DB が無ければ止める）、
// 決めた・移した結果を操作履歴と管理者へのお知らせに残す。
func (p *dataPlace) afterDatabaseReady(ctx context.Context, db *store.DB, checkOnly bool) {
	if p == nil {
		return
	}
	if err := p.store.MarkDatabaseReady(); err != nil {
		slog.Warn("保存場所の記録を仕上げられませんでした（次の起動でもう一度試します）", "error", err)
	}
	if checkOnly {
		return
	}
	if p.chosen {
		summary := "業務データの保存場所を決めました（" + p.loc.Root + "）"
		if p.reconnected {
			summary = "前に使っていた業務データを引き継いで、保存場所に決めました（" + p.loc.Root + "）"
		}
		if p.restored {
			summary = "バックアップから始めました（業務データの保存場所: " + p.loc.Root + "）"
		}
		audit.Record(ctx, db.Write(), audit.Entry{
			Action: audit.ActionSettingUpdate, TargetType: "data_location", Summary: summary,
			Detail: map[string]any{"root": p.loc.Root, "layout": p.loc.Layout, "reconnected": p.reconnected, "restored": p.restored},
		})
	}
	if res, err := p.store.TakeMoveResult(); err != nil {
		slog.Warn("保存場所を移した結果を読めません", "error", err)
	} else if res != nil {
		recordMoveResult(ctx, db, res)
	}
}

// serverOptions は、「設定」の「保存・バックアップ設定」の画面に渡すもの（nil なら画面からは移さない）。
func (p *dataPlace) serverOptions() *server.StorageOptions {
	if p == nil {
		return nil
	}
	return &server.StorageOptions{Store: p.store, Location: p.loc, System: p.sys}
}

// recordMoveResult は、移した（移せなかった）結果を、操作履歴と管理者へのお知らせに残す。
func recordMoveResult(ctx context.Context, db *store.DB, res *datalocation.MoveResult) {
	audit.Record(ctx, db.Write(), audit.Entry{
		Action: audit.ActionSettingUpdate, TargetType: "data_location", Summary: res.Message,
		Detail: map[string]any{
			"ok": res.OK, "from": res.From, "to": res.To, "files": res.Files, "bytes": res.Bytes,
			"tables": res.Tables, "rows": res.Rows, "steps": res.Steps, "requested_by": res.RequestedBy, "finished_at": res.FinishedAt,
		},
	})
	title, sev := "業務データの保存場所を移しました", notify.SeverityInfo
	if !res.OK {
		title, sev = "業務データの保存場所を移せませんでした（元の保存場所のまま使っています）", notify.SeverityWarn
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind:         notify.KindSystem,
		Severity:     sev,
		Title:        title,
		Body:         truncateForNotice(res.Message),
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

// forgetBackupDirInside は、画面で決めたバックアップの保存先が、移す前の保存場所の中なら、その決めを消す
// （移した先の backups を使う。移す前の場所へバックアップを書き続けないように）。
func forgetBackupDirInside(ctx context.Context, db *store.DB, oldRoot string) {
	dir := readSetting(ctx, db, "backup.dir")
	if dir == "" || !datalocation.Within(dir, oldRoot) {
		return
	}
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM app_setting WHERE key = 'backup.dir'`); err != nil {
		slog.Warn("バックアップの保存先の決めを消せませんでした", "error", err)
		return
	}
	audit.Record(ctx, db.Write(), audit.Entry{
		Action: audit.ActionSettingUpdate, TargetType: "backup",
		Summary: "バックアップの保存先が移す前の保存場所の中だったため、移した先の backups に戻しました",
		Detail:  map[string]any{"old": dir},
	})
}

// programDir は、プログラム（gyomu.exe）の場所（画面に出すだけ）。
func programDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}
