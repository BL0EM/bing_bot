package main

import (
	"fmt"
	"strings"

	"ms-rewards-supervisor/internal/shared"
)

// RectI helper for pure cross-platform positioning tests.
// Note: dpi_dwm_windows.go defines RectI on Windows; guard via build tag if ever cross-compiled.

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
	y := parentItemRect.Top - padTop
	if y+subH > workArea.Bottom {
		y = workArea.Bottom - subH
	}
	if y < workArea.Top {
		y = workArea.Top
	}

	x := parentMenuRect.Right + gap
	if x+subW > workArea.Right {
		leftX := parentMenuRect.Left - gap - subW
		if leftX >= workArea.Left {
			x = leftX
		} else {
			x = workArea.Right - subW
		}
	}
	if x < workArea.Left {
		x = workArea.Left
	}
	return x, y
}

// DarkMenuItem describes one row in the custom Windows 11 Dark Mode popup menu.
type DarkMenuItem struct {
	Label      string
	Subtitle   string // Optional line 2 for header rows
	Hint       string // Right-aligned muted value/shortcut
	DotARGB    uint32 // Non-zero draws a colored status dot before Header title
	Checked    bool
	Disabled   bool
	Separator  bool
	Header     bool
	Danger     bool // Uses subtle #4A2B2B hover highlight
	Submenu    []DarkMenuItem
	OnClick    func()
	KeepOpen   bool // reserved for future inline toggles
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
				Label: "Thêm vào chặn ngủ",
				OnClick: func() {
					if onAdd != nil {
						onAdd(activeExe)
					}
				},
			},
			{
				Label:    "Tắt chặn ngủ cho app này",
				Disabled: true,
			},
			{Separator: true},
			{
				Label:    "Xóa khỏi danh sách",
				Disabled: true,
			},
		}
	}

	return []DarkMenuItem{
		{
			Label:    "Bật chặn ngủ",
			Checked:  enabled,
			Disabled: enabled,
			OnClick: func() {
				if onEnable != nil {
					onEnable(activeExe)
				}
			},
		},
		{
			Label:    "Tắt chặn ngủ cho app này",
			Disabled: !enabled,
			OnClick: func() {
				if onDisable != nil {
					onDisable(activeExe)
				}
			},
		},
		{Separator: true},
		{
			Label:  "Xóa khỏi danh sách",
			Danger: true,
			OnClick: func() {
				if onRemove != nil {
					onRemove(activeExe)
				}
			},
		},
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
