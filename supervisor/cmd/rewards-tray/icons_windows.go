//go:build windows

package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	smCxSmIcon     = 49
	icoResourceVer = 0x00030000
)

var (
	modUser32Icon                = windows.NewLazySystemDLL("user32.dll")
	procDestroyIcon              = modUser32Icon.NewProc("DestroyIcon")
	procCreateIconFromResourceEx = modUser32Icon.NewProc("CreateIconFromResourceEx")
	procGetSystemMetricsForDpi   = modUser32Icon.NewProc("GetSystemMetricsForDpi")
	procGetSystemMetrics         = modUser32Icon.NewProc("GetSystemMetrics")
	procFindWindowW              = modUser32Icon.NewProc("FindWindowW")
)

type trayIcons struct {
	done    windows.Handle
	pending windows.Handle
	running windows.Handle
	paused  windows.Handle
}

func (ti *trayIcons) Destroy() {
	if ti == nil {
		return
	}
	for _, h := range []*windows.Handle{&ti.done, &ti.pending, &ti.running, &ti.paused} {
		if *h != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(*h))
			*h = 0
		}
	}
}

func (ti *trayIcons) ResolveByState(state string) windows.Handle {
	if ti == nil {
		return 0
	}
	switch state {
	case "running":
		return ti.running
	case "paused":
		return ti.paused
	case "done":
		return ti.done
	case "pending":
		return ti.pending
	default:
		return 0
	}
}

func getTrayIconTargetPx() (targetPx int, taskbarDPI uint32) {
	tbClass, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
	tbHwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(tbClass)), 0)
	if tbHwnd != 0 {
		taskbarDPI = getDpiForWindow(windows.Handle(tbHwnd))
	} else {
		taskbarDPI = getDpiForPoint(0, 0)
	}
	if taskbarDPI < 72 || taskbarDPI > 480 {
		taskbarDPI = 96
	}

	var px uintptr
	if procGetSystemMetricsForDpi.Find() == nil {
		px, _, _ = procGetSystemMetricsForDpi.Call(smCxSmIcon, uintptr(taskbarDPI))
	}
	if int(px) <= 0 {
		px, _, _ = procGetSystemMetrics.Call(smCxSmIcon)
	}
	targetPx = int(px)
	if targetPx < 16 {
		targetPx = 16
	}
	if targetPx > 64 {
		targetPx = 64
	}
	return targetPx, taskbarDPI
}

func createIconFromEmbeddedICO(name string, raw []byte, targetPx int) (windows.Handle, icoFrame, error) {
	frames, err := parseICOFrames(raw)
	if err != nil {
		return 0, icoFrame{}, fmt.Errorf("%s: %w", name, err)
	}
	frame, err := selectBestICOFrame(frames, targetPx)
	if err != nil {
		return 0, icoFrame{}, fmt.Errorf("%s: %w", name, err)
	}
	payload := raw[frame.Offset : frame.Offset+frame.Size]
	if len(payload) == 0 {
		return 0, frame, fmt.Errorf("%s: empty frame payload", name)
	}

	hIcon, _, callErr := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&payload[0])),
		uintptr(len(payload)),
		1, // fIcon = TRUE
		icoResourceVer,
		uintptr(targetPx),
		uintptr(targetPx),
		0, // LR_DEFAULTCOLOR
	)
	if hIcon == 0 {
		return 0, frame, fmt.Errorf("%s: CreateIconFromResourceEx failed: %v", name, callErr)
	}
	return windows.Handle(hIcon), frame, nil
}

func loadOneTrayIcon(name string, raw []byte, targetPx int) windows.Handle {
	h, frame, err := createIconFromEmbeddedICO(name, raw, targetPx)
	if err != nil {
		logTrayf("ERROR loading embedded ICO %s: %v", name, err)
		return 0
	}
	logTrayf("Loaded embedded ICO %s: frame=%dx%d (%d bytes) -> hIcon=0x%x",
		name, frame.Width, frame.Height, frame.Size, h)
	return h
}

func loadTrayIcons() trayIcons {
	targetPx, taskbarDPI := getTrayIconTargetPx()
	logTrayf("Tray icon metrics: targetPx=%d (taskbar_dpi=%d)", targetPx, taskbarDPI)
	return trayIcons{
		pending: loadOneTrayIcon("bing_pending.ico", bingPendingICO, targetPx),
		done:    loadOneTrayIcon("bing_done.ico", bingDoneICO, targetPx),
		running: loadOneTrayIcon("bing_running.ico", bingRunningICO, targetPx),
		paused:  loadOneTrayIcon("bing_paused.ico", bingPausedICO, targetPx),
	}
}
