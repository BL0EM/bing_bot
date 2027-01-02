//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"ms-rewards-supervisor/internal/shared"
)

var (
	modComdlg32          = windows.NewLazySystemDLL("comdlg32.dll")
	procGetOpenFileNameW = modComdlg32.NewProc("GetOpenFileNameW")
	procCreateSolidBrush = modGdi32UI.NewProc("CreateSolidBrush")
	procSetBkColor       = modGdi32UI.NewProc("SetBkColor")
	procSetFocus         = modUser32UI.NewProc("SetFocus")
	procMoveWindow       = modUser32UI.NewProc("MoveWindow")
)

const (
	ofnFileMustExist = 0x00001000
	ofnPathMustExist = 0x00000800
	ofnNoChangeDir   = 0x00000008
	ofnHideReadOnly  = 0x00000004

	wsOverlapped   = 0x00000000
	wsCaption      = 0x00C00000
	wsSysMenu      = 0x00080000
	wsChild        = 0x40000000
	wsVisible      = 0x10000000
	wsTabStop      = 0x00010000
	esAutoHScroll  = 0x00000080
	wmSetFont      = 0x0030
	wmGetText      = 0x000D
	wmGetTextLen   = 0x000E
	wmClose        = 0x0010
	wmCommand      = 0x0111
	wmDestroy      = 0x0002
	wmCtlColorEdit = 0x0133
	wmMouseWheel   = 0x020A
	enSetFocus     = 0x0100
	enKillFocus    = 0x0200
	swShow         = 5

	dlgCtrlActiveStart  = 101
	dlgCtrlActiveEnd    = 102
	dlgCtrlSchedStart   = 103
	dlgCtrlSchedInt     = 104
	dlgCtrlSleepWait    = 105
	dlgCtrlMaxEmergency = 106

	// Colorful Cartoon Material 3 settings color palette
	colDlgBgARGB         = 0xFFFFF6DC
	colDlgCardARGB       = 0xFFFFFFFF
	colDlgCardBorderARGB = 0xFF2B2D42
	colDlgInputBgARGB    = 0xFFF8FAFC
	colDlgInputBorder    = 0xFFCBD5E1
	colDlgInputFocus     = 0xFF06D6A0
	colDlgListBgARGB     = 0xFFF8FAFC
	colDlgListBorder     = 0xFFCBD5E1
	colDlgAccentARGB     = 0xFF06D6A0
	colDlgAccentHover    = 0xFF10B981
	colDlgBtnARGB        = 0xFFFFF3BF
	colDlgBtnHover       = 0xFFFFD166
	colDlgBtnBorder      = 0xFF2B2D42
	colDlgDangerHover    = 0xFFFFD6D6
	colDlgSwitchOffARGB  = 0xFFCBD5E1
	colDlgTextRGB        = 0x2B2D42
	colDlgMutedRGB       = 0x64748B
	colDlgErrRGB         = 0xDC2626
)

type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// OpenExeFileDialog opens the native Windows *.exe file picker without changing cwd.
func OpenExeFileDialog(owner windows.Handle) (string, bool) {
	fileBuf := make([]uint16, 1024)
	filter := []uint16{}
	filter = append(filter, utf16Str("Ứng dụng (*.exe)")...)
	filter = append(filter, 0)
	filter = append(filter, utf16Str("*.exe")...)
	filter = append(filter, 0)
	filter = append(filter, utf16Str("Tất cả file (*.*)")...)
	filter = append(filter, 0)
	filter = append(filter, utf16Str("*.*")...)
	filter = append(filter, 0, 0)

	titlePtr, _ := windows.UTF16PtrFromString("Chọn file .exe chặn Auto-Sleep")
	ofn := openFileNameW{
		lStructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner:   uintptr(owner),
		lpstrFilter: &filter[0],
		lpstrFile:   &fileBuf[0],
		nMaxFile:    uint32(len(fileBuf)),
		lpstrTitle:  titlePtr,
		flags:       ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir | ofnHideReadOnly,
	}
	ret, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		return "", false
	}
	selected := strings.TrimSpace(windows.UTF16ToString(fileBuf))
	if selected == "" {
		return "", false
	}
	return filepath.Base(selected), true
}

func getWindowText(hwnd uintptr) string {
	length, _, _ := procSendMessageW.Call(hwnd, wmGetTextLen, 0, 0)
	if length == 0 {
		return ""
	}
	buf := make([]uint16, int(length)+2)
	_, _, _ = procSendMessageW.Call(hwnd, wmGetText, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	return strings.TrimSpace(windows.UTF16ToString(buf))
}

func ptInRect(rc RectI, x, y int32) bool {
	return x >= rc.Left && x < rc.Right && y >= rc.Top && y < rc.Bottom
}

type dlgEditField struct {
	id      int
	label   string
	boxRect RectI
	hwnd    uintptr
}

type settingsDialogState struct {
	hwnd         windows.Handle
	owner        windows.Handle
	dpi          uint32
	clientW      int32
	clientH      int32
	fontName     string
	fontTitle    uintptr
	fontRegular  uintptr
	fontSmall    uintptr
	fontBold     uintptr
	editBrush    uintptr
	cfg          shared.Config
	apps         []shared.SleepBlockApp
	respectApps  bool
	fields       map[int]*dlgEditField
	focusedID    int
	card1Rect    RectI
	card2Rect    RectI
	card3Rect    RectI
	switchRect   RectI
	listRect     RectI
	btnAddRun    RectI
	btnAddExe    RectI
	btnSave      RectI
	btnCancel    RectI
	hoverKey     string // "save", "cancel", "addRun", "addExe", "switch", "chk:N", "del:N"
	scrollOffset int32
	errMsg       string
	onSave       func(updated shared.Config, schedChanged bool)
	tracking     bool
}

var (
	settingsDlgMu     sync.Mutex
	activeSettingsDlg *settingsDialogState
	settingsClassOnce sync.Once
	settingsClassErr  error
	settingsWndProcCB = syscall.NewCallback(settingsDialogWndProc)
)

const settingsDialogClassName = "MSRewardsDarkSettingsDialog"

func ensureSettingsDialogClass() error {
	settingsClassOnce.Do(func() {
		classPtr, _ := windows.UTF16PtrFromString(settingsDialogClassName)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		hCursor, _, _ := procLoadCursorW.Call(0, 32512)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   settingsWndProcCB,
			hInstance:     hInst,
			hCursor:       hCursor,
			lpszClassName: classPtr,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			settingsClassErr = fmt.Errorf("RegisterClassExW failed: %w", err)
		}
	})
	return settingsClassErr
}

func (d *settingsDialogState) s(px int32) int32 {
	return scalePx(px, d.dpi)
}

func (d *settingsDialogState) createEdit(id int, initial string, box RectI) uintptr {
	cls, _ := windows.UTF16PtrFromString("EDIT")
	txt, _ := windows.UTF16PtrFromString(initial)
	hInst, _, _ := procGetModuleHandleW.Call(0)
	padX := d.s(9)
	padY := d.s(6)
	ctrl, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(txt)),
		wsChild|wsVisible|wsTabStop|esAutoHScroll,
		uintptr(uint32(box.Left+padX)),
		uintptr(uint32(box.Top+padY)),
		uintptr(uint32(box.Right-box.Left-padX*2)),
		uintptr(uint32(box.Bottom-box.Top-padY*2)),
		uintptr(d.hwnd),
		uintptr(id),
		hInst,
		0,
	)
	if ctrl != 0 && d.fontRegular != 0 {
		_, _, _ = procSendMessageW.Call(ctrl, wmSetFont, d.fontRegular, 1)
	}
	return ctrl
}

func (d *settingsDialogState) rowHeight() int32 {
	return d.s(30)
}

func (d *settingsDialogState) maxScroll() int32 {
	contentH := int32(len(d.apps)) * d.rowHeight()
	viewH := d.listRect.Bottom - d.listRect.Top - d.s(4)
	if contentH <= viewH {
		return 0
	}
	return contentH - viewH
}

func (d *settingsDialogState) clampScroll() {
	ms := d.maxScroll()
	if d.scrollOffset < 0 {
		d.scrollOffset = 0
	}
	if d.scrollOffset > ms {
		d.scrollOffset = ms
	}
}

func (d *settingsDialogState) addOrEnableApp(exe string) {
	clean := strings.TrimSpace(filepath.Base(exe))
	if clean == "" || clean == "." {
		return
	}
	for i := range d.apps {
		if strings.EqualFold(d.apps[i].Exe, clean) {
			d.apps[i].Enabled = true
			d.errMsg = ""
			_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
			return
		}
	}
	d.apps = append(d.apps, shared.SleepBlockApp{Exe: clean, Enabled: true})
	d.errMsg = ""
	d.scrollOffset = d.maxScroll()
	_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
}

func (d *settingsDialogState) hitTest(x, y int32) string {
	if ptInRect(d.btnSave, x, y) {
		return "save"
	}
	if ptInRect(d.btnCancel, x, y) {
		return "cancel"
	}
	if ptInRect(d.btnAddRun, x, y) {
		return "addRun"
	}
	if ptInRect(d.btnAddExe, x, y) {
		return "addExe"
	}
	if ptInRect(d.switchRect, x, y) {
		return "switch"
	}
	if ptInRect(d.listRect, x, y) {
		rh := d.rowHeight()
		relY := y - (d.listRect.Top + d.s(2)) + d.scrollOffset
		if relY >= 0 {
			idx := int(relY / rh)
			if idx >= 0 && idx < len(d.apps) {
				delLeft := d.listRect.Right - d.s(30)
				if x >= delLeft && x <= d.listRect.Right-d.s(4) {
					return fmt.Sprintf("del:%d", idx)
				}
				return fmt.Sprintf("chk:%d", idx)
			}
		}
	}
	return ""
}

func (d *settingsDialogState) drawButton(g uintptr, memDC uintptr, rc RectI, text string, accent, hovered bool) {
	var fill, border uint32
	if accent {
		fill = colDlgAccentARGB
		if hovered {
			fill = colDlgAccentHover
		}
		border = fill
	} else {
		fill = colDlgBtnARGB
		if hovered {
			fill = colDlgBtnHover
		}
		border = colDlgBtnBorder
	}
	gpDrawRoundedRectBorder(g, fill, border, rc.Left, rc.Top, rc.Right-rc.Left, rc.Bottom-rc.Top, d.s(6))

	_, _ = g, memDC
	// Text rendered in GDI pass via drawButtonText
}

func (d *settingsDialogState) drawText(hdc uintptr, font uintptr, rgb uint32, text string, rc RectI, flags uintptr) {
	old, _, _ := procSelectObject.Call(hdc, font)
	_, _, _ = procSetTextColor.Call(hdc, rgbToColorRef(rgb))
	ptr, _ := windows.UTF16PtrFromString(text)
	r := rc
	_, _, _ = procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags|dtNoPrefix)
	_, _, _ = procSelectObject.Call(hdc, old)
}

func (d *settingsDialogState) paint() {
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

	var g uintptr
	if st, _, _ := procGdipCreateFromHDC.Call(memDC, uintptr(unsafe.Pointer(&g))); st == 0 && g != 0 {
		_, _, _ = procGdipSetSmoothingMode.Call(g, gpSmoothingAntiAlias)
		_, _, _ = procGdipSetPixelOffsetMode.Call(g, gpPixelOffsetHalf)
		_, _, _ = procGdipGraphicsClear.Call(g, colDlgBgARGB)

		// 3 Dark Cards
		for _, c := range []RectI{d.card1Rect, d.card2Rect, d.card3Rect} {
			gpDrawRoundedRectBorder(g, colDlgCardARGB, colDlgCardBorderARGB, c.Left, c.Top, c.Right-c.Left, c.Bottom-c.Top, d.s(8))
		}

		// Input rounded borders
		for id, f := range d.fields {
			bCol := uint32(colDlgInputBorder)
			if id == d.focusedID {
				bCol = colDlgInputFocus
			}
			b := f.boxRect
			gpDrawRoundedRectBorder(g, colDlgInputBgARGB, bCol, b.Left, b.Top, b.Right-b.Left, b.Bottom-b.Top, d.s(5))
		}

		// Toggle switch for respect_running_apps
		swTrack := uint32(colDlgSwitchOffARGB)
		if d.respectApps {
			swTrack = colDlgAccentARGB
		}
		swW := d.s(40)
		swH := d.s(20)
		swX := d.switchRect.Right - swW
		swY := d.switchRect.Top + (d.switchRect.Bottom-d.switchRect.Top-swH)/2
		gpFillRoundedRect(g, swTrack, swX, swY, swW, swH, swH/2)
		knobR := d.s(7)
		knobX := swX + d.s(10)
		if d.respectApps {
			knobX = swX + swW - d.s(10)
		}
		gpFillCircle(g, 0xFFFFFFFF, knobX, swY+swH/2, knobR)

		// App list container
		lr := d.listRect
		gpDrawRoundedRectBorder(g, colDlgListBgARGB, colDlgListBorder, lr.Left, lr.Top, lr.Right-lr.Left, lr.Bottom-lr.Top, d.s(6))

		// Visible rows
		rh := d.rowHeight()
		for i, a := range d.apps {
			rowTop := lr.Top + d.s(2) + int32(i)*rh - d.scrollOffset
			rowBot := rowTop + rh
			if rowBot <= lr.Top+d.s(2) || rowTop >= lr.Bottom-d.s(2) {
				continue
			}
			if d.hoverKey == fmt.Sprintf("chk:%d", i) {
				gpFillRoundedRect(g, 0xFF333333, lr.Left+d.s(4), rowTop+d.s(2), lr.Right-lr.Left-d.s(8), rh-d.s(4), d.s(4))
			}
			// Checkbox
			cbSz := d.s(15)
			cbX := lr.Left + d.s(10)
			cbY := rowTop + (rh-cbSz)/2
			if a.Enabled {
				gpFillRoundedRect(g, colDlgAccentARGB, cbX, cbY, cbSz, cbSz, d.s(3))
				drawCheckmarkVector(g, 0xFFFFFFFF, cbX+d.s(2), cbY+d.s(2), cbSz-d.s(4), float64(d.s(15))/10.0)
			} else {
				gpDrawRoundedRectBorder(g, colDlgInputBgARGB, 0xFF666666, cbX, cbY, cbSz, cbSz, d.s(3))
			}

			// Delete × button
			delRc := RectI{Left: lr.Right - d.s(28), Top: rowTop + d.s(3), Right: lr.Right - d.s(6), Bottom: rowBot - d.s(3)}
			if d.hoverKey == fmt.Sprintf("del:%d", i) {
				gpFillRoundedRect(g, colDlgDangerHover, delRc.Left, delRc.Top, delRc.Right-delRc.Left, delRc.Bottom-delRc.Top, d.s(4))
			}
			drawCloseXVector(g, 0xFF9A9A9A, (delRc.Left+delRc.Right)/2, (delRc.Top+delRc.Bottom)/2, d.s(4), float64(d.s(13))/10.0)
		}

		// Buttons
		d.drawButton(g, memDC, d.btnAddRun, "+ App đang mở", false, d.hoverKey == "addRun")
		d.drawButton(g, memDC, d.btnAddExe, "+ Chọn file .exe", false, d.hoverKey == "addExe")
		d.drawButton(g, memDC, d.btnSave, "Lưu", true, d.hoverKey == "save")
		d.drawButton(g, memDC, d.btnCancel, "Hủy", false, d.hoverKey == "cancel")

		_, _, _ = procGdipDeleteGraphics.Call(g)
	}

	// ClearType text pass
	_, _, _ = procSetBkMode.Call(memDC, transparentBk)
	d.drawText(memDC, d.fontTitle, colDlgTextRGB, "Lịch chạy & Khung giờ",
		RectI{Left: d.card1Rect.Left + d.s(14), Top: d.card1Rect.Top + d.s(10), Right: d.card1Rect.Right - d.s(14), Bottom: d.card1Rect.Top + d.s(30)},
		dtLeft|dtVCenter|dtSingleLine)
	d.drawText(memDC, d.fontTitle, colDlgTextRGB, "Tự động ngủ & Khẩn cấp",
		RectI{Left: d.card2Rect.Left + d.s(14), Top: d.card2Rect.Top + d.s(10), Right: d.card2Rect.Right - d.s(14), Bottom: d.card2Rect.Top + d.s(30)},
		dtLeft|dtVCenter|dtSingleLine)
	d.drawText(memDC, d.fontTitle, colDlgTextRGB, "Danh sách App chặn Auto-Sleep",
		RectI{Left: d.card3Rect.Left + d.s(14), Top: d.card3Rect.Top + d.s(11), Right: d.btnAddRun.Left - d.s(8), Bottom: d.card3Rect.Top + d.s(33)},
		dtLeft|dtVCenter|dtSingleLine)

	// Field labels
	for _, f := range d.fields {
		lrc := RectI{Left: f.boxRect.Left, Top: f.boxRect.Top - d.s(19), Right: f.boxRect.Right, Bottom: f.boxRect.Top - d.s(2)}
		d.drawText(memDC, d.fontSmall, colDlgMutedRGB, f.label, lrc, dtLeft|dtVCenter|dtSingleLine)
	}

	// Toggle switch label
	d.drawText(memDC, d.fontRegular, colDlgTextRGB, "Chặn ngủ khi app đang mở",
		RectI{Left: d.switchRect.Left, Top: d.switchRect.Top, Right: d.switchRect.Right - d.s(48), Bottom: d.switchRect.Bottom},
		dtLeft|dtVCenter|dtSingleLine)

	// List item text
	lr := d.listRect
	if len(d.apps) == 0 {
		d.drawText(memDC, d.fontSmall, colDlgMutedRGB, "Chưa có ứng dụng nào. Nhấn \"+ App đang mở\" hoặc \"+ Chọn file .exe\".", lr, dtLeft|dtVCenter|dtSingleLine)
	} else {
		rh := d.rowHeight()
		for i, a := range d.apps {
			rowTop := lr.Top + d.s(2) + int32(i)*rh - d.scrollOffset
			rowBot := rowTop + rh
			if rowBot <= lr.Top+d.s(2) || rowTop >= lr.Bottom-d.s(2) {
				continue
			}
			col := uint32(colDlgTextRGB)
			if !a.Enabled {
				col = colDlgMutedRGB
			}
			d.drawText(memDC, d.fontRegular, col, a.Exe,
				RectI{Left: lr.Left + d.s(32), Top: rowTop, Right: lr.Right - d.s(34), Bottom: rowBot},
				dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
		}
	}

	// Button labels (DT_CENTER = 1)
	d.drawText(memDC, d.fontSmall, colDlgTextRGB, "+ App đang mở", d.btnAddRun, 1|dtVCenter|dtSingleLine)
	d.drawText(memDC, d.fontSmall, colDlgTextRGB, "+ Chọn file .exe", d.btnAddExe, 1|dtVCenter|dtSingleLine)
	d.drawText(memDC, d.fontBold, 0xFFFFFF, "Lưu", d.btnSave, 1|dtVCenter|dtSingleLine)
	d.drawText(memDC, d.fontRegular, colDlgTextRGB, "Hủy", d.btnCancel, 1|dtVCenter|dtSingleLine)

	// Inline validation error message
	if d.errMsg != "" {
		d.drawText(memDC, d.fontSmall, colDlgErrRGB, d.errMsg,
			RectI{Left: d.s(18), Top: d.btnSave.Top, Right: d.btnSave.Left - d.s(12), Bottom: d.btnSave.Bottom},
			dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
	}

	_, _, _ = procBitBlt.Call(hdc, 0, 0, uintptr(uint32(w)), uintptr(uint32(h)), memDC, 0, 0, 0x00CC0020)
}

func (d *settingsDialogState) handleSave() {
	aStart := getWindowText(d.fields[dlgCtrlActiveStart].hwnd)
	aEnd := getWindowText(d.fields[dlgCtrlActiveEnd].hwnd)
	sStart := getWindowText(d.fields[dlgCtrlSchedStart].hwnd)
	if _, _, ok := shared.ValidateHHMM(aStart); !ok {
		d.errMsg = "Giờ bắt đầu phải có dạng HH:MM (vd: 07:00)."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}
	if _, _, ok := shared.ValidateHHMM(aEnd); !ok {
		d.errMsg = "Giờ kết thúc phải có dạng HH:MM (vd: 22:30)."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}
	if _, _, ok := shared.ValidateHHMM(sStart); !ok {
		d.errMsg = "Giờ chạy đầu tiên phải có dạng HH:MM (vd: 07:05)."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}
	sInt, err1 := strconv.Atoi(getWindowText(d.fields[dlgCtrlSchedInt].hwnd))
	if err1 != nil || sInt < 5 || sInt > 1440 {
		d.errMsg = "Chu kỳ lịch phải từ 5 đến 1440 phút."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}
	waitSec, err2 := strconv.Atoi(getWindowText(d.fields[dlgCtrlSleepWait].hwnd))
	if err2 != nil || waitSec < 1 || waitSec > 3600 {
		d.errMsg = "Thời gian chờ rảnh phải từ 1 đến 3600 giây."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}
	maxEm, err3 := strconv.Atoi(getWindowText(d.fields[dlgCtrlMaxEmergency].hwnd))
	if err3 != nil || maxEm < 1 || maxEm > 50 {
		d.errMsg = "Số vòng khẩn cấp phải từ 1 đến 50."
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		return
	}

	updated := d.cfg
	schedChanged := updated.ScheduleStart != sStart || updated.ScheduleIntervalMin != sInt
	updated.ActiveStart = aStart
	updated.ActiveEnd = aEnd
	updated.ScheduleStart = sStart
	updated.ScheduleIntervalMin = sInt
	updated.AutoSleepWaitSec = waitSec
	updated.MaxEmergencyRounds = maxEm
	updated.RespectRunningApps = d.respectApps
	updated.SleepBlockApps = shared.NormalizeSleepBlockApps(d.apps)
	updated = shared.NormalizeConfig(updated)

	onSave := d.onSave
	_, _, _ = procDestroyWindow.Call(uintptr(d.hwnd))
	if onSave != nil {
		onSave(updated, schedChanged)
	}
}

func (d *settingsDialogState) handleClick(x, y int32) {
	hit := d.hitTest(x, y)
	// Clicking an input border focuses its edit control
	for _, f := range d.fields {
		if ptInRect(f.boxRect, x, y) {
			_, _, _ = procSetFocus.Call(f.hwnd)
			return
		}
	}
	switch {
	case hit == "save":
		d.handleSave()
	case hit == "cancel":
		_, _, _ = procDestroyWindow.Call(uintptr(d.hwnd))
	case hit == "switch":
		d.respectApps = !d.respectApps
		_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
	case hit == "addExe":
		if exeName, ok := OpenExeFileDialog(d.hwnd); ok {
			d.addOrEnableApp(exeName)
		}
	case hit == "addRun":
		running := shared.ListVisibleWindowApps()
		items := make([]DarkMenuItem, 0, maxInt(1, len(running)))
		if len(running) == 0 {
			items = append(items, DarkMenuItem{Label: "(Không tìm thấy app đang mở)", Disabled: true})
		} else {
			for _, exe := range running {
				exeCopy := exe
				items = append(items, DarkMenuItem{
					Label:   exeCopy,
					OnClick: func() { d.addOrEnableApp(exeCopy) },
				})
			}
		}
		var wr RectI
		_, _, _ = procGetWindowRect.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&wr)))
		var cr RectI
		_, _, _ = procGetClientRect.Call(uintptr(d.hwnd), uintptr(unsafe.Pointer(&cr)))
		// Approximate screen origin of client area using bottom-right alignment
		originX := wr.Right - (cr.Right - cr.Left) - d.s(8)
		originY := wr.Bottom - (cr.Bottom - cr.Top) - d.s(8)
		ShowDarkPopupMenu(d.hwnd, originX+d.btnAddRun.Left, originY+d.btnAddRun.Bottom+d.s(2), items, DarkPopupOptions{TriggerMsg: "SETTINGS_ADD_RUNNING"})
	case strings.HasPrefix(hit, "chk:"):
		idx, _ := strconv.Atoi(strings.TrimPrefix(hit, "chk:"))
		if idx >= 0 && idx < len(d.apps) {
			d.apps[idx].Enabled = !d.apps[idx].Enabled
			_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		}
	case strings.HasPrefix(hit, "del:"):
		idx, _ := strconv.Atoi(strings.TrimPrefix(hit, "del:"))
		if idx >= 0 && idx < len(d.apps) {
			d.apps = append(d.apps[:idx], d.apps[idx+1:]...)
			d.clampScroll()
			_, _, _ = procInvalidateRect.Call(uintptr(d.hwnd), 0, 0)
		}
	}
}

func settingsDialogWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	settingsDlgMu.Lock()
	d := activeSettingsDlg
	settingsDlgMu.Unlock()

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
	case wmCtlColorEdit:
		_, _, _ = procSetTextColor.Call(wParam, rgbToColorRef(colDlgTextRGB))
		_, _, _ = procSetBkColor.Call(wParam, rgbToColorRef(0xF8FAFC))
		return d.editBrush
	case wmCommand:
		notifyCode := (wParam >> 16) & 0xFFFF
		ctrlID := int(wParam & 0xFFFF)
		if notifyCode == enSetFocus {
			d.focusedID = ctrlID
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		} else if notifyCode == enKillFocus && d.focusedID == ctrlID {
			d.focusedID = 0
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0
	case wmMouseMove:
		if !d.tracking {
			tme := trackMouseEventStruct{cbSize: uint32(unsafe.Sizeof(trackMouseEventStruct{})), dwFlags: tmeLeave, hwndTrack: hwnd}
			_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			d.tracking = true
		}
		mx := int32(int16(lParam & 0xFFFF))
		my := int32(int16((lParam >> 16) & 0xFFFF))
		hit := d.hitTest(mx, my)
		if hit != d.hoverKey {
			d.hoverKey = hit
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
		d.handleClick(mx, my)
		return 0
	case wmMouseWheel:
		delta := int16((wParam >> 16) & 0xFFFF)
		if delta > 0 {
			d.scrollOffset -= d.rowHeight()
		} else if delta < 0 {
			d.scrollOffset += d.rowHeight()
		}
		d.clampScroll()
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return 0
	case wmKeyDown:
		if wParam == vkEscape {
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		}
	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		settingsDlgMu.Lock()
		if activeSettingsDlg == d {
			for _, f := range []*uintptr{&d.fontTitle, &d.fontRegular, &d.fontSmall, &d.fontBold, &d.editBrush} {
				if *f != 0 {
					_, _, _ = procDeleteObject.Call(*f)
					*f = 0
				}
			}
			activeSettingsDlg = nil
		}
		settingsDlgMu.Unlock()
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// ShowSettingsDialog opens the Windows 11 Dark Mode rounded detailed settings dialog.
func ShowSettingsDialog(owner windows.Handle, cfg shared.Config, onSave func(updated shared.Config, schedChanged bool)) {
	defer logPanicRecover("ShowSettingsDialog")
	settingsDlgMu.Lock()
	if activeSettingsDlg != nil && activeSettingsDlg.hwnd != 0 {
		existing := activeSettingsDlg.hwnd
		settingsDlgMu.Unlock()
		_, _, _ = procSetForegroundWindow.Call(uintptr(existing))
		return
	}
	settingsDlgMu.Unlock()

	if err := ensureSettingsDialogClass(); err != nil {
		logTrayf("ShowSettingsDialog class error: %v", err)
		return
	}

	dpi := getDpiForWindow(owner)
	fontName := resolveUIFontName()
	appsCopy := make([]shared.SleepBlockApp, len(cfg.SleepBlockApps))
	copy(appsCopy, cfg.SleepBlockApps)

	d := &settingsDialogState{
		owner:       owner,
		dpi:         dpi,
		fontName:    fontName,
		fontTitle:   createClearTypeFont(fontName, scalePx(14, dpi), fwSemiBold),
		fontRegular: createClearTypeFont(fontName, scalePx(13, dpi), fwNormal),
		fontSmall:   createClearTypeFont(fontName, scalePx(12, dpi), fwNormal),
		fontBold:    createClearTypeFont(fontName, scalePx(13, dpi), fwSemiBold),
		cfg:         cfg,
		apps:        appsCopy,
		respectApps: cfg.RespectRunningApps,
		fields:      make(map[int]*dlgEditField),
		onSave:      onSave,
	}
	d.editBrush, _, _ = procCreateSolidBrush.Call(rgbToColorRef(0xF8FAFC))

	d.clientW = d.s(540)
	d.clientH = d.s(548)
	pad := d.s(16)
	cardW := d.clientW - pad*2
	colGap := d.s(14)
	fieldW := (cardW - d.s(28) - colGap) / 2
	inputH := d.s(30)

	// Card 1: Schedule & Active Hours
	d.card1Rect = RectI{Left: pad, Top: pad, Right: pad + cardW, Bottom: pad + d.s(154)}
	c1x1 := d.card1Rect.Left + d.s(14)
	c1x2 := c1x1 + fieldW + colGap
	r1y := d.card1Rect.Top + d.s(56)
	r2y := r1y + d.s(56)
	d.fields[dlgCtrlActiveStart] = &dlgEditField{id: dlgCtrlActiveStart, label: "Giờ bắt đầu (HH:MM)", boxRect: RectI{Left: c1x1, Top: r1y, Right: c1x1 + fieldW, Bottom: r1y + inputH}}
	d.fields[dlgCtrlActiveEnd] = &dlgEditField{id: dlgCtrlActiveEnd, label: "Giờ kết thúc (HH:MM)", boxRect: RectI{Left: c1x2, Top: r1y, Right: c1x2 + fieldW, Bottom: r1y + inputH}}
	d.fields[dlgCtrlSchedStart] = &dlgEditField{id: dlgCtrlSchedStart, label: "Giờ chạy đầu tiên (HH:MM)", boxRect: RectI{Left: c1x1, Top: r2y, Right: c1x1 + fieldW, Bottom: r2y + inputH}}
	d.fields[dlgCtrlSchedInt] = &dlgEditField{id: dlgCtrlSchedInt, label: "Chu kỳ Task Scheduler (phút)", boxRect: RectI{Left: c1x2, Top: r2y, Right: c1x2 + fieldW, Bottom: r2y + inputH}}

	// Card 2: Auto-Sleep & Emergency
	c2Top := d.card1Rect.Bottom + d.s(12)
	d.card2Rect = RectI{Left: pad, Top: c2Top, Right: pad + cardW, Bottom: c2Top + d.s(132)}
	c2y := d.card2Rect.Top + d.s(56)
	d.fields[dlgCtrlSleepWait] = &dlgEditField{id: dlgCtrlSleepWait, label: "Chờ rảnh trước khi ngủ (giây)", boxRect: RectI{Left: c1x1, Top: c2y, Right: c1x1 + fieldW, Bottom: c2y + inputH}}
	d.fields[dlgCtrlMaxEmergency] = &dlgEditField{id: dlgCtrlMaxEmergency, label: "Số vòng tối đa khẩn cấp", boxRect: RectI{Left: c1x2, Top: c2y, Right: c1x2 + fieldW, Bottom: c2y + inputH}}
	d.switchRect = RectI{Left: c1x1, Top: c2y + inputH + d.s(10), Right: d.card2Rect.Right - d.s(14), Bottom: d.card2Rect.Bottom - d.s(10)}

	// Card 3: Sleep-block apps visual list
	c3Top := d.card2Rect.Bottom + d.s(12)
	d.card3Rect = RectI{Left: pad, Top: c3Top, Right: pad + cardW, Bottom: c3Top + d.s(164)}
	d.btnAddExe = RectI{Left: d.card3Rect.Right - d.s(118), Top: d.card3Rect.Top + d.s(9), Right: d.card3Rect.Right - d.s(14), Bottom: d.card3Rect.Top + d.s(35)}
	d.btnAddRun = RectI{Left: d.btnAddExe.Left - d.s(112), Top: d.btnAddExe.Top, Right: d.btnAddExe.Left - d.s(8), Bottom: d.btnAddExe.Bottom}
	d.listRect = RectI{Left: c1x1, Top: d.card3Rect.Top + d.s(44), Right: d.card3Rect.Right - d.s(14), Bottom: d.card3Rect.Bottom - d.s(12)}

	// Footer
	btnY := d.card3Rect.Bottom + d.s(14)
	btnH := d.s(32)
	d.btnCancel = RectI{Left: d.clientW - pad - d.s(86), Top: btnY, Right: d.clientW - pad, Bottom: btnY + btnH}
	d.btnSave = RectI{Left: d.btnCancel.Left - d.s(96), Top: btnY, Right: d.btnCancel.Left - d.s(10), Bottom: btnY + btnH}

	settingsDlgMu.Lock()
	activeSettingsDlg = d
	settingsDlgMu.Unlock()

	classPtr, _ := windows.UTF16PtrFromString(settingsDialogClassName)
	titlePtr, _ := windows.UTF16PtrFromString("Cài đặt chi tiết — Công cụ kiếm tiền tiêu vặt")
	hInst, _, _ := procGetModuleHandleW.Call(0)

	// Center window inside monitor work area
	wa := getMonitorWorkAreaForWindow(owner)
	winW := d.clientW + d.s(16)
	winH := d.clientH + d.s(39)
	wx := wa.Left + (wa.Right-wa.Left-winW)/2
	wy := wa.Top + (wa.Bottom-wa.Top-winH)/2

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlapped|wsCaption|wsSysMenu,
		uintptr(uint32(wx)), uintptr(uint32(wy)),
		uintptr(uint32(winW)), uintptr(uint32(winH)),
		uintptr(owner), 0, hInst, 0,
	)
	if hwnd == 0 {
		settingsDlgMu.Lock()
		activeSettingsDlg = nil
		settingsDlgMu.Unlock()
		return
	}
	d.hwnd = windows.Handle(hwnd)
	applyDarkWindowChrome(d.hwnd, true)

	// Resize so actual client area matches d.clientW x d.clientH precisely
	var cr RectI
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
	var wr RectI
	_, _, _ = procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	extraW := (wr.Right - wr.Left) - (cr.Right - cr.Left)
	extraH := (wr.Bottom - wr.Top) - (cr.Bottom - cr.Top)
	finalW := d.clientW + extraW
	finalH := d.clientH + extraH
	wx = wa.Left + (wa.Right-wa.Left-finalW)/2
	wy = wa.Top + (wa.Bottom-wa.Top-finalH)/2
	_, _, _ = procMoveWindow.Call(hwnd, uintptr(uint32(wx)), uintptr(uint32(wy)), uintptr(uint32(finalW)), uintptr(uint32(finalH)), 0)

	// Create dark borderless Edit controls
	d.fields[dlgCtrlActiveStart].hwnd = d.createEdit(dlgCtrlActiveStart, cfg.ActiveStart, d.fields[dlgCtrlActiveStart].boxRect)
	d.fields[dlgCtrlActiveEnd].hwnd = d.createEdit(dlgCtrlActiveEnd, cfg.ActiveEnd, d.fields[dlgCtrlActiveEnd].boxRect)
	d.fields[dlgCtrlSchedStart].hwnd = d.createEdit(dlgCtrlSchedStart, cfg.ScheduleStart, d.fields[dlgCtrlSchedStart].boxRect)
	d.fields[dlgCtrlSchedInt].hwnd = d.createEdit(dlgCtrlSchedInt, strconv.Itoa(cfg.ScheduleIntervalMin), d.fields[dlgCtrlSchedInt].boxRect)
	d.fields[dlgCtrlSleepWait].hwnd = d.createEdit(dlgCtrlSleepWait, strconv.Itoa(cfg.AutoSleepWaitSec), d.fields[dlgCtrlSleepWait].boxRect)
	d.fields[dlgCtrlMaxEmergency].hwnd = d.createEdit(dlgCtrlMaxEmergency, strconv.Itoa(cfg.MaxEmergencyRounds), d.fields[dlgCtrlMaxEmergency].boxRect)

	_, _, _ = procShowWindow.Call(hwnd, swShow)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}
