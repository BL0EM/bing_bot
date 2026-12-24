package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"ms-rewards-supervisor/internal/shared"
)

func TestFilterWindowAppNames(t *testing.T) {
	raw := []string{
		"explorer.exe",
		"  TextInputHost.exe ",
		"ApplicationFrameHost.exe",
		"ShellExperienceHost.exe",
		"SearchHost.exe",
		"rewards-tray.exe",
		"rewards-supervisor.exe",
		"chrome.exe",
		"CHROME.EXE",
		"C:\\Program Files\\App\\Code.exe",
		"Antigravity.exe",
		"",
	}
	got := shared.FilterWindowAppNames(raw)
	want := []string{"Antigravity.exe", "chrome.exe", "Code.exe"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FilterWindowAppNames() = %v, want %v", got, want)
	}
}

func TestRunEmergencyLoop_StopsOnAllDone(t *testing.T) {
	snaps := []ProgressSnapshot{
		{Points: 100, PCCur: 0, PCMax: 90},
		{Points: 130, PCCur: 30, PCMax: 90},
		{Points: 200, PCCur: 90, PCMax: 90, AllDone: true},
	}
	idx := 0
	res := RunEmergencyLoop(
		context.Background(),
		10,
		func() ProgressSnapshot {
			s := snaps[idx]
			if idx < len(snaps)-1 {
				idx++
			}
			return s
		},
		func(_ context.Context, _ int) int { return 0 },
	)
	if res.StopReason != "all_done" || res.RoundsExecuted != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestRunEmergencyLoop_StopsAfterTwoStaleRounds(t *testing.T) {
	snaps := []ProgressSnapshot{
		{Points: 100, PCCur: 9, PCMax: 90},
		{Points: 112, PCCur: 21, PCMax: 90}, // improved -> streak reset
		{Points: 112, PCCur: 21, PCMax: 90}, // stale 1
		{Points: 112, PCCur: 21, PCMax: 90}, // stale 2 -> stop
	}
	idx := 0
	res := RunEmergencyLoop(
		context.Background(),
		10,
		func() ProgressSnapshot {
			s := snaps[idx]
			if idx < len(snaps)-1 {
				idx++
			}
			return s
		},
		func(_ context.Context, _ int) int { return 0 },
	)
	if res.StopReason != "no_progress" || res.RoundsExecuted != 3 {
		t.Fatalf("expected no_progress after 3 rounds (1 gain + 2 stale), got %+v", res)
	}
}

func TestRunEmergencyLoop_RespectsMaxRoundsAndCancel(t *testing.T) {
	pts := 100
	res := RunEmergencyLoop(
		context.Background(),
		3,
		func() ProgressSnapshot {
			pts += 3
			return ProgressSnapshot{Points: pts, PCMax: 90}
		},
		func(_ context.Context, _ int) int { return 0 },
	)
	if res.StopReason != "max_rounds" || res.RoundsExecuted != 3 {
		t.Fatalf("expected max_rounds=3, got %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	res2 := RunEmergencyLoop(
		ctx,
		5,
		func() ProgressSnapshot { return ProgressSnapshot{Points: 100, PCMax: 90} },
		func(_ context.Context, _ int) int {
			cancel()
			return 0
		},
	)
	if res2.StopReason != "canceled" || res2.RoundsExecuted != 1 {
		t.Fatalf("expected canceled at round 1, got %+v", res2)
	}
}

func TestFormatTooltip_UTF16Limit(t *testing.T) {
	cfg := shared.DefaultConfig()
	cfg.RespectRunningApps = true
	cfg.SleepBlockApps = []shared.SleepBlockApp{
		{Exe: "Antigravity.exe", Enabled: true},
		{Exe: "Code.exe", Enabled: true},
	}
	snap := ProgressSnapshot{
		Points:              999999,
		PCCur:               90,
		PCMax:               90,
		MobileCur:           60,
		MobileMax:           60,
		EdgeBrowsingMinutes: 30,
		VisualSearchDone:    true,
		RewardsAppDone:      true,
		AllDone:             true,
	}
	tip := FormatTooltip(cfg, snap, false, "")
	if len(utf16.Encode([]rune(tip))) > 127 {
		t.Fatalf("tooltip exceeded 127 UTF-16 units (%d): %q", len(utf16.Encode([]rune(tip))), tip)
	}
	if !strings.Contains(tip, "MS Rewards") {
		t.Fatalf("tooltip missing header: %q", tip)
	}
}

func TestComputeRootMenuPos_ClampsAboveTaskbarAndEdges(t *testing.T) {
	wa := RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1032}

	// Click near bottom-right taskbar corner -> flips left and above taskbar
	x, y := ComputeRootMenuPos(1890, 1020, 280, 420, wa)
	if x+280 > wa.Right || y+420 > wa.Bottom || x < wa.Left || y < wa.Top {
		t.Fatalf("bottom-right clamp failed: got (%d,%d) for wa=%+v", x, y, wa)
	}
	if x != 1890-280 || y != 1020-420 {
		t.Fatalf("expected flip to (%d,%d), got (%d,%d)", 1890-280, 1020-420, x, y)
	}

	// Negative multi-monitor left offset
	waNeg := RectI{Left: -1920, Top: 0, Right: 0, Bottom: 1040}
	xn, yn := ComputeRootMenuPos(-1900, 10, 260, 300, waNeg)
	if xn < waNeg.Left || yn < waNeg.Top || xn+260 > waNeg.Right {
		t.Fatalf("negative monitor clamp failed: got (%d,%d)", xn, yn)
	}
}

func TestComputeSubmenuPos_OpensLeftNearRightEdgeAndAlignsTop(t *testing.T) {
	wa := RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1032}
	parentMenu := RectI{Left: 1620, Top: 500, Right: 1900, Bottom: 1000}
	parentItem := RectI{Left: 1620, Top: 680, Right: 1900, Bottom: 710}

	x, y := ComputeSubmenuPos(parentMenu, parentItem, 240, 200, 5, 3, wa)
	if x != parentMenu.Left-3-240 {
		t.Fatalf("expected submenu to open on LEFT at %d, got %d", parentMenu.Left-3-240, x)
	}
	if y != parentItem.Top-5 {
		t.Fatalf("expected submenu top aligned to %d, got %d", parentItem.Top-5, y)
	}

	// Plenty of room on right -> opens right
	parentLeft := RectI{Left: 100, Top: 100, Right: 360, Bottom: 500}
	itemLeft := RectI{Left: 100, Top: 220, Right: 360, Bottom: 250}
	xr, yr := ComputeSubmenuPos(parentLeft, itemLeft, 240, 180, 5, 3, wa)
	if xr != parentLeft.Right+3 || yr != itemLeft.Top-5 {
		t.Fatalf("expected submenu on RIGHT at (%d,%d), got (%d,%d)", parentLeft.Right+3, itemLeft.Top-5, xr, yr)
	}

	// Overflow bottom -> clamps bottom edge inside workArea
	itemBottom := RectI{Left: 1620, Top: 950, Right: 1900, Bottom: 980}
	_, yb := ComputeSubmenuPos(parentMenu, itemBottom, 240, 300, 5, 3, wa)
	if yb+300 != wa.Bottom {
		t.Fatalf("expected bottom clamp to %d, got %d", wa.Bottom-300, yb)
	}
}

func TestBuildActiveAppSubmenu_States(t *testing.T) {
	cfg := shared.DefaultConfig()
	cfg.SleepBlockApps = []shared.SleepBlockApp{
		{Exe: "Code.exe", Enabled: false},
		{Exe: "Blender.exe", Enabled: true},
	}

	// Not in list
	subNew := BuildActiveAppSubmenu(cfg, "Photoshop.exe", nil, nil, nil, nil)
	if subNew[0].Label != "Thêm vào chặn ngủ" || subNew[0].Disabled || !subNew[1].Disabled || !subNew[3].Disabled {
		t.Fatalf("unexpected submenu for unlisted app: %+v", subNew)
	}

	// In list, disabled
	subOff := BuildActiveAppSubmenu(cfg, "code.exe", nil, nil, nil, nil)
	if subOff[0].Label != "Bật chặn ngủ" || subOff[0].Disabled || !subOff[1].Disabled || subOff[3].Disabled {
		t.Fatalf("unexpected submenu for disabled listed app: %+v", subOff)
	}

	// In list, enabled
	subOn := BuildActiveAppSubmenu(cfg, "BLENDER.EXE", nil, nil, nil, nil)
	if !subOn[0].Checked || !subOn[0].Disabled || subOn[1].Disabled || subOn[3].Disabled {
		t.Fatalf("unexpected submenu for enabled listed app: %+v", subOn)
	}
}

func TestIsSystemNoiseApp(t *testing.T) {
	for _, noisy := range []string{"explorer.exe", "EXPLORER.EXE", "SearchHost.exe", "ShellExperienceHost.exe", "rewards-tray.exe", ""} {
		if !shared.IsSystemNoiseApp(noisy) {
			t.Errorf("expected %q to be filtered as system noise", noisy)
		}
	}
	for _, valid := range []string{"Code.exe", "Antigravity.exe", "chrome.exe", "msedge.exe"} {
		if shared.IsSystemNoiseApp(valid) {
			t.Errorf("expected %q NOT to be filtered as system noise", valid)
		}
	}
}
