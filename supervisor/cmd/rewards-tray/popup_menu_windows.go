//go:build windows

package main

import (
	"fmt"
	"math"
	"sync"
	"syscall"
	"time"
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

	wmPaint         = 0x000F
	wmEraseBkgnd    = 0x0014
	wmActivate      = 0x0006
	wmMouseActivate = 0x0021
	wmMouseMove     = 0x0200
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmMouseLeave    = 0x02A3
	wmKeyDown       = 0x0100
	waInactive      = 0
	maNoActivate    = 3

	swpNoSize     = 0x0001
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	diNormal      = 0x0003

	vkLButton = 0x01
	vkRButton = 0x02
	vkReturn  = 0x0D
	vkEscape  = 0x1B
	vkLeft    = 0x25
	vkUp      = 0x26
	vkRight   = 0x27
	vkDown    = 0x28

	timerOpenSubmenu  = 101
	timerCloseSubmenu = 102
	timerAnimID       = 103
	glassAnimTickMs   = 8 // ~120fps when paired with active timeBeginPeriod(1)

	dtLeft        = 0x00000000
	dtCenter      = 0x00000001
	dtRight       = 0x00000002
	dtVCenter     = 0x00000004
	dtSingleLine  = 0x00000020
	dtNoPrefix    = 0x00000800
	dtEndEllipsis = 0x00008000
	transparentBk = 1

	tmeLeave = 0x00000002

	// Subtle fallback ARGB dot constant kept for compatibility
	colMenuTextRGB = 0xF5F7FA
)

var (
	procBeginPaint          = modUser32UI.NewProc("BeginPaint")
	procEndPaint            = modUser32UI.NewProc("EndPaint")
	procInvalidateRect      = modUser32UI.NewProc("InvalidateRect")
	procGetClientRect       = modUser32UI.NewProc("GetClientRect")
	procGetWindowRect       = modUser32UI.NewProc("GetWindowRect")
	procSetWindowPos        = modUser32UI.NewProc("SetWindowPos")
	procGetForegroundWindow = modUser32UI.NewProc("GetForegroundWindow")
	procGetAsyncKeyState    = modUser32UI.NewProc("GetAsyncKeyState")
	procDrawIconEx          = modUser32UI.NewProc("DrawIconEx")
	procDrawTextW           = modUser32UI.NewProc("DrawTextW")
	procTrackMouseEvent     = modUser32UI.NewProc("TrackMouseEvent")
	procLoadCursorW         = modUser32UI.NewProc("LoadCursorW")
	procCreateCompatibleDC  = modGdi32UI.NewProc("CreateCompatibleDC")
	procCreateCompatibleBmp = modGdi32UI.NewProc("CreateCompatibleBitmap")
	procDeleteDC            = modGdi32UI.NewProc("DeleteDC")
	procSelectObject        = modGdi32UI.NewProc("SelectObject")
	procBitBlt              = modGdi32UI.NewProc("BitBlt")
	procSetBkMode           = modGdi32UI.NewProc("SetBkMode")
	procSetTextColor        = modGdi32UI.NewProc("SetTextColor")
	procRedrawWindow        = modUser32UI.NewProc("RedrawWindow")
	modWinmm                = windows.NewLazySystemDLL("winmm.dll")
	procTimeBeginPeriod     = modWinmm.NewProc("timeBeginPeriod")
	procTimeEndPeriod       = modWinmm.NewProc("timeEndPeriod")

	timerResMu    sync.Mutex
	timerResCount int
)

const (
	rdwInvalidate = 0x0001
	rdwUpdateNow  = 0x0100
)

func acquireHiResTimer() {
	timerResMu.Lock()
	if timerResCount == 0 {
		_, _, _ = procTimeBeginPeriod.Call(1)
	}
	timerResCount++
	timerResMu.Unlock()
}

func releaseHiResTimer() {
	timerResMu.Lock()
	if timerResCount > 0 {
		timerResCount--
		if timerResCount == 0 {
			_, _, _ = procTimeEndPeriod.Call(1)
		}
	}
	timerResMu.Unlock()
}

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
	itemRects    []RectI // single source of truth for draw, hitTest, hover pill, submenu anchor
	rect         RectI   // current physical screen rect
	targetX      int32   // final X after submenu reveal slide
	width        int32
	height       int32
	hoverIdx     int
	openSubIdx   int
	openSubLabel string
	pendingSub   int
	tracking     bool
	dpi          uint32
	padTop       int32
	checkColW    int32
	chevronColW  int32
	surf             *bgraSurface
	bgCache          *bgraSurface
	anim             GlassAnimState
	lastAnimTick     time.Time
	animRunning      bool
	hiResTimerHeld   bool
	closeTimerActive bool
	closeTimerIsSafe bool
	lastScreenPt     PointI
	hasLastMouse     bool
	backdropMode     string
}

// DarkPopupOptions configures a dark Acrylic popup menu session.
type DarkPopupOptions struct {
	TriggerMsg   string
	RebuildItems func() []DarkMenuItem
	ResolveIcon  func(state string) windows.Handle
	IconRect     *RectI
	FromTray     bool
}

type popupSession struct {
	levels             []*popupLevel
	fontDisplay        string
	fontBody           string
	fontSmall          string
	textCache          *textMaskCache
	dpi                uint32
	closing            bool
	refreshing         bool
	anchorX            int32
	anchorY            int32
	originBottom       int32
	anchorAboveTaskbar bool
	owner              windows.Handle
	rebuildItems       func() []DarkMenuItem
	resolveIcon        func(state string) windows.Handle
	onClose            func()
}

type popupTriggerAction int

const (
	popupActionOpen popupTriggerAction = iota
	popupActionIgnore
	popupActionCloseOnly
)

const popupDebounceWindow = 180 * time.Millisecond

var (
	popupMu           sync.Mutex
	activePopup       *popupSession
	lastMenuOpenTime  time.Time
	lastMenuCloseTime time.Time
	popupClassOnce    sync.Once
	popupWndProcCB    = syscall.NewCallback(darkPopupWndProc)
)

func decidePopupTrigger(isOpen bool, now, lastOpen, lastClose time.Time, debounce time.Duration) popupTriggerAction {
	if isOpen {
		if !lastOpen.IsZero() && now.Sub(lastOpen) < debounce {
			return popupActionIgnore
		}
		return popupActionCloseOnly
	}
	if !lastClose.IsZero() && now.Sub(lastClose) < debounce {
		return popupActionIgnore
	}
	return popupActionOpen
}

// CheckDarkPopupTrigger determines whether a tray click should open, close, or ignore the popup menu.
func CheckDarkPopupTrigger(now time.Time) popupTriggerAction {
	popupMu.Lock()
	isOpen := activePopup != nil && !activePopup.closing
	lastOpen := lastMenuOpenTime
	lastClose := lastMenuCloseTime
	popupMu.Unlock()
	return decidePopupTrigger(isOpen, now, lastOpen, lastClose, popupDebounceWindow)
}

func trayMsgName(msg uint32) string {
	switch msg {
	case wmRButtonUp:
		return "WM_RBUTTONUP"
	case wmLButtonUp:
		return "WM_LBUTTONUP"
	case wmLButtonDblClk:
		return "WM_LBUTTONDBLCLK"
	default:
		return fmt.Sprintf("0x%04X", msg)
	}
}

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

func (s *popupSession) levelHwnds() []uintptr {
	out := make([]uintptr, 0, len(s.levels))
	for _, lvl := range s.levels {
		if lvl.hwnd != 0 {
			out = append(out, uintptr(lvl.hwnd))
		}
	}
	return out
}

// cancelCloseTimersAncestors cancels close timers ONLY on strict ancestor levels (< lvlIdx)
// while the cursor is interacting inside a child submenu. It must never kill lvlIdx's own close timer.
func (s *popupSession) cancelCloseTimersAncestors(lvlIdx int) {
	if lvlIdx <= 0 {
		return
	}
	if lvlIdx > len(s.levels) {
		lvlIdx = len(s.levels)
	}
	for i := 0; i < lvlIdx; i++ {
		if s.levels[i].hwnd != 0 {
			_, _, _ = procKillTimer.Call(uintptr(s.levels[i].hwnd), timerCloseSubmenu)
		}
		s.levels[i].closeTimerActive = false
		s.levels[i].closeTimerIsSafe = false
	}
}

func (s *popupSession) cancelCloseTimersUpTo(lvlIdx int) {
	if lvlIdx < 0 {
		return
	}
	if lvlIdx >= len(s.levels) {
		lvlIdx = len(s.levels) - 1
	}
	for i := 0; i <= lvlIdx; i++ {
		if s.levels[i].hwnd != 0 {
			_, _, _ = procKillTimer.Call(uintptr(s.levels[i].hwnd), timerCloseSubmenu)
		}
		s.levels[i].closeTimerActive = false
		s.levels[i].closeTimerIsSafe = false
	}
}

func isMouseButtonDown() bool {
	l, _, _ := procGetAsyncKeyState.Call(vkLButton)
	r, _, _ := procGetAsyncKeyState.Call(vkRButton)
	return (l&0x8000) != 0 || (r&0x8000) != 0
}

func (s *popupSession) ensureLevelAnimTimer(lvl *popupLevel) {
	if lvl == nil || lvl.hwnd == 0 {
		return
	}
	if !lvl.animRunning {
		if !lvl.hiResTimerHeld {
			acquireHiResTimer()
			lvl.hiResTimerHeld = true
		}
		lvl.lastAnimTick = time.Now()
		lvl.animRunning = true
		_, _, _ = procSetTimer.Call(uintptr(lvl.hwnd), timerAnimID, glassAnimTickMs, 0)
	}
}

func (s *popupSession) stopLevelAnimTimer(lvl *popupLevel) {
	if lvl == nil {
		return
	}
	if lvl.hwnd != 0 {
		_, _, _ = procKillTimer.Call(uintptr(lvl.hwnd), timerAnimID)
	}
	lvl.animRunning = false
	if lvl.hiResTimerHeld {
		releaseHiResTimer()
		lvl.hiResTimerHeld = false
	}
}

func (s *popupSession) setPillTarget(lvl *popupLevel, idx int, targetAlpha float64, cursorX float64, immediate bool) {
	if lvl == nil {
		return
	}
	if targetAlpha > 0 && idx >= 0 && idx < len(lvl.items) {
		it := lvl.items[idx]
		if !it.Separator && !it.Header && !it.Disabled {
			rc := lvl.itemRects[idx]
			lvl.anim.TargetY = float64(rc.Top + 1)
			lvl.anim.TargetH = float64(rc.Bottom - rc.Top - 2)
			lvl.anim.TargetAlpha = targetAlpha
			if it.Danger {
				lvl.anim.TargetDanger = 1.0
			} else {
				lvl.anim.TargetDanger = 0.0
			}
			if cursorX >= 0 {
				lvl.anim.TargetX = cursorX
			} else {
				lvl.anim.TargetX = float64(lvl.width) * 0.5
			}
			if immediate {
				lvl.anim.Initialized = true
				lvl.anim.CurY = lvl.anim.TargetY
				lvl.anim.CurH = lvl.anim.TargetH
				lvl.anim.VelY = 0
				lvl.anim.VelH = 0
				lvl.anim.CurX = lvl.anim.TargetX
				lvl.anim.CurAlpha = targetAlpha
				lvl.anim.VelAlpha = 0
				lvl.anim.CurDangerMix = lvl.anim.TargetDanger
				return
			}
			s.ensureLevelAnimTimer(lvl)
			return
		}
	}
	lvl.anim.TargetAlpha = 0
	if immediate {
		lvl.anim.CurAlpha = 0
		lvl.anim.VelAlpha = 0
		lvl.anim.VelY = 0
		lvl.anim.VelH = 0
		lvl.anim.Initialized = false
		return
	}
	if lvl.anim.Initialized || lvl.anim.RevealProgress < 1.0 {
		s.ensureLevelAnimTimer(lvl)
	}
}

func (s *popupSession) syncLevelPill(lvlIdx int, cursorX float64) {
	if lvlIdx < 0 || lvlIdx >= len(s.levels) {
		return
	}
	lvl := s.levels[lvlIdx]
	childHasCursor := lvlIdx+1 < len(s.levels) && s.levels[lvlIdx+1].tracking
	pillIdx, pillAlpha, _ := ComputeParentPillVisualState(lvl.hoverIdx, lvl.openSubIdx, childHasCursor)
	s.setPillTarget(lvl, pillIdx, pillAlpha, cursorX, false)
}

func (s *popupSession) computeLevelLayout(items []DarkMenuItem, dpi uint32, isRoot bool) (rects []RectI, width, height, padTop, checkColW, chevronColW int32) {
	padTop = scalePx(6, dpi)
	padBot := scalePx(6, dpi)
	checkColW = scalePx(28, dpi)
	chevronColW = scalePx(22, dpi)
	rightPad := scalePx(14, dpi)
	minHintGap := scalePx(24, dpi)
	rowH := scalePx(33, dpi)
	headerH := scalePx(82, dpi)
	headerSimpleH := scalePx(52, dpi)
	sepH := scalePx(10, dpi)

	hasAnySubmenu := false
	maxContentW := scalePx(220, dpi)
	if isRoot {
		maxContentW = scalePx(320, dpi)
	}

	bodyPx := scalePx(13, dpi)
	smallPx := scalePx(11, dpi)
	dispPx := scalePx(14, dpi)

	for _, it := range items {
		if it.Separator {
			continue
		}
		if it.Header {
			if it.HeaderData != nil {
				hd := it.HeaderData
				ptsText := formatPointsComma(hd.Points) + " pts"
				wTop := scalePx(14, dpi) + scalePx(28, dpi) + scalePx(10, dpi) +
					s.textCache.measureWidth(s.fontDisplay, dispPx, fwSemiBold, hd.StatusLabel) +
					scalePx(18, dpi) +
					s.textCache.measureWidth(s.fontSmall, smallPx, fwSemiBold, ptsText) + scalePx(18, dpi) +
					scalePx(14, dpi)
				if wTop > maxContentW {
					maxContentW = wTop
				}
			} else {
				lead := scalePx(44, dpi)
				w1 := lead + s.textCache.measureWidth(s.fontDisplay, dispPx, fwSemiBold, it.Label) + scalePx(16, dpi)
				w2 := lead + s.textCache.measureWidth(s.fontSmall, smallPx, fwNormal, it.Subtitle) + scalePx(16, dpi)
				if w1 > maxContentW {
					maxContentW = w1
				}
				if w2 > maxContentW {
					maxContentW = w2
				}
			}
			continue
		}
		lw := s.textCache.measureWidth(s.fontBody, bodyPx, fwMedium, it.Label)
		hw := int32(0)
		if it.Hint != "" {
			hw = minHintGap + s.textCache.measureWidth(s.fontSmall, smallPx, fwNormal, it.Hint)
		}
		total := checkColW + scalePx(2, dpi) + lw + hw + rightPad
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
	maxCap := scalePx(420, dpi)
	if maxContentW > maxCap {
		maxContentW = maxCap
	}
	minCap := scalePx(220, dpi)
	if isRoot {
		minCap = scalePx(320, dpi)
	}
	if maxContentW < minCap {
		maxContentW = minCap
	}

	rects = make([]RectI, len(items))
	y := padTop
	for i, it := range items {
		var h int32
		switch {
		case it.Separator:
			h = sepH
		case it.Header:
			if it.HeaderData != nil {
				h = headerH
			} else {
				h = headerSimpleH
			}
		default:
			h = rowH
		}
		rects[i] = RectI{Left: 0, Top: y, Right: maxContentW, Bottom: y + h}
		y += h
	}
	height = y + padBot
	width = maxContentW
	return rects, width, height, padTop, checkColW, chevronColW
}

func (s *popupSession) layoutLevel(items []DarkMenuItem, dpi uint32, isRoot bool) (*popupLevel, int32, int32) {
	rects, maxContentW, totalH, padTop, checkColW, chevronColW := s.computeLevelLayout(items, dpi, isRoot)
	return &popupLevel{
		items:       items,
		itemRects:   rects,
		width:       maxContentW,
		height:      totalH,
		targetX:     0,
		hoverIdx:    -1,
		openSubIdx:  -1,
		pendingSub:  -1,
		dpi:         dpi,
		padTop:      padTop,
		checkColW:   checkColW,
		chevronColW: chevronColW,
		anim: GlassAnimState{
			RevealProgress: 1.0,
		},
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
	lvl.surf = newBGRASurface(lvl.width, lvl.height)

	mode, hr := applyAcrylicBackdrop(lvl.hwnd, false)
	if isSub && hr != 0 && mode == "BACKDROP_NONE" {
		if applySWCAAcrylicFallback(lvl.hwnd) {
			mode = "SWCA_ACRYLIC_FALLBACK"
		}
	}
	lvl.backdropMode = mode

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
		if lvl.hwnd != 0 {
			_, _, _ = procKillTimer.Call(uintptr(lvl.hwnd), timerOpenSubmenu)
			_, _, _ = procKillTimer.Call(uintptr(lvl.hwnd), timerCloseSubmenu)
			s.stopLevelAnimTimer(lvl)
			_, _, _ = procDestroyWindow.Call(uintptr(lvl.hwnd))
			lvl.hwnd = 0
		}
		if lvl.surf != nil {
			lvl.surf.Destroy()
			lvl.surf = nil
		}
		if lvl.bgCache != nil {
			lvl.bgCache.Destroy()
			lvl.bgCache = nil
		}
	}
	if fromIdx < len(s.levels) {
		s.levels = s.levels[:fromIdx]
	}
	if fromIdx > 0 && fromIdx-1 < len(s.levels) {
		parent := s.levels[fromIdx-1]
		parent.openSubIdx = -1
		parent.openSubLabel = ""
		parent.closeTimerActive = false
		parent.closeTimerIsSafe = false
		s.syncLevelPill(fromIdx-1, parent.anim.TargetX)
		_, _, _ = procInvalidateRect.Call(uintptr(parent.hwnd), 0, 0)
	}
}

func (s *popupSession) closeAllWithReason(reason string, itemLabel string, newHwnd windows.Handle) {
	if s.closing {
		return
	}
	s.closing = true
	if reason == "" {
		reason = "WA_INACTIVE"
	}
	itemText := itemLabel
	if itemText == "" {
		itemText = "-"
	}
	logTrayf("Closed dark popup menu (reason=%s, item=%s, new_hwnd=0x%x)", reason, itemText, uintptr(newHwnd))
	s.closeLevelsFrom(0)
	if s.textCache != nil {
		s.textCache.Destroy()
		s.textCache = nil
	}
	popupMu.Lock()
	if activePopup == s {
		activePopup = nil
	}
	lastMenuCloseTime = time.Now()
	popupMu.Unlock()
	if s.onClose != nil {
		s.onClose()
	}
}

func (s *popupSession) refreshInPlace() {
	if s.closing || s.refreshing || s.rebuildItems == nil || len(s.levels) == 0 {
		return
	}
	s.refreshing = true
	defer func() { s.refreshing = false }()

	newRootItems := s.rebuildItems()
	if s.closing || len(s.levels) == 0 {
		return
	}

	curItems := newRootItems
	for i := 0; i < len(s.levels); i++ {
		lvl := s.levels[i]
		if i > 0 {
			parent := s.levels[i-1]
			matchIdx := MatchSubmenuItemIndex(parent.items, parent.openSubIdx, parent.openSubLabel)
			if matchIdx < 0 {
				s.closeLevelsFrom(i)
				break
			}
			parent.openSubIdx = matchIdx
			parent.openSubLabel = parent.items[matchIdx].Label
			curItems = parent.items[matchIdx].Submenu
		}

		rects, newW, newH, padTop, checkColW, chevronColW := s.computeLevelLayout(curItems, lvl.dpi, i == 0)
		lvl.items = curItems
		lvl.itemRects = rects
		lvl.padTop = padTop
		lvl.checkColW = checkColW
		lvl.chevronColW = chevronColW
		if lvl.hoverIdx >= len(curItems) {
			lvl.hoverIdx = -1
		}
		if lvl.pendingSub >= len(curItems) {
			lvl.pendingSub = -1
		}

		var newX, newY int32
		if i == 0 {
			workArea, _ := getMonitorInfoAndDpiForPoint(s.anchorX, s.anchorY)
			newX, newY = ComputeAnchoredRootPos(lvl.rect, s.anchorAboveTaskbar, newW, newH, workArea)
		} else {
			workArea, _ := getMonitorInfoAndDpiForPoint(lvl.rect.Left, lvl.rect.Top)
			newX, newY = ComputeAnchoredSubmenuPos(RectI{Left: lvl.targetX, Top: lvl.rect.Top, Right: lvl.targetX + lvl.width, Bottom: lvl.rect.Bottom}, newW, newH, workArea)
		}

		if newX != lvl.rect.Left || newY != lvl.rect.Top || newW != lvl.width || newH != lvl.height {
			_, _, _ = procSetWindowPos.Call(
				uintptr(lvl.hwnd),
				0,
				uintptr(uint32(newX)),
				uintptr(uint32(newY)),
				uintptr(uint32(newW)),
				uintptr(uint32(newH)),
				swpNoZOrder|swpNoActivate,
			)
			lvl.width = newW
			lvl.height = newH
			lvl.targetX = newX
			lvl.rect = RectI{Left: newX, Top: newY, Right: newX + newW, Bottom: newY + newH}
			if lvl.surf != nil {
				lvl.surf.EnsureSize(newW, newH)
			}
			if i == 0 {
				s.originBottom = lvl.rect.Bottom
			}
		}

		// Keep single sliding glass pill aligned to updated itemRects without jumping.
		s.syncLevelPill(i, lvl.anim.TargetX)
		_, _, _ = procInvalidateRect.Call(uintptr(lvl.hwnd), 0, 0)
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

	lvl, subW, subH := s.layoutLevel(it.Submenu, s.dpi, false)
	ir := parent.itemRects[itemIdx]
	screenItem := RectI{
		Left:   parent.rect.Left + ir.Left,
		Top:    parent.rect.Top + ir.Top,
		Right:  parent.rect.Left + ir.Right,
		Bottom: parent.rect.Top + ir.Bottom,
	}
	workArea, _ := getMonitorInfoAndDpiForPoint(parent.rect.Left, parent.rect.Top)
	gap := int32(4)
	x, y := ComputeSubmenuPosWithMargin(parent.rect, screenItem, subW, subH, lvl.padTop, gap, 8, workArea)

	// Submenu reveal slide: start 10px shifted from final targetX toward parent side.
	revealDir := 1.0
	if x < parent.rect.Left {
		revealDir = -1.0
	}
	startX := x - int32(math.Round(10.0*revealDir))
	lvl.targetX = x
	lvl.anim.RevealProgress = 0.0
	lvl.anim.RevealDir = revealDir

	if !s.createLevelWindow(lvl, startX, y, true) {
		return
	}
	if focusFirst {
		for i, sub := range lvl.items {
			if !sub.Separator && !sub.Header && !sub.Disabled {
				lvl.hoverIdx = i
				s.setPillTarget(lvl, i, 1.0, float64(lvl.width)*0.5, true)
				break
			}
		}
	}
	parent.openSubIdx = itemIdx
	parent.openSubLabel = it.Label
	parent.closeTimerActive = false
	parent.closeTimerIsSafe = false
	s.levels = append(s.levels, lvl)
	s.ensureLevelAnimTimer(lvl)

	logTrayf("Opened dark submenu (label=%s, parentRowY=%d, sub=(%d,%d,%d,%d), backdrop=%s)",
		it.Label, screenItem.Top, x, y, subW, subH, lvl.backdropMode)

	_, _, _ = procInvalidateRect.Call(uintptr(parent.hwnd), 0, 0)
	_, _, _ = procInvalidateRect.Call(uintptr(lvl.hwnd), 0, 0)
}

func (s *popupSession) paintHeaderCard(surf *bgraSurface, lvl *popupLevel, rc RectI, it DarkMenuItem, alphaScale float64) {
	hd := it.HeaderData
	dpi := lvl.dpi
	cardPadX := scalePx(8, dpi)
	card := RectI{
		Left:   rc.Left + cardPadX,
		Top:    rc.Top + scalePx(2, dpi),
		Right:  rc.Right - cardPadX,
		Bottom: rc.Bottom - scalePx(4, dpi),
	}
	radius := float64(scalePx(8, dpi))
	surf.fillRoundedRect(card, radius, 255, 255, 255, uint8(math.Round(255*alphaScale)))
	surf.drawRoundedRectBorder(card, radius, 2.0, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))

	innerPad := scalePx(10, dpi)
	logoSz := scalePx(22, dpi)
	if dpi >= 120 {
		logoSz = scalePx(26, dpi)
	}
	logoX := card.Left + innerPad
	logoY := card.Top + innerPad

	if sp := getBingLogoSprite(hd.IconState, logoSz); sp != nil {
		surf.blitSpritePremul(sp, logoX, logoY, alphaScale)
	}

	// Row 1: bold status label + right-aligned emerald points pill
	ptsText := formatPointsComma(hd.Points) + " pts"
	smallPx := scalePx(11, dpi)
	dispPx := scalePx(14, dpi)
	ptsTextW := s.textCache.measureWidth(s.fontSmall, smallPx, fwSemiBold, ptsText)
	pillH := scalePx(21, dpi)
	pillPadX := scalePx(8, dpi)
	pillW := ptsTextW + pillPadX*2
	pillRc := RectI{
		Left:   card.Right - innerPad - pillW,
		Top:    card.Top + innerPad + (logoSz-pillH)/2,
		Right:  card.Right - innerPad,
		Bottom: card.Top + innerPad + (logoSz-pillH)/2 + pillH,
	}
	surf.fillRoundedRect(pillRc, float64(pillH)*0.5, 0x06, 0xD6, 0xA0, uint8(math.Round(255*alphaScale)))
	surf.drawRoundedRectBorder(pillRc, float64(pillH)*0.5, 1.5, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))
	drawCrispTextBGRA(surf, s.textCache, s.fontSmall, smallPx, fwSemiBold, ptsText, pillRc, dtCenter|dtVCenter, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))

	titleRc := RectI{
		Left:   logoX + logoSz + scalePx(9, dpi),
		Top:    card.Top + innerPad - scalePx(1, dpi),
		Right:  pillRc.Left - scalePx(8, dpi),
		Bottom: card.Top + innerPad + logoSz + scalePx(1, dpi),
	}
	drawCrispTextBGRA(surf, s.textCache, s.fontDisplay, dispPx, fwSemiBold, hd.StatusLabel, titleRc, dtLeft|dtVCenter, 0x1E, 0x29, 0x3B, uint8(math.Round(255*alphaScale)))

	// Row 2: 3 micro progress bars (PC, Mob, Edge) + 2 micro status chips (VS, App)
	row2Top := card.Top + innerPad + logoSz + scalePx(10, dpi)
	microPx := scalePx(10, dpi)
	chipH := scalePx(19, dpi)
	chipGap := scalePx(5, dpi)

	vsText := "VS ✗"
	if hd.VSDone {
		vsText = "VS ✓"
	}
	appText := "App ✗"
	if hd.AppDone {
		appText = "App ✓"
	}
	vsW := s.textCache.measureWidth(s.fontSmall, microPx, fwSemiBold, vsText) + scalePx(10, dpi)
	appW := s.textCache.measureWidth(s.fontSmall, microPx, fwSemiBold, appText) + scalePx(10, dpi)
	chipsRight := card.Right - innerPad
	appRc := RectI{Left: chipsRight - appW, Top: row2Top + scalePx(3, dpi), Right: chipsRight, Bottom: row2Top + scalePx(3, dpi) + chipH}
	vsRc := RectI{Left: appRc.Left - chipGap - vsW, Top: appRc.Top, Right: appRc.Left - chipGap, Bottom: appRc.Bottom}

	drawMicroChip := func(crc RectI, text string, done bool) {
		r := float64(crc.Bottom-crc.Top) * 0.5
		if done {
			surf.fillRoundedRect(crc, r, 0x06, 0xD6, 0xA0, uint8(math.Round(255*alphaScale)))
			surf.drawRoundedRectBorder(crc, r, 1.5, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))
			drawCrispTextBGRA(surf, s.textCache, s.fontSmall, microPx, fwSemiBold, text, crc, dtCenter|dtVCenter, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))
		} else {
			surf.fillRoundedRect(crc, r, 0xF1, 0xF5, 0xF9, uint8(math.Round(250*alphaScale)))
			surf.drawRoundedRectBorder(crc, r, 1.5, 0x2B, 0x2D, 0x42, uint8(math.Round(220*alphaScale)))
			drawCrispTextBGRA(surf, s.textCache, s.fontSmall, microPx, fwMedium, text, crc, dtCenter|dtVCenter, 0x2B, 0x2D, 0x42, uint8(math.Round(245*alphaScale)))
		}
	}
	drawMicroChip(vsRc, vsText, hd.VSDone)
	drawMicroChip(appRc, appText, hd.AppDone)

	barsLeft := card.Left + innerPad
	barsRight := vsRc.Left - scalePx(10, dpi)
	barGap := scalePx(8, dpi)
	availW := barsRight - barsLeft - barGap*2
	barW := availW / 3
	if barW < scalePx(34, dpi) {
		barW = scalePx(34, dpi)
	}
	barH := scalePx(3, dpi)
	if barH < 3 {
		barH = 3
	}

	type barSpec struct {
		lbl string
		cur int
		max int
	}
	bars := [3]barSpec{
		{fmt.Sprintf("PC %d/%d", hd.PCCur, hd.PCMax), hd.PCCur, hd.PCMax},
		{fmt.Sprintf("Mob %d/%d", hd.MobileCur, hd.MobileMax), hd.MobileCur, hd.MobileMax},
		{fmt.Sprintf("Edge %d/%d", hd.EdgeMin, hd.EdgeMax), hd.EdgeMin, hd.EdgeMax},
	}
	bx := barsLeft
	for _, b := range bars {
		pct := 0.0
		if b.max > 0 {
			pct = float64(b.cur) / float64(b.max)
		}
		lblRc := RectI{Left: bx, Top: row2Top - scalePx(1, dpi), Right: bx + barW, Bottom: row2Top + scalePx(13, dpi)}
		drawCrispTextBGRA(surf, s.textCache, s.fontSmall, microPx, fwNormal, b.lbl, lblRc, dtLeft|dtVCenter, 0x47, 0x55, 0x69, uint8(math.Round(250*alphaScale)))
		trackRc := RectI{Left: bx, Top: row2Top + scalePx(16, dpi), Right: bx + barW, Bottom: row2Top + scalePx(16, dpi) + barH}
		surf.fillProgressBar(trackRc, pct)
		bx += barW + barGap
	}
}

func (s *popupSession) paintLevel(lvl *popupLevel) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(uintptr(lvl.hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(lvl.hwnd), uintptr(unsafe.Pointer(&ps)))

	w, h := lvl.width, lvl.height
	if lvl.surf == nil {
		lvl.surf = newBGRASurface(w, h)
	}
	if !lvl.surf.EnsureSize(w, h) {
		return
	}
	surf := lvl.surf
	dpi := lvl.dpi

	// Subtle reveal opacity when a submenu first slides open
	alphaScale := 1.0
	if lvl.anim.RevealProgress < 1.0 {
		e := revealEaseCubic(lvl.anim.RevealProgress)
		alphaScale = 0.25 + 0.75*e
	}

	// Vibrant 3D cartoon pastel gradient (#FFF4CC sunny cream -> #D9F7FF sky mint)
	if alphaScale >= 0.999 {
		if lvl.bgCache == nil {
			lvl.bgCache = newBGRASurface(w, h)
			lvl.bgCache.fillGlassBackground(0xFF, 0xF4, 0xCC, 250, 0xD9, 0xF7, 0xFF, 252)
		} else if lvl.bgCache.w != w || lvl.bgCache.h != h {
			lvl.bgCache.EnsureSize(w, h)
			lvl.bgCache.fillGlassBackground(0xFF, 0xF4, 0xCC, 250, 0xD9, 0xF7, 0xFF, 252)
		}
		copy(surf.pixels, lvl.bgCache.pixels)
	} else {
		topA := uint8(math.Round(250.0 * alphaScale))
		botA := uint8(math.Round(252.0 * alphaScale))
		surf.fillGlassBackground(0xFF, 0xF4, 0xCC, topA, 0xD9, 0xF7, 0xFF, botA)
	}

	pillInset := float64(scalePx(6, dpi))
	pillRadius := float64(scalePx(10, dpi))
	sepInset := scalePx(12, dpi)

	// Single dynamic sliding pill under cursor rendered at sub-pixel precision (no second static box on openSubIdx)
	if lvl.anim.CurAlpha > 0.01 && lvl.anim.CurH > 2 {
		surf.drawGlassPillF(
			pillInset,
			lvl.anim.CurY,
			float64(w)-pillInset,
			lvl.anim.CurY+lvl.anim.CurH,
			pillRadius,
			lvl.anim.CurX,
			lvl.anim.CurAlpha*alphaScale,
			lvl.anim.CurDangerMix,
		)
	}

	// Crisp comic dark ink outer rim (#2B2D42) aligned flush with Windows 11 DWMWCP_ROUND (8 DIPs)
	outerStroke := 2.0
	outerR := math.Max(1.0, float64(scalePx(8, dpi))-outerStroke*0.5)
	surf.drawRoundedRectBorder(RectI{Left: 0, Top: 0, Right: w, Bottom: h}, outerR, outerStroke, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))

	bodyPx := scalePx(13, dpi)
	smallPx := scalePx(11, dpi)
	dispPx := scalePx(14, dpi)

	for i, it := range lvl.items {
		rc := lvl.itemRects[i]
		if it.Separator {
			midY := (rc.Top + rc.Bottom) / 2
			surf.drawSeparatorLine(sepInset, w-sepInset, midY)
			continue
		}
		if it.Header {
			if it.HeaderData != nil {
				s.paintHeaderCard(surf, lvl, rc, it, alphaScale)
			} else {
				logoSz := scalePx(20, dpi)
				logoX := scalePx(12, dpi)
				logoY := rc.Top + (rc.Bottom-rc.Top-logoSz)/2
				if sp := getBingLogoSprite(it.HeaderIconState, logoSz); sp != nil {
					surf.blitSpritePremul(sp, logoX, logoY, alphaScale)
				}
				titleRc := RectI{Left: scalePx(40, dpi), Top: rc.Top + scalePx(6, dpi), Right: w - scalePx(12, dpi), Bottom: rc.Top + scalePx(26, dpi)}
				drawCrispTextBGRA(surf, s.textCache, s.fontDisplay, dispPx, fwSemiBold, it.Label, titleRc, dtLeft|dtVCenter, 0x2B, 0x2D, 0x42, uint8(math.Round(255*alphaScale)))
				if it.Subtitle != "" {
					subRc := RectI{Left: scalePx(40, dpi), Top: rc.Top + scalePx(26, dpi), Right: w - scalePx(12, dpi), Bottom: rc.Bottom - scalePx(4, dpi)}
					drawCrispTextBGRA(surf, s.textCache, s.fontSmall, smallPx, fwNormal, it.Subtitle, subRc, dtLeft|dtVCenter, 0x64, 0x74, 0x8B, uint8(math.Round(245*alphaScale)))
				}
			}
			continue
		}

		// Colorful 3D cartoon dot badge on left column when not checked (makes every row pop with color!)
		if it.Checked {
			chkR, chkG, chkB := uint8(0x05), uint8(0x96), uint8(0x69)
			chkA := uint8(math.Round(255 * alphaScale))
			if it.Disabled {
				chkR, chkG, chkB = 0x94, 0xA3, 0xB8
			}
			chkSz := scalePx(13, dpi)
			chkX := (lvl.checkColW-chkSz)/2 + scalePx(3, dpi)
			chkY := rc.Top + (rc.Bottom-rc.Top-chkSz)/2
			surf.drawCheckmarkAA(chkX, chkY, chkSz, chkR, chkG, chkB, chkA)
		} else if !it.Disabled {
			palette := [5][3]uint8{
				{0x06, 0xD6, 0xA0}, // mint
				{0x4C, 0xC9, 0xF0}, // sky
				{0xFF, 0xD1, 0x66}, // sun
				{0xA7, 0x8B, 0xFA}, // purple
				{0xFF, 0x6B, 0x6B}, // coral
			}
			c := palette[i%len(palette)]
			if it.Danger {
				c = [3]uint8{0xFF, 0x6B, 0x6B}
			}
			dotSz := scalePx(9, dpi)
			dotX := (lvl.checkColW-dotSz)/2 + scalePx(4, dpi)
			dotY := rc.Top + (rc.Bottom-rc.Top-dotSz)/2
			dotRc := RectI{Left: dotX, Top: dotY, Right: dotX + dotSz, Bottom: dotY + dotSz}
			surf.fillRoundedRect(dotRc, float64(dotSz)*0.5, c[0], c[1], c[2], uint8(math.Round(245*alphaScale)))
			surf.drawRoundedRectBorder(dotRc, float64(dotSz)*0.5, 1.2, 0x2B, 0x2D, 0x42, uint8(math.Round(230*alphaScale)))
		}

		// Submenu chevron (dark ink, sky accent while open)
		if len(it.Submenu) > 0 {
			cr, cg, cb := uint8(0x47), uint8(0x55), uint8(0x69)
			ca := uint8(math.Round(240 * alphaScale))
			if it.Disabled {
				cr, cg, cb = 0x94, 0xA3, 0xB8
			} else if i == lvl.openSubIdx {
				cr, cg, cb = 0x02, 0x84, 0xC7
				ca = uint8(math.Round(255 * alphaScale))
			}
			chevSz := scalePx(11, dpi)
			chevX := w - lvl.chevronColW + scalePx(3, dpi)
			chevY := rc.Top + (rc.Bottom-rc.Top-chevSz)/2
			surf.drawChevronRightAA(chevX, chevY, chevSz, cr, cg, cb, ca)
		}

		// Cartoon Material 3 text colors (#2B2D42 primary, #64748B hint, #94A3B8 disabled, coral red on danger hover)
		lr, lg, lb := uint8(0x2B), uint8(0x2D), uint8(0x42)
		hr, hg, hb := uint8(0x64), uint8(0x74), uint8(0x8B)
		if it.Danger && i == lvl.hoverIdx && !it.Disabled {
			lr, lg, lb = 0xDC, 0x26, 0x26
		}
		if it.Disabled {
			lr, lg, lb = 0x94, 0xA3, 0xB8
			hr, hg, hb = 0x94, 0xA3, 0xB8
		}

		rightLimit := w - lvl.chevronColW - scalePx(6, dpi)
		if it.Hint != "" {
			hintW := s.textCache.measureWidth(s.fontSmall, smallPx, fwNormal, it.Hint) + scalePx(6, dpi)
			hintRect := RectI{Left: rightLimit - hintW, Top: rc.Top, Right: rightLimit, Bottom: rc.Bottom}
			drawCrispTextBGRA(surf, s.textCache, s.fontSmall, smallPx, fwNormal, it.Hint, hintRect, dtRight|dtVCenter, hr, hg, hb, uint8(math.Round(245*alphaScale)))
			rightLimit -= hintW + scalePx(10, dpi)
		}

		lblRect := RectI{Left: lvl.checkColW + scalePx(2, dpi), Top: rc.Top, Right: rightLimit, Bottom: rc.Bottom}
		drawCrispTextBGRA(surf, s.textCache, s.fontBody, bodyPx, fwMedium, it.Label, lblRect, dtLeft|dtVCenter, lr, lg, lb, uint8(math.Round(255*alphaScale)))
	}

	surf.BlitTo(hdc)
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
	case wmDpiChanged:
		// Prevent double-scaling while popup is already laid out in target monitor physical pixels.
		return 0
	case wmPaint:
		sess.paintLevel(lvl)
		return 0
	case wmMouseActivate:
		if lvlIdx > 0 {
			return maNoActivate
		}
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
		// Cancel close timers ONLY on strict ancestor levels (< lvlIdx) so this level's own
		// close timer can finish closing stale submenus!
		sess.cancelCloseTimersAncestors(lvlIdx)
		if lvlIdx > 0 {
			sess.syncLevelPill(lvlIdx-1, -1)
		}

		mx := int32(int16(lParam & 0xFFFF))
		my := int32(int16((lParam >> 16) & 0xFFFF))
		curScreen := PointI{X: lvl.rect.Left + mx, Y: lvl.rect.Top + my}
		inSafeTriangle := false
		if lvl.hasLastMouse && lvl.openSubIdx >= 0 && lvlIdx+1 < len(sess.levels) {
			inSafeTriangle = IsMovingTowardSubmenu(lvl.lastScreenPt, curScreen, sess.levels[lvlIdx+1].rect)
		}
		lvl.lastScreenPt = curScreen
		lvl.hasLastMouse = true

		idx := hitTestLevel(lvl, my)
		hasSub := false
		disabled := false
		if idx >= 0 && idx < len(lvl.items) {
			hasSub = len(lvl.items[idx].Submenu) > 0
			disabled = lvl.items[idx].Disabled || lvl.items[idx].Separator || lvl.items[idx].Header
		}
		action, delayMs := DecideSubmenuHoverAction(idx, lvl.openSubIdx, hasSub, disabled, inSafeTriangle)

		if idx != lvl.hoverIdx {
			lvl.hoverIdx = idx
			_, _, _ = procKillTimer.Call(hwnd, timerOpenSubmenu)
			switch action {
			case "KEEP":
				_, _, _ = procKillTimer.Call(hwnd, timerCloseSubmenu)
				lvl.closeTimerActive = false
				lvl.closeTimerIsSafe = false
			case "OPEN_NEW":
				_, _, _ = procKillTimer.Call(hwnd, timerCloseSubmenu)
				lvl.closeTimerActive = false
				lvl.closeTimerIsSafe = false
				lvl.pendingSub = idx
				_, _, _ = procSetTimer.Call(hwnd, timerOpenSubmenu, uintptr(delayMs), 0)
			case "CLOSE_DELAYED":
				lvl.closeTimerActive = true
				lvl.closeTimerIsSafe = inSafeTriangle
				_, _, _ = procSetTimer.Call(hwnd, timerCloseSubmenu, uintptr(delayMs), 0)
			}
		} else if action == "CLOSE_DELAYED" {
			// Self-healing guard: re-arm if missing, or speed up when leaving safe triangle.
			if !lvl.closeTimerActive || (lvl.closeTimerIsSafe && !inSafeTriangle) {
				lvl.closeTimerActive = true
				lvl.closeTimerIsSafe = inSafeTriangle
				_, _, _ = procSetTimer.Call(hwnd, timerCloseSubmenu, uintptr(delayMs), 0)
			}
		}
		sess.syncLevelPill(lvlIdx, float64(mx))
		return 0
	case wmMouseLeave:
		lvl.tracking = false
		lvl.hoverIdx = -1
		lvl.hasLastMouse = false
		_, _, _ = procKillTimer.Call(hwnd, timerOpenSubmenu)

		var pt point
		_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		inChildBridge := false
		if lvlIdx+1 < len(sess.levels) {
			cr := sess.levels[lvlIdx+1].rect
			if pt.x >= cr.Left-6 && pt.x <= cr.Right+6 && pt.y >= cr.Top && pt.y <= cr.Bottom {
				inChildBridge = true
			}
		}
		if inChildBridge && lvl.openSubIdx >= 0 {
			sess.setPillTarget(lvl, lvl.openSubIdx, 0.45, float64(lvl.width)*0.5, false)
		} else {
			sess.setPillTarget(lvl, -1, 0.0, lvl.anim.TargetX, false)
			if lvl.openSubIdx >= 0 && !lvl.closeTimerActive {
				lvl.closeTimerActive = true
				lvl.closeTimerIsSafe = false
				_, _, _ = procSetTimer.Call(hwnd, timerCloseSubmenu, submenuCloseFastDelay, 0)
			}
		}
		if lvlIdx > 0 {
			sess.syncLevelPill(lvlIdx-1, -1)
		}
		return 0
	case wmTimer:
		if wParam == timerAnimID {
			now := time.Now()
			dtMs := float64(now.Sub(lvl.lastAnimTick).Microseconds()) / 1000.0
			lvl.lastAnimTick = now

			prevReveal := lvl.anim.RevealProgress
			active := stepGlassAnim(&lvl.anim, dtMs)

			if lvlIdx > 0 && lvl.anim.RevealProgress != prevReveal {
				e := revealEaseCubic(lvl.anim.RevealProgress)
				curX := lvl.targetX - int32(math.Round(10.0*lvl.anim.RevealDir*(1.0-e)))
				if curX != lvl.rect.Left {
					_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(uint32(curX)), uintptr(uint32(lvl.rect.Top)), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
					lvl.rect.Left = curX
					lvl.rect.Right = curX + lvl.width
				}
			}

			// Present immediately with no WM_PAINT queue lag.
			_, _, _ = procRedrawWindow.Call(hwnd, 0, 0, rdwInvalidate|rdwUpdateNow)
			if !active {
				s := sess
				s.stopLevelAnimTimer(lvl)
			}
			return 0
		}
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
			lvl.closeTimerActive = false
			lvl.closeTimerIsSafe = false
			childHasCursor := lvlIdx+1 < len(sess.levels) && sess.levels[lvlIdx+1].tracking
			if !childHasCursor && lvl.hoverIdx != lvl.openSubIdx {
				sess.closeLevelsFrom(lvlIdx + 1)
				sess.syncLevelPill(lvlIdx, lvl.anim.TargetX)
			}
			return 0
		}
	case wmLButtonDown:
		sess.cancelCloseTimersUpTo(lvlIdx)
		return 0
	case wmLButtonUp:
		sess.cancelCloseTimersUpTo(lvlIdx)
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
		if it.KeepOpen {
			if cb != nil {
				cb()
			}
			sess.refreshInPlace()
			return 0
		}
		sess.closeAllWithReason("ITEM_CLICK", it.Label, 0)
		if cb != nil {
			cb()
		}
		return 0
	case wmKeyDown:
		deepIdx := len(sess.levels) - 1
		deep := sess.levels[deepIdx]
		switch wParam {
		case vkEscape:
			if deepIdx > 0 {
				sess.closeLevelsFrom(deepIdx)
			} else {
				sess.closeAllWithReason("ESC", "", 0)
			}
		case vkLeft:
			if deepIdx > 0 {
				sess.closeLevelsFrom(deepIdx)
			}
		case vkDown:
			sess.movePopupSelection(deepIdx, deep, 1)
		case vkUp:
			sess.movePopupSelection(deepIdx, deep, -1)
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
				if it.KeepOpen {
					sess.cancelCloseTimersUpTo(deepIdx)
					if cb != nil {
						cb()
					}
					sess.refreshInPlace()
					return 0
				}
				sess.closeAllWithReason("ITEM_CLICK", it.Label, 0)
				if cb != nil {
					cb()
				}
			}
		}
		return 0
	case wmActivate:
		if lvlIdx != 0 {
			return 0
		}
		if (wParam & 0xFFFF) == waInactive {
			other := windows.Handle(lParam)
			fg, _, _ := procGetForegroundWindow.Call()
			if ShouldCloseOnDeactivate(uintptr(other), fg, sess.levelHwnds()) {
				reason := "WA_INACTIVE"
				if isMouseButtonDown() {
					reason = "OUTSIDE_CLICK"
				}
				sess.closeAllWithReason(reason, "", other)
			}
		}
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (s *popupSession) movePopupSelection(lvlIdx int, lvl *popupLevel, dir int) {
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
			if lvl.openSubIdx >= 0 && lvl.openSubIdx != cur {
				s.closeLevelsFrom(lvlIdx + 1)
			}
			s.syncLevelPill(lvlIdx, float64(lvl.width)*0.5)
			_, _, _ = procInvalidateRect.Call(uintptr(lvl.hwnd), 0, 0)
			return
		}
	}
}

// CloseActiveDarkPopup closes any currently visible dark popup menu stack.
func CloseActiveDarkPopup(reason ...string) {
	popupMu.Lock()
	sess := activePopup
	popupMu.Unlock()
	if sess != nil {
		r := "TRAY_TOGGLE"
		if len(reason) > 0 && reason[0] != "" {
			r = reason[0]
		}
		sess.closeAllWithReason(r, "", 0)
	}
}

// RefreshActiveDarkPopup refreshes the currently open dark popup menu in-place if one exists.
func RefreshActiveDarkPopup() {
	popupMu.Lock()
	sess := activePopup
	popupMu.Unlock()
	if sess != nil && !sess.closing {
		sess.refreshInPlace()
	}
}

// ShowDarkPopupMenu opens a Windows 11 Acrylic Glass popup menu positioned strictly in physical pixels.
func ShowDarkPopupMenu(owner windows.Handle, cx, cy int32, items []DarkMenuItem, opts DarkPopupOptions) {
	defer logPanicRecover("ShowDarkPopupMenu")
	CloseActiveDarkPopup("REOPEN")
	ensureDarkPopupClass()

	msgName := opts.TriggerMsg
	if msgName == "" {
		msgName = "DIRECT"
	}

	// Query monitor work area and effective DPI BEFORE laying out or creating any window.
	rcWork, monDpi := getMonitorInfoAndDpiForPoint(cx, cy)
	fontDisplay, fontBody, fontSmall := resolveUIFonts()

	sess := &popupSession{
		owner:        owner,
		dpi:          monDpi,
		fontDisplay:  fontDisplay,
		fontBody:     fontBody,
		fontSmall:    fontSmall,
		textCache:    newTextMaskCache(),
		anchorX:      cx,
		anchorY:      cy,
		rebuildItems: opts.RebuildItems,
		resolveIcon:  opts.ResolveIcon,
	}

	popupMu.Lock()
	activePopup = sess
	popupMu.Unlock()

	rootLvl, w, h := sess.layoutLevel(items, monDpi, true)
	x, y, aboveTaskbar := ComputeRootMenuPosForContext(cx, cy, opts.IconRect, w, h, monDpi, rcWork, opts.FromTray)
	sess.originBottom = y + h
	sess.anchorAboveTaskbar = aboveTaskbar
	rootLvl.targetX = x

	if !sess.createLevelWindow(rootLvl, x, y, false) {
		logTrayf("Failed to create dark popup menu window (msg=%s)", msgName)
		sess.closeAllWithReason("CREATE_FAILED", "", 0)
		return
	}
	sess.levels = []*popupLevel{rootLvl}
	popupMu.Lock()
	lastMenuOpenTime = time.Now()
	popupMu.Unlock()

	ir := RectI{}
	if opts.IconRect != nil {
		ir = *opts.IconRect
	}
	logTrayf("Opened dark popup menu (msg=%s, cursor=(%d,%d), iconRect=(%d,%d,%d,%d), monDpi=%d, rcWork=(%d,%d,%d,%d), root=(%d,%d,%d,%d), backdrop=%s, font=%s)",
		msgName, cx, cy, ir.Left, ir.Top, ir.Right, ir.Bottom, monDpi,
		rcWork.Left, rcWork.Top, rcWork.Right, rcWork.Bottom,
		x, y, w, h, rootLvl.backdropMode, fontBody)
}
