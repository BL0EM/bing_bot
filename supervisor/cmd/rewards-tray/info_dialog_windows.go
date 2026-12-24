//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"ms-rewards-supervisor/internal/shared"
)

const infoDialogClassName = "MSRewardsDarkInfoDialog"

type infoDialogState struct {
	hwnd        windows.Handle
	dpi         uint32
	clientW     int32
	clientH     int32
	fontTitle   uintptr
	fontRegular uintptr
	fontSmall   uintptr
	btnClose    RectI
	hoverClose  bool
	tracking    bool
	rows        [][2]string
}

var (
	infoDlgMu      sync.Mutex
	activeInfoDlg  *infoDialogState
	infoClassOnce  sync.Once
	infoWndProcCB  = syscall.NewCallback(infoDialogWndProc)
)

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

func (d *infoDialogState) drawText(hdc, font uintptr, rgb uint32, text string, rc RectI, flags uintptr) {
	old, _, _ := procSelectObject.Call(hdc, font)
	_, _, _ = procSetTextColor.Call(hdc, rgbToColorRef(rgb))
	ptr, _ := windows.UTF16PtrFromString(text)
	r := rc
	_, _, _ = procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags|dtNoPrefix|dtEndEllipsis)
	_, _, _ = procSelectObject.Call(hdc, old)
}

func (d *infoDialogState) paint() {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&ps)))

	w, h := d.clientW, d.clientH
	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBmp.Call(hdc, uintptr(uint32(w)), uintptr(uint32(h)))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	pad := d.s(16)
	card := RectI{Left: pad, Top: pad, Right: w - pad, Bottom: d.btnClose.Top - d.s(12)}

	var g uintptr
	if st, _, _ := procGdipCreateFromHDC.Call(memDC, uintptr(unsafe.Pointer(&g))); st == 0 && g != 0 {
		_, _, _ = procGdipSetSmoothingMode.Call(g, gpSmoothingAntiAlias)
		_, _, _ = procGdipSetPixelOffsetMode.Call(g, gpPixelOffsetHalf)
		_, _, _ = procGdipGraphicsClear.Call(g, colDlgBgARGB)
		gpDrawRoundedRectBorder(g, colDlgCardARGB, colDlgCardBorderARGB, card.Left, card.Top, card.Right-card.Left, card.Bottom-card.Top, d.s(8))
		fill := uint32(colDlgBtnARGB)
		if d.hoverClose {
			fill = colDlgBtnHover
		}
		gpDrawRoundedRectBorder(g, fill, colDlgBtnBorder, d.btnClose.Left, d.btnClose.Top, d.btnClose.Right-d.btnClose.Left, d.btnClose.Bottom-d.btnClose.Top, d.s(6))
		_, _, _ = procGdipDeleteGraphics.Call(g)
	}

	_, _, _ = procSetBkMode.Call(memDC, transparentBk)
	d.drawText(memDC, d.fontTitle, colDlgTextRGB, "Thông tin & đường dẫn", RectI{Left: card.Left + d.s(14), Top: card.Top + d.s(10), Right: card.Right - d.s(14), Bottom: card.Top + d.s(30)}, dtLeft|dtVCenter|dtSingleLine)
	y := card.Top + d.s(38)
	rowH := d.s(24)
	labelW := d.s(132)
	for _, r := range d.rows {
		d.drawText(memDC, d.fontSmall, colDlgMutedRGB, r[0], RectI{Left: card.Left + d.s(14), Top: y, Right: card.Left + d.s(14) + labelW, Bottom: y + rowH}, dtLeft|dtVCenter|dtSingleLine)
		d.drawText(memDC, d.fontRegular, colDlgTextRGB, r[1], RectI{Left: card.Left + d.s(18) + labelW, Top: y, Right: card.Right - d.s(14), Bottom: y + rowH}, dtLeft|dtVCenter|dtSingleLine)
		y += rowH
	}
	d.drawText(memDC, d.fontRegular, colDlgTextRGB, "Đóng", d.btnClose, 1|dtVCenter|dtSingleLine)

	_, _, _ = procBitBlt.Call(hdc, 0, 0, uintptr(uint32(w)), uintptr(uint32(h)), memDC, 0, 0, 0x00CC0020)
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
		h := ptInRect(d.btnClose, mx, my)
		if h != d.hoverClose {
			d.hoverClose = h
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmMouseLeave:
		d.tracking = false
		if d.hoverClose {
			d.hoverClose = false
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmLButtonUp:
		mx := int32(int16(lParam & 0xFFFF))
		my := int32(int16((lParam >> 16) & 0xFFFF))
		if ptInRect(d.btnClose, mx, my) {
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0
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
			for _, f := range []*uintptr{&d.fontTitle, &d.fontRegular, &d.fontSmall} {
				if *f != 0 {
					_, _, _ = procDeleteObject.Call(*f)
					*f = 0
				}
			}
			activeInfoDlg = nil
		}
		infoDlgMu.Unlock()
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// ShowInfoDialog opens a compact dark info popup instead of a white MessageBox.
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
	dpi := getDpiForWindow(owner)
	fontName := resolveUIFontName()
	rows := [][2]string{
		{"Thư mục bot:", rootDir},
		{"Cấu hình:", shared.ConfigPath(rootDir)},
		{"Cơ sở dữ liệu:", filepath.Join(rootDir, "data", "rewards.db")},
		{"Log tray:", filepath.Join(rootDir, "logs", "tray.log")},
		{"Log hôm nay:", filepath.Join(rootDir, "logs", fmt.Sprintf("supervisor_%s.log", time.Now().Format("2006-01-02")))},
		{"Task Scheduler:", taskSchedName},
		{"PID / SessionId:", fmt.Sprintf("%d / %d", os.Getpid(), getCurrentSessionID())},
	}

	d := &infoDialogState{
		dpi:         dpi,
		fontTitle:   createClearTypeFont(fontName, scalePx(14, dpi), fwSemiBold),
		fontRegular: createClearTypeFont(fontName, scalePx(12, dpi), fwNormal),
		fontSmall:   createClearTypeFont(fontName, scalePx(12, dpi), fwNormal),
		rows:        rows,
	}
	d.clientW = d.s(540)
	d.clientH = d.s(290)
	d.btnClose = RectI{Left: d.clientW - d.s(16) - d.s(86), Top: d.clientH - d.s(14) - d.s(30), Right: d.clientW - d.s(16), Bottom: d.clientH - d.s(14)}

	infoDlgMu.Lock()
	activeInfoDlg = d
	infoDlgMu.Unlock()

	classPtr, _ := windows.UTF16PtrFromString(infoDialogClassName)
	titlePtr, _ := windows.UTF16PtrFromString("Thông tin & đường dẫn — MS Rewards Bot")
	hInst, _, _ := procGetModuleHandleW.Call(0)
	wa := getMonitorWorkAreaForWindow(owner)
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlapped|wsCaption|wsSysMenu,
		uintptr(uint32(wa.Left+100)), uintptr(uint32(wa.Top+100)),
		uintptr(uint32(d.clientW+d.s(16))), uintptr(uint32(d.clientH+d.s(39))),
		uintptr(owner), 0, hInst, 0,
	)
	if hwnd == 0 {
		infoDlgMu.Lock()
		activeInfoDlg = nil
		infoDlgMu.Unlock()
		return
	}
	d.hwnd = windows.Handle(hwnd)
	applyDarkWindowChrome(d.hwnd, true)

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
}
