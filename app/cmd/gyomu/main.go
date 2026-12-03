// コマンド gyomu は親機で動くローカル業務管理サーバー。
//
// 起動の流れ
//  1. 設定を読む（会社のデータの全消去の予約があれば、ここで消す。erase.go）
//  2. 業務データの保存場所を確かめる（見つからなければ、空の DB を作らずに止める。はじめての起動なら、
//     この端末のブラウザで決めてもらう。dataplace.go）
//  3. 保留中の復元があれば適用する（DB を開く前に行う必要がある）
//  4. 保存場所を移す予約があれば移す（DB を開く前。新しい場所で起動できなければ元の場所に戻す）
//  5. DB を開き、マイグレーションを適用し、モジュール定義を同期する
//  6. HTTP サーバーを起動する
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/documents"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/instancelock"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/recovery"
	"gyomu/app/internal/search"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/winenv"
)

// version はビルド時に -ldflags で埋め込む。
var version = "0.1.0-dev"

func main() {
	// 窓を出さずに動く（desktop.go）。コマンドから使う指示だけ、コマンドプロンプトの窓に出す
	closeOwnConsole := func() {}
	switch consoleMode(os.Args[1:]) {
	case "parent":
		useParentConsole()
	case "own":
		closeOwnConsole = useOwnConsole()
	}
	desktop = !stdHandleValid(windows.STD_OUTPUT_HANDLE)
	watchSignals()

	// 置いたファイルの照らし合わせ（置き場の一覧と記録を比べて報告するだけ。何も消さない・直さない）
	if len(os.Args) > 1 && os.Args[1] == "storage-reconcile" {
		os.Exit(runStorageReconcile(os.Args[2:], os.Stdout, os.Stderr))
	}
	var (
		configPath  = flag.String("config", "", "設定ファイルの場所")
		showVersion = flag.Bool("version", false, "バージョンを表示して終了する")
		checkOnly   = flag.Bool("check", false, "設定と DB を確認して終了する（起動はしない）")
		testClock   = flag.Bool("test-clock", false, "開発・検証用: GYOMU_TEST_NOW か GYOMU_TEST_CLOCK_OFFSET の時計で動かす（本番のデータでは使わない。testclock.go）")
		// 新しい版を入れたあとにうまく動かないとき（rollback.go）
		rollbackDB   = flag.Bool("rollback-db", false, "新しい版を入れたあと、データベースを更新の前の写し（pre-migrate）へ戻す（データベースは開かない。戻す前に、いまのデータベースを退避する）")
		rollbackFile = flag.String("rollback-file", "", "-rollback-db で戻す写しの名前（省略すると、いちばん新しい写し）")
		assumeYes    = flag.Bool("yes", false, "-rollback-db の確認（「はい」の入力）を省く")
		// ログオンの自動起動・起動し直し（ブラウザを開かない。desktop.go）
		backgroundFlag = flag.Bool("background", false, "起動してもブラウザを開かない（ログオンの自動起動で使う）")
		// インストーラの「会社のデータの保存場所」の画面が使う（installdata.go）
		checkDataDirFlag = flag.String("check-data-dir", "", "インストーラ用: 業務データの保存場所に使えるかを確かめる（何も残さない）")
		setDataDirFlag   = flag.String("set-data-dir", "", "インストーラ用: 業務データの保存場所に決める")
		useExistingFlag  = flag.Bool("use-existing", false, "インストーラ用: -set-data-dir で、前に使っていた業務データを引き継ぐ")
		resultFlag       = flag.String("result", "", "インストーラ用: 結果を書くファイル")
	)
	flag.Parse()
	background = *backgroundFlag

	// 知らない指示・打ち間違い（例: `gyomu read-only -on`）で、黙って業務のサーバーが起動しないようにする。
	// ここは設定を読む前・データの置き場を触る前なので、何も作らずに終わる（args.go）
	if code := rejectUnknownArgs(flag.Args(), os.Stderr); code >= 0 {
		os.Exit(code)
	}

	if *checkDataDirFlag != "" || *setDataDirFlag != "" {
		os.Exit(runInstallerDataDir(*checkDataDirFlag, *setDataDirFlag, *useExistingFlag, *resultFlag))
	}
	if *showVersion {
		fmt.Printf("%s version %s\n", branding.TechnicalID, version)
		return
	}
	if *rollbackDB {
		err := runRollbackDB(context.Background(), *configPath, *rollbackFile, *assumeYes, os.Stdin, os.Stdout, time.Now())
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nデータベースを戻せませんでした:\n  %v\n\n", err)
		}
		closeOwnConsole()
		if err != nil {
			os.Exit(1)
		}
		return
	}

	err := run(*configPath, *checkOnly, *testClock)
	close(runFinished)
	switch {
	case errors.Is(err, errStoppedBeforeChoice) && stopRequested():
		// はじめての起動の画面のまま、終了・起動し直しを選んだ（失敗ではない）
	case err != nil:
		slog.Error("起動できませんでした", "error", err)
		if desktop {
			// 窓が無いため、知らせの窓で理由を出す
			showStartError(err)
		} else {
			// 起動失敗は利用者にも分かるよう、日本語で標準エラーへ出す
			fmt.Fprintf(os.Stderr, "\n起動できませんでした:\n  %v\n\n", err)
		}
		os.Exit(1)
	}
	if restartRequested.Load() {
		restartSelf(*configPath)
	}
}

func run(configPath string, checkOnly, testClockFlag bool) error {
	// ---- 1) 設定 --------------------------------------------------------
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	setupLogging(cfg)
	appName = cfg.Brand.DisplayName

	// 窓を出さずに動くとき（desktop.go）: 同じポートでもう動いていれば、ブラウザで開くだけにする。
	// 動かすときは、通知領域にアイコンを置く（「ブラウザで開く」「起動し直す」「終了する」）
	if desktop && !checkOnly {
		release, ok := claimInstance(cfg.Network.Port)
		if !ok {
			slog.Info("もう動いています。ブラウザで開きます", "url", appURL(cfg))
			if !background {
				openBrowser(appURL(cfg))
			}
			return nil
		}
		defer release()
		defer startDesktop(cfg)()
	}

	// 開発・検証のためのテスト用の時計（-test-clock を付けたときだけ。本番では使わない。testclock.go）
	tc, err := resolveTestClock(testClockFlag, cfg, os.Getenv, time.Now())
	if err != nil {
		return err
	}
	defer tc.install()()

	ctx := context.Background()

	// アプリが Windows に登録するもの（ファイアウォールの規則・自動起動）の名前を記録する（アンインストールで消すため）
	winenv.RecordRegistrationsIn(filepath.Join(config.ControlDir(), winenv.RegistrationsFileName))

	// ---- 1') 会社のデータの全消去の予約（erase.go） ------------
	// 予約があれば、保存場所を確かめる前・データベースを開く前に消す。消し終えたら保存場所の記録が無くなるため、
	// そのまま、はじめての起動の画面（結果を出す）になる
	if err := runPendingErase(cfg, checkOnly); err != nil {
		return err
	}
	// ---- 2) 業務データの保存場所（dataplace.go） ----------------
	// 記録した保存場所を確かめる。見つからなければ、空のデータベースを作らずに起動を止める。
	// はじめての起動なら、この端末のブラウザで保存場所を決めてもらう（データベースを開く前）
	place, err := resolveDataPlace(ctx, &cfg, checkOnly)
	if err != nil {
		return err
	}

	// ---- 2'') 二重起動の防止（instancelock） ---------------------------------
	// 同じ置き場で 2 つめのアプリが動くと、片方の書き込みがもう片方から見えないまま進む。
	// 置き場の鍵を取れなければ、データベースを開かずに止める（-check は読むだけなので鍵を取らない）
	if !checkOnly {
		lock, err := instancelock.Acquire(cfg.Storage.DataDir)
		if err != nil {
			return err
		}
		defer lock.Release()
	}

	slog.Info("起動しています",
		"version", version,
		"data_dir", cfg.Storage.DataDir,
		"config", orDefault(cfg.SourcePath, "(既定値)"),
	)

	// 業務データベースの置き場所だけは、作れなければ安全に続けられない。
	// 添付・ログ・バックアップの保存先は、作れなくても業務は続けられるため警告に留める。
	// バックアップ先の異常は、起動後に管理者へ通知し、画面から保存先を直せるようにする。
	if err := os.MkdirAll(filepath.Dir(cfg.DatabasePath()), 0o700); err != nil {
		return fmt.Errorf("データベースの保存先を作成できません (%s): %w", filepath.Dir(cfg.DatabasePath()), err)
	}
	for _, dir := range []string{cfg.AttachmentDir(), cfg.SharedDocumentDir(), cfg.MailAttachmentDir(), cfg.LogDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			slog.Warn("フォルダを作成できません。関連する機能が使えない可能性があります", "dir", dir, "error", err)
		}
	}

	// 採番の控え（DB の外に置く）
	// 復元で DB が過去へ戻っても、発行済みの伝票番号を再利用しないための控え。
	watermark := openWatermark(cfg)

	// ---- 3) 保留中の復元・4) 保存場所を移す予約・5) データベース ------------------
	// 復元はデータベースを開く前に行う（開いたあとではファイルを差し替えられない）。いまのデータの名前を変えて残してから置き、
	// 整合性と件数を確かめる。通らなければ残したデータに戻して起動を続ける（管理者へ知らせる）。復元したデータで開けなければ
	// （DB の移行の失敗など）、復元の前のデータに戻して開き直す（restorestart.go）。
	// 移す予約（「設定」の「保存・バックアップ設定」）があれば、復元のあと・データベースを開く前に移す
	// （アプリが止まった状態で写し、件数と SHA-256 で確かめてから切り替える）。移せなければ元の場所のまま続け、
	// 新しい場所で起動できなければ元の場所に戻す（dataplace.go）。データベースを開き、整合性・マイグレーション・機能の定義を確かめる
	dirBefore := cfg.Storage.DataDir
	db, restored, prior, err := applyRestoreAndOpen(ctx, &cfg, place, checkOnly, watermark)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	// 業務データと設定のフォルダの権限（親の権限を引き継がない。前の版で作ったものも絞る。できなくても業務は止めない。secure.go）
	if !checkOnly {
		secureDataFolders(cfg)
	}
	applied := restored != nil && restored.OK
	if cfg.Storage.DataDir != dirBefore {
		watermark = openWatermark(cfg) // 移した先の控え（一緒に移してある）を使う
	}
	// 共有資料の受け取りの途中で止まった一時ファイルを片付ける（1 日より前のもの）
	if n := documents.NewFiles(cfg.SharedDocumentDir(), cfg.SharedDocumentMaxBytes(), nil).CleanupIncoming(24 * time.Hour); n > 0 {
		slog.Info("共有資料の受け取りの途中で止まった一時ファイルを片付けました", "count", n)
	}

	// ---- 6) 採番の整合 --------------------------------------------------
	// 控えより遅れているカウンターを進める（復元の直後はここで再利用が防がれる）
	numbering.UseWatermark(watermark)
	if adj, err := numbering.Reconcile(ctx, db, watermark); err != nil {
		slog.Warn("採番の整合確認に失敗しました", "error", err)
	} else if len(adj) > 0 {
		for _, a := range adj {
			slog.Info("発行済みの番号を再利用しないよう、採番を進めました",
				"code", a.Code, "period", a.Period, "from", a.From, "to", a.To)
		}
		audit.Record(ctx, db.Write(), audit.Entry{
			Action:     audit.ActionSettingUpdate,
			TargetType: "numbering",
			Summary:    fmt.Sprintf("発行済みの番号を再利用しないよう、採番を %d 件進めました", len(adj)),
			Detail:     map[string]any{"adjustments": adj, "after_restore": applied},
		})
	}

	// ---- 5) 各機能の組み立て --------------------------------------------
	// 公開範囲: 管理者が「接続設定」の画面で保存した値を使う（環境変数 GYOMU_EXPOSE があればそちら）
	if cfg.ApplyAdminExpose(readSetting(ctx, db, "network.expose")) {
		slog.Info("接続設定の画面で保存した公開範囲を使います", "expose", cfg.Network.Expose)
	}
	// 社内 LAN の HTTPS: 管理者が「接続設定」の画面で保存した値を使う（社内 LAN へ公開しているときだけ効く）
	if cfg.ApplyAdminHTTPS(readSetting(ctx, db, "network.https_enabled")) {
		slog.Info("接続設定の画面で保存した「社内 LAN の HTTPS」を使います", "https", cfg.Network.HTTPSEnabled)
	}

	sessions := auth.NewSessionManager(db, time.Duration(cfg.Session.IdleTimeoutMinutes)*time.Minute)
	authn := auth.NewAuthenticator(db, sessions, auth.LoginPolicy{
		MaxFailures: cfg.Session.MaxLoginFailures,
		Lockout:     time.Duration(cfg.Session.LockoutMinutes) * time.Minute,
	})

	backupMgr := backup.NewManager(backup.Options{
		DB:            db,
		DataDir:       cfg.Storage.DataDir,
		DatabasePath:  cfg.DatabasePath(),
		AttachmentDir: cfg.AttachmentDir(),
		// 共有資料（すべての版のファイル）もバックアップと復元に入れる
		SharedDocumentDir: cfg.SharedDocumentDir(),
		// 社内メールの添付もバックアップと復元に入れる
		MailAttachmentDir: cfg.MailAttachmentDir(),
		BackupDir:         cfg.Storage.BackupDir,
		AppVersion:        version,
		KeepGens:          cfg.Backup.KeepGenerations,
		// 設定ファイルの写しを書庫に入れる（復元では戻さない）。画面で決めていないときの暗号化は、設定ファイルの backup.encrypt
		ConfigPath:     cfg.SourcePath,
		EncryptDefault: cfg.Backup.Encrypt,
		// 世代の置き場（変わっていないファイルを写し直さない）と、世代を残す決まり（画面で決めていないとき。日・週・月の境目は会社のタイムゾーン）
		Format: backup.FormatStore,
		Retention: backup.RetentionPolicy{Daily: cfg.Backup.Retention.Daily, Weekly: cfg.Backup.Retention.Weekly,
			Monthly: cfg.Backup.Retention.Monthly},
		Location: timeutil.Location(cfg.CompanyDefaults.Timezone),
		// 戻すファイル（添付ファイル・共有資料）を確かめる口は、下で受け取りの検査（filescan）を作ってから差し込む
	})
	// 自動のバックアップは、作った直後に試しの復元をする（試していないものを「復元できます」と出さない）
	backupMgr.TestAfterAuto = true
	// 前に止まった作業の残り（平文の写しを含む作業領域・途中まで書いたファイル）を片付ける
	backupMgr.CleanupWork()
	// 戻したデータの、この PC に結び付くもの（保存先の決め・接続の設定・ログインの失敗の記録・セッション）を整える。
	// 同じ PC なら戻す前のこの PC のものに、新しい PC なら元の PC のものを引き継がない（internal/recovery）
	if restored != nil && restored.OK {
		if rep, err := recovery.Apply(ctx, db, restored, prior); err != nil {
			slog.Error("バックアップから戻したあと、この PC に結び付くものを整えられませんでした", "error", err)
			restored.Steps = append(restored.Steps, "この PC に結び付くもの（保存先の決め・接続の設定など）を整えられませんでした: "+err.Error())
		} else if rep != nil && rep.NewPC {
			slog.Info("新しい PC へ復旧しました（元の PC のログインの失敗の記録・バックアップの実行の記録を片付けました）")
		}
	}
	// 復元の結果を残す（別の PC から戻したときは、この PC に無い保存先の決めを既定に戻す）
	if restored != nil {
		recordRestoreResult(ctx, db, restored, backupMgr.AfterRestore(ctx, restored))
	}

	// 画面から変更した保存先があれば、それを使う
	if dir := readSetting(ctx, db, "backup.dir"); dir != "" {
		backupMgr.UseBackupDir(dir)
	}
	// バックアップ先に問題があっても業務は止めない。管理者へ知らせ、画面から直せるようにする
	if h := backupMgr.CheckHealth(); !h.OK {
		slog.Error("バックアップの保存先に問題があります（業務は続けます）", "dir", h.Dir, "problem", h.Problem)
		notifyBackupDirProblem(ctx, db, h)
	}
	// 暗号化すると決めているのにパスフレーズが使えない（別の PC から移した など）ときは、管理者へ知らせる
	if st := backupMgr.ProtectionStatus(); st.Encrypt && !st.Ready {
		slog.Error("バックアップの暗号化の決めに問題があります（自動のバックアップは作りません）", "problem", st.Problem)
		notifyBackupProtectionProblem(ctx, db, st)
	}

	// 受け取るファイルの共通の口（隔離の場所 → 名前・形式 → ウイルスの検査 → 安全なものだけを正式な場所へ）。
	// 検査器が無い・止まっている・時間切れ・失敗のときは受け付けない（検査を省く設定は無い）
	scanner, scanTimeout := filescan.FromConfig(cfg.FileScan)
	intake := filescan.New(filescan.Options{Dir: cfg.QuarantineDir(), Scanner: scanner, Timeout: scanTimeout, DB: db})
	// 復元・試しの復元で戻すファイル（添付ファイル・共有資料）も、受け取りと同じ決まり（形式・ウイルスの検査）で確かめる。
	// 受け付けられないものが 1 つでもあれば戻さない
	backupMgr.RestoreFileCheck = intake.CheckRestored
	if n := intake.CleanupQuarantine(); n > 0 {
		slog.Info("受け取りの途中で止まった、隔離の場所のファイルを片付けました", "count", n)
	}
	if st := scanner.Status(ctx); !st.Ready {
		slog.Warn("ウイルスの検査器を使えません。添付ファイル・共有資料を受け付けません（管理画面の「ウイルス検査」で確かめられます）",
			"scanner", st.Name, "reason", st.Detail)
	}

	// ファイルの置き場: 業務データの場所のフォルダ（これまでと同じ置き方）
	files, err := newFileStorage(cfg, db)
	if err != nil {
		return err
	}
	logFileStorage(cfg)
	attachMgr := attach.NewManager(attach.Options{
		DB:         db,
		Dir:        cfg.AttachmentDir(),
		MaxBytes:   cfg.AttachmentMaxBytes(),
		AllowedExt: cfg.Storage.AttachmentAllowedExt,
		Intake:     intake,
		Files:      files,
	})
	if ignored := attachMgr.IgnoredExt(); len(ignored) > 0 {
		slog.Warn("添付ファイルの許可リスト（storage.attachment_allowed_ext）のうち、危険な形式・中身を確かめられない形式は受け付けません",
			"ext", ignored)
	}

	// 接続元・名前の確かめ。保存してある VPN の接続元の範囲・使ってよい名前は、server.New が入れる
	guard, err := netguard.New(netguard.Options{RestrictToLocalSubnet: cfg.Network.RestrictToLocalSubnet})
	if err != nil {
		return err
	}
	// 社内 LAN の HTTPS（親機の中だけの認証局）。中身は server.New のあと（使ってよい名前を読んでから）入れる
	lanTLS := &server.LANTLS{}

	// 横断検索。索引は業務データの場所の search（バックアップに入れない）。
	// 復元したときは、索引を必ず作り直す（索引の版・変更の控えの番号でも、戻ったことを見つける）
	approvalEngine := approval.NewEngine(db)
	searchSvc := search.New(search.Options{
		DB: db, Dir: cfg.SearchIndexDir(), Approval: approvalEngine,
		ForceRebuild: applied, ForceReason: "バックアップから復元したため",
	})
	defer func() { _ = searchSvc.Close() }()

	srv, err := server.New(server.Options{
		DB:       db,
		Config:   cfg,
		Auth:     authn,
		Approval: approvalEngine,
		Backup:   backupMgr,
		Attach:   attachMgr,
		// 受け取るファイルの共通の口（共有資料も同じ口を通す）
		FileScan: intake,
		Guard:    guard,
		LANTLS:   lanTLS,
		OSEnv:    winenv.New(),
		Version:  version,
		// 業務データの保存場所（記録で持つとき。「設定」の「保存・バックアップ設定」から移す予約ができる）
		Storage: place.serverOptions(),
		// ファイルの置き場（添付と同じもの。容量の画面・照らし合わせ・共有資料・全データの書き出しに使う）
		FileStore: files,
		Search:    searchSvc,
		// バックアップの保存先を選ぶ窓（親機の画面に Windows の「フォルダーの選択」を出す）
		FolderPicker:          folderpick.Native(),
		FolderPickerAvailable: folderpick.Available,
	})
	if err != nil {
		return err
	}

	if checkOnly {
		v, _ := db.SchemaVersion(ctx)
		fmt.Printf("確認しました。設定・データベースともに問題ありません（スキーマ版 %d）\n", v)
		return nil
	}

	// 社内 LAN の HTTPS: 認証局と、サーバーの証明書を用意する（使ってよい名前は、server.New が guard に入れた）
	initLANTLS(ctx, cfg, db, guard, lanTLS)

	// アプリの版が変わったことを操作履歴に残す
	recordVersionChange(ctx, db, version)

	// テスト用の時計で起動したこと・やめたことを操作履歴に残す。時計の使い方が前回と変わったら、
	// ログイン中のセッションを失効させる（testclock.go）。ふだんの起動では何もしない
	if err := recordClockMode(ctx, db, tc, time.Now()); err != nil {
		return err
	}

	// ---- 6) HTTP サーバー ------------------------------------------------
	httpServer := &http.Server{
		Addr:              cfg.ListenAddress(),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		// 添付ファイルのアップロードを考慮して書き込みは長めに取る
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  2 * time.Minute,
	}

	printStartupBanner(cfg, lanTLS.Active)
	tc.printBanner() // テスト用の時計で動いているときだけ（testclock.go）

	// 背景処理（期限切れセッションの掃除・ログイン試行の記録・送信の識別子の控え）
	defer startBackgroundJobs(ctx, db, sessions, authn)()

	// 親機のネットワーク（DHCP でのアドレスの変更・VPN のアダプターの増減）を 1 分ごとに読み直す
	stopGuard := guard.Start(ctx, time.Minute)
	defer stopGuard()
	// 社内 LAN の HTTPS: 親機のアドレス・名前が変わったら、サーバーの証明書を作り直す（1 分ごと）
	stopLANTLS := startLANTLSRefresh(ctx, cfg, guard, lanTLS)
	defer stopLANTLS()

	// 期限通知の見回り（車検・点検・納期・入金予定日・クレーム・工程の期限）
	defer startDeadlineScanner(ctx, db)()

	// 横断検索の係（索引を開き、要れば背景で作り直し、変更を 1 秒ごとに反映する。検索の直前にも反映する）
	stopSearch := searchSvc.Start(ctx)
	defer stopSearch()

	// 36 協定の上限に近づいた・超えた人へのお知らせの見回り（勤怠。起動の少し後と 1 時間ごと）
	defer startOvertimeScanner(ctx, db)()

	// GPS 打刻の位置の片付け（会社が決めた日数を過ぎた位置を消す。起動の少し後と 6 時間ごと。gps_purge_job.go）
	defer startGPSPurge(ctx, db)()

	// 社内メールの片付け（ごみ箱の日数を過ぎたもの・全員が消して保持の日数を過ぎた実体。起動の少し後と 6 時間ごと。mail_job.go）
	defer startMailCleanup(ctx, db, cfg, files)()

	// 社外通知の中継（会社管理者が有効にしたときだけ、確かめ済みの宛先へ送る。起動の少し後と 5 分ごと。outbound_job.go）
	defer startOutboundNotices(ctx, db, cfg)()

	// 自動バックアップ
	stopBackup := backupMgr.StartDailyScheduler(ctx, backup.SchedulerOptions{
		Enabled:  cfg.Backup.Enabled,
		DailyAt:  cfg.Backup.DailyAt,
		Location: timeutil.Location(cfg.CompanyDefaults.Timezone),
		OnResult: func(archive *backup.Archive, err error) {
			notifyBackupResult(context.Background(), db, archive, err)
		},
	})
	defer stopBackup()
	// 外付けの媒体が外れて自動のバックアップが失敗したら、つなぎ直したときに自動で作り直す（業務は止めない）
	if cfg.Backup.Enabled {
		stopReconnect := backupMgr.StartReconnectWatch(ctx, backup.ReconnectOptions{
			OnResult: func(archive *backup.Archive, err error) {
				notifyBackupOutcome(context.Background(), db, archive, err, true)
			},
		})
		defer stopReconnect()
	}

	// ごみ箱の毎日の片付け（戻せる期限を過ぎたものの完全削除。起動の 5 分後と 1 日ごと）
	stopTrash := srv.StartTrashJobs(ctx)
	defer stopTrash()

	// 定期請求の見回り（起動の少しあとと 1 時間ごと。recurring_job.go）。
	// 親機が止まっていたぶんも、起きたときに拾う
	defer startRecurringInvoices(ctx, srv.SalesService())()

	// 待ち受け（社内 LAN の HTTPS を使うときは、同じポートで TLS と平文を分ける。lanhttps.go）
	errCh := make(chan error, 3)
	httpsServer, err := serveHTTP(cfg, httpServer, srv.Handler(), lanTLS, errCh)
	if err != nil {
		return err
	}
	slog.Info("待ち受けを始めました", "url", appURL(cfg), "listen", cfg.ListenAddress())
	if desktop {
		if !background {
			openBrowser(appURL(cfg))
		}
		notifyDesktop("動いています。ブラウザで " + appURL(cfg) + " を開いて使います。\n止めるときは、通知領域のこのアイコンを右クリックして「終了する」を選びます。")
	}

	// 終了の求め（通知領域の「終了する」・Ctrl+C・Windows の終了）で安全に停止する
	select {
	case err := <-errCh:
		return err
	case <-stopCh:
		slog.Info("終了要求を受け取りました。停止しています")
	}

	// 新しい登録・変更と長い作業（書き出し・ファイルの取り出し）を断り、受け付け済みのものの終わりを待つ（GYOMU_DRAIN_SECONDS まで）
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), time.Duration(cfg.DrainSeconds)*time.Second)
	if err := srv.Drain(drainCtx); err != nil {
		slog.Warn("受け付け済みの作業が終わる前に止めます", "error", err)
	}
	cancelDrain()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Warn("停止処理でエラーが発生しました", "error", err)
	}
	if httpsServer != nil {
		if err := httpsServer.Shutdown(shutdownCtx); err != nil {
			slog.Warn("HTTPS の停止処理でエラーが発生しました", "error", err)
		}
	}

	// WAL を本体へ書き戻してから終了する（次回起動を速くし、破損の余地を減らす）
	if err := db.Checkpoint(context.Background()); err != nil {
		slog.Warn("データベースの書き戻しに失敗しました", "error", err)
	}
	slog.Info("停止しました")
	return nil
}

// openWatermark は、採番の控え（業務データの保存場所のいちばん上）を読む。読めなければ空で始める（DB の記録から作り直す）。
func openWatermark(cfg config.Config) *numbering.Watermark {
	path := numbering.DefaultWatermarkPath(cfg.Storage.DataDir)
	w, err := numbering.OpenWatermark(path)
	if err != nil {
		slog.Warn("採番の控えを読み込めません。DB の記録から作り直します", "error", err)
		w = numbering.NewEmptyWatermark(path)
	}
	return w
}

// openDatabase は、データベースを開いて整合性を確かめ、マイグレーションを適用し（適用の前に写して戻せることを確かめる）、
// 機能の定義と権限を同期する。どこかで失敗したら閉じてから返す（保存場所を移したあとの「起動の確かめ」にも使う）。
func openDatabase(ctx context.Context, cfg config.Config) (*store.DB, error) {
	if openDatabaseHook != nil {
		if err := openDatabaseHook(cfg); err != nil {
			return nil, err
		}
	}
	db, err := store.Open(cfg.DatabasePath())
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*store.DB, error) {
		_ = db.Close()
		return nil, err
	}
	// 壊れた DB のまま業務を続けると被害が広がるため、ここでは起動を止める。
	// （バックアップ先の異常とは違い、安全に続けられない障害として扱う）
	if err := db.QuickCheck(ctx); err != nil {
		return fail(fmt.Errorf("データベースが壊れている可能性があります。被害が広がらないよう起動を中止しました。\n"+
			"  バックアップからの復元をご検討ください。\n  詳細: %w", err))
	}
	// 未適用のマイグレーションがあれば、適用の前に DB を写して、戻せることを確かめる（既存のデータを変える前のバックアップ）。
	// 写せないときは、データを変えずに起動を止める（premigrate.go）
	copyPath, err := backupBeforeMigrate(ctx, db, preMigrateDirs(ctx, cfg, db), time.Now())
	if err != nil {
		return fail(err)
	}
	if copyPath != "" {
		slog.Info("データベースを更新する前に写しを取りました（うまく動かないときは -rollback-db で戻せます）", "path", copyPath)
	}
	res, err := db.Migrate(ctx)
	if err != nil {
		return fail(err)
	}
	if len(res.Applied) > 0 {
		slog.Info("データベースを更新しました",
			"from", res.FromVersion, "to", res.ToVersion, "count", len(res.Applied))
	}
	// 廃止した広告の表示の記録のファイルを片付ける（業務の DB とは別のファイル。premigrate.go）
	removeRetiredAdQueue(filepath.Dir(cfg.DatabasePath()))

	// モジュール定義の同期
	if err := modules.Sync(ctx, db); err != nil {
		return fail(err)
	}
	// 人ごとに個別に設定した人の権限を、いまの役割から作り直す（新しい版で基本の権限が増えても引き継ぐ）
	if err := rbac.RefreshAllIndividual(ctx, db); err != nil {
		return fail(err)
	}
	// 個別に「ユーザーの管理」を任されているのに範囲を持っていない人へ、範囲を引き継ぐ。
	// 安全に決められない分は、管理者の確かめを待つ（それまでは、いちばん狭い範囲で動く）
	if n, err := rbac.BackfillManageScopes(ctx, db); err != nil {
		return fail(err)
	} else if n > 0 {
		slog.Info("ユーザーの管理の範囲を引き継ぎました", "count", n)
	}
	return db, nil
}

// openDatabaseHook は、試験で「新しい保存場所で起動できない」を起こすためのもの（普段は nil）。
var openDatabaseHook func(cfg config.Config) error

// setupLogging はログの出力先と水準を設定する。
func setupLogging(cfg config.Config) {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.Log.Level) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	// 標準出力（つないであれば）と、ログのファイル（desktop.go）へ出す
	handler := slog.NewTextHandler(logWriter(cfg), &slog.HandlerOptions{Level: level})
	slog.SetDefault(slog.New(handler))
}

// printStartupBanner は接続先を分かりやすく表示する。
func printStartupBanner(cfg config.Config, lanHTTPS bool) {
	name := cfg.Brand.DisplayName
	line := strings.Repeat("=", 60)

	fmt.Printf("\n%s\n  %s  (version %s)\n%s\n", line, name, version, line)
	fmt.Printf("\n  この端末から:  http://localhost:%d\n", cfg.Network.Port)
	fmt.Printf("  公開範囲:      %s（%s）\n", exposeText(cfg.Network.Expose), exposeSourceText(cfg.Network.ExposeSource))

	if cfg.Network.Expose == config.ExposeLAN {
		urls, err := netguard.ConnectionURLs(cfg.Network.Port)
		if err == nil && len(urls) > 0 {
			fmt.Printf("\n  社内LANの子機から（下のいずれかをブラウザに入力）:\n")
			for _, u := range urls {
				if lanHTTPS {
					u.URL = "https://" + strings.TrimPrefix(u.URL, "http://")
				}
				fmt.Printf("      %-24s  [%s]\n", u.URL, u.Name)
			}
			if lanHTTPS {
				fmt.Printf("\n  ※ 社内LANからの通信は暗号化しています（HTTPS。親機の中の認証局）。子機には、親機の認証局の公開の証明書を入れてください。\n")
				fmt.Printf("     証明書の警告が出たら、先へ進まずに、管理者が確かめてください。社内ネットワークの中と、会社の VPN を通してだけ使ってください。\n")
			} else {
				fmt.Printf("\n  ※ 通信は暗号化されていません。社内ネットワークの中と、会社の VPN を通してだけ使ってください。\n")
			}
			fmt.Printf("  ※ VPN の接続元・使ってよい名前は、「設定」の「接続設定」で許可します。\n")
			fmt.Printf("  ※ 親機のIPアドレスが変わると接続できなくなります。\n")
			fmt.Printf("     固定IPまたはルーターのDHCP予約の設定をおすすめします。\n")
		} else {
			fmt.Printf("\n  社内LANへの公開は有効ですが、利用できるアドレスが見つかりませんでした。\n")
		}
	} else {
		fmt.Printf("\n  社内LANへの公開: 無効（この端末からのみ利用できます）\n")
		fmt.Printf("  子機から使うには、「設定」の「接続設定」で公開を有効にしてください。\n")
	}

	fmt.Printf("\n  終了するには Ctrl+C を押してください。\n\n%s\n\n", line)
}

func exposeText(expose string) string {
	if expose == config.ExposeLAN {
		return "社内LAN（と、許可した VPN の範囲）"
	}
	return "この端末のみ"
}

func exposeSourceText(source string) string {
	switch source {
	case config.ExposeFromEnv:
		return "環境変数 GYOMU_EXPOSE で指定"
	case config.ExposeFromAdmin:
		return "接続設定の画面で保存した値"
	case config.ExposeFromConfig:
		return "設定ファイル config.yaml で指定"
	}
	return "既定"
}

// startBackgroundJobs は定期的な後片付けを行う。
func startBackgroundJobs(ctx context.Context, db *store.DB, sessions *auth.SessionManager, authn *auth.Authenticator) func() {
	ctx, cancel := context.WithCancel(ctx)

	go func() {
		// 起動直後に 1 回、その後は 6 時間ごと
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()

		for {
			if n, err := sessions.CleanupExpired(ctx); err != nil {
				slog.Warn("期限切れセッションの整理に失敗しました", "error", err)
			} else if n > 0 {
				slog.Debug("期限切れセッションを整理しました", "count", n)
			}
			if _, err := authn.CleanupAttempts(ctx); err != nil {
				slog.Warn("ログイン試行記録の整理に失敗しました", "error", err)
			}
			// 押し直しの控え（送信の識別子）は 30 日で片付ける
			if n, err := biz.PurgeRequestKeys(ctx, db.Write(), timeutil.Now()); err != nil {
				slog.Warn("送信の識別子の控えの整理に失敗しました", "error", err)
			} else if n > 0 {
				slog.Debug("古い送信の識別子の控えを整理しました", "count", n)
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	return cancel
}

// disconnectedNoticeWindow は、「保存先がつながっていない」お知らせを重ねない長さ（このあいだに作った同じお知らせを、まだ読んでいない人がいれば作らない）。
const disconnectedNoticeWindow = 30 * 24 * time.Hour

// notifyBackupResult は自動バックアップの結果を管理者へ知らせ、監査ログへ残す。
//
// 失敗に気づけないと「バックアップを取っているつもりだった」状態になるため、
// 成功も失敗も記録する（成功の通知は控えめに、失敗は重要度を上げて）。
func notifyBackupResult(ctx context.Context, db *store.DB, archive *backup.Archive, runErr error) {
	notifyBackupOutcome(ctx, db, archive, runErr, false)
}

// notifyBackupOutcome は、自動バックアップの結果を知らせる。retried は、保存先がつながり直したので作り直した結果であること。
//
// 外付けの媒体が外れた・書き込み禁止のまま毎日失敗しても、まだ読んでいないお知らせがあれば重ねない（管理者へは 1 つ）。
// 業務は止めず、つなぎ直したら自動で作り直す（backup.StartReconnectWatch）。容量不足などほかの失敗は、これまでどおり毎回知らせる。
func notifyBackupOutcome(ctx context.Context, db *store.DB, archive *backup.Archive, runErr error, retried bool) {
	if runErr != nil {
		summary := "自動バックアップに失敗しました"
		if retried {
			summary = "保存先がつながったので自動バックアップを作り直しましたが、失敗しました"
		}
		audit.Record(ctx, db.Write(), audit.Entry{
			Action:     audit.ActionBackupCreate,
			TargetType: "backup",
			Summary:    summary,
			Detail:     map[string]any{"error": runErr.Error(), "retried": retried},
		})
		n := notify.New{
			Kind:         notify.KindBackupFailed,
			Severity:     notify.SeverityCritical,
			Title:        summary,
			Body:         truncateForNotice(backupFailureText(runErr)),
			LinkPath:     "/settings/backup",
			SourceModule: "backup",
			RoleCodes:    []string{rbac.RoleCodeAdmin},
		}
		if backup.RetryableWhenReconnected(runErr) {
			n.Title = "バックアップの保存先がつながっていないため、自動バックアップを作れませんでした"
			n.Body = truncateForNotice("業務はそのまま続けられます。保存先の媒体をつなぐ（書き込み禁止を戻す）と、自動で作り直します。" + backupFailureText(runErr))
			_, _ = notify.CreateUnlessUnread(ctx, db.Write(), n, disconnectedNoticeWindow)
			return
		}
		_, _ = notify.Create(ctx, db.Write(), n)
		return
	}
	if archive == nil {
		return
	}

	audit.Record(ctx, db.Write(), audit.Entry{
		Action:     audit.ActionBackupCreate,
		TargetType: "backup",
		Summary:    fmt.Sprintf("自動バックアップを作成しました（%s）", archive.Name),
		Detail: map[string]any{"size_bytes": archive.SizeBytes, "sha256": archive.SHA256, "warnings": archive.Warnings,
			"test_restore": archive.TestRestore, "retried": retried},
	})
	// 作れたが気をつけること（試しの復元の問題・古い世代を消せなかった）は、重要度を上げて知らせる
	sev, title := notify.SeverityInfo, "自動バックアップが完了しました"
	if retried {
		title = "保存先がつながったので、失敗していた自動バックアップを作り直しました"
	}
	body := fmt.Sprintf("%s（%.1f MB）", archive.Name, float64(archive.SizeBytes)/1024/1024)
	if tr := archive.TestRestore; tr != nil {
		if tr.OK {
			body += "。試しの復元で、戻せることを確かめました"
		} else {
			sev, title = notify.SeverityWarn, "自動バックアップは作れましたが、試しの復元で問題が見つかりました"
			body += "。" + tr.Message
		}
	}
	if len(archive.Warnings) > 0 {
		sev, title = notify.SeverityWarn, "自動バックアップは作れましたが、注意があります"
		body += "。" + strings.Join(archive.Warnings, " ")
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind:         notify.KindBackupSucceeded,
		Severity:     sev,
		Title:        title,
		Body:         truncateForNotice(body),
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

// backupFailureText は、バックアップの失敗の原因と直し方を、お知らせの文にする。
func backupFailureText(err error) string {
	if be := backup.AsError(err); be != nil {
		if be.Remedy != "" {
			return be.Error() + " " + be.Remedy
		}
		return be.Error()
	}
	return "保存先の空き容量と書き込み権限をご確認ください。原因: " + err.Error()
}

// recordRestoreResult は、復元の結果（復元した・確かめに通らず元に戻した）を、操作履歴と管理者へのお知らせに残す。
func recordRestoreResult(ctx context.Context, db *store.DB, res *backup.RestoreResult, notes []string) {
	audit.Record(ctx, db.Write(), audit.Entry{
		Action: audit.ActionBackupRestore, TargetType: "backup", Summary: res.Message,
		Detail: map[string]any{
			"ok": res.OK, "rolled_back": res.RolledBack, "archive": res.Archive, "sha256": res.SHA256, "problems": res.Problems,
			"steps": res.Steps, "aside_suffix": res.AsideSuffix, "other_place": res.OtherPlace,
			"start_from_backup": res.StartFromBackup, "authenticity": res.Authenticity, "safety_backup": res.SafetyBackup,
		},
	})
	title, sev, body := "バックアップから復元しました", notify.SeverityInfo, res.Message
	if !res.OK {
		title, sev = "バックアップから復元できませんでした（元のデータのまま動いています）", notify.SeverityCritical
		body += " " + strings.Join(res.Problems, " ")
	}
	if len(notes) > 0 {
		body += " " + strings.Join(notes, " ")
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind:         notify.KindSystem,
		Severity:     sev,
		Title:        title,
		Body:         truncateForNotice(body),
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

// notifyBackupProtectionProblem は、暗号化すると決めているのにパスフレーズが使えないことを管理者へ知らせる
// （未読の同じ種類のお知らせが 24 時間以内にあれば、新しく作らない）。
func notifyBackupProtectionProblem(ctx context.Context, db *store.DB, st backup.ProtectionStatus) {
	var recent int
	_ = db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM notification n
        JOIN notification_recipient nr ON nr.notification_id = n.id
        WHERE n.kind = ? AND nr.read_at IS NULL AND n.created_at > ?`,
		notify.KindBackupFailed,
		timeutil.Format(timeutil.Now().Add(-24*time.Hour))).Scan(&recent)
	if recent > 0 {
		return
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind:         notify.KindBackupFailed,
		Severity:     notify.SeverityCritical,
		Title:        "バックアップの暗号化のパスフレーズが使えません（自動のバックアップを作れません）",
		Body:         truncateForNotice(st.Problem + " " + st.Remedy),
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

// lastVersionKey は、最後に起動したアプリの版（app_setting）。
const lastVersionKey = "app.last_version"

// recordVersionChange は、アプリの版が前の起動から変わったら、操作履歴に残す（はじめての起動では記録だけ）。
func recordVersionChange(ctx context.Context, db *store.DB, running string) {
	prev := readSetting(ctx, db, lastVersionKey)
	if prev == running {
		return
	}
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		lastVersionKey, running, timeutil.NowString()); err != nil {
		slog.Warn("アプリの版を記録できませんでした", "error", err)
		return
	}
	if prev == "" {
		return
	}
	audit.Record(ctx, db.Write(), audit.Entry{Action: audit.ActionAppVersionChange, TargetType: "app_update",
		Summary: fmt.Sprintf("アプリの版が %s から %s に変わりました", prev, running),
		Detail:  map[string]any{"from": prev, "to": running}})
}

// readSetting は app_setting の値を読む（無ければ空文字）。
func readSetting(ctx context.Context, db *store.DB, key string) string {
	var v string
	_ = db.Read().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	return strings.TrimSpace(v)
}

// notifyBackupDirProblem はバックアップ先の異常を管理者へ知らせる。
//
// 再起動のたびに同じ通知が積み重ならないよう、未読の同じ通知が
// 24 時間以内にあれば新しく作らない。
func notifyBackupDirProblem(ctx context.Context, db *store.DB, h backup.Health) {
	var recent int
	_ = db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM notification n
        JOIN notification_recipient nr ON nr.notification_id = n.id
        WHERE n.kind = ? AND nr.read_at IS NULL AND n.created_at > ?`,
		notify.KindBackupDirProblem,
		timeutil.Format(timeutil.Now().Add(-24*time.Hour))).Scan(&recent)

	audit.Record(ctx, db.Write(), audit.Entry{
		Action:     audit.ActionBackupCreate,
		TargetType: "backup",
		Summary:    "バックアップの保存先に問題があります（業務は続けています）",
		Detail:     map[string]any{"dir": h.Dir, "problem": h.Problem},
	})
	if recent > 0 {
		return
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind:     notify.KindBackupDirProblem,
		Severity: notify.SeverityCritical,
		Title:    "バックアップを保存できない状態です",
		Body: "業務はそのまま続けられますが、バックアップが作られません。" +
			"バックアップの画面で保存先を直してください。原因: " + truncateForNotice(h.Problem),
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

func truncateForNotice(s string) string {
	const max = 200
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
