package main

import (
	"fmt"
	"strings"

	"ms-rewards-supervisor/internal/shared"
)

// RectI helper for pure cross-platform positioning tests.
// Note: dpi_dwm_windows.go defines RectI on Windows; guard via build tag if ever cross-compiled.

const (
	submenuOpenDelay      = 110
	submenuCloseSafeDelay = 220
	submenuCloseFastDelay = 100
)

// PointI represents an integer screen or client point.
type PointI struct {
	X int32
	Y int32
}

func triSign(p1, p2, p3 PointI) int64 {
	return int64(p1.X-p3.X)*int64(p2.Y-p3.Y) - int64(p2.X-p3.X)*int64(p1.Y-p3.Y)
}

func pointInTriangle(pt, a, b, c PointI) bool {
	d1 := triSign(pt, a, b)
	d2 := triSign(pt, b, c)
	d3 := triSign(pt, c, a)
	hasNeg := (d1 < 0) || (d2 < 0) || (d3 < 0)
	hasPos := (d1 > 0) || (d2 > 0) || (d3 > 0)
	return !(hasNeg && hasPos)
}

// IsMovingTowardSubmenu reports whether cursor movement from prevPt to curPt travels
// horizontally inside the safe triangle pointing toward the open submenu window.
func IsMovingTowardSubmenu(prevPt, curPt PointI, subRect RectI) bool {
	dx := curPt.X - prevPt.X
	if subRect.Right <= subRect.Left || subRect.Bottom <= subRect.Top {
		return false
	}
	var edgeX int32
	if subRect.Right <= prevPt.X+8 {
		// Submenu is to the LEFT of the parent menu
		if dx >= -1 {
			return false
		}
		edgeX = subRect.Right
	} else if subRect.Left >= prevPt.X-8 {
		// Submenu is to the RIGHT of the parent menu
		if dx <= 1 {
			return false
		}
		edgeX = subRect.Left
	} else {
		return false
	}
	b := PointI{X: edgeX, Y: subRect.Top - 16}
	c := PointI{X: edgeX, Y: subRect.Bottom + 16}
	return pointInTriangle(curPt, prevPt, b, c)
}

// DecideSubmenuHoverAction returns the submenu timer transition for a parent row hover change.
func DecideSubmenuHoverAction(idx, openSubIdx int, hasSubmenu, disabled, inSafeTriangle bool) (action string, delayMs uint32) {
	if openSubIdx >= 0 && idx == openSubIdx {
		return "KEEP", 0
	}
	if idx >= 0 && hasSubmenu && !disabled && idx != openSubIdx {
		return "OPEN_NEW", submenuOpenDelay
	}
	if openSubIdx >= 0 {
		if inSafeTriangle {
			return "CLOSE_DELAYED", submenuCloseSafeDelay
		}
		return "CLOSE_DELAYED", submenuCloseFastDelay
	}
	return "NONE", 0
}

// MenuHeaderData carries rich progress card metrics rendered in the dark glass menu header.
type MenuHeaderData struct {
	StatusLabel string
	IconState   string
	Points      int
	PCCur       int
	PCMax       int
	MobileCur   int
	MobileMax   int
	EdgeMin     int
	EdgeMax     int
	VSDone      bool
	AppDone     bool
}

func taskbarBottomGap(dpi uint32) int32 {
	if dpi >= 120 {
		return 8
	}
	if dpi <= 96 {
		return 6
	}
	gap := int32(6 + (dpi-96)/12)
	if gap < 6 {
		gap = 6
	}
	if gap > 8 {
		gap = 8
	}
	return gap
}

func absInt32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func scalePxPure(px int32, dpi uint32) int32 {
	if dpi == 0 {
		dpi = 96
	}
	return (px*int32(dpi) + 48) / 96
}

// ComputeRootMenuPosForContext positions the root popup in physical pixels on the target monitor.
// When opened from the bottom taskbar tray area, the menu bottom locks 6-8px above rcWork.Bottom.
func ComputeRootMenuPosForContext(cursorX, cursorY int32, iconRect *RectI, w, h int32, dpi uint32, workArea RectI, fromTray bool) (int32, int32, bool) {
	const edgePad int32 = 8
	bottomGap := taskbarBottomGap(dpi)
	threshold := scalePxPure(80, dpi)

	nearTaskbar := fromTray && (cursorY >= workArea.Bottom-threshold ||
		(iconRect != nil && iconRect.Right > iconRect.Left && iconRect.Bottom >= workArea.Bottom-threshold))

	// Also anchor cleanly above taskbar when opening from the Windows 11 '^' overflow flyout
	// in the bottom-right corner (where iconRect sits ~100-220px above rcWork.Bottom).
	overflowY := workArea.Bottom - scalePxPure(260, dpi)
	overflowX := workArea.Right - scalePxPure(420, dpi)
	inOverflowZone := fromTray && ((cursorY >= overflowY && cursorX >= overflowX) ||
		(iconRect != nil && iconRect.Right > iconRect.Left && iconRect.Bottom >= overflowY && iconRect.Right >= overflowX))

	anchorX := cursorX
	if iconRect != nil && iconRect.Right > iconRect.Left && iconRect.Bottom > iconRect.Top {
		icx := (iconRect.Left + iconRect.Right) / 2
		if absInt32(icx-cursorX) <= 200 {
			anchorX = icx
		}
	}

	if nearTaskbar || inOverflowZone {
		y := workArea.Bottom - bottomGap - h
		if y < workArea.Top+edgePad {
			y = workArea.Top + edgePad
		}
		x := anchorX - w/2
		if x+w > workArea.Right-edgePad {
			x = workArea.Right - edgePad - w
		}
		if x < workArea.Left+edgePad {
			x = workArea.Left + edgePad
		}
		return x, y, true
	}

	x := cursorX + 4
	y := cursorY + 4
	if x+w > workArea.Right-edgePad {
		x = cursorX - 4 - w
	}
	if y+h > workArea.Bottom-edgePad {
		y = cursorY - 4 - h
	}
	if x+w > workArea.Right-edgePad {
		x = workArea.Right - edgePad - w
	}
	if x < workArea.Left+edgePad {
		x = workArea.Left + edgePad
	}
	if y+h > workArea.Bottom-edgePad {
		y = workArea.Bottom - edgePad - h
	}
	if y < workArea.Top+edgePad {
		y = workArea.Top + edgePad
	}
	return x, y, y < cursorY
}

// ComputeRootMenuPos places a root popup menu anchored at (cx, cy) strictly within workArea.
func ComputeRootMenuPos(cx, cy, w, h int32, workArea RectI) (int32, int32) {
	x := cx
	y := cy
	if x+w > workArea.Right {
		x = cx - w
	}
	if y+h > workArea.Bottom {
		y = cy - h
	}
	if x+w > workArea.Right {
		x = workArea.Right - w
	}
	if y+h > workArea.Bottom {
		y = workArea.Bottom - h
	}
	if x < workArea.Left {
		x = workArea.Left
	}
	if y < workArea.Top {
		y = workArea.Top
	}
	return x, y
}

// ComputeSubmenuPos aligns a submenu vertically with parentItemRect.Top - padTop,
// placing it to the LEFT of parentMenuRect (with gap) when the right side would overflow workArea.
func ComputeSubmenuPos(parentMenuRect, parentItemRect RectI, subW, subH, padTop, gap int32, workArea RectI) (int32, int32) {
	return ComputeSubmenuPosWithMargin(parentMenuRect, parentItemRect, subW, subH, padTop, gap, 0, workArea)
}

// ComputeSubmenuPosWithMargin aligns subY + padTop == parentItemRect.Top and clamps inside workArea inset by margin.
func ComputeSubmenuPosWithMargin(parentMenuRect, parentItemRect RectI, subW, subH, padTop, gap, margin int32, workArea RectI) (int32, int32) {
	y := parentItemRect.Top - padTop
	if y+subH > workArea.Bottom-margin {
		y = workArea.Bottom - margin - subH
	}
	if y < workArea.Top+margin {
		y = workArea.Top + margin
	}

	x := parentMenuRect.Right + gap
	if x+subW > workArea.Right-margin {
		leftX := parentMenuRect.Left - gap - subW
		if leftX >= workArea.Left+margin {
			x = leftX
		} else {
			x = workArea.Right - margin - subW
		}
	}
	if x < workArea.Left+margin {
		x = workArea.Left + margin
	}
	return x, y
}

// ComputeAnchoredRootPos preserves the root popup's left edge and locks its bottom edge
// when anchored above the taskbar so in-place height changes never slide items downward.
func ComputeAnchoredRootPos(prevRect RectI, anchorAboveTaskbar bool, newW, newH int32, workArea RectI) (int32, int32) {
	prevW := prevRect.Right - prevRect.Left
	prevH := prevRect.Bottom - prevRect.Top
	if newW == prevW && newH == prevH {
		return prevRect.Left, prevRect.Top
	}

	x := prevRect.Left
	if x+newW > workArea.Right {
		x = workArea.Right - newW
	}
	if x < workArea.Left {
		x = workArea.Left
	}

	var y int32
	if anchorAboveTaskbar {
		y = prevRect.Bottom - newH
	} else {
		y = prevRect.Top
	}
	if y+newH > workArea.Bottom {
		y = workArea.Bottom - newH
	}
	if y < workArea.Top {
		y = workArea.Top
	}
	return x, y
}

// ComputeAnchoredSubmenuPos keeps an open submenu's (left, top) pinned on in-place refresh,
// clamping only when a resized submenu would overflow workArea (inset by 8px).
func ComputeAnchoredSubmenuPos(prevRect RectI, newW, newH int32, workArea RectI) (int32, int32) {
	const margin int32 = 8
	x := prevRect.Left
	y := prevRect.Top
	if x+newW > workArea.Right-margin {
		x = workArea.Right - margin - newW
	}
	if x < workArea.Left+margin {
		x = workArea.Left + margin
	}
	if y+newH > workArea.Bottom-margin {
		y = workArea.Bottom - margin - newH
	}
	if y < workArea.Top+margin {
		y = workArea.Top + margin
	}
	return x, y
}

// MatchSubmenuItemIndex finds the matching submenu row after an in-place rebuild so openPath stays intact
// even when dynamic rows (like added/removed apps) shift indices.
func MatchSubmenuItemIndex(items []DarkMenuItem, prevIdx int, prevLabel string) int {
	if prevLabel != "" {
		for i, it := range items {
			if it.Label == prevLabel && len(it.Submenu) > 0 && !it.Disabled {
				return i
			}
		}
		if strings.HasPrefix(prevLabel, "App đang dùng (") {
			for i, it := range items {
				if strings.HasPrefix(it.Label, "App đang dùng (") && len(it.Submenu) > 0 && !it.Disabled {
					return i
				}
			}
		}
	}
	if prevIdx >= 0 && prevIdx < len(items) && len(items[prevIdx].Submenu) > 0 && !items[prevIdx].Disabled {
		return prevIdx
	}
	return -1
}

// ShouldCloseOnDeactivate returns false if activation moved to (or remains on) any window
// belonging to the active popup menu tree.
func ShouldCloseOnDeactivate(newHwnd uintptr, fgHwnd uintptr, popupHwnds []uintptr) bool {
	for _, h := range popupHwnds {
		if h == 0 {
			continue
		}
		if newHwnd != 0 && h == newHwnd {
			return false
		}
		if fgHwnd != 0 && h == fgHwnd {
			return false
		}
	}
	return true
}

// DarkMenuItem describes one row in the custom Windows 11 Acrylic Dark Mode popup menu.
type DarkMenuItem struct {
	Label           string
	Subtitle        string // Optional line 2 for header rows
	Hint            string // Right-aligned muted value/shortcut
	DotARGB         uint32 // Non-zero draws a colored status dot before Header title (fallback if no icon)
	HeaderIconState string // "pending" | "done" | "running" | "paused" for Header Bing logo
	HeaderData      *MenuHeaderData
	Checked         bool
	Disabled        bool
	Separator       bool
	Header          bool
	Danger          bool // Uses subtle rose-glass hover highlight
	Submenu         []DarkMenuItem
	OnClick         func()
	KeepOpen        bool
}

// BuildActiveAppSubmenu builds the quick-action submenu for the user's current foreground app.
func BuildActiveAppSubmenu(
	cfg shared.Config,
	activeExe string,
	onAdd func(exe string),
	onEnable func(exe string),
	onDisable func(exe string),
	onRemove func(exe string),
) []DarkMenuItem {
	inList := false
	enabled := false
	for _, a := range cfg.SleepBlockApps {
		if strings.EqualFold(strings.TrimSpace(a.Exe), strings.TrimSpace(activeExe)) {
			inList = true
			enabled = a.Enabled
			break
		}
	}

	if !inList {
		return []DarkMenuItem{
			{
				Label:    "Thêm vào chặn ngủ",
				KeepOpen: true,
				OnClick: func() {
					if onAdd != nil {
						onAdd(activeExe)
					}
				},
			},
			{
				Label:    "Tắt chặn ngủ cho app này",
				Disabled: true,
				KeepOpen: true,
			},
			{Separator: true},
			{
				Label:    "Xóa khỏi danh sách",
				Disabled: true,
				KeepOpen: true,
			},
		}
	}

	return []DarkMenuItem{
		{
			Label:    "Bật chặn ngủ",
			Checked:  enabled,
			Disabled: enabled,
			KeepOpen: true,
			OnClick: func() {
				if onEnable != nil {
					onEnable(activeExe)
				}
			},
		},
		{
			Label:    "Tắt chặn ngủ cho app này",
			Disabled: !enabled,
			KeepOpen: true,
			OnClick: func() {
				if onDisable != nil {
					onDisable(activeExe)
				}
			},
		},
		{Separator: true},
		{
			Label:    "Xóa khỏi danh sách",
			Danger:   true,
			KeepOpen: true,
			OnClick: func() {
				if onRemove != nil {
					onRemove(activeExe)
				}
			},
		},
	}
}

func headerIconState(cfg shared.Config, snap ProgressSnapshot, running bool) string {
	switch {
	case running:
		return "running"
	case cfg.BotPaused:
		return "paused"
	case snap.AllDone:
		return "done"
	default:
		return "pending"
	}
}

func formatHeaderStatusShort(cfg shared.Config, snap ProgressSnapshot, running bool, mode string, curRound int, maxRounds int) string {
	switch {
	case running && strings.EqualFold(mode, "emergency"):
		if maxRounds > 0 && curRound > 0 {
			return fmt.Sprintf("Khẩn cấp %d/%d", curRound, maxRounds)
		}
		return "Khẩn cấp"
	case running:
		return "Đang chạy"
	case cfg.BotPaused:
		return "Đang tạm dừng"
	case snap.AllDone:
		return "Hoàn thành"
	default:
		return "Sẵn sàng"
	}
}

func formatHeaderState(cfg shared.Config, snap ProgressSnapshot, running bool, mode string, curRound int, maxRounds int) (title string, dotARGB uint32) {
	switch {
	case running && strings.EqualFold(mode, "emergency"):
		if maxRounds > 0 && curRound > 0 {
			return fmt.Sprintf("Khẩn cấp %d/%d", curRound, maxRounds), 0xFFFB923C
		}
		return "Khẩn cấp", 0xFFFB923C
	case running:
		return "Đang chạy", 0xFFFB923C
	case cfg.BotPaused:
		return "Đang tạm dừng", 0xFF9CA3AF
	case snap.AllDone:
		return fmt.Sprintf("Hoàn thành • %d pts", snap.Points), 0xFF34D399
	default:
		return fmt.Sprintf("Sẵn sàng • %d pts", snap.Points), 0xFF60A5FA
	}
}

func countEnabledBlockApps(cfg shared.Config) int {
	n := 0
	for _, a := range cfg.SleepBlockApps {
		if a.Enabled && strings.TrimSpace(a.Exe) != "" {
			n++
		}
	}
	return n
}
