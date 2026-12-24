//go:build windows

package main

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	darkPopupClassName = "MSRewardsDarkPopupClass"

	csDropShadow   = 0x00020000
	wsPopup        = 0x80000000
	wsExTopMost    = 0x00000008
	wsExToolWindow = 0x00000080
	wsExNoActivate = 0x08000000

	wmPaint        = 0x000F
	wmEraseBkgnd   = 0x0014
	wmActivate     = 0x0006
	wmMouseMove    = 0x0200
	wmLButtonDown  = 0x0201
	wmLButtonUp    = 0x0202
	wmMouseLeave   = 0x02A3
	wmKeyDown      = 0x0100
	waInactive     = 0

	vkReturn = 0x0D
	vkEscape = 0x1B
	vkLeft   = 0x25
	vkUp     = 0x26
	vkRight  = 0x27
	vkDown   = 0x28

	timerOpenSubmenu  = 101
	timerCloseSubmenu = 102
	submenuOpenDelay  = 120
	submenuCloseDelay = 150

	dtLeft        = 0x00000000
	dtRight       = 0x00000002
	dtVCenter     = 0x00000004
	dtSingleLine  = 0x00000020
	dtNoPrefix    = 0x00000800
	dtEndEllipsis = 0x00008000
	transparentBk = 1

	tmeLeave = 0x00000002

	// Windows 11 Dark Mode palette
	colMenuBgARGB       = 0xFF2B2B2B
	colMenuBorderARGB   = 0xFF454545
	colMenuHoverARGB    = 0xFF3A3A3A
	colMenuDangerARGB   = 0xFF4A2B2B
	colMenuSepARGB      = 0xFF3E3E3E
	colMenuTextRGB      = 0xF3F3F3
	colMenuHintRGB      = 0x9A9A9A
	colMenuDisabledRGB  = 0x6E6E6E
	colMenuTextARGB     = 0xFFF3F3F3
	colMenuHintARGB     = 0xFF9A9A9A
	colMenuDisabledARGB = 0xFF6E6E6E
)

var (
	procBeginPaint           = modUser32UI.NewProc("BeginPaint")
	procEndPaint             = modUser32UI.NewProc("EndPaint")
	procInvalidateRect       = modUser32UI.NewProc("InvalidateRect")
	procGetClientRect        = modUser32UI.NewProc("GetClientRect")
	procGetWindowRect        = modUser32UI.NewProc("GetWindowRect")
	procDrawTextW            = modUser32UI.NewProc("DrawTextW")
	procTrackMouseEvent      = modUser32UI.NewProc("TrackMouseEvent")
	procLoadCursorW          = modUser32UI.NewProc("LoadCursorW")
	procCreateCompatibleDC   = modGdi32UI.NewProc("CreateCompatibleDC")
	procCreateCompatibleBmp  = modGdi32UI.NewProc("CreateCompatibleBitmap")
	procDeleteDC             = modGdi32UI.NewProc("DeleteDC")
	procSelectObject         = modGdi32UI.NewProc("SelectObject")
	procBitBlt               = modGdi32UI.NewProc("BitBlt")
	procSetBkMode            = modGdi32UI.NewProc("SetBkMode")
	procSetTextColor         = modGdi32UI.NewProc("SetTextColor")
)

type paintStruct struct {
	hdc         uintptr
	fErase      int32
	rcPaint     RectI
	fRestore    int32
	fIncUpdate  int32
	rgbReserved [32]byte
}

type trackMouseEventStruct struct {
	cbSize      uint32
	dwFlags     uint32
	hwndTrack   uintptr
	dwHoverTime uint32
}

type popupLevel struct {
	hwnd         windows.Handle
	items        []DarkMenuItem
	itemRects    []RectI
	rect         RectI // screen rect
	width        int32
	height       int32
	hoverIdx     int
	openSubIdx   int
	pendingSub   int
	tracking     bool
	dpi          uint32
	padTop       int32
	checkColW    int32
	chevronColW  int32
}

type popupSession struct {
	levels      []*popupLevel
	fontName    string
	fontRegular uintptr
	fontBold    uintptr
	fontSmall   uintptr
	dpi         uint32
	closing     bool
	owner       windows.Handle
	onClose     func()
}

var (
	popupMu        sync.Mutex
	activePopup    *popupSession
	popupClassOnce sync.Once
	popupWndProcCB = syscall.NewCallback(darkPopupWndProc)
)

func ensureDarkPopupClass() {
	popupClassOnce.Do(func() {
		classPtr, _ := windows.UTF16PtrFromString(darkPopupClassName)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		hCursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			style:         csDropShadow,
			lpfnWndProc:   popupWndProcCB,
			hInstance:     hInst,
			hCursor:       hCursor,
			lpszClassName: classPtr,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func (s *popupSession) findLevel(hwnd windows.Handle) (int, *popupLevel) {
	for i, lvl := range s.levels {
		if lvl.hwnd == hwnd {
			return i, lvl
		}
	}
	return -1, nil
}

func (s *popupSession) isOwnWindow(hwnd windows.Handle) bool {
	if hwnd == 0 {
		return false
	}
	idx, _ := s.findLevel(hwnd)
	return idx >= 0
}

func measureTextWidth(hdc uintptr, font uintptr, text string) int32 {
	if text == "" {
		return 0
	}
	old := uintptr(0)
	if font != 0 {
		old, _, _ = procSelectObject.Call(hdc, font)
	}
	var rc RectI
	ptr, _ := windows.UTF16PtrFromString(text)
	// DT_CALCRECT = 0x400
	_, _, _ = procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), 0x400|dtSingleLine|dtNoPrefix)
	if old != 0 {
		_, _, _ = procSelectObject.Call(hdc, old)
	}
	return rc.Right - rc.Left
}

func (s *popupSession) layoutLevel(items []DarkMenuItem, dpi uint32) (*popupLevel, int32, int32) {
	padTop := scalePx(5, dpi)
	padBot := scalePx(5, dpi)
	checkColW := scalePx(26, dpi)
	chevronColW := scalePx(22, dpi)
	rightPad := scalePx(12, dpi)
	minHintGap := scalePx(22, dpi)
	rowH := scalePx(30, dpi)
	headerH := scalePx(48, dpi)
	sepH := scalePx(9, dpi)

	memDC, _, _ := procCreateCompatibleDC.Call(0)
	defer procDeleteDC.Call(memDC)

	hasAnySubmenu := false
	maxContentW := scalePx(200, dpi)

	for _, it := range items {
		if it.Separator {
			continue
		}
		if it.Header {
			w1 := scalePx(14, dpi) + scalePx(16, dpi) + measureTextWidth(memDC, s.fontBold, it.Label) + scalePx(16, dpi)
			w2 := scalePx(14, dpi) + measureTextWidth(memDC, s.fontSmall, it.Subtitle) + scalePx(16, dpi)
			if w1 > maxContentW {
				maxContentW = w1
			}
			if w2 > maxContentW {
				maxContentW = w2
			}
			continue
		}
		lw := measureTextWidth(memDC, s.fontRegular, it.Label)
		hw := int32(0)
		if it.Hint != "" {
			hw = minHintGap + measureTextWidth(memDC, s.fontSmall, it.Hint)
		}
		total := checkColW + lw + hw + rightPad
		if len(it.Submenu) > 0 {
			hasAnySubmenu = true
			total += chevronColW
		}
		if total > maxContentW {
			maxContentW = total
		}
	}

	if !hasAnySubmenu {
		chevronColW = scalePx(8, dpi)
	}
	maxCap := scalePx(380, dpi)
	if maxContentW > maxCap {
		maxContentW = maxCap
	}
	minCap := scalePx(230, dpi)
	if maxContentW < minCap {
		maxContentW = minCap
	}

	rects := make([]RectI, len(items))
	y := padTop
	for i, it := range items {
		var h int32
		switch {
		case it.Separator:
			h = sepH
		case it.Header:
			h = headerH
		default:
			h = rowH
		}
		rects[i] = RectI{Left: 0, Top: y, Right: maxContentW, Bottom: y + h}
		y += h
	}
	totalH := y + padBot

	return &popupLevel{
		items:       items,
		itemRects:   rects,
		width:       maxContentW,
		height:      totalH,
		hoverIdx:    -1,
		openSubIdx:  -1,
		pendingSub:  -1,
		dpi:         dpi,
		padTop:      padTop,
		checkColW:   checkColW,
		chevronColW: chevronColW,
	}, maxContentW, totalH
}

func (s *popupSession) createLevelWindow(lvl *popupLevel, x, y int32, isSub bool) bool {
	classPtr, _ := windows.UTF16PtrFromString(darkPopupClassName)
	hInst, _, _ := procGetModuleHandleW.Call(0)
	exStyle := uintptr(wsExTopMost | wsExToolWindow)
	if isSub {
		exStyle |= wsExNoActivate
	}
	hwnd, _, _ := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(classPtr)),
		0,
		wsPopup,
		uintptr(uint32(x)),
		uintptr(uint32(y)),
		uintptr(uint32(lvl.width)),
		uintptr(uint32(lvl.height)),
		uintptr(s.owner),
		0, hInst, 0,
	)
	if hwnd == 0 {
		return false
	}
	lvl.hwnd = windows.Handle(hwnd)
	lvl.rect = RectI{Left: x, Top: y, Right: x + lvl.width, Bottom: y + lvl.height}
	applyDarkWindowChrome(lvl.hwnd, false)
	// SW_SHOWNA (8) for submenus so root retains keyboard focus; SW_SHOW (5) for root.
	showCmd := uintptr(5)
	if isSub {
		showCmd = 8
	}
	_, _, _ = procShowWindow.Call(hwnd, showCmd)
	if !isSub {
		_, _, _ = procSetForegroundWindow.Call(hwnd)
	}
	return true
}

func (s *popupSession) closeLevelsFrom(fromIdx int) {
	if fromIdx < 0 {
		fromIdx = 0
	}
	for i := len(s.levels) - 1; i >= fromIdx; i-- {
		lvl := s.levels[i]
		_, _, _ = procKillTimer.Call(uintptr(lvl.hwnd), timerOpenSubmenu)
		_, _, _ = procKillTimer.Call(uintptr(lvl.hwnd), timerCloseSubmenu)
		if lvl.hwnd != 0 {
			_, _, _ = procDestroyWindow.Call(uintptr(lvl.hwnd))
			lvl.hwnd = 0
		}
	}
	if fromIdx < len(s.levels) {
		s.levels = s.levels[:fromIdx]
	}
	if fromIdx > 0 && fromIdx-1 < len(s.levels) {
		parent := s.levels[fromIdx-1]
		parent.openSubIdx = -1
		_, _, _ = procInvalidateRect.Call(uintptr(parent.hwnd), 0, 0)
	}
}

func (s *popupSession) closeAll() {
	if s.closing {
		return
	}
	s.closing = true
	s.closeLevelsFrom(0)
	if s.fontRegular != 0 {
		_, _, _ = procDeleteObject.Call(s.fontRegular)
		s.fontRegular = 0
	}
	if s.fontBold != 0 {
		_, _, _ = procDeleteObject.Call(s.fontBold)
		s.fontBold = 0
	}
	if s.fontSmall != 0 {
		_, _, _ = procDeleteObject.Call(s.fontSmall)
		s.fontSmall = 0
	}
	popupMu.Lock()
	if activePopup == s {
		activePopup = nil
	}
	popupMu.Unlock()
	if s.onClose != nil {
		s.onClose()
	}
}

func (s *popupSession) openSubmenu(parentIdx int, itemIdx int, focusFirst bool) {
	if parentIdx < 0 || parentIdx >= len(s.levels) {
		return
	}
	parent := s.levels[parentIdx]
	if itemIdx < 0 || itemIdx >= len(parent.items) {
		return
	}
	it := parent.items[itemIdx]
	if len(it.Submenu) == 0 || it.Disabled {
		return
	}
	if parent.openSubIdx == itemIdx && len(s.levels) > parentIdx+1 {
		return
	}

	s.closeLevelsFrom(parentIdx + 1)

	lvl, subW, subH := s.layoutLevel(it.Submenu, s.dpi)
	ir := parent.itemRects[itemIdx]
	screenItem := RectI{
		Left:   parent.rect.Left + ir.Left,
		Top:    parent.rect.Top + ir.Top,
		Right:  parent.rect.Left + ir.Right,
		Bottom: parent.rect.Top + ir.Bottom,
	}
	workArea := getMonitorWorkAreaForPoint(parent.rect.Left, parent.rect.Top)
	gap := scalePx(3, s.dpi)
	x, y := ComputeSubmenuPos(parent.rect, screenItem, subW, subH, lvl.padTop, gap, workArea)

	if !s.createLevelWindow(lvl, x, y, true) {
		return
	}
	if focusFirst {
		for i, sub := range lvl.items {
			if !sub.Separator && !sub.Header && !sub.Disabled {
				lvl.hoverIdx = i
				break
			}
		}
	}
	parent.openSubIdx = itemIdx
	s.levels = append(s.levels, lvl)
	_, _, _ = procInvalidateRect.Call(uintptr(parent.hwnd), 0, 0)
	_, _, _ = procInvalidateRect.Call(uintptr(lvl.hwnd), 0, 0)
}

func (s *popupSession) paintLevel(lvl *popupLevel) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(uintptr(lvl.hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(lvl.hwnd), uintptr(unsafe.Pointer(&ps)))

	w, h := lvl.width, lvl.height
	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBmp.Call(hdc, uintptr(uint32(w)), uintptr(uint32(h)))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	// Stage 1: GDI+ antialiased background, hover pills, separators, dots, checkmarks, chevrons
	var g uintptr
	if st, _, _ := procGdipCreateFromHDC.Call(memDC, uintptr(unsafe.Pointer(&g))); st == 0 && g != 0 {
		_, _, _ = procGdipSetSmoothingMode.Call(g, gpSmoothingAntiAlias)
		_, _, _ = procGdipSetPixelOffsetMode.Call(g, gpPixelOffsetHalf)
		_, _, _ = procGdipGraphicsClear.Call(g, colMenuBgARGB)
		// Subtle inner border aligned with DWM border
		gpDrawRoundedRectBorder(g, colMenuBgARGB, colMenuBorderARGB, 0, 0, w, h, scalePx(8, lvl.dpi))

		pillInset := scalePx(4, lvl.dpi)
		pillRadius := scalePx(5, lvl.dpi)
		sepInset := scalePx(10, lvl.dpi)

		for i, it := range lvl.items {
			rc := lvl.itemRects[i]
			if it.Separator {
				midY := (rc.Top + rc.Bottom) / 2
				gpFillRect(g, colMenuSepARGB, sepInset, midY, w-sepInset*2, 1)
				continue
			}
			if it.Header {
				if it.DotARGB != 0 {
					dotR := scalePx(4, lvl.dpi)
					gpFillCircle(g, it.DotARGB, scalePx(16, lvl.dpi), rc.Top+scalePx(16, lvl.dpi), dotR)
				}
				continue
			}
			if !it.Disabled && (i == lvl.hoverIdx || i == lvl.openSubIdx) {
				hoverCol := uint32(colMenuHoverARGB)
				if it.Danger {
					hoverCol = colMenuDangerARGB
				}
				gpFillRoundedRect(g, hoverCol, pillInset, rc.Top+1, w-pillInset*2, rc.Bottom-rc.Top-2, pillRadius)
			}
			if it.Checked {
				chkCol := uint32(colMenuTextARGB)
				if it.Disabled {
					chkCol = colMenuDisabledARGB
				}
				chkSz := scalePx(12, lvl.dpi)
				chkX := (lvl.checkColW - chkSz) / 2 + scalePx(2, lvl.dpi)
				chkY := rc.Top + (rc.Bottom-rc.Top-chkSz)/2
				drawCheckmarkVector(g, chkCol, chkX, chkY, chkSz, float64(scalePx(16, lvl.dpi))/10.0)
			}
			if len(it.Submenu) > 0 {
				chevCol := uint32(colMenuHintARGB)
				if it.Disabled {
					chevCol = colMenuDisabledARGB
				}
				chevSz := scalePx(11, lvl.dpi)
				chevX := w - lvl.chevronColW + scalePx(4, lvl.dpi)
				chevY := rc.Top + (rc.Bottom-rc.Top-chevSz)/2
				drawChevronRightVector(g, chevCol, chevX, chevY, chevSz, float64(scalePx(14, lvl.dpi))/10.0)
			}
		}
		_, _, _ = procGdipDeleteGraphics.Call(g)
	}

	// Stage 2: Native ClearType GDI text (razor-sharp Vietnamese diacritics)
	_, _, _ = procSetBkMode.Call(memDC, transparentBk)
	for i, it := range lvl.items {
		if it.Separator {
			continue
		}
		rc := lvl.itemRects[i]
		if it.Header {
			titleX := scalePx(14, lvl.dpi)
			if it.DotARGB != 0 {
				titleX = scalePx(27, lvl.dpi)
			}
			r1 := RectI{Left: titleX, Top: rc.Top + scalePx(6, lvl.dpi), Right: w - scalePx(12, lvl.dpi), Bottom: rc.Top + scalePx(26, lvl.dpi)}
			oldF, _, _ := procSelectObject.Call(memDC, s.fontBold)
			_, _, _ = procSetTextColor.Call(memDC, rgbToColorRef(colMenuTextRGB))
			p1, _ := windows.UTF16PtrFromString(it.Label)
			_, _, _ = procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(p1)), ^uintptr(0), uintptr(unsafe.Pointer(&r1)), dtLeft|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
			_, _, _ = procSelectObject.Call(memDC, oldF)

			if it.Subtitle != "" {
				r2 := RectI{Left: scalePx(14, lvl.dpi), Top: rc.Top + scalePx(25, lvl.dpi), Right: w - scalePx(12, lvl.dpi), Bottom: rc.Bottom - scalePx(4, lvl.dpi)}
				oldF2, _, _ := procSelectObject.Call(memDC, s.fontSmall)
				_, _, _ = procSetTextColor.Call(memDC, rgbToColorRef(colMenuHintRGB))
				p2, _ := windows.UTF16PtrFromString(it.Subtitle)
				_, _, _ = procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(p2)), ^uintptr(0), uintptr(unsafe.Pointer(&r2)), dtLeft|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
				_, _, _ = procSelectObject.Call(memDC, oldF2)
			}
			continue
		}

		labelCol := uint32(colMenuTextRGB)
		hintCol := uint32(colMenuHintRGB)
		if it.Disabled {
			labelCol = colMenuDisabledRGB
			hintCol = colMenuDisabledRGB
		}

		rightLimit := w - lvl.chevronColW - scalePx(6, lvl.dpi)
		if it.Hint != "" {
			hintW := measureTextWidth(memDC, s.fontSmall, it.Hint) + scalePx(6, lvl.dpi)
			hintRect := RectI{Left: rightLimit - hintW, Top: rc.Top, Right: rightLimit, Bottom: rc.Bottom}
			oldFH, _, _ := procSelectObject.Call(memDC, s.fontSmall)
			_, _, _ = procSetTextColor.Call(memDC, rgbToColorRef(hintCol))
			ph, _ := windows.UTF16PtrFromString(it.Hint)
			_, _, _ = procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(ph)), ^uintptr(0), uintptr(unsafe.Pointer(&hintRect)), dtRight|dtVCenter|dtSingleLine|dtNoPrefix)
			_, _, _ = procSelectObject.Call(memDC, oldFH)
			rightLimit -= hintW + scalePx(10, lvl.dpi)
		}

		lblRect := RectI{Left: lvl.checkColW + scalePx(2, lvl.dpi), Top: rc.Top, Right: rightLimit, Bottom: rc.Bottom}
		oldFL, _, _ := procSelectObject.Call(memDC, s.fontRegular)
		_, _, _ = procSetTextColor.Call(memDC, rgbToColorRef(labelCol))
		pl, _ := windows.UTF16PtrFromString(it.Label)
		_, _, _ = procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(pl)), ^uintptr(0), uintptr(unsafe.Pointer(&lblRect)), dtLeft|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
		_, _, _ = procSelectObject.Call(memDC, oldFL)
	}

	// SRCCOPY = 0x00CC0020
	_, _, _ = procBitBlt.Call(hdc, 0, 0, uintptr(uint32(w)), uintptr(uint32(h)), memDC, 0, 0, 0x00CC0020)
}

func hitTestLevel(lvl *popupLevel, my int32) int {
	for i, rc := range lvl.itemRects {
		if my >= rc.Top && my < rc.Bottom {
			return i
		}
	}
	return -1
}

func darkPopupWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	popupMu.Lock()
	sess := activePopup
	popupMu.Unlock()
	if sess == nil || sess.closing {
		ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return ret
	}

	lvlIdx, lvl := sess.findLevel(windows.Handle(hwnd))
	if lvl == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		sess.paintLevel(lvl)
		return 0
	case wmMouseMove:
		if !lvl.tracking {
			tme := trackMouseEventStruct{
				cbSize:    uint32(unsafe.Sizeof(trackMouseEventStruct{})),
				dwFlags:   tmeLeave,
				hwndTrack: hwnd,
			}
			_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			lvl.tracking = true
		}
		// Cancel any pending close timer on ancestor levels while cursor is inside this submenu.
		for i := 0; i < lvlIdx; i++ {
			_, _, _ = procKillTimer.Call(uintptr(sess.levels[i].hwnd), timerCloseSubmenu)
		}

		my := int32(int16((lParam >> 16) & 0xFFFF))
		idx := hitTestLevel(lvl, my)
		if idx != lvl.hoverIdx {
			lvl.hoverIdx = idx
			_, _, _ = procKillTimer.Call(hwnd, timerOpenSubmenu)
			if idx >= 0 && !lvl.items[idx].Separator && !lvl.items[idx].Header && !lvl.items[idx].Disabled {
				if len(lvl.items[idx].Submenu) > 0 {
					if lvl.openSubIdx != idx {
						lvl.pendingSub = idx
						_, _, _ = procSetTimer.Call(hwnd, timerOpenSubmenu, submenuOpenDelay, 0)
					}
					if lvl.openSubIdx == idx {
						_, _, _ = procKillTimer.Call(hwnd, timerCloseSubmenu)
					}
				} else if lvl.openSubIdx >= 0 {
					_, _, _ = procSetTimer.Call(hwnd, timerCloseSubmenu, submenuCloseDelay, 0)
				}
			} else if lvl.openSubIdx >= 0 {
				_, _, _ = procSetTimer.Call(hwnd, timerCloseSubmenu, submenuCloseDelay, 0)
			}
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmMouseLeave:
		lvl.tracking = false
		_, _, _ = procKillTimer.Call(hwnd, timerOpenSubmenu)
		if lvl.hoverIdx != -1 {
			lvl.hoverIdx = -1
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmTimer:
		if wParam == timerOpenSubmenu {
			_, _, _ = procKillTimer.Call(hwnd, timerOpenSubmenu)
			target := lvl.pendingSub
			lvl.pendingSub = -1
			if target >= 0 && target == lvl.hoverIdx {
				sess.openSubmenu(lvlIdx, target, false)
			}
			return 0
		}
		if wParam == timerCloseSubmenu {
			_, _, _ = procKillTimer.Call(hwnd, timerCloseSubmenu)
			if lvl.hoverIdx != lvl.openSubIdx {
				sess.closeLevelsFrom(lvlIdx + 1)
			}
			return 0
		}
	case wmLButtonDown:
		return 0
	case wmLButtonUp:
		my := int32(int16((lParam >> 16) & 0xFFFF))
		idx := hitTestLevel(lvl, my)
		if idx < 0 || idx >= len(lvl.items) {
			return 0
		}
		it := lvl.items[idx]
		if it.Separator || it.Header || it.Disabled {
			return 0
		}
		if len(it.Submenu) > 0 {
			sess.openSubmenu(lvlIdx, idx, false)
			return 0
		}
		cb := it.OnClick
		sess.closeAll()
		if cb != nil {
			cb()
		}
		return 0
	case wmKeyDown:
		// Always operate on the deepest open submenu level.
		deepIdx := len(sess.levels) - 1
		deep := sess.levels[deepIdx]
		switch wParam {
		case vkEscape:
			if deepIdx > 0 {
				sess.closeLevelsFrom(deepIdx)
			} else {
				sess.closeAll()
			}
		case vkLeft:
			if deepIdx > 0 {
				sess.closeLevelsFrom(deepIdx)
			}
		case vkDown:
			movePopupSelection(deep, 1)
		case vkUp:
			movePopupSelection(deep, -1)
		case vkRight:
			if deep.hoverIdx >= 0 && deep.hoverIdx < len(deep.items) {
				it := deep.items[deep.hoverIdx]
				if len(it.Submenu) > 0 && !it.Disabled {
					sess.openSubmenu(deepIdx, deep.hoverIdx, true)
				}
			}
		case vkReturn:
			if deep.hoverIdx >= 0 && deep.hoverIdx < len(deep.items) {
				it := deep.items[deep.hoverIdx]
				if it.Separator || it.Header || it.Disabled {
					return 0
				}
				if len(it.Submenu) > 0 {
					sess.openSubmenu(deepIdx, deep.hoverIdx, true)
					return 0
				}
				cb := it.OnClick
				sess.closeAll()
				if cb != nil {
					cb()
				}
			}
		}
		return 0
	case wmActivate:
		if (wParam & 0xFFFF) == waInactive {
			other := windows.Handle(lParam)
			if !sess.isOwnWindow(other) {
				sess.closeAll()
			}
		}
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func movePopupSelection(lvl *popupLevel, dir int) {
	n := len(lvl.items)
	if n == 0 {
		return
	}
	cur := lvl.hoverIdx
	for step := 0; step < n; step++ {
		if cur < 0 {
			if dir > 0 {
				cur = 0
			} else {
				cur = n - 1
			}
		} else {
			cur = (cur + dir + n) % n
		}
		it := lvl.items[cur]
		if !it.Separator && !it.Header && !it.Disabled {
			lvl.hoverIdx = cur
			_, _, _ = procInvalidateRect.Call(uintptr(lvl.hwnd), 0, 0)
			return
		}
	}
}

// CloseActiveDarkPopup closes any currently visible dark popup menu stack.
func CloseActiveDarkPopup() {
	popupMu.Lock()
	sess := activePopup
	popupMu.Unlock()
	if sess != nil {
		sess.closeAll()
	}
}

// ShowDarkPopupMenu opens a Windows 11 Dark Mode rounded popup menu at screen coordinates (cx, cy).
func ShowDarkPopupMenu(owner windows.Handle, cx, cy int32, items []DarkMenuItem) {
	defer logPanicRecover("ShowDarkPopupMenu")
	CloseActiveDarkPopup()
	ensureDarkPopupClass()

	dpi := getDpiForPoint(cx, cy)
	fontName := resolveUIFontName()
	sess := &popupSession{
		owner:       owner,
		dpi:         dpi,
		fontName:    fontName,
		fontRegular: createClearTypeFont(fontName, scalePx(13, dpi), fwNormal),
		fontBold:    createClearTypeFont(fontName, scalePx(13, dpi), fwSemiBold),
		fontSmall:   createClearTypeFont(fontName, scalePx(12, dpi), fwNormal),
	}

	popupMu.Lock()
	activePopup = sess
	popupMu.Unlock()

	rootLvl, w, h := sess.layoutLevel(items, dpi)
	workArea := getMonitorWorkAreaForPoint(cx, cy)
	x, y := ComputeRootMenuPos(cx, cy, w, h, workArea)

	if !sess.createLevelWindow(rootLvl, x, y, false) {
		logTrayf("Failed to create dark popup menu window")
		sess.closeAll()
		return
	}
	sess.levels = []*popupLevel{rootLvl}
	logTrayf("Opened dark popup menu (dpi=%d, font=%s, pos=%d,%d, size=%dx%d)", dpi, fontName, x, y, w, h)
}

func formatActiveHoursHint(cfg interface{ GetActiveHours() (bool, string, string) }) string {
	en, s, e := cfg.GetActiveHours()
	if !en {
		return "24/7"
	}
	return fmt.Sprintf("%s–%s", s, e)
}
