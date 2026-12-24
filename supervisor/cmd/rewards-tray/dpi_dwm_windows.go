//go:build windows

package main

import (
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	monitorDefaultToNearest              = 2
	mdtEffectiveDPI                      = 0

	dwmwaUseImmersiveDarkMode     = 20
	dwmwaWindowCornerPreference   = 33
	dwmwaBorderColor              = 34
	dwmwaCaptionColor             = 35
	dwmwaTextColor                = 36
	dwmwcpRound                   = 2

	cleartypeQuality = 5
	fwNormal         = 400
	fwMedium         = 500
	fwSemiBold       = 600
	fwBold           = 700
)

var (
	modShcore   = windows.NewLazySystemDLL("shcore.dll")
	modDwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	modGdi32UI  = windows.NewLazySystemDLL("gdi32.dll")
	modUser32UI = windows.NewLazySystemDLL("user32.dll")

	procSetProcessDpiAwarenessCtx = modUser32UI.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDpiAwareness    = modShcore.NewProc("SetProcessDpiAwareness")
	procGetDpiForMonitor          = modShcore.NewProc("GetDpiForMonitor")
	procMonitorFromPoint          = modUser32UI.NewProc("MonitorFromPoint")
	procMonitorFromWindow         = modUser32UI.NewProc("MonitorFromWindow")
	procGetMonitorInfoW           = modUser32UI.NewProc("GetMonitorInfoW")
	procDwmSetWindowAttribute     = modDwmapi.NewProc("DwmSetWindowAttribute")
	procCreateFontW               = modGdi32UI.NewProc("CreateFontW")
	procDeleteObject              = modGdi32UI.NewProc("DeleteObject")
)

// RectI is an integer screen/client rectangle matching Win32 RECT.
type RectI struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfo struct {
	cbSize    uint32
	rcMonitor RectI
	rcWork    RectI
	dwFlags   uint32
}

// initDPIAwareness activates Per-Monitor DPI Awareness v2 before creating any window or font.
func initDPIAwareness() string {
	r1, _, _ := procSetProcessDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2)
	if r1 != 0 {
		return "PER_MONITOR_AWARE_V2"
	}
	hr, _, _ := procSetProcessDpiAwareness.Call(2)
	if hr == 0 {
		return "PER_MONITOR_AWARE_SHCORE"
	}
	return "SYSTEM_FALLBACK"
}

func packPointLParam(x, y int32) uintptr {
	return uintptr(uint32(x)) | (uintptr(uint32(y)) << 32)
}

func getDpiForMonitorHandle(hMon uintptr) uint32 {
	if hMon == 0 {
		return 96
	}
	var dpiX, dpiY uint32
	hr, _, _ := procGetDpiForMonitor.Call(
		hMon,
		mdtEffectiveDPI,
		uintptr(unsafe.Pointer(&dpiX)),
		uintptr(unsafe.Pointer(&dpiY)),
	)
	if hr == 0 && dpiX >= 72 && dpiX <= 480 {
		return dpiX
	}
	return 96
}

func getDpiForPoint(x, y int32) uint32 {
	hMon, _, _ := procMonitorFromPoint.Call(packPointLParam(x, y), monitorDefaultToNearest)
	return getDpiForMonitorHandle(hMon)
}

func getDpiForWindow(hwnd windows.Handle) uint32 {
	hMon, _, _ := procMonitorFromWindow.Call(uintptr(hwnd), monitorDefaultToNearest)
	return getDpiForMonitorHandle(hMon)
}

func getMonitorWorkAreaForPoint(x, y int32) RectI {
	hMon, _, _ := procMonitorFromPoint.Call(packPointLParam(x, y), monitorDefaultToNearest)
	if hMon == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	}
	var mi monitorInfo
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	ret, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ret == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	}
	return mi.rcWork
}

func getMonitorWorkAreaForWindow(hwnd windows.Handle) RectI {
	hMon, _, _ := procMonitorFromWindow.Call(uintptr(hwnd), monitorDefaultToNearest)
	if hMon == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	}
	var mi monitorInfo
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	ret, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ret == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	}
	return mi.rcWork
}

func scalePx(px int32, dpi uint32) int32 {
	if dpi == 0 {
		dpi = 96
	}
	return int32(math.Round(float64(px) * float64(dpi) / 96.0))
}

func setDwmAttrUint32(hwnd windows.Handle, attr uint32, val uint32) {
	_, _, _ = procDwmSetWindowAttribute.Call(
		uintptr(hwnd),
		uintptr(attr),
		uintptr(unsafe.Pointer(&val)),
		4,
	)
}

// applyDarkWindowChrome configures Windows 11 DWM rounded corners, dark mode, border, and optional caption colors.
func applyDarkWindowChrome(hwnd windows.Handle, withCaption bool) {
	setDwmAttrUint32(hwnd, dwmwaUseImmersiveDarkMode, 1)
	setDwmAttrUint32(hwnd, dwmwaWindowCornerPreference, dwmwcpRound)
	setDwmAttrUint32(hwnd, dwmwaBorderColor, 0x00454545) // COLORREF BGR for #454545
	if withCaption {
		setDwmAttrUint32(hwnd, dwmwaCaptionColor, 0x00202020) // COLORREF BGR for #202020
		setDwmAttrUint32(hwnd, dwmwaTextColor, 0x00F3F3F3)    // COLORREF BGR for #F3F3F3
	}
}

func createClearTypeFont(face string, pxHeight int32, weight int32) uintptr {
	facePtr, _ := windows.UTF16PtrFromString(face)
	negH := -pxHeight
	hFont, _, _ := procCreateFontW.Call(
		uintptr(uint32(negH)),
		0, 0, 0,
		uintptr(uint32(weight)),
		0, 0, 0,
		1, // DEFAULT_CHARSET
		0, 0,
		cleartypeQuality,
		0,
		uintptr(unsafe.Pointer(facePtr)),
	)
	return hFont
}
