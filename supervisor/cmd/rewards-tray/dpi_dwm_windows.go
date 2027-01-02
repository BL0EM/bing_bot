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

	dwmwaUseImmersiveDarkMode   = 20
	dwmwaWindowCornerPreference = 33
	dwmwaBorderColor            = 34
	dwmwaCaptionColor           = 35
	dwmwaTextColor              = 36
	dwmwaSystemBackdropType     = 38
	dwmwaColorNone              = 0xFFFFFFFE
	dwmwcpRound                 = 2
	dwmsbtTransientWindow       = 3 // Windows 11 Acrylic frosted glass

	wcaAccentPolicy               = 19
	accentEnableAcrylicBlurBehind = 4

	wmDpiChanged = 0x02E0

	antialiasedQuality = 4
	cleartypeQuality   = 5
	fwNormal           = 400
	fwMedium           = 500
	fwSemiBold         = 600
	fwBold             = 700
)

var (
	modShcore   = windows.NewLazySystemDLL("shcore.dll")
	modDwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	modGdi32UI  = windows.NewLazySystemDLL("gdi32.dll")
	modUser32UI = windows.NewLazySystemDLL("user32.dll")

	procSetProcessDpiAwarenessCtx   = modUser32UI.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDpiAwareness      = modShcore.NewProc("SetProcessDpiAwareness")
	procGetDpiForMonitor            = modShcore.NewProc("GetDpiForMonitor")
	procGetDpiForSystem             = modUser32UI.NewProc("GetDpiForSystem")
	procMonitorFromPoint            = modUser32UI.NewProc("MonitorFromPoint")
	procMonitorFromWindow           = modUser32UI.NewProc("MonitorFromWindow")
	procGetMonitorInfoW             = modUser32UI.NewProc("GetMonitorInfoW")
	procSetWindowCompositionAttrib  = modUser32UI.NewProc("SetWindowCompositionAttribute")
	procDwmSetWindowAttribute       = modDwmapi.NewProc("DwmSetWindowAttribute")
	procDwmExtendFrameIntoClient    = modDwmapi.NewProc("DwmExtendFrameIntoClientArea")
	procCreateFontW                 = modGdi32UI.NewProc("CreateFontW")
	procDeleteObject                = modGdi32UI.NewProc("DeleteObject")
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

type dwmMargins struct {
	cxLeftWidth    int32
	cxRightWidth   int32
	cyTopHeight    int32
	cyBottomHeight int32
}

type accentPolicy struct {
	AccentState   uint32
	AccentFlags   uint32
	GradientColor uint32
	AnimationId   uint32
}

type windowCompositionAttribData struct {
	Attrib uint32
	pvData uintptr
	cbData uintptr
}

type notifyIconIdentifier struct {
	cbSize   uint32
	hWnd     uintptr
	uID      uint32
	guidItem windows.GUID
}

func getSystemFallbackDPI() uint32 {
	if procGetDpiForSystem.Find() == nil {
		d, _, _ := procGetDpiForSystem.Call()
		if d >= 72 && d <= 480 {
			return uint32(d)
		}
	}
	return 96
}

func getDpiForMonitorHandle(hMon uintptr) uint32 {
	if hMon == 0 {
		return getSystemFallbackDPI()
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
	return getSystemFallbackDPI()
}

// getMonitorInfoAndDpiForPoint returns physical rcWork and effective DPI for the monitor containing (x, y).
func getMonitorInfoAndDpiForPoint(x, y int32) (RectI, uint32) {
	hMon, _, _ := procMonitorFromPoint.Call(packPointLParam(x, y), monitorDefaultToNearest)
	dpi := getDpiForMonitorHandle(hMon)
	if hMon == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}, dpi
	}
	var mi monitorInfo
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	ret, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ret == 0 {
		return RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1040}, dpi
	}
	return mi.rcWork, dpi
}

// getTrayIconRect queries Shell_NotifyIconGetRect for the tray icon's physical screen rectangle.
func getTrayIconRect(hwnd windows.Handle, uID uint32) (RectI, bool) {
	procGetRect := modShell32Main.NewProc("Shell_NotifyIconGetRect")
	if procGetRect.Find() != nil || hwnd == 0 {
		return RectI{}, false
	}
	ident := notifyIconIdentifier{
		cbSize: uint32(unsafe.Sizeof(notifyIconIdentifier{})),
		hWnd:   uintptr(hwnd),
		uID:    uID,
	}
	var rc RectI
	hr, _, _ := procGetRect.Call(uintptr(unsafe.Pointer(&ident)), uintptr(unsafe.Pointer(&rc)))
	if hr != 0 {
		return RectI{}, false
	}
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return RectI{}, false
	}
	return rc, true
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

func setDwmAttrUint32(hwnd windows.Handle, attr uint32, val uint32) uintptr {
	hr, _, _ := procDwmSetWindowAttribute.Call(
		uintptr(hwnd),
		uintptr(attr),
		uintptr(unsafe.Pointer(&val)),
		4,
	)
	return hr
}

func applySWCAAcrylicFallback(hwnd windows.Handle) bool {
	if procSetWindowCompositionAttrib.Find() != nil {
		return false
	}
	// ABGR tint: alpha=0xB8, R=0x1A, G=0x1C, B=0x22 -> 0xB8221C1A
	policy := accentPolicy{
		AccentState:   accentEnableAcrylicBlurBehind,
		AccentFlags:   2,
		GradientColor: 0xB8221C1A,
	}
	data := windowCompositionAttribData{
		Attrib: wcaAccentPolicy,
		pvData: uintptr(unsafe.Pointer(&policy)),
		cbData: unsafe.Sizeof(policy),
	}
	ret, _, _ := procSetWindowCompositionAttrib.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&data)))
	return ret != 0
}

// applyAcrylicBackdrop enables native Windows 11 Acrylic frosted glass (attr 38 = DWMSBT_TRANSIENTWINDOW),
// falling back to SetWindowCompositionAttribute (ACCENT_ENABLE_ACRYLICBLURBEHIND) if unsupported.
func applyAcrylicBackdrop(hwnd windows.Handle, withCaption bool) (string, uintptr) {
	margins := dwmMargins{cxLeftWidth: -1, cxRightWidth: -1, cyTopHeight: -1, cyBottomHeight: -1}
	_, _, _ = procDwmExtendFrameIntoClient.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&margins)))
	_ = setDwmAttrUint32(hwnd, dwmwaUseImmersiveDarkMode, 1)
	_ = setDwmAttrUint32(hwnd, dwmwaWindowCornerPreference, dwmwcpRound)
	if withCaption {
		_ = setDwmAttrUint32(hwnd, dwmwaCaptionColor, 0x001E1A18)
		_ = setDwmAttrUint32(hwnd, dwmwaTextColor, 0x00FAF7F5)
		_ = setDwmAttrUint32(hwnd, dwmwaBorderColor, 0x00454545)
	} else {
		_ = setDwmAttrUint32(hwnd, dwmwaBorderColor, dwmwaColorNone)
	}

	hr := setDwmAttrUint32(hwnd, dwmwaSystemBackdropType, dwmsbtTransientWindow)
	if hr == 0 {
		return "DWM_ACRYLIC_38(S_OK)", 0
	}
	if applySWCAAcrylicFallback(hwnd) {
		return "SWCA_ACRYLIC_FALLBACK", hr
	}
	return "BACKDROP_NONE", hr
}

func isFontFamilyAvailable(name string) bool {
	namePtr, _ := windows.UTF16PtrFromString(name)
	var fam uintptr
	st, _, _ := procGdipCreateFontFamilyFromNm.Call(uintptr(unsafe.Pointer(namePtr)), 0, uintptr(unsafe.Pointer(&fam)))
	if st == 0 && fam != 0 {
		_, _, _ = procGdipDeleteFontFamily.Call(fam)
		return true
	}
	return false
}

func pickFirstFont(candidates []string) string {
	for _, c := range candidates {
		if isFontFamilyAvailable(c) {
			return c
		}
	}
	return "Segoe UI"
}

// resolveUIFonts selects the best installed fonts for crisp Vietnamese typography.
func resolveUIFonts() (displayFont, bodyFont, smallFont string) {
	displayFont = pickFirstFont([]string{"Segoe UI Variable Display", "Be Vietnam Pro", "Inter", "Segoe UI"})
	bodyFont = pickFirstFont([]string{"Segoe UI Variable Text", "Be Vietnam Pro", "Inter", "Segoe UI"})
	smallFont = pickFirstFont([]string{"Segoe UI Variable Small", "Segoe UI Variable Text", "Segoe UI"})
	return displayFont, bodyFont, smallFont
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

func createAntialiasedFont(face string, pxHeight int32, weight int32) uintptr {
	facePtr, _ := windows.UTF16PtrFromString(face)
	negH := -pxHeight
	hFont, _, _ := procCreateFontW.Call(
		uintptr(uint32(negH)),
		0, 0, 0,
		uintptr(uint32(weight)),
		0, 0, 0,
		1, // DEFAULT_CHARSET
		0, 0,
		antialiasedQuality,
		0,
		uintptr(unsafe.Pointer(facePtr)),
	)
	return hFont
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
