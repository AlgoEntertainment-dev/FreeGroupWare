//go:build windows

// Package tray は、通知領域（タスクバーの右下）のアイコンと、その右クリックのメニュー。
//
// アプリは窓を出さずに動く（黒い画面を出さない）。動いていることを示し、開く・起動し直す・終了するを選べるように、
// 通知領域にアイコンを置く。Windows の終了・サインアウト・インストーラの入れ替え（再起動マネージャー）の知らせも、
// この見えない窓で受け取り、アプリを安全に止める。
package tray

import (
	"errors"
	"image"
	"image/color"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Options は、アイコンとメニューの決め。
type Options struct {
	// Tip は、アイコンに重ねたときに出る文（127 文字まで）
	Tip string
	// Icon は、一辺 size 画素のアイコンの絵を描く（nil なら Windows の既定のアプリのアイコン）
	Icon func(size int) image.Image
	// OnOpen は「ブラウザで開く」とアイコンのダブルクリック
	OnOpen func()
	// OnRestart は「起動し直す」（確かめは呼ぶ側で行う）
	OnRestart func()
	// OnQuit は「終了する」（確かめは呼ぶ側で行う）
	OnQuit func()
	// OnClose は、ほかのプログラムからの終了の求め（taskkill・インストーラの入れ替え）。確かめずに止める
	OnClose func()
	// OnEndSession は、Windows の終了・サインアウト。止め終えるまで戻らない（呼ぶ側で時間を区切る）
	OnEndSession func()
}

// Tray は、置いたアイコン。
type Tray struct {
	opt    Options
	hwnd   windows.HWND
	icon   windows.Handle
	ownIco bool
	done   chan struct{}
	mu     sync.Mutex
	closed bool
}

const (
	wmDestroy          = 0x0002
	wmClose            = 0x0010
	wmQueryEndSession  = 0x0011
	wmEndSession       = 0x0016
	wmLButtonDblClk    = 0x0203
	wmRButtonUp        = 0x0205
	wmContextMenu      = 0x007B
	wmApp              = 0x8000
	wmTrayCallback     = wmApp + 1
	wmTrayRemove       = wmApp + 2
	nimAdd             = 0
	nimModify          = 1
	nimDelete          = 2
	nifMessage         = 0x01
	nifIcon            = 0x02
	nifTip             = 0x04
	nifInfo            = 0x10
	niifInfo           = 0x01
	mfString           = 0x0000
	mfSeparator        = 0x0800
	mfDefault          = 0x1000
	tpmRightButton     = 0x0002
	tpmReturnCmd       = 0x0100
	tpmNoNotify        = 0x0080
	idiApplication     = 32512
	smCxSmIcon         = 49
	cmdOpen            = 1
	cmdRestart         = 2
	cmdQuit            = 3
	endSessionWaitTime = 25 * time.Second
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	gdi32   = windows.NewLazySystemDLL("gdi32.dll")

	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procCreateBitmap           = gdi32.NewProc("CreateBitmap")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct{ X, Y int32 }

type msg struct {
	HWnd     windows.HWND
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       point
	LPrivate uint32
}

type notifyIconData struct {
	CbSize           uint32
	HWnd             windows.HWND
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  windows.Handle
	HbmColor windows.Handle
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// 窓の手続きは 1 つの Go の関数で受ける（アイコンは 1 つだけ置く）。
var (
	current        *Tray
	currentMu      sync.Mutex
	wndProcPtr     = windows.NewCallback(wndProc)
	taskbarCreated uint32
	classOnce      sync.Once
	classErr       error
	className      = windows.StringToUTF16Ptr("GyomuTrayWindow")
)

// ErrRunning は、もうアイコンを置いていること。
var ErrRunning = errors.New("通知領域のアイコンは、もう置いてあります")

// Start は、通知領域にアイコンを置く（見えない窓と、そのメッセージの受け取りを専用のスレッドで動かす）。
func Start(opt Options) (*Tray, error) {
	currentMu.Lock()
	if current != nil {
		currentMu.Unlock()
		return nil, ErrRunning
	}
	t := &Tray{opt: opt, done: make(chan struct{})}
	current = t
	currentMu.Unlock()

	ready := make(chan error, 1)
	go t.loop(ready)
	if err := <-ready; err != nil {
		currentMu.Lock()
		current = nil
		currentMu.Unlock()
		return nil, err
	}
	return t, nil
}

func (t *Tray) loop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.done)

	classOnce.Do(func() {
		wc := wndClassEx{WndProc: wndProcPtr, ClassName: className}
		wc.Size = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			classErr = err
		}
		r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated"))))
		taskbarCreated = uint32(r)
	})
	if classErr != nil {
		ready <- classErr
		return
	}
	// 見えない最上位の窓（メッセージ専用の窓では、Windows の終了の知らせ・タスクバーの作り直しが届かないため）
	h, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(className)),
		0, 0, 0, 0, 0, 0, 0, 0, 0)
	if h == 0 {
		ready <- err
		return
	}
	t.hwnd = windows.HWND(h)
	t.icon, t.ownIco = makeIcon(t.opt.Icon)
	if err := t.add(); err != nil {
		procDestroyWindow.Call(h)
		ready <- err
		return
	}
	ready <- nil

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if t.ownIco && t.icon != 0 {
		procDestroyIcon.Call(uintptr(t.icon))
	}
}

func (t *Tray) data() notifyIconData {
	var d notifyIconData
	d.CbSize = uint32(unsafe.Sizeof(d))
	d.HWnd = t.hwnd
	d.UID = 1
	return d
}

func (t *Tray) add() error {
	d := t.data()
	d.UFlags = nifMessage | nifIcon | nifTip
	d.UCallbackMessage = wmTrayCallback
	d.HIcon = t.icon
	copyUTF16(d.SzTip[:], t.opt.Tip)
	if r, _, err := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&d))); r == 0 {
		return err
	}
	return nil
}

// Notify は、アイコンから知らせ（Windows の通知）を出す。
func (t *Tray) Notify(title, text string) {
	if t == nil {
		return
	}
	d := t.data()
	d.UFlags = nifInfo
	d.DwInfoFlags = niifInfo
	copyUTF16(d.SzInfoTitle[:], title)
	copyUTF16(d.SzInfo[:], text)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&d)))
}

// Close は、アイコンを外して窓を閉じる（待たない。Windows の終了の知らせを受けている途中でも止まらないように）。
func (t *Tray) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	d := t.data()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
	procPostMessageW.Call(uintptr(t.hwnd), wmTrayRemove, 0, 0)
}

func wndProc(hwnd uintptr, m uint32, wp, lp uintptr) uintptr {
	currentMu.Lock()
	t := current
	currentMu.Unlock()
	if t == nil || uintptr(t.hwnd) != hwnd {
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(m), wp, lp)
		return r
	}
	switch m {
	case wmTrayCallback:
		switch uint32(lp) {
		case wmLButtonDblClk:
			call(t.opt.OnOpen)
		case wmRButtonUp, wmContextMenu:
			t.showMenu()
		}
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wp != 0 && t.opt.OnEndSession != nil {
			// 止め終えるまで待つ（ここから戻ると、Windows はこのプロセスを終わらせる）
			finished := make(chan struct{})
			go func() { t.opt.OnEndSession(); close(finished) }()
			select {
			case <-finished:
			case <-time.After(endSessionWaitTime):
			}
		}
		return 0
	case wmClose:
		call(t.opt.OnClose)
		return 0
	case wmTrayRemove:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		currentMu.Lock()
		if current == t {
			current = nil
		}
		currentMu.Unlock()
		procPostQuitMessage.Call(0)
		return 0
	}
	if taskbarCreated != 0 && m == taskbarCreated {
		// エクスプローラーが起動し直した（タスクバーが作り直された）ので、アイコンを置き直す
		_ = t.add()
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(m), wp, lp)
	return r
}

func (t *Tray) showMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	appendItem := func(flags uint32, id uintptr, label string) {
		var p uintptr
		if label != "" {
			p = uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(label)))
		}
		procAppendMenuW.Call(menu, uintptr(flags), id, p)
	}
	appendItem(mfString|mfDefault, cmdOpen, "ブラウザで開く")
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, cmdRestart, "起動し直す")
	appendItem(mfString, cmdQuit, "終了する")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// 前に出しておかないと、メニューの外を押しても閉じない（Windows の決まり）
	procSetForegroundWindow.Call(uintptr(t.hwnd))
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X), uintptr(pt.Y), 0, uintptr(t.hwnd), 0)
	procPostMessageW.Call(uintptr(t.hwnd), 0, 0, 0)
	switch cmd {
	case cmdOpen:
		call(t.opt.OnOpen)
	case cmdRestart:
		call(t.opt.OnRestart)
	case cmdQuit:
		call(t.opt.OnQuit)
	}
}

// call は、メニューの仕事を別のゴルーチンで行う（確かめの窓を出しても、アイコンの受け取りを止めない）。
func call(f func()) {
	if f != nil {
		go f()
	}
}

func copyUTF16(dst []uint16, s string) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

// makeIcon は、絵からアイコンを作る（作れなければ Windows の既定のアプリのアイコン）。own は、あとで消すものか。
func makeIcon(draw func(size int) image.Image) (h windows.Handle, own bool) {
	if draw != nil {
		// 通知領域の小さいアイコンの大きさ（画面の拡大率に合わせた大きさ。分からなければ 16）
		size, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
		if size == 0 || size > 256 {
			size = 16
		}
		if h := iconFromImage(draw(int(size))); h != 0 {
			return h, true
		}
	}
	r, _, _ := procLoadIconW.Call(0, idiApplication)
	return windows.Handle(r), false
}

func iconFromImage(img image.Image) windows.Handle {
	if img == nil {
		return 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return 0
	}
	bi := bitmapInfoHeader{Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	bi.Size = uint32(unsafe.Sizeof(bi))
	var bits unsafe.Pointer
	colorBmp, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if colorBmp == 0 || bits == nil {
		return 0
	}
	defer procDeleteObject.Call(colorBmp)
	px := unsafe.Slice((*byte)(bits), w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := nrgba(img, b.Min.X+x, b.Min.Y+y)
			i := (y*w + x) * 4
			px[i], px[i+1], px[i+2], px[i+3] = c.B, c.G, c.R, c.A
		}
	}
	// 透けるところは色の絵の透明度で決まる。白黒の型は 0 で埋めたものを渡す（1 行は 2 バイトの倍数）
	maskBits := make([]byte, ((w+15)/16*2)*h)
	mask, _, _ := procCreateBitmap.Call(uintptr(w), uintptr(h), 1, 1, uintptr(unsafe.Pointer(&maskBits[0])))
	if mask == 0 {
		return 0
	}
	defer procDeleteObject.Call(mask)
	ii := iconInfo{FIcon: 1, HbmMask: windows.Handle(mask), HbmColor: windows.Handle(colorBmp)}
	r, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return windows.Handle(r)
}

func nrgba(img image.Image, x, y int) color.NRGBA {
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}
