//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"ms-rewards-supervisor/internal/shared"
)

const (
	infoDialogClassName = "MSRewardsDarkInfoDialog"
	infoTimerCopyReset  = 201
	gmemMoveable        = 0x0002
	cfUnicodeText       = 13
)

var (
	modKernel32Clip      = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard    = modUser32UI.NewProc("OpenClipboard")
	procCloseClipboard   = modUser32UI.NewProc("CloseClipboard")
	procEmptyClipboard   = modUser32UI.NewProc("EmptyClipboard")
	procSetClipboardData = modUser32UI.NewProc("SetClipboardData")
	procGlobalAlloc      = modKernel32Clip.NewProc("GlobalAlloc")
	procGlobalLock       = modKernel32Clip.NewProc("GlobalLock")
	procGlobalUnlock     = modKernel32Clip.NewProc("GlobalUnlock")
	procGlobalFree       = modKernel32Clip.NewProc("GlobalFree")
)

type infoPathRow struct {
	label    string
	path     string
	openArg  string // optional explorer /select target
	isFile   bool
	btnOpen  RectI
	btnCopy  RectI
}

type infoDialogState struct {
	hwnd        windows.Handle
	dpi         uint32
	clientW     int32
	clientH     int32
	fontDisplay string
	fontBody    string
	fontSmall   string
	surf        *bgraSurface
	textCache   *textMaskCache
	btnClose    RectI
	rows        []infoPathRow
	headerCard  RectI
	pathsCard   RectI
	hoverKey    string // "close", "open:i", "copy:i"
	copiedIdx   int
	tracking    bool
	backdrop    string
}

var (
	infoDlgMu     sync.Mutex
	activeInfoDlg *infoDialogState
	infoClassOnce sync.Once
	infoWndProcCB = syscall.NewCallback(infoDialogWndProc)
)

func copyTextToClipboard(hwnd windows.Handle, text string) bool {
	u16, err := windows.UTF16FromString(text)
	if err != nil || len(u16) == 0 {
		return false
	}
	byteLen := uintptr(len(u16) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return false
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	_, _, _ = procGlobalUnlock.Call(hMem)

	if ok, _, _ := procOpenClipboard.Call(uintptr(hwnd)); ok == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()
	if ret, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem); ret == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	return true
}

func ensureInfoDialogClass() {
	infoClassOnce.Do(func() {
		classPtr, _ := windows.UTF16PtrFromString(infoDialogClassName)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		hCursor, _, _ := procLoadCursorW.Call(0, 32512)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   infoWndProcCB,
			hInstance:     hInst,
			hCursor:       hCursor,
			lpszClassName: classPtr,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func (d *infoDialogState) s(px int32) int32 {
	return scalePx(px, d.dpi)
}

func (d *infoDialogState) hitTest(mx, my int32) string {
	if ptInRect(d.btnClose, mx, my) {
		return "close"
	}
	for i, r := range d.rows {
		if ptInRect(r.btnOpen, mx, my) {
			return fmt.Sprintf("open:%d", i)
		}
		if ptInRect(r.btnCopy, mx, my) {
			return fmt.Sprintf("copy:%d", i)
		}
	}
	return ""
}

func (d *infoDialogState) drawGlassBtn(surf *bgraSurface, rc RectI, label string, hovered bool, accentGreen bool) {
	rad := float64(d.s(6))
	switch {
	case accentGreen:
		surf.fillRoundedRect(rc, rad, 52, 211, 153, 46)
		surf.drawRoundedRectBorder(rc, rad, 1.0, 52, 211, 153, 102)
		drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwSemiBold, label, rc, dtCenter|dtVCenter, 0x86, 0xEF, 0xAC, 255)
	case hovered:
		surf.fillRoundedRect(rc, rad, 255, 255, 255, 36)
		surf.drawRoundedRectBorder(rc, rad, 1.0, 255, 255, 255, 62)
		drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwMedium, label, rc, dtCenter|dtVCenter, 0xFF, 0xFF, 0xFF, 255)
	default:
		surf.fillRoundedRect(rc, rad, 255, 255, 255, 18)
		surf.drawRoundedRectBorder(rc, rad, 1.0, 255, 255, 255, 34)
		drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwMedium, label, rc, dtCenter|dtVCenter, 0xE5, 0xE9, 0xF0, 245)
	}
}

func (d *infoDialogState) paint() {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&ps)))

	if d.surf == nil {
		d.surf = newBGRASurface(d.clientW, d.clientH)
	}
	if !d.surf.EnsureSize(d.clientW, d.clientH) {
		return
	}
	surf := d.surf

	// Vibrant 3D cartoon pastel background (#FFF4CC -> #D9F7FF)
	surf.fillGlassBackground(0xFF, 0xF4, 0xCC, 250, 0xD9, 0xF7, 0xFF, 252)
	surf.drawRoundedRectBorder(RectI{Left: 0, Top: 0, Right: d.clientW, Bottom: d.clientH}, float64(d.s(12)), 2.0, 0x2B, 0x2D, 0x42, 250)

	// Header Card
	hc := d.headerCard
	surf.fillRoundedRect(hc, float64(d.s(12)), 255, 255, 255, 252)
	surf.drawRoundedRectBorder(hc, float64(d.s(12)), 2.0, 0x2B, 0x2D, 0x42, 255)

	logoSz := d.s(36)
	if sp := getBingLogoSprite("done", logoSz); sp != nil {
		surf.blitSpritePremul(sp, hc.Left+d.s(14), hc.Top+d.s(14), 1.0)
	}
	textLeft := hc.Left + d.s(14) + logoSz + d.s(14)
	drawCrispTextBGRA(surf, d.textCache, d.fontDisplay, d.s(16), fwSemiBold, "Công cụ kiếm tiền tiêu vặt",
		RectI{Left: textLeft, Top: hc.Top + d.s(12), Right: hc.Right - d.s(14), Bottom: hc.Top + d.s(34)},
		dtLeft|dtVCenter, 0x2B, 0x2D, 0x42, 255)
	drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(12), fwNormal, "Bản nâng cấp BienLon • Giao diện Hoạt hình 3D",
		RectI{Left: textLeft, Top: hc.Top + d.s(33), Right: hc.Right - d.s(14), Bottom: hc.Top + d.s(52)},
		dtLeft|dtVCenter, 0x64, 0x74, 0x8B, 245)

	// Status chips row inside Header Card
	chipY := hc.Top + d.s(62)
	chipH := d.s(22)
	chip1Text := fmt.Sprintf("PID %d • Session %d", os.Getpid(), getCurrentSessionID())
	chip1W := d.textCache.measureWidth(d.fontSmall, d.s(11), fwMedium, chip1Text) + d.s(16)
	c1 := RectI{Left: hc.Left + d.s(14), Top: chipY, Right: hc.Left + d.s(14) + chip1W, Bottom: chipY + chipH}
	surf.fillRoundedRect(c1, float64(chipH)*0.5, 0x06, 0xD6, 0xA0, 250)
	surf.drawRoundedRectBorder(c1, float64(chipH)*0.5, 1.5, 0x2B, 0x2D, 0x42, 255)
	drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwMedium, chip1Text, c1, dtCenter|dtVCenter, 0x2B, 0x2D, 0x42, 255)

	chip2Text := fmt.Sprintf("Task: %s", taskSchedName)
	chip2W := d.textCache.measureWidth(d.fontSmall, d.s(11), fwMedium, chip2Text) + d.s(16)
	c2 := RectI{Left: c1.Right + d.s(8), Top: chipY, Right: c1.Right + d.s(8) + chip2W, Bottom: chipY + chipH}
	if c2.Right > hc.Right-d.s(14) {
		c2.Right = hc.Right - d.s(14)
	}
	surf.fillRoundedRect(c2, float64(chipH)*0.5, 0xFF, 0xD1, 0x66, 250)
	surf.drawRoundedRectBorder(c2, float64(chipH)*0.5, 1.5, 0x2B, 0x2D, 0x42, 255)
	drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwMedium, chip2Text, c2, dtCenter|dtVCenter, 0x2B, 0x2D, 0x42, 255)

	// Paths Card
	pc := d.pathsCard
	surf.fillRoundedRect(pc, float64(d.s(12)), 255, 255, 255, 252)
	surf.drawRoundedRectBorder(pc, float64(d.s(12)), 2.0, 0x2B, 0x2D, 0x42, 255)
	drawCrispTextBGRA(surf, d.textCache, d.fontDisplay, d.s(12), fwSemiBold, "Đường dẫn & tệp hệ thống",
		RectI{Left: pc.Left + d.s(14), Top: pc.Top + d.s(10), Right: pc.Right - d.s(14), Bottom: pc.Top + d.s(28)},
		dtLeft|dtVCenter, 0x2B, 0x2D, 0x42, 255)

	for i, r := range d.rows {
		rowTop := r.btnOpen.Top - d.s(8)
		if i > 0 {
			surf.drawSeparatorLine(pc.Left+d.s(14), pc.Right-d.s(14), rowTop)
		}
		textRight := r.btnOpen.Left - d.s(10)
		drawCrispTextBGRA(surf, d.textCache, d.fontBody, d.s(12), fwMedium, r.label,
			RectI{Left: pc.Left + d.s(14), Top: rowTop + d.s(4), Right: textRight, Bottom: rowTop + d.s(21)},
			dtLeft|dtVCenter, 0x2B, 0x2D, 0x42, 255)
		drawCrispTextBGRA(surf, d.textCache, d.fontSmall, d.s(11), fwNormal, r.path,
			RectI{Left: pc.Left + d.s(14), Top: rowTop + d.s(20), Right: textRight, Bottom: rowTop + d.s(37)},
			dtLeft|dtVCenter, 0x9F, 0xA8, 0xB6, 235)

		d.drawGlassBtn(surf, r.btnOpen, "Mở", d.hoverKey == fmt.Sprintf("open:%d", i), false)
		copyLabel := "Copy"
		copied := d.copiedIdx == i
		if copied {
			copyLabel = "Đã chép"
		}
		d.drawGlassBtn(surf, r.btnCopy, copyLabel, d.hoverKey == fmt.Sprintf("copy:%d", i), copied)
	}

	// Close button
	d.drawGlassBtn(surf, d.btnClose, "Đóng", d.hoverKey == "close", false)

	surf.BlitTo(hdc)
}

func infoDialogWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	infoDlgMu.Lock()
	d := activeInfoDlg
	infoDlgMu.Unlock()
	if d == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return ret
	}
	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmDpiChanged:
		return 0
	case wmPaint:
		d.paint()
		return 0
	case wmMouseMove:
		if !d.tracking {
			tme := trackMouseEventStruct{cbSize: uint32(unsafe.Sizeof(trackMouseEventStruct{})), dwFlags: tmeLeave, hwndTrack: hwnd}
			_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			d.tracking = true
		}
		mx := int32(int16(lParam & 0xFFFF))
		my := int32(int16((lParam >> 16) & 0xFFFF))
		hk := d.hitTest(mx, my)
		if hk != d.hoverKey {
			d.hoverKey = hk
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmMouseLeave:
		d.tracking = false
		if d.hoverKey != "" {
			d.hoverKey = ""
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmLButtonUp:
		mx := int32(int16(lParam & 0xFFFF))
		my := int32(int16((lParam >> 16) & 0xFFFF))
		hit := d.hitTest(mx, my)
		if hit == "close" {
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		}
		for i, r := range d.rows {
			if hit == fmt.Sprintf("open:%d", i) {
				if r.isFile && r.openArg != "" {
					_ = ShellOpen(r.openArg)
				} else {
					_ = ShellOpen(r.path)
				}
				return 0
			}
			if hit == fmt.Sprintf("copy:%d", i) {
				if copyTextToClipboard(d.hwnd, r.path) {
					d.copiedIdx = i
					_, _, _ = procKillTimer.Call(hwnd, infoTimerCopyReset)
					_, _, _ = procSetTimer.Call(hwnd, infoTimerCopyReset, 1500, 0)
					_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
				}
				return 0
			}
		}
		return 0
	case wmTimer:
		if wParam == infoTimerCopyReset {
			_, _, _ = procKillTimer.Call(hwnd, infoTimerCopyReset)
			if d.copiedIdx != -1 {
				d.copiedIdx = -1
				_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
			}
			return 0
		}
	case wmKeyDown:
		if wParam == vkEscape || wParam == vkReturn {
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		}
	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		infoDlgMu.Lock()
		if activeInfoDlg == d {
			_, _, _ = procKillTimer.Call(hwnd, infoTimerCopyReset)
			if d.surf != nil {
				d.surf.Destroy()
				d.surf = nil
			}
			if d.textCache != nil {
				d.textCache.Destroy()
				d.textCache = nil
			}
			activeInfoDlg = nil
		}
		infoDlgMu.Unlock()
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// ShowInfoDialog opens the redesigned Windows 11 Acrylic info & paths dialog.
func ShowInfoDialog(owner windows.Handle, rootDir string) {
	infoDlgMu.Lock()
	if activeInfoDlg != nil && activeInfoDlg.hwnd != 0 {
		ex := activeInfoDlg.hwnd
		infoDlgMu.Unlock()
		_, _, _ = procSetForegroundWindow.Call(uintptr(ex))
		return
	}
	infoDlgMu.Unlock()

	ensureInfoDialogClass()

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	wa, dpi := getMonitorInfoAndDpiForPoint(pt.x, pt.y)
	fontDisplay, fontBody, fontSmall := resolveUIFonts()

	d := &infoDialogState{
		dpi:         dpi,
		fontDisplay: fontDisplay,
		fontBody:    fontBody,
		fontSmall:   fontSmall,
		textCache:   newTextMaskCache(),
		copiedIdx:   -1,
	}

	pad := d.s(16)
	d.clientW = d.s(600)
	d.headerCard = RectI{Left: pad, Top: pad, Right: d.clientW - pad, Bottom: pad + d.s(98)}

	rawRows := []infoPathRow{
		{label: "Cấu hình (config.json)", path: shared.ConfigPath(rootDir)},
		{label: "Nhật ký tray (tray.log)", path: filepath.Join(rootDir, "logs", "tray.log")},
		{label: "Supervisor (.exe)", path: filepath.Join(rootDir, "rewards-supervisor.exe"), openArg: rootDir, isFile: true},
		{label: "Kho ảnh Visual Search", path: filepath.Join(rootDir, "data", "vs_images")},
		{label: "Thư mục bot", path: rootDir},
	}

	rowH := d.s(42)
	btnH := d.s(26)
	btnOpenW := d.s(48)
	btnCopyW := d.s(68)
	btnGap := d.s(6)

	pathsTop := d.headerCard.Bottom + d.s(12)
	y := pathsTop + d.s(36)
	for i := range rawRows {
		copyRight := d.clientW - pad - d.s(14)
		rawRows[i].btnCopy = RectI{Left: copyRight - btnCopyW, Top: y + (rowH-btnH)/2, Right: copyRight, Bottom: y + (rowH-btnH)/2 + btnH}
		rawRows[i].btnOpen = RectI{Left: rawRows[i].btnCopy.Left - btnGap - btnOpenW, Top: y + (rowH-btnH)/2, Right: rawRows[i].btnCopy.Left - btnGap, Bottom: y + (rowH-btnH)/2 + btnH}
		y += rowH
	}
	d.rows = rawRows
	d.pathsCard = RectI{Left: pad, Top: pathsTop, Right: d.clientW - pad, Bottom: y + d.s(6)}

	closeW := d.s(90)
	closeH := d.s(32)
	d.clientH = d.pathsCard.Bottom + d.s(14) + closeH + d.s(14)
	d.btnClose = RectI{Left: d.clientW - pad - closeW, Top: d.clientH - d.s(14) - closeH, Right: d.clientW - pad, Bottom: d.clientH - d.s(14)}

	infoDlgMu.Lock()
	activeInfoDlg = d
	infoDlgMu.Unlock()

	classPtr, _ := windows.UTF16PtrFromString(infoDialogClassName)
	titlePtr, _ := windows.UTF16PtrFromString("Thông tin & đường dẫn — Công cụ kiếm tiền tiêu vặt")
	hInst, _, _ := procGetModuleHandleW.Call(0)
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlapped|wsCaption|wsSysMenu,
		uintptr(uint32(wa.Left+120)), uintptr(uint32(wa.Top+100)),
		uintptr(uint32(d.clientW+d.s(16))), uintptr(uint32(d.clientH+d.s(39))),
		uintptr(owner), 0, hInst, 0,
	)
	if hwnd == 0 {
		infoDlgMu.Lock()
		d.textCache.Destroy()
		activeInfoDlg = nil
		infoDlgMu.Unlock()
		return
	}
	d.hwnd = windows.Handle(hwnd)
	mode, hr := applyAcrylicBackdrop(d.hwnd, true)
	d.backdrop = mode

	var cr, wr RectI
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
	_, _, _ = procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	fw := d.clientW + (wr.Right - wr.Left) - (cr.Right - cr.Left)
	fh := d.clientH + (wr.Bottom - wr.Top) - (cr.Bottom - cr.Top)
	wx := wa.Left + (wa.Right-wa.Left-fw)/2
	wy := wa.Top + (wa.Bottom-wa.Top-fh)/2
	_, _, _ = procMoveWindow.Call(hwnd, uintptr(uint32(wx)), uintptr(uint32(wy)), uintptr(uint32(fw)), uintptr(uint32(fh)), 0)

	_, _, _ = procShowWindow.Call(hwnd, swShow)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	logTrayf("Opened info dialog (dpi=%d, backdrop=%s, hr=0x%x)", dpi, mode, hr)
}
