//go:build windows

package main

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"ms-rewards-supervisor/internal/shared"
)

const (
	trayMutexName    = `Local\MSRewardsTrayMutex`
	trayClassName    = "MSRewardsTrayHiddenWindow"
	trayIconID       = 1
	timerRefreshID   = 1
	timerFgTrackID   = 2
	refreshInterval  = 10000 // ms
	fgTrackInterval  = 1500  // ms
	nimAddMaxRetries = 3
	nimAddRetryDelay = 300 * time.Millisecond

	wmApp             = 0x8000
	wmTrayCallback    = wmApp + 1
	wmAppRefreshDone  = wmApp + 2
	wmAppBalloon      = wmApp + 3
	wmAppPopupRefresh = wmApp + 4

	wmTimer         = 0x0113
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001
)

var (
	modUser32Main   = windows.NewLazySystemDLL("user32.dll")
	modShell32Main  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32Main = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW    = modUser32Main.NewProc("RegisterClassExW")
	procCreateWindowExW     = modUser32Main.NewProc("CreateWindowExW")
	procDestroyWindow       = modUser32Main.NewProc("DestroyWindow")
	procDefWindowProcW      = modUser32Main.NewProc("DefWindowProcW")
	procGetMessageW         = modUser32Main.NewProc("GetMessageW")
	procTranslateMessage    = modUser32Main.NewProc("TranslateMessage")
	procDispatchMessageW    = modUser32Main.NewProc("DispatchMessageW")
	procPostQuitMessage     = modUser32Main.NewProc("PostQuitMessage")
	procPostMessageW        = modUser32Main.NewProc("PostMessageW")
	procSendMessageW        = modUser32Main.NewProc("SendMessageW")
	procSetTimer            = modUser32Main.NewProc("SetTimer")
	procKillTimer           = modUser32Main.NewProc("KillTimer")
	procRegisterWindowMsgW  = modUser32Main.NewProc("RegisterWindowMessageW")
	procSetForegroundWindow = modUser32Main.NewProc("SetForegroundWindow")
	procGetCursorPos        = modUser32Main.NewProc("GetCursorPos")
	procShowWindow          = modUser32Main.NewProc("ShowWindow")
	procShellNotifyIconW    = modShell32Main.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW    = modKernel32Main.NewProc("GetModuleHandleW")
)

type point struct {
	x int32
	y int32
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

type balloonMsg struct {
	title string
	body  string
}

type trayApp struct {
	rootDir          string
	hwnd             windows.Handle
	icons            trayIcons
	cfg              shared.Config
	snap             ProgressSnapshot
	running          bool
	runMode          string
	lastActiveApp    string
	msgTaskbarCreate uint32
	runner           *SupervisorRunner

	refreshMu  sync.Mutex
	refreshing bool
	balloonMu  sync.Mutex
	balloonQ   []balloonMsg
	quitting   bool
}

var (
	globalTrayApp *trayApp
	trayWndProcCB = syscall.NewCallback(trayWndProc)
)

func utf16Str(s string) []uint16 {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return []uint16{0}
	}
	if len(u) > 0 && u[len(u)-1] == 0 {
		return u[:len(u)-1]
	}
	return u
}

func copyUTF16Fixed(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	u := utf16Str(s)
	maxCopy := len(dst) - 1
	if maxCopy <= 0 {
		return
	}
	if len(u) > maxCopy {
		u = u[:maxCopy]
	}
	copy(dst, u)
}

func acquireTrayMutex() (windows.Handle, bool) {
	ptr, err := windows.UTF16PtrFromString(trayMutexName)
	if err != nil {
		return 0, false
	}
	h, createErr := windows.CreateMutex(nil, false, ptr)
	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return 0, false
	}
	if createErr != nil || h == 0 {
		return 0, false
	}
	return h, true
}

func (app *trayApp) captureForegroundApp() {
	exe := strings.TrimSpace(shared.GetForegroundAppExe())
	if exe != "" && !shared.IsSystemNoiseApp(exe) {
		app.lastActiveApp = exe
	}
}

func (app *trayApp) currentIcon() windows.Handle {
	switch {
	case app.running:
		return app.icons.running
	case app.cfg.BotPaused:
		return app.icons.paused
	case app.snap.AllDone:
		return app.icons.done
	default:
		return app.icons.pending
	}
}

func (app *trayApp) baseNID() notifyIconDataW {
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = uintptr(app.hwnd)
	nid.uID = trayIconID
	nid.uCallbackMessage = wmTrayCallback
	nid.hIcon = uintptr(app.currentIcon())
	copyUTF16Fixed(nid.szTip[:], FormatTooltip(app.cfg, app.snap, app.running, app.runMode))
	return nid
}

func (app *trayApp) addTrayIconWithRetry() bool {
	nid := app.baseNID()
	nid.uFlags = nifMessage | nifIcon | nifTip
	for attempt := 1; attempt <= nimAddMaxRetries; attempt++ {
		ret, _, callErr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		ok := ret != 0
		logTrayf("Shell_NotifyIconW(NIM_ADD) attempt %d/%d: ok=%v cbSize=%d hIcon=0x%x err=%v",
			attempt, nimAddMaxRetries, ok, nid.cbSize, nid.hIcon, callErr)
		if ok {
			return true
		}
		if attempt < nimAddMaxRetries {
			time.Sleep(nimAddRetryDelay)
		}
	}
	return false
}

func (app *trayApp) updateTrayAppearance() {
	nid := app.baseNID()
	nid.uFlags = nifIcon | nifTip
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (app *trayApp) deleteTrayIcon() {
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = uintptr(app.hwnd)
	nid.uID = trayIconID
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (app *trayApp) showBalloon(title, body string) {
	if !app.cfg.NotificationsEnabled {
		return
	}
	nid := app.baseNID()
	nid.uFlags = nifInfo | nifIcon | nifTip
	nid.dwInfoFlags = niifInfo
	copyUTF16Fixed(nid.szInfoTitle[:], TruncateUTF16(title, 63))
	copyUTF16Fixed(nid.szInfo[:], TruncateUTF16(body, 255))
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (app *trayApp) showBalloonAsync(title, body string) {
	app.balloonMu.Lock()
	app.balloonQ = append(app.balloonQ, balloonMsg{title: title, body: body})
	app.balloonMu.Unlock()
	if app.hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(app.hwnd), wmAppBalloon, 0, 0)
	}
}

func (app *trayApp) flushBalloons() {
	app.balloonMu.Lock()
	pending := app.balloonQ
	app.balloonQ = nil
	app.balloonMu.Unlock()
	for _, b := range pending {
		app.showBalloon(b.title, b.body)
	}
}

func (app *trayApp) requestRefreshAsync() {
	app.refreshMu.Lock()
	if app.refreshing || app.quitting {
		app.refreshMu.Unlock()
		return
	}
	app.refreshing = true
	app.refreshMu.Unlock()

	go func() {
		defer logPanicRecover("requestRefreshAsync")
		defer func() {
			app.refreshMu.Lock()
			app.refreshing = false
			app.refreshMu.Unlock()
		}()
		cfg, _ := shared.LoadConfig(app.rootDir)
		snap := ReadProgressSnapshot(app.rootDir)
		running, mode := app.runner.ActiveStatus()

		app.refreshMu.Lock()
		app.cfg = cfg
		app.snap = snap
		app.running = running
		app.runMode = mode
		app.refreshMu.Unlock()

		if app.hwnd != 0 {
			_, _, _ = procPostMessageW.Call(uintptr(app.hwnd), wmAppRefreshDone, 0, 0)
		}
	}()
}

func (app *trayApp) requestPopupRefreshAsync() {
	if app.hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(app.hwnd), wmAppPopupRefresh, 0, 0)
	}
}

func (app *trayApp) quit() {
	if app.quitting {
		return
	}
	app.quitting = true
	logTrayf("Tray quitting cleanly...")
	CloseActiveDarkPopup("QUIT")
	_, _, _ = procKillTimer.Call(uintptr(app.hwnd), timerRefreshID)
	_, _, _ = procKillTimer.Call(uintptr(app.hwnd), timerFgTrackID)
	app.deleteTrayIcon()
	app.icons.Destroy()
	_, _, _ = procDestroyWindow.Call(uintptr(app.hwnd))
	_, _, _ = procPostQuitMessage.Call(0)
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	defer logPanicRecover("trayWndProc")
	app := globalTrayApp
	if app != nil && app.msgTaskbarCreate != 0 && msg == app.msgTaskbarCreate {
		logTrayf("TaskbarCreated received -> re-adding tray icon")
		app.addTrayIconWithRetry()
		return 0
	}

	switch msg {
	case wmTimer:
		if app == nil {
			return 0
		}
		if wParam == timerRefreshID {
			app.requestRefreshAsync()
		} else if wParam == timerFgTrackID {
			app.captureForegroundApp()
		}
		return 0
	case wmAppRefreshDone:
		if app != nil {
			app.updateTrayAppearance()
			RefreshActiveDarkPopup()
		}
		return 0
	case wmAppPopupRefresh:
		if app != nil {
			app.updateTrayAppearance()
			RefreshActiveDarkPopup()
		}
		return 0
	case wmAppBalloon:
		if app != nil {
			app.flushBalloons()
		}
		return 0
	case wmTrayCallback:
		if app == nil {
			return 0
		}
		trayMsg := uint32(lParam & 0xFFFF)
		switch trayMsg {
		case wmRButtonUp, wmLButtonUp:
			app.showContextMenu(trayMsgName(trayMsg))
		case wmLButtonDblClk:
			CloseActiveDarkPopup("TRAY_TOGGLE")
			app.openSettingsDialog()
		}
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func main() {
	// MUST be called first before creating any window or font!
	dpiMode := initDPIAwareness()

	rootDir := resolveRootDir()
	initTrayLogger(rootDir)
	defer closeTrayLogger()
	defer logPanicRecover("main")

	logTrayf("=== Starting rewards-tray.exe (pid=%d, session=%d, dpi_mode=%s, root=%s) ===",
		os.Getpid(), getCurrentSessionID(), dpiMode, rootDir)

	// Single-instance mutex so duplicate tray icons never spawn.
	mtx, ok := acquireTrayMutex()
	if !ok {
		logTrayf("Single-instance mutex already held -> exiting cleanly.")
		return
	}
	defer windows.CloseHandle(mtx)

	// Lock main OS thread for hidden window creation & Win32 message loop.
	// NOTE: rewards-tray.exe NEVER calls SetThreadExecutionState.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	gdipToken, gdipErr := initGdiplus()
	if gdipErr != nil {
		logTrayf("GDI+ init error: %v", gdipErr)
		return
	}
	defer shutdownGdiplus(gdipToken)
	dispFont, bodyFont, smallFont := resolveUIFonts()
	logTrayf("GDI+ initialized (fonts: display=%q, body=%q, small=%q)", dispFont, bodyFont, smallFont)

	cfg, _ := shared.LoadConfig(rootDir)
	icons := loadTrayIcons()
	logTrayf("Icon handles created: done=0x%x pending=0x%x running=0x%x paused=0x%x",
		icons.done, icons.pending, icons.running, icons.paused)

	app := &trayApp{
		rootDir: rootDir,
		cfg:     cfg,
		icons:   icons,
	}
	app.captureForegroundApp()
	app.runner = NewSupervisorRunner(
		rootDir,
		func(title, msg string) { app.showBalloonAsync(title, msg) },
		func() { app.requestRefreshAsync() },
	)
	globalTrayApp = app

	taskbarMsgPtr, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarMsgPtr)))
	app.msgTaskbarCreate = uint32(tbMsg)

	classPtr, _ := windows.UTF16PtrFromString(trayClassName)
	hInst, _, _ := procGetModuleHandleW.Call(0)
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   trayWndProcCB,
		hInstance:     hInst,
		lpszClassName: classPtr,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	winTitle, _ := windows.UTF16PtrFromString("MSRewardsTray")
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(winTitle)),
		0,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		logTrayf("Failed to create hidden tray window -> exiting.")
		app.icons.Destroy()
		return
	}
	app.hwnd = windows.Handle(hwnd)

	app.snap = ReadProgressSnapshot(rootDir)
	app.running, app.runMode = app.runner.ActiveStatus()

	if !app.addTrayIconWithRetry() {
		logTrayf("ERROR: Shell_NotifyIconW(NIM_ADD) failed after %d retries -> releasing mutex and exiting.", nimAddMaxRetries)
		app.icons.Destroy()
		_, _, _ = procDestroyWindow.Call(hwnd)
		return
	}

	_, _, _ = procSetTimer.Call(hwnd, timerRefreshID, refreshInterval, 0)
	_, _, _ = procSetTimer.Call(hwnd, timerFgTrackID, fgTrackInterval, 0)

	var m winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	logTrayf("Message loop ended cleanly.")
}
