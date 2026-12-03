package main

// 窓を出さずに動く（黒い画面を出さない）ための部品。
//
// gyomu.exe は、Windows の画面のプログラム（-H=windowsgui。tools/release.ps1）として作る。そのため:
//   - ふだんの起動（デスクトップ・スタートメニュー・ログオンの自動起動）では窓を出さず、通知領域にアイコンを置く
//     （右クリックで「ブラウザで開く」「起動し直す」「終了する」）。起動したらブラウザで開く（-background のときは開かない）
//   - 起動できなかった理由は、知らせの窓（メッセージボックス）とログのファイルに出す
//   - 同じポートでもう動いていれば、新しく動かさずに、ブラウザで開くだけにする
//   - コマンドから使う指示（-version・-check・storage-reconcile）は、呼んだコマンドプロンプトの窓に出す。
//     -rollback-db は、確かめの入力を受けるため、自分の窓を開く
//   - 標準出力をつないで起動したとき（開発・試験）は、これまでどおり、そこへ出す（アイコンは置かない）

import (
	"bufio"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/server"
	"gyomu/app/internal/tray"
)

var (
	stopOnce sync.Once
	// stopCh は、止める求め（通知領域の「終了する」・Ctrl+C・Windows の終了）で閉じる
	stopCh = make(chan struct{})
	// restartRequested は、通知領域の「起動し直す」（止めたあと、もう一度起動する）
	restartRequested atomic.Bool
	// runFinished は、止め終えたら閉じる（Windows の終了の知らせを受けたとき、ここまで待つ）
	runFinished = make(chan struct{})
	// desktop は、窓を出さずに利用者の画面で動いていること（標準出力が無い）
	desktop bool
	// background は、ログオンの自動起動・起動し直し（ブラウザを開かない）
	background bool
	// appName は、知らせの窓の題に使う名前（設定を読んだら製品名にする）
	appName = branding.Defaults().DisplayName
	// logPath は、ログのファイルの場所（開けなければ空）
	logPath string
	appTray *tray.Tray
)

// errStoppedBeforeChoice は、はじめての起動で、保存場所を決める前に止めたこと（失敗ではない）。
var errStoppedBeforeChoice = errors.New("業務データの保存場所を決める前に終了しました（データは何も作っていません）")

// logRotateBytes は、ログのファイルを 1 つ前へ回す大きさ。
const logRotateBytes = 10 << 20

func requestStop() { stopOnce.Do(func() { close(stopCh) }) }

func stopRequested() bool {
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

// watchSignals は、Ctrl+C・終了の合図を、止める求めにする。
func watchSignals() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		requestStop()
	}()
}

// ---------------------------------------------------------------------------
// コンソール（コマンドプロンプトの窓）
// ---------------------------------------------------------------------------

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procAllocConsole  = kernel32.NewProc("AllocConsole")
	procFreeConsole   = kernel32.NewProc("FreeConsole")
)

const attachParentProcess = ^uint32(0)

// idYes は、知らせの窓で「はい」を押したときの返り値（IDYES）。
const idYes = 6

// stdHandleValid は、標準の入出力（id）がつながっているか（コンソール・ファイル・パイプ）。
func stdHandleValid(id uint32) bool {
	h, err := windows.GetStdHandle(id)
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return false
	}
	t, err := windows.GetFileType(h)
	return err == nil && t != windows.FILE_TYPE_UNKNOWN
}

// stdRedirected は、標準の入出力（id）が、ファイルかパイプにつないであるか（コンソールではない）。
func stdRedirected(id uint32) bool {
	h, err := windows.GetStdHandle(id)
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return false
	}
	t, err := windows.GetFileType(h)
	return err == nil && (t == windows.FILE_TYPE_DISK || t == windows.FILE_TYPE_PIPE)
}

func openConsoleFile(name string) *os.File {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil
	}
	return os.NewFile(uintptr(h), name)
}

// useConsoleStd は、つながっていない標準の入出力を、いまのコンソールへ向ける。
func useConsoleStd(out, errOut, in bool) {
	if out || errOut {
		if f := openConsoleFile("CONOUT$"); f != nil {
			if out {
				os.Stdout = f
				_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, windows.Handle(f.Fd()))
			}
			if errOut {
				os.Stderr = f
				_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd()))
			}
		}
	}
	if in {
		if f := openConsoleFile("CONIN$"); f != nil {
			os.Stdin = f
			_ = windows.SetStdHandle(windows.STD_INPUT_HANDLE, windows.Handle(f.Fd()))
		}
	}
}

// useParentConsole は、呼んだコマンドプロンプトの窓に出す（標準出力をつないであれば、そのまま使う）。
func useParentConsole() {
	out, errOut := !stdHandleValid(windows.STD_OUTPUT_HANDLE), !stdHandleValid(windows.STD_ERROR_HANDLE)
	if !out && !errOut {
		return
	}
	if r, _, _ := procAttachConsole.Call(uintptr(attachParentProcess)); r == 0 {
		return
	}
	useConsoleStd(out, errOut, false)
	// コマンドプロンプトは、この指示の終わりを待たずに次の入力の行を出しているため、行を改めてから出す
	fmt.Fprintln(os.Stdout)
}

// useOwnConsole は、入力を受ける指示（-rollback-db）のために、自分の窓を開く（入出力をファイル・パイプにつないであれば、そのまま使う）。
// コマンドプロンプトから呼ばれたときも自分の窓を開く（コマンドプロンプトは、この指示の終わりを待たずに次の入力を受けるため、
// 同じ窓で「はい」を受けると、取り合いになる）。返す関数は、終わったときに、読んでから閉じられるよう Enter キーを待つ。
func useOwnConsole() func() {
	if stdRedirected(windows.STD_INPUT_HANDLE) && stdRedirected(windows.STD_OUTPUT_HANDLE) {
		return func() {}
	}
	_, _, _ = procFreeConsole.Call()
	if r, _, _ := procAllocConsole.Call(); r == 0 {
		return func() {}
	}
	useConsoleStd(true, true, true)
	return func() {
		fmt.Fprint(os.Stdout, "\nEnter キーを押すと、この窓を閉じます。")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
}

// consoleMode は、引数から、コンソールの使い方を決める（"none": 窓を出さない・"parent": 呼んだ窓に出す・"own": 自分の窓を開く）。
func consoleMode(args []string) string {
	mode := "none"
	for i := 0; i < len(args); i++ {
		a := strings.TrimLeft(args[i], "-")
		name, _, hasValue := strings.Cut(a, "=")
		switch name {
		case "background":
		case "check-data-dir", "set-data-dir", "result":
			// インストーラが使う指示（結果はファイルに書く。窓は出さない）
			if !hasValue {
				i++
			}
			return "none"
		case "rollback-db":
			return "own"
		default:
			mode = "parent"
		}
	}
	return mode
}

// ---------------------------------------------------------------------------
// ログ
// ---------------------------------------------------------------------------

// logDirFor は、ログのファイルを置くフォルダ（設定・環境変数で置き場を決めているときは、その置き場の logs）。
func logDirFor(cfg config.Config) string {
	if cfg.Storage.DataDirExplicit {
		return filepath.Join(cfg.Storage.DataDir, "logs")
	}
	return filepath.Join(config.ControlDir(), "logs")
}

// openLogFile は、ログのファイルを開く（大きくなったら、1 つ前の名前へ回す）。開けなければ nil。
func openLogFile(dir string) (*os.File, string) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, ""
	}
	p := filepath.Join(dir, branding.TechnicalID+".log")
	if st, err := os.Stat(p); err == nil && st.Size() > logRotateBytes {
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, ""
	}
	return f, p
}

// logWriter は、ログの出し先（標準出力がつながっていれば、そこにも出す）。
func logWriter(cfg config.Config) io.Writer {
	var ws []io.Writer
	if stdHandleValid(windows.STD_OUTPUT_HANDLE) {
		ws = append(ws, os.Stdout)
	}
	if f, p := openLogFile(logDirFor(cfg)); f != nil {
		logPath = p
		ws = append(ws, f)
		// 思いがけない停止（panic）の記録も、ログのファイルに残す（窓が無いと見えないため）
		if !stdHandleValid(windows.STD_ERROR_HANDLE) {
			_ = debug.SetCrashOutput(f, debug.CrashOptions{})
		}
	}
	switch len(ws) {
	case 0:
		return io.Discard
	case 1:
		return ws[0]
	}
	return io.MultiWriter(ws...)
}

// ---------------------------------------------------------------------------
// 知らせの窓・ブラウザ・二重起動
// ---------------------------------------------------------------------------

func messageBox(text string, flags uint32) int32 {
	t, _ := windows.UTF16PtrFromString(appName)
	m, _ := windows.UTF16PtrFromString(text)
	r, _ := windows.MessageBox(0, m, t, flags|windows.MB_SETFOREGROUND|windows.MB_TOPMOST)
	return r
}

// showStartError は、起動できなかった理由を知らせの窓に出す（ログのファイルの場所も示す）。
func showStartError(err error) {
	text := "起動できませんでした。\n\n" + err.Error()
	if logPath != "" {
		text += "\n\n記録（ログ）: " + logPath
	}
	messageBox(text, windows.MB_OK|windows.MB_ICONERROR)
}

func askYesNo(text string) bool {
	return messageBox(text, windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2) == idYes
}

// appURL は、この端末から開くアドレス。
func appURL(cfg config.Config) string { return fmt.Sprintf("http://localhost:%d", cfg.Network.Port) }

// openBrowser は、既定のブラウザでアドレスを開く。
func openBrowser(url string) {
	verb, _ := windows.UTF16PtrFromString("open")
	file, _ := windows.UTF16PtrFromString(url)
	if err := windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		slog.Warn("ブラウザを開けませんでした", "url", url, "error", err)
	}
}

// claimInstance は、同じポートで動くアプリが 1 つだけになるよう、名前つきの印を取る（このパソコンにサインインしている人ごと）。
// もう動いていれば ok は false。確かめられないときは、データの置き場の鍵（instancelock）に任せる。
func claimInstance(port int) (release func(), ok bool) {
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`Local\%s-app-%d`, branding.TechnicalID, port))
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, false
	}
	if err != nil || h == 0 {
		return func() {}, true
	}
	return func() { _ = windows.CloseHandle(h) }, true
}

// startDesktop は、通知領域にアイコンを置く（返す関数で外す）。
func startDesktop(cfg config.Config) func() {
	url := appURL(cfg)
	t, err := tray.Start(tray.Options{
		Tip:    cfg.Brand.DisplayName + "（動いています）",
		Icon:   func(size int) image.Image { return server.AppIconImage(size, cfg.Brand.ThemeColor) },
		OnOpen: func() { openBrowser(url) },
		OnRestart: func() {
			if askYesNo("アプリを起動し直します。\n起動し直すあいだ（数十秒）は、どのパソコンからも使えません。\n\n起動し直しますか？") {
				restartRequested.Store(true)
				requestStop()
			}
		},
		OnQuit: func() {
			if askYesNo("アプリを終了します。\n終了すると、このパソコンからも、ほかのパソコン・スマートフォンからも使えなくなります。\n\n終了しますか？") {
				requestStop()
			}
		},
		OnClose: requestStop,
		OnEndSession: func() {
			slog.Info("Windows の終了・サインアウトの知らせを受けました。止めています")
			requestStop()
			select {
			case <-runFinished:
			case <-time.After(20 * time.Second):
			}
		},
	})
	if err != nil {
		slog.Warn("通知領域にアイコンを置けませんでした（アプリは動いています）", "error", err)
		return func() {}
	}
	appTray = t
	return func() {
		t.Close()
		appTray = nil
	}
}

// notifyDesktop は、通知領域のアイコンから知らせを出す（アイコンが無ければ何もしない）。
func notifyDesktop(text string) {
	if appTray != nil {
		appTray.Notify(appName, text)
	}
}

// restartSelf は、止め終えたあとに、もう一度起動する（ブラウザは開かない。開いている画面が、つながり直す）。
func restartSelf(configPath string) {
	exe, err := os.Executable()
	if err != nil {
		slog.Error("起動し直せませんでした（実行ファイルの場所が分かりません）", "error", err)
		return
	}
	args := []string{"-background"}
	if configPath != "" {
		args = append(args, "-config", configPath)
	}
	if err := exec.Command(exe, args...).Start(); err != nil {
		slog.Error("起動し直せませんでした", "error", err)
		if desktop {
			messageBox("起動し直せませんでした。デスクトップかスタートメニューから起動してください。\n\n"+err.Error(), windows.MB_OK|windows.MB_ICONERROR)
		}
	}
}
