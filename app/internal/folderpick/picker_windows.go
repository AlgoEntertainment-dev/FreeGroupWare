//go:build windows

package folderpick

// Windows の「フォルダーの選択」の窓（IFileOpenDialog に FOS_PICKFOLDERS）を、COM の STA で出す。
//
//   - COM のメソッドは、仮想関数の表（vtable）の番号で呼ぶ（IUnknown → IModalWindow → IFileDialog → IFileOpenDialog の順の番号）
//   - 窓の持ち主には、画面の真ん中に置いた、大きさ 0 のいちばん手前（WS_EX_TOPMOST）の見えない窓を使う
//     （ブラウザの後ろに隠れないように。持ち主より手前に出る決まりを使う）
//   - 期限が来たら、窓のスレッドの窓（#32770）に WM_CLOSE を送って閉じる（「キャンセル」と同じになる）

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modOle32   = windows.NewLazySystemDLL("ole32.dll")
	modShell32 = windows.NewLazySystemDLL("shell32.dll")
	modUser32  = windows.NewLazySystemDLL("user32.dll")

	procCoInitializeEx              = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize              = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance            = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree               = modOle32.NewProc("CoTaskMemFree")
	procSHCreateItemFromParsingName = modShell32.NewProc("SHCreateItemFromParsingName")
	procCreateWindowExW             = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow               = modUser32.NewProc("DestroyWindow")
	procEnumThreadWindows           = modUser32.NewProc("EnumThreadWindows")
	procGetClassNameW               = modUser32.NewProc("GetClassNameW")
	procPostMessageW                = modUser32.NewProc("PostMessageW")
	procGetSystemMetrics            = modUser32.NewProc("GetSystemMetrics")
	procGetProcessWindowStation     = modUser32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformationW   = modUser32.NewProc("GetUserObjectInformationW")
)

var (
	// CLSID_FileOpenDialog {DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}
	clsidFileOpenDialog = windows.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	// IID_IFileOpenDialog {D57C7288-D4AD-4768-BE02-9D969532D960}
	iidIFileOpenDialog = windows.GUID{Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
	// IID_IShellItem {43826D1E-E718-42EE-BC55-A1E261C37BFE}
	iidIShellItem = windows.GUID{Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	clsctxInprocServer      = 0x1

	fosNoChangeDir     = 0x00000008
	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	fosDontAddToRecent = 0x02000000

	sigdnFileSysPath = 0x80058000

	// hresultCancelled は HRESULT_FROM_WIN32(ERROR_CANCELLED)（「キャンセル」・閉じた）
	hresultCancelled = 0x800704C7

	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080
	wsPopup        = 0x80000000

	wmClose   = 0x0010
	wmCommand = 0x0111
	idOK      = 1

	smCxScreen = 0
	smCyScreen = 1

	uoiFlags   = 1
	wsfVisible = 0x0001

	// dialogClass は、窓（ダイアログ）の窓の種類の名前
	dialogClass = "#32770"
)

// vtable の番号。
const (
	vtRelease          = 2  // IUnknown::Release
	vtShow             = 3  // IModalWindow::Show
	vtSetOptions       = 9  // IFileDialog::SetOptions
	vtGetOptions       = 10 // IFileDialog::GetOptions
	vtSetFolder        = 12 // IFileDialog::SetFolder
	vtSetTitle         = 17 // IFileDialog::SetTitle
	vtSetOkButtonLabel = 18 // IFileDialog::SetOkButtonLabel
	vtGetResult        = 20 // IFileDialog::GetResult
	vtGetDisplayName   = 5  // IShellItem::GetDisplayName
)

// busy は、窓を 1 つずつにする（窓のスレッドが終わるときに外す）。
var busy sync.Mutex

// onDialogThread は、試験のときだけ、窓を出すスレッドの番号を受け取る（ふだんは nil）。
var onDialogThread func(threadID uint32)

func nativePick(ctx context.Context, o Options) (Result, error) {
	if ok, why := available(); !ok {
		return Result{}, fmt.Errorf("%w（%s）", ErrUnavailable, why)
	}
	if !busy.TryLock() {
		return Result{}, ErrBusy
	}
	type outcome struct {
		res Result
		err error
	}
	done := make(chan outcome, 1)
	tid := make(chan uint32, 1)
	go func() {
		// 窓のスレッドが終わるまで、次の窓を出さない（期限で先に返しても、窓が閉じ終わるまでは 1 つ）
		defer busy.Unlock()
		// COM の STA は、1 つの OS のスレッドの上で使う
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		tid <- windows.GetCurrentThreadId()
		res, err := showDialog(o)
		done <- outcome{res, err}
	}()
	threadID := <-tid
	if hook := onDialogThread; hook != nil {
		hook(threadID)
	}
	select {
	case r := <-done:
		return r.res, r.err
	case <-ctx.Done():
	}
	// 期限が来た・画面が閉じられた: 窓を閉じる（閉じ終わるまで少し待つ。閉じられなくても、呼んだ側には返す）
	give := time.After(10 * time.Second)
	for {
		closeThreadDialogs(threadID, wmClose, 0)
		select {
		case <-done:
			return Result{Canceled: true}, ctx.Err()
		case <-give:
			return Result{Canceled: true}, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// comCall は、COM のメソッドを vtable の番号で呼ぶ（戻り値は HRESULT）。
func comCall(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vtbl, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

func comRelease(obj unsafe.Pointer) {
	if obj != nil {
		comCall(obj, vtRelease)
	}
}

// showDialog は、窓を出して、選ばれたフォルダを返す（呼ぶ goroutine は OS のスレッドに固定してあること）。
func showDialog(o Options) (Result, error) {
	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
	switch uint32(hr) {
	case 0, 1: // S_OK・S_FALSE（このスレッドで、すでに初期化してある）
		defer func() { _, _, _ = procCoUninitialize.Call() }()
	default:
		return Result{}, fmt.Errorf("Windows の部品（COM）を使えません（0x%08X）", uint32(hr))
	}
	var dlg unsafe.Pointer
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)), uintptr(unsafe.Pointer(&dlg)))
	if failed(hr) || dlg == nil {
		return Result{}, fmt.Errorf("フォルダを選ぶ窓を作れません（0x%08X）", uint32(hr))
	}
	defer comRelease(dlg)

	var opts uint32
	if hr := comCall(dlg, vtGetOptions, uintptr(unsafe.Pointer(&opts))); failed(hr) {
		return Result{}, fmt.Errorf("フォルダを選ぶ窓の設定を読めません（0x%08X）", uint32(hr))
	}
	opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist | fosNoChangeDir | fosDontAddToRecent
	if hr := comCall(dlg, vtSetOptions, uintptr(opts)); failed(hr) {
		return Result{}, fmt.Errorf("フォルダを選ぶ窓を、フォルダを選ぶ形にできません（0x%08X）", uint32(hr))
	}
	setText(dlg, vtSetTitle, o.Title)
	setText(dlg, vtSetOkButtonLabel, o.OKLabel)
	if o.StartDir != "" {
		setFolder(dlg, o.StartDir) // 開けないフォルダ（外した媒体など）なら、Windows の既定で開く
	}

	owner := createOwner()
	defer func() {
		if owner != 0 {
			_, _, _ = procDestroyWindow.Call(owner)
		}
	}()
	hr = comCall(dlg, vtShow, owner)
	switch {
	case uint32(hr) == hresultCancelled:
		return Result{Canceled: true}, nil
	case failed(hr):
		return Result{}, fmt.Errorf("フォルダを選ぶ窓を出せません（0x%08X）", uint32(hr))
	}
	var item unsafe.Pointer
	if hr := comCall(dlg, vtGetResult, uintptr(unsafe.Pointer(&item))); failed(hr) || item == nil {
		return Result{}, fmt.Errorf("選ばれたフォルダを読めません（0x%08X）", uint32(hr))
	}
	defer comRelease(item)
	var p *uint16
	if hr := comCall(item, vtGetDisplayName, sigdnFileSysPath, uintptr(unsafe.Pointer(&p))); failed(hr) || p == nil {
		return Result{}, fmt.Errorf("選ばれたものは、ドライブのフォルダではありません（0x%08X）。ドライブ・NAS のフォルダを選んでください", uint32(hr))
	}
	path := windows.UTF16PtrToString(p)
	_, _, _ = procCoTaskMemFree.Call(uintptr(unsafe.Pointer(p)))
	return Result{Path: path}, nil
}

// setText は、題・ボタンの名前を決める（空なら何もしない）。
func setText(dlg unsafe.Pointer, index int, s string) {
	if s == "" {
		return
	}
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return
	}
	comCall(dlg, index, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

// setFolder は、はじめに開くフォルダを決める（開けなければ何もしない）。
func setFolder(dlg unsafe.Pointer, dir string) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return
	}
	var item unsafe.Pointer
	hr, _, _ := procSHCreateItemFromParsingName.Call(uintptr(unsafe.Pointer(p)), 0,
		uintptr(unsafe.Pointer(&iidIShellItem)), uintptr(unsafe.Pointer(&item)))
	runtime.KeepAlive(p)
	if failed(hr) || item == nil {
		return
	}
	comCall(dlg, vtSetFolder, uintptr(item))
	comRelease(item)
}

// createOwner は、窓の持ち主にする、画面の真ん中の見えない窓（いちばん手前）を作る（作れなければ 0。そのときは持ち主なしで出す）。
func createOwner() uintptr {
	cls, _ := windows.UTF16PtrFromString("STATIC")
	name, _ := windows.UTF16PtrFromString("")
	cx, _, _ := procGetSystemMetrics.Call(smCxScreen)
	cy, _, _ := procGetSystemMetrics.Call(smCyScreen)
	h, _, _ := procCreateWindowExW.Call(wsExTopmost|wsExToolWindow, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(name)),
		wsPopup, cx/2, cy/2, 0, 0, 0, 0, 0, 0)
	runtime.KeepAlive(cls)
	runtime.KeepAlive(name)
	return h
}

var (
	enumOnce sync.Once
	enumCB   uintptr
	// enumMsg・enumWParam は、EnumThreadWindows の呼び出しの間だけ使う（呼び出しは closeMu で 1 つずつ）
	closeMu    sync.Mutex
	enumMsg    uintptr
	enumWParam uintptr
)

// closeThreadDialogs は、スレッドの窓（#32770）に msg を送る（WM_CLOSE で閉じる。試験では WM_COMMAND の IDOK で「決める」を押す）。
func closeThreadDialogs(threadID uint32, msg, wparam uintptr) {
	enumOnce.Do(func() {
		enumCB = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
			buf := make([]uint16, 64)
			n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			if n > 0 && windows.UTF16ToString(buf[:n]) == dialogClass {
				_, _, _ = procPostMessageW.Call(hwnd, enumMsg, enumWParam, 0)
			}
			return 1
		})
	})
	closeMu.Lock()
	defer closeMu.Unlock()
	enumMsg, enumWParam = msg, wparam
	_, _, _ = procEnumThreadWindows.Call(uintptr(threadID), enumCB, 0)
}

func available() (bool, string) {
	var sid uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sid); err == nil && sid == 0 {
		return false, "サービス（Windows のセッション 0）として動いているため、画面に窓を出せません"
	}
	if h, _, _ := procGetProcessWindowStation.Call(); h != 0 {
		var flags struct {
			inherit  int32
			reserved int32
			flags    uint32
		}
		var need uint32
		r, _, _ := procGetUserObjectInformationW.Call(h, uoiFlags, uintptr(unsafe.Pointer(&flags)), unsafe.Sizeof(flags),
			uintptr(unsafe.Pointer(&need)))
		if r != 0 && flags.flags&wsfVisible == 0 {
			return false, "画面の無い場所（見えないウィンドウ ステーション）で動いているため、窓を出せません"
		}
	}
	return true, ""
}
