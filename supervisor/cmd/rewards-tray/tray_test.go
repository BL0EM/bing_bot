package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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

func TestDecidePopupTrigger_DebounceAndToggle(t *testing.T) {
	base := time.Date(2026, 12, 25, 21, 0, 0, 0, time.Local)
	debounce := 180 * time.Millisecond

	// 1. Closed with zero timestamps -> open
	if got := decidePopupTrigger(false, base, time.Time{}, time.Time{}, debounce); got != popupActionOpen {
		t.Fatalf("closed initial: got %v, want popupActionOpen", got)
	}

	// 2. Open within debounce of lastOpen -> ignore duplicate/bounce
	if got := decidePopupTrigger(true, base.Add(90*time.Millisecond), base, time.Time{}, debounce); got != popupActionIgnore {
		t.Fatalf("open within debounce: got %v, want popupActionIgnore", got)
	}

	// 3. Open past debounce of lastOpen -> close cleanly (toggle)
	if got := decidePopupTrigger(true, base.Add(250*time.Millisecond), base, time.Time{}, debounce); got != popupActionCloseOnly {
		t.Fatalf("open past debounce: got %v, want popupActionCloseOnly", got)
	}

	// 4. Closed within debounce of lastClose (WM_ACTIVATE -> WM_*BUTTONUP) -> ignore reopen
	if got := decidePopupTrigger(false, base.Add(110*time.Millisecond), time.Time{}, base, debounce); got != popupActionIgnore {
		t.Fatalf("closed within close debounce: got %v, want popupActionIgnore", got)
	}

	// 5. Closed past debounce of lastClose -> open normally
	if got := decidePopupTrigger(false, base.Add(200*time.Millisecond), time.Time{}, base, debounce); got != popupActionOpen {
		t.Fatalf("closed past close debounce: got %v, want popupActionOpen", got)
	}
}

func findMenuItem(items []DarkMenuItem, label string) (DarkMenuItem, bool) {
	for _, it := range items {
		if it.Label == label {
			return it, true
		}
	}
	return DarkMenuItem{}, false
}

func TestMenuKeepOpenFlags(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "data"), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	cfg := shared.DefaultConfig()
	cfg.SleepBlockApps = []shared.SleepBlockApp{
		{Exe: "Code.exe", Enabled: true},
		{Exe: "Blender.exe", Enabled: false},
	}
	if err := shared.SaveConfig(tmp, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	app := &trayApp{
		rootDir:       tmp,
		cfg:           cfg,
		lastActiveApp: "Code.exe",
		runner:        NewSupervisorRunner(tmp, nil, nil),
	}
	items := app.buildTrayMenuItemsWithOptions(false)

	// Header should carry the embedded icon state
	if !items[0].Header || items[0].HeaderIconState != "pending" {
		t.Fatalf("unexpected header item: %+v", items[0])
	}

	// Root KeepOpen: false actions
	for _, lbl := range []string{
		"Chạy ngay (Bình thường)",
		"Chạy khẩn cấp (Bỏ anti-bot)",
		"Dừng lượt đang chạy",
		"Mở tệp cấu hình",
		"Mở tệp nhật ký",
		"Cài đặt chi tiết...",
		"Thông tin & đường dẫn",
		"Thoát",
	} {
		it, ok := findMenuItem(items, lbl)
		if !ok {
			t.Fatalf("missing root item %q", lbl)
		}
		if it.KeepOpen {
			t.Errorf("root item %q should have KeepOpen=false", lbl)
		}
	}

	// Root KeepOpen: true toggles
	for _, lbl := range []string{
		"Tạm dừng lịch tự động",
		"Tải lại cấu hình",
		"Khởi động cùng hệ thống",
	} {
		it, ok := findMenuItem(items, lbl)
		if !ok {
			t.Fatalf("missing root item %q", lbl)
		}
		if !it.KeepOpen {
			t.Errorf("root item %q should have KeepOpen=true", lbl)
		}
	}

	// Tự động ngủ submenu: all clickable items KeepOpen=true
	sleepItem, ok := findMenuItem(items, "Tự động ngủ")
	if !ok {
		t.Fatal("missing Tự động ngủ")
	}
	for _, sub := range sleepItem.Submenu {
		if sub.Separator {
			continue
		}
		if !sub.KeepOpen {
			t.Errorf("Tự động ngủ -> %q should have KeepOpen=true", sub.Label)
		}
	}

	// App chặn ngủ submenu
	blockItem, ok := findMenuItem(items, "App chặn ngủ")
	if !ok {
		t.Fatal("missing App chặn ngủ")
	}
	for _, sub := range blockItem.Submenu {
		if sub.Separator || sub.Header {
			continue
		}
		switch sub.Label {
		case "Thêm từ file .exe...":
			if sub.KeepOpen {
				t.Errorf("App chặn ngủ -> %q should have KeepOpen=false", sub.Label)
			}
		case "Thêm từ app đang chạy", "Xóa app":
			for _, leaf := range sub.Submenu {
				if leaf.Disabled || leaf.Separator {
					continue
				}
				if !leaf.KeepOpen {
					t.Errorf("App chặn ngủ -> %s -> %q should have KeepOpen=true", sub.Label, leaf.Label)
				}
			}
		case "App đang dùng (Code.exe)":
			for _, leaf := range sub.Submenu {
				if leaf.Separator {
					continue
				}
				if !leaf.KeepOpen {
					t.Errorf("App đang dùng -> %q should have KeepOpen=true", leaf.Label)
				}
			}
		default:
			if !sub.Disabled && !sub.KeepOpen {
				t.Errorf("App chặn ngủ -> %q should have KeepOpen=true", sub.Label)
			}
		}
	}

	// Khung giờ chạy submenu
	hoursItem, ok := findMenuItem(items, "Khung giờ chạy")
	if !ok {
		t.Fatal("missing Khung giờ chạy")
	}
	for _, sub := range hoursItem.Submenu {
		if sub.Separator {
			continue
		}
		want := sub.Label != "Tùy chỉnh..."
		if sub.KeepOpen != want {
			t.Errorf("Khung giờ chạy -> %q KeepOpen=%v, want %v", sub.Label, sub.KeepOpen, want)
		}
	}

	// Chu kỳ lịch submenu
	schedItem, ok := findMenuItem(items, "Chu kỳ lịch")
	if !ok {
		t.Fatal("missing Chu kỳ lịch")
	}
	for _, sub := range schedItem.Submenu {
		if sub.Separator {
			continue
		}
		want := sub.Label != "Tùy chỉnh..."
		if sub.KeepOpen != want {
			t.Errorf("Chu kỳ lịch -> %q KeepOpen=%v, want %v", sub.Label, sub.KeepOpen, want)
		}
	}

	// Nhiệm vụ đang bật submenu
	tasksItem, ok := findMenuItem(items, "Nhiệm vụ đang bật")
	if !ok {
		t.Fatal("missing Nhiệm vụ đang bật")
	}
	for _, sub := range tasksItem.Submenu {
		if sub.Separator {
			continue
		}
		if !sub.KeepOpen {
			t.Errorf("Nhiệm vụ đang bật -> %q should have KeepOpen=true", sub.Label)
		}
	}

	// Tiện ích khác submenu
	utilsItem, ok := findMenuItem(items, "Tiện ích khác")
	if !ok {
		t.Fatal("missing Tiện ích khác")
	}
	for _, sub := range utilsItem.Submenu {
		if sub.Separator {
			continue
		}
		want := sub.Label == "Reset cờ Visual Search hôm nay"
		if sub.KeepOpen != want {
			t.Errorf("Tiện ích khác -> %q KeepOpen=%v, want %v", sub.Label, sub.KeepOpen, want)
		}
	}
}

func TestInPlaceAnchorAndOpenPath(t *testing.T) {
	wa := RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1032}
	prevRoot := RectI{Left: 1500, Top: 400, Right: 1850, Bottom: 1000}

	// Same size -> exact same (left, top)
	x, y := ComputeAnchoredRootPos(prevRoot, true, 350, 600, wa)
	if x != prevRoot.Left || y != prevRoot.Top {
		t.Fatalf("same-size root moved: got (%d,%d), want (%d,%d)", x, y, prevRoot.Left, prevRoot.Top)
	}

	// Opened above taskbar & height shrinks -> bottom stays pinned at 1000
	x, y = ComputeAnchoredRootPos(prevRoot, true, 350, 520, wa)
	if x != 1500 || y+520 != 1000 {
		t.Fatalf("bottom anchor broken on shrink: got (%d,%d) bottom=%d, want left=1500 bottom=1000", x, y, y+520)
	}

	// Opened above taskbar & height grows -> bottom stays pinned at 1000
	x, y = ComputeAnchoredRootPos(prevRoot, true, 360, 650, wa)
	if x != 1500 || y+650 != 1000 {
		t.Fatalf("bottom anchor broken on grow: got (%d,%d) bottom=%d, want left=1500 bottom=1000", x, y, y+650)
	}

	// Opened below cursor -> top stays pinned when fitting inside workArea
	x, y = ComputeAnchoredRootPos(prevRoot, false, 350, 620, wa)
	if x != 1500 || y != 400 {
		t.Fatalf("top anchor broken: got (%d,%d), want (1500,400)", x, y)
	}
	// Opened below cursor -> clamps to workArea.Bottom when overflowing
	x, y = ComputeAnchoredRootPos(prevRoot, false, 350, 640, wa)
	if x != 1500 || y+640 != wa.Bottom {
		t.Fatalf("top anchor bottom clamp broken: got (%d,%d) bottom=%d", x, y, y+640)
	}

	// Submenu anchored position clamps only on workArea overflow
	prevSub := RectI{Left: 1200, Top: 760, Right: 1480, Bottom: 960}
	sx, sy := ComputeAnchoredSubmenuPos(prevSub, 280, 200, wa)
	if sx != 1200 || sy != 760 {
		t.Fatalf("unchanged submenu moved: got (%d,%d), want (1200,760)", sx, sy)
	}
	sx, sy = ComputeAnchoredSubmenuPos(prevSub, 280, 320, wa)
	if sx != 1200 || sy+320 != wa.Bottom-8 {
		t.Fatalf("grown submenu not clamped: got (%d,%d) bottom=%d, want %d", sx, sy, sy+320, wa.Bottom-8)
	}

	// MatchSubmenuItemIndex follows label across index shifts and App đang dùng (<exe>)
	rebuilt := []DarkMenuItem{
		{Label: "Chặn ngủ khi app đang mở"},
		{Label: "App đang dùng (NewApp.exe)", Submenu: []DarkMenuItem{{Label: "Thêm vào chặn ngủ"}}},
		{Label: "Thêm từ app đang chạy", Submenu: []DarkMenuItem{{Label: "foo.exe"}}},
		{Label: "Xóa app", Submenu: []DarkMenuItem{{Label: "bar.exe"}}},
	}
	if idx := MatchSubmenuItemIndex(rebuilt, 5, "Xóa app"); idx != 3 {
		t.Fatalf("expected Xóa app shifted index 3, got %d", idx)
	}
	if idx := MatchSubmenuItemIndex(rebuilt, 1, "App đang dùng (OldApp.exe)"); idx != 1 {
		t.Fatalf("expected App đang dùng prefix match index 1, got %d", idx)
	}

	// ShouldCloseOnDeactivate ignores internal popup windows
	popups := []uintptr{0x1001, 0x2002}
	if ShouldCloseOnDeactivate(0x2002, 0x9999, popups) {
		t.Fatal("should NOT close when WA_INACTIVE target is a submenu HWND")
	}
	if ShouldCloseOnDeactivate(0x0, 0x1001, popups) {
		t.Fatal("should NOT close when GetForegroundWindow() is still inside popup tree")
	}
	if !ShouldCloseOnDeactivate(0x9999, 0x8888, popups) {
		t.Fatal("should close when both target and foreground are external HWNDs")
	}
}

func TestEmbeddedICOParser(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"bing_pending.ico", bingPendingICO},
		{"bing_done.ico", bingDoneICO},
		{"bing_running.ico", bingRunningICO},
		{"bing_paused.ico", bingPausedICO},
	}
	wantSizes := []int{16, 20, 24, 32, 48, 64}

	for _, tc := range cases {
		frames, err := parseICOFrames(tc.data)
		if err != nil {
			t.Fatalf("%s: parseICOFrames failed: %v", tc.name, err)
		}
		if len(frames) != len(wantSizes) {
			t.Fatalf("%s: got %d frames, want %d", tc.name, len(frames), len(wantSizes))
		}
		for _, wantSz := range wantSizes {
			f, err := selectBestICOFrame(frames, wantSz)
			if err != nil {
				t.Fatalf("%s target=%d: %v", tc.name, wantSz, err)
			}
			if f.Width != wantSz || f.Height != wantSz {
				t.Fatalf("%s target=%d: got frame %dx%d", tc.name, wantSz, f.Width, f.Height)
			}
			if f.Size == 0 || uint64(f.Offset)+uint64(f.Size) > uint64(len(tc.data)) {
				t.Fatalf("%s target=%d: invalid bounds offset=%d size=%d", tc.name, wantSz, f.Offset, f.Size)
			}
		}
		// Nearest larger fallback: target 28 -> 32
		f28, err := selectBestICOFrame(frames, 28)
		if err != nil || f28.Width != 32 {
			t.Fatalf("%s target=28: got %+v err=%v, want 32", tc.name, f28, err)
		}
	}

	// Live Win32 load verification
	icons := loadTrayIcons()
	defer icons.Destroy()
	if icons.pending == 0 || icons.done == 0 || icons.running == 0 || icons.paused == 0 {
		t.Fatalf("loadTrayIcons() returned zero handle: %+v", icons)
	}
}

func TestComputeRootMenuPosForContext_TaskbarBottomAlignment(t *testing.T) {
	wa := RectI{Left: 0, Top: 0, Right: 2560, Bottom: 1380}

	// DPI 96: bottom gap must be 6px above rcWork.Bottom (no 100px gap)
	ir96 := RectI{Left: 2300, Top: 1390, Right: 2324, Bottom: 1414}
	x, y, above := ComputeRootMenuPosForContext(2312, 1370, &ir96, 320, 620, 96, wa, true)
	if !above {
		t.Fatal("expected aboveTaskbar=true for dpi=96 taskbar click")
	}
	if gap := wa.Bottom - (y + 620); gap != 6 {
		t.Fatalf("dpi=96 bottom gap = %d, want 6 (y=%d, rcWork.Bottom=%d)", gap, y, wa.Bottom)
	}
	if x < wa.Left+8 || x+320 > wa.Right-8 {
		t.Fatalf("dpi=96 x out of bounds: x=%d", x)
	}

	// DPI 120: bottom gap must be 8px even if cursor clicked slightly higher in tray band (Bottom - 60)
	ir120 := RectI{Left: 2280, Top: 1388, Right: 2310, Bottom: 1418}
	x120, y120, above120 := ComputeRootMenuPosForContext(2295, wa.Bottom-60, &ir120, 390, 740, 120, wa, true)
	if !above120 {
		t.Fatal("expected aboveTaskbar=true for dpi=120 taskbar click")
	}
	if gap := wa.Bottom - (y120 + 740); gap != 8 {
		t.Fatalf("dpi=120 bottom gap = %d, want 8 (y=%d, rcWork.Bottom=%d)", gap, y120, wa.Bottom)
	}
	if x120 < wa.Left+8 || x120+390 > wa.Right-8 {
		t.Fatalf("dpi=120 x out of bounds: x=%d", x120)
	}

	// Non-taskbar click (e.g., Settings dialog button) opens at (cx+4, cy+4)
	xd, yd, aboveD := ComputeRootMenuPosForContext(500, 300, nil, 240, 200, 120, wa, false)
	if aboveD || xd != 504 || yd != 304 {
		t.Fatalf("non-taskbar click: got (%d,%d,above=%v), want (504,304,above=false)", xd, yd, aboveD)
	}
}

func TestComputeSubmenuPosWithMargin_MatchesParentRowExact(t *testing.T) {
	wa := RectI{Left: 0, Top: 0, Right: 1920, Bottom: 1032}
	parentMenu := RectI{Left: 1520, Top: 320, Right: 1912, Bottom: 1024}
	parentRow := RectI{Left: 1520, Top: 560, Right: 1912, Bottom: 601}
	subPadTop := int32(7)

	// Opens on LEFT near right edge with 4px gap and exact row top alignment (subY + subPadTop == parentRow.Top)
	sx, sy := ComputeSubmenuPosWithMargin(parentMenu, parentRow, 280, 240, subPadTop, 4, 8, wa)
	if sx != parentMenu.Left-4-280 {
		t.Fatalf("expected left gap 4px at x=%d, got %d", parentMenu.Left-4-280, sx)
	}
	if sy+subPadTop != parentRow.Top {
		t.Fatalf("submenu top mismatch: sy(%d)+padTop(%d)=%d != parentRow.Top(%d)", sy, subPadTop, sy+subPadTop, parentRow.Top)
	}

	// Overflow bottom clamps strictly to rcWork.Bottom - 8
	bottomRow := RectI{Left: 1520, Top: 940, Right: 1912, Bottom: 981}
	_, syb := ComputeSubmenuPosWithMargin(parentMenu, bottomRow, 280, 260, subPadTop, 4, 8, wa)
	if syb+260 != wa.Bottom-8 {
		t.Fatalf("expected bottom clamp to %d, got %d", wa.Bottom-8-260, syb)
	}
}

func TestGlassAnimStep_ConvergesAndStops(t *testing.T) {
	st := GlassAnimState{
		TargetY:        220,
		TargetH:        40,
		TargetAlpha:    1.0,
		TargetX:        180,
		TargetDanger:   1.0,
		RevealProgress: 0.0,
		RevealDir:      -1.0,
	}

	// First step initializes pill and advances reveal
	active := stepGlassAnim(&st, 15.0)
	if !active || !st.Initialized {
		t.Fatalf("expected active & initialized after first step: %+v", st)
	}
	if st.CurAlpha <= 0 || st.RevealProgress <= 0 {
		t.Fatalf("expected progress on alpha and reveal: %+v", st)
	}

	// Move target down and step until settled
	st.TargetY = 300
	st.TargetX = 240
	steps := 0
	for steps < 120 {
		steps++
		if !stepGlassAnim(&st, 15.0) {
			break
		}
	}
	if steps >= 120 {
		t.Fatalf("animation did not settle within 120 ticks: %+v", st)
	}
	if st.CurY != 300 || st.CurX != 240 || st.CurAlpha != 1.0 || st.CurDangerMix != 1.0 || st.RevealProgress != 1.0 {
		t.Fatalf("animation settled to wrong target values: %+v", st)
	}

	// Fade-out de-initializes pill
	st.TargetAlpha = 0.0
	for i := 0; i < 80; i++ {
		if !stepGlassAnim(&st, 15.0) {
			break
		}
	}
	if st.Initialized || st.CurAlpha != 0 {
		t.Fatalf("expected fade-out to clear Initialized & alpha=0: %+v", st)
	}

	if got := formatPointsComma(16140); got != "16,140" {
		t.Fatalf("formatPointsComma(16140) = %q, want 16,140", got)
	}
}

func TestSingleHighlightPillState_NoDoubleBox(t *testing.T) {
	// Hovering another row on parent while a submenu is open -> ONLY hoverIdx gets pill (alpha=1.0),
	// openSubIdx only keeps accentChevronIdx for the subtle '>' tint (no second glass box).
	idx, alpha, chev := ComputeParentPillVisualState(11, 6, false)
	if idx != 11 || alpha != 1.0 || chev != 6 {
		t.Fatalf("hover != openSub: got (idx=%d, alpha=%.2f, chev=%d), want (11, 1.00, 6)", idx, alpha, chev)
	}

	// Cursor inside child submenu -> parent pill dims softly to 0.45 at openSubIdx
	idx, alpha, chev = ComputeParentPillVisualState(-1, 6, true)
	if idx != 6 || alpha != 0.45 || chev != 6 {
		t.Fatalf("cursor in child: got (idx=%d, alpha=%.2f, chev=%d), want (6, 0.45, 6)", idx, alpha, chev)
	}

	// Cursor left whole popup tree -> pill fades cleanly to 0.0
	idx, alpha, chev = ComputeParentPillVisualState(-1, 6, false)
	if idx != -1 || alpha != 0.0 || chev != 6 {
		t.Fatalf("cursor outside: got (idx=%d, alpha=%.2f, chev=%d), want (-1, 0.00, 6)", idx, alpha, chev)
	}
}

func TestSafeTriangleAndSubmenuCloseDecision(t *testing.T) {
	// Submenu placed to the LEFT of parent menu
	subLeft := RectI{Left: 1600, Top: 780, Right: 1880, Bottom: 1060}

	// Moving horizontally toward left submenu -> inside safe triangle -> 220ms
	if !IsMovingTowardSubmenu(PointI{X: 1960, Y: 840}, PointI{X: 1910, Y: 860}, subLeft) {
		t.Fatal("expected horizontal move toward left submenu to be in safe triangle")
	}
	act, delay := DecideSubmenuHoverAction(8, 6, false, false, true)
	if act != "CLOSE_DELAYED" || delay != 220 {
		t.Fatalf("safe triangle close: got (%s,%d), want (CLOSE_DELAYED,220)", act, delay)
	}

	// Moving vertically down to a non-submenu row -> NOT in safe triangle -> fast 100ms close
	if IsMovingTowardSubmenu(PointI{X: 1960, Y: 840}, PointI{X: 1960, Y: 900}, subLeft) {
		t.Fatal("vertical move down should NOT be in safe triangle")
	}
	act, delay = DecideSubmenuHoverAction(12, 6, false, false, false)
	if act != "CLOSE_DELAYED" || delay != 100 {
		t.Fatalf("fast vertical close: got (%s,%d), want (CLOSE_DELAYED,100)", act, delay)
	}

	// Moving to another '>' row -> OPEN_NEW (110ms)
	act, delay = DecideSubmenuHoverAction(7, 6, true, false, false)
	if act != "OPEN_NEW" || delay != 110 {
		t.Fatalf("switch submenu: got (%s,%d), want (OPEN_NEW,110)", act, delay)
	}

	// Moving back onto same open '>' row -> KEEP
	act, delay = DecideSubmenuHoverAction(6, 6, true, false, false)
	if act != "KEEP" || delay != 0 {
		t.Fatalf("keep open submenu: got (%s,%d), want (KEEP,0)", act, delay)
	}

	// Right-side submenu horizontal move
	subRight := RectI{Left: 500, Top: 400, Right: 760, Bottom: 660}
	if !IsMovingTowardSubmenu(PointI{X: 400, Y: 460}, PointI{X: 455, Y: 475}, subRight) {
		t.Fatal("expected horizontal move toward right submenu to be in safe triangle")
	}
}

func TestComputeRootMenuPosForContext_OverflowFlyoutBottomDock(t *testing.T) {
	// Exact coordinates captured in logs/tray.log from Windows 11 '^' overflow flyout at 120 DPI
	wa := RectI{Left: 0, Top: 0, Right: 2560, Bottom: 1540}
	iconRect := RectI{Left: 2277, Top: 1367, Right: 2327, Bottom: 1417}

	x, y, above := ComputeRootMenuPosForContext(2310, 1394, &iconRect, 400, 868, 120, wa, true)
	if !above {
		t.Fatal("expected aboveTaskbar=true for overflow '^' flyout icon")
	}
	if bottom := y + 868; bottom != wa.Bottom-8 {
		t.Fatalf("overflow root bottom = %d, want %d (8px above rcWork.Bottom)", bottom, wa.Bottom-8)
	}
	if x < wa.Left+8 || x+400 > wa.Right-8 {
		t.Fatalf("overflow root x out of bounds: %d", x)
	}

	// Non-tray dialog click at the same coordinates must NOT dock to taskbar bottom (wa.Bottom-8=1532)
	xd, yd, _ := ComputeRootMenuPosForContext(2310, 1394, nil, 240, 200, 120, wa, false)
	if xd != 2310-4-240 || yd != 1394-4-200 {
		t.Fatalf("non-tray click affected by overflow rule: got (%d,%d), want (%d,%d)", xd, yd, 2310-4-240, 1394-4-200)
	}
	if yd+200 == wa.Bottom-8 {
		t.Fatalf("non-tray click must not dock to taskbar bottom: bottom=%d", yd+200)
	}
}
