//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"ms-rewards-supervisor/internal/shared"
)

func (app *trayApp) saveCfg(cfg shared.Config) bool {
	cfg = shared.NormalizeConfig(cfg)
	if err := shared.SaveConfig(app.rootDir, cfg); err != nil {
		app.showBalloon("Lỗi lưu cấu hình", err.Error())
		logTrayf("SaveConfig error: %v", err)
		return false
	}
	app.cfg = cfg
	app.updateTrayAppearance()
	return true
}

func (app *trayApp) addOrEnableBlockApp(exe string) {
	clean := strings.TrimSpace(filepath.Base(exe))
	if clean == "" || clean == "." {
		return
	}
	cfg := app.cfg
	found := false
	for i := range cfg.SleepBlockApps {
		if strings.EqualFold(cfg.SleepBlockApps[i].Exe, clean) {
			cfg.SleepBlockApps[i].Enabled = true
			found = true
			break
		}
	}
	if !found {
		cfg.SleepBlockApps = append(cfg.SleepBlockApps, shared.SleepBlockApp{Exe: clean, Enabled: true})
	}
	if app.saveCfg(cfg) {
		app.showBalloon("App chặn ngủ", fmt.Sprintf("Đã thêm/bật %s trong danh sách chặn ngủ.", clean))
	}
}

func (app *trayApp) disableBlockApp(exe string) {
	clean := strings.TrimSpace(filepath.Base(exe))
	cfg := app.cfg
	changed := false
	for i := range cfg.SleepBlockApps {
		if strings.EqualFold(cfg.SleepBlockApps[i].Exe, clean) {
			if cfg.SleepBlockApps[i].Enabled {
				cfg.SleepBlockApps[i].Enabled = false
				changed = true
			}
			break
		}
	}
	if changed && app.saveCfg(cfg) {
		app.showBalloon("App chặn ngủ", fmt.Sprintf("Đã tắt chặn ngủ cho %s.", clean))
	}
}

func (app *trayApp) removeBlockApp(exe string) {
	cfg := app.cfg
	next := make([]shared.SleepBlockApp, 0, len(cfg.SleepBlockApps))
	for _, a := range cfg.SleepBlockApps {
		if !strings.EqualFold(strings.TrimSpace(a.Exe), strings.TrimSpace(exe)) {
			next = append(next, a)
		}
	}
	cfg.SleepBlockApps = next
	if app.saveCfg(cfg) {
		app.showBalloon("App chặn ngủ", fmt.Sprintf("Đã xóa %s khỏi danh sách chặn ngủ.", exe))
	}
}

func (app *trayApp) openSettingsDialog() {
	ShowSettingsDialog(app.hwnd, app.cfg, func(updated shared.Config, schedChanged bool) {
		if !app.saveCfg(updated) {
			return
		}
		if schedChanged {
			go func(c shared.Config) {
				if err := UpdateTaskSchedulerSchedule(app.rootDir, c); err != nil {
					app.showBalloonAsync("Lỗi đồng bộ Task Scheduler", err.Error())
				} else {
					app.showBalloonAsync("Đã cập nhật lịch", fmt.Sprintf("Bắt đầu %s, mỗi %d phút.", c.ScheduleStart, c.ScheduleIntervalMin))
				}
			}(updated)
		} else {
			app.showBalloon("MS Rewards Bot", "Đã lưu cấu hình vào data/config.json.")
		}
	})
}

func (app *trayApp) buildTrayMenuItems() []DarkMenuItem {
	return app.buildTrayMenuItemsWithOptions(true)
}

func (app *trayApp) buildTrayMenuItemsWithOptions(reloadSnapshot bool) []DarkMenuItem {
	// Always reload latest data/config.json (<1ms) before building/rebuilding the menu.
	cfg, _ := shared.LoadConfig(app.rootDir)
	app.cfg = cfg

	var snap ProgressSnapshot
	if reloadSnapshot {
		snap = ReadProgressSnapshot(app.rootDir)
		app.snap = snap
	} else {
		today := time.Now().Format("2006-01-02")
		if st, matched := shared.ReadDailyStatus(app.rootDir, today); matched && st.PCMax > 0 {
			snap = ProgressSnapshot{
				DateKey:                 st.DateKey,
				AllDone:                 st.AllDone,
				Points:                  st.Points,
				PCCur:                   st.PCCur,
				PCMax:                   st.PCMax,
				MobileCur:               st.MobileCur,
				MobileMax:               st.MobileMax,
				EdgeBrowsingMinutes:     st.EdgeBrowsingMinutes,
				VisualSearchDone:        st.VisualSearchDone,
				RewardsAppDone:          st.RewardsAppDone,
				AttemptedOffersCount:    st.AttemptedOffersCount,
				AttemptedAppOffersCount: st.AttemptedAppOffersCount,
				HasData:                 true,
			}
			app.snap = snap
		} else {
			snap = app.snap
			if snap.PCMax <= 0 {
				snap.PCMax = 90
			}
			if snap.MobileMax <= 0 {
				snap.MobileMax = 60
			}
		}
	}

	var running bool
	var mode string
	var curRound, maxRounds int
	if app.runner != nil {
		running, mode, curRound, maxRounds = app.runner.ActiveProgress()
	}
	app.running = running
	app.runMode = mode
	if app.hwnd != 0 {
		app.updateTrayAppearance()
	}

	headerTitle, dotARGB := formatHeaderState(cfg, snap, running, mode, curRound, maxRounds)
	headerShort := formatHeaderStatusShort(cfg, snap, running, mode, curRound, maxRounds)
	iconState := headerIconState(cfg, snap, running)
	headerSub := fmt.Sprintf("PC %d/%d • Mob %d/%d • Edge %d/30 • VS %s • App %s",
		snap.PCCur, snap.PCMax, snap.MobileCur, snap.MobileMax, snap.EdgeBrowsingMinutes,
		boolFlag(snap.VisualSearchDone), boolFlag(snap.RewardsAppDone))
	headerData := &MenuHeaderData{
		StatusLabel: headerShort,
		IconState:   iconState,
		Points:      snap.Points,
		PCCur:       snap.PCCur,
		PCMax:       snap.PCMax,
		MobileCur:   snap.MobileCur,
		MobileMax:   snap.MobileMax,
		EdgeMin:     snap.EdgeBrowsingMinutes,
		EdgeMax:     30,
		VSDone:      snap.VisualSearchDone,
		AppDone:     snap.RewardsAppDone,
	}

	sleepHint := "Tắt"
	if cfg.AutoSleepEnabled {
		if strings.EqualFold(cfg.AutoSleepMode, "hibernate") {
			sleepHint = "Hibernate"
		} else {
			sleepHint = "Sleep"
		}
	}

	enabledBlockCount := countEnabledBlockApps(cfg)
	blockHint := "Tắt"
	if cfg.RespectRunningApps {
		blockHint = fmt.Sprintf("%d bật", enabledBlockCount)
	}

	hoursHint := "24/7"
	if cfg.ActiveHoursEnabled {
		hoursHint = fmt.Sprintf("%s–%s", cfg.ActiveStart, cfg.ActiveEnd)
	}

	// Build Tự động ngủ submenu
	sleepSub := []DarkMenuItem{
		{
			Label:    "Bật (Sleep)",
			Checked:  cfg.AutoSleepEnabled && cfg.AutoSleepMode == "sleep",
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepEnabled = true; c.AutoSleepMode = "sleep"; app.saveCfg(c) },
		},
		{
			Label:    "Bật (Hibernate)",
			Checked:  cfg.AutoSleepEnabled && cfg.AutoSleepMode == "hibernate",
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepEnabled = true; c.AutoSleepMode = "hibernate"; app.saveCfg(c) },
		},
		{
			Label:    "Tắt",
			Checked:  !cfg.AutoSleepEnabled,
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepEnabled = false; app.saveCfg(c) },
		},
		{Separator: true},
		{
			Label:    "Chờ rảnh 10 giây",
			Checked:  cfg.AutoSleepWaitSec == 10,
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepWaitSec = 10; app.saveCfg(c) },
		},
		{
			Label:    "Chờ rảnh 30 giây",
			Checked:  cfg.AutoSleepWaitSec == 30,
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepWaitSec = 30; app.saveCfg(c) },
		},
		{
			Label:    "Chờ rảnh 60 giây",
			Checked:  cfg.AutoSleepWaitSec == 60,
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.AutoSleepWaitSec = 60; app.saveCfg(c) },
		},
	}

	// Build App chặn ngủ submenu
	appBlockSub := []DarkMenuItem{
		{
			Label:    "Chặn ngủ khi app đang mở",
			Checked:  cfg.RespectRunningApps,
			Hint:     map[bool]string{true: "Bật", false: "Tắt"}[cfg.RespectRunningApps],
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.RespectRunningApps = !c.RespectRunningApps; app.saveCfg(c) },
		},
		{Separator: true},
	}

	// Quick-capture active foreground app item
	activeApp := strings.TrimSpace(app.lastActiveApp)
	if activeApp != "" && !shared.IsSystemNoiseApp(activeApp) {
		appBlockSub = append(appBlockSub, DarkMenuItem{
			Label: fmt.Sprintf("App đang dùng (%s)", activeApp),
			Submenu: BuildActiveAppSubmenu(
				cfg,
				activeApp,
				app.addOrEnableBlockApp,
				app.addOrEnableBlockApp,
				app.disableBlockApp,
				app.removeBlockApp,
			),
		})
	} else {
		appBlockSub = append(appBlockSub, DarkMenuItem{
			Label:    "App đang dùng (không phát hiện)",
			Disabled: true,
		})
	}
	appBlockSub = append(appBlockSub, DarkMenuItem{Separator: true})

	if len(cfg.SleepBlockApps) == 0 {
		appBlockSub = append(appBlockSub, DarkMenuItem{
			Label:    "(Chưa có app nào trong danh sách)",
			Disabled: true,
		})
	} else {
		for _, a := range cfg.SleepBlockApps {
			exeName := a.Exe
			appBlockSub = append(appBlockSub, DarkMenuItem{
				Label:    exeName,
				Checked:  a.Enabled,
				KeepOpen: true,
				OnClick: func() {
					c := app.cfg
					for i := range c.SleepBlockApps {
						if strings.EqualFold(c.SleepBlockApps[i].Exe, exeName) {
							c.SleepBlockApps[i].Enabled = !c.SleepBlockApps[i].Enabled
							break
						}
					}
					app.saveCfg(c)
				},
			})
		}
	}

	// Running apps submenu
	runningApps := shared.ListVisibleWindowApps()
	runningSub := make([]DarkMenuItem, 0, maxInt(1, len(runningApps)))
	if len(runningApps) == 0 {
		runningSub = append(runningSub, DarkMenuItem{Label: "(Không tìm thấy app đang mở)", Disabled: true})
	} else {
		for _, exe := range runningApps {
			exeCopy := exe
			runningSub = append(runningSub, DarkMenuItem{
				Label:    exeCopy,
				KeepOpen: true,
				OnClick:  func() { app.addOrEnableBlockApp(exeCopy) },
			})
		}
	}

	// Remove apps submenu
	removeSub := make([]DarkMenuItem, 0, maxInt(1, len(cfg.SleepBlockApps)))
	if len(cfg.SleepBlockApps) == 0 {
		removeSub = append(removeSub, DarkMenuItem{Label: "(Danh sách trống)", Disabled: true})
	} else {
		for _, a := range cfg.SleepBlockApps {
			exeCopy := a.Exe
			removeSub = append(removeSub, DarkMenuItem{
				Label:    exeCopy,
				Danger:   true,
				KeepOpen: true,
				OnClick:  func() { app.removeBlockApp(exeCopy) },
			})
		}
	}

	appBlockSub = append(appBlockSub,
		DarkMenuItem{Separator: true},
		DarkMenuItem{Label: "Thêm từ app đang chạy", Submenu: runningSub},
		DarkMenuItem{
			Label:    "Thêm từ file .exe...",
			KeepOpen: false,
			OnClick: func() {
				if exeName, ok := OpenExeFileDialog(app.hwnd); ok {
					app.addOrEnableBlockApp(exeName)
				}
			},
		},
		DarkMenuItem{Label: "Xóa app", Submenu: removeSub},
		DarkMenuItem{
			Label:    "Bỏ chọn tất cả",
			Disabled: enabledBlockCount == 0,
			KeepOpen: true,
			OnClick: func() {
				c := app.cfg
				for i := range c.SleepBlockApps {
					c.SleepBlockApps[i].Enabled = false
				}
				app.saveCfg(c)
			},
		},
		DarkMenuItem{
			Label:    "Xóa toàn bộ",
			Danger:   true,
			Disabled: len(cfg.SleepBlockApps) == 0,
			KeepOpen: true,
			OnClick: func() {
				c := app.cfg
				c.SleepBlockApps = []shared.SleepBlockApp{}
				if app.saveCfg(c) {
					app.showBalloon("App chặn ngủ", "Đã xóa toàn bộ danh sách app chặn ngủ.")
				}
			},
		},
	)

	// Active hours submenu
	hoursSub := []DarkMenuItem{
		{
			Label:    "06:30 – 23:00",
			Checked:  cfg.ActiveHoursEnabled && cfg.ActiveStart == "06:30" && cfg.ActiveEnd == "23:00",
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.ActiveHoursEnabled = true; c.ActiveStart, c.ActiveEnd = "06:30", "23:00"; app.saveCfg(c) },
		},
		{
			Label:    "07:00 – 22:30",
			Checked:  cfg.ActiveHoursEnabled && cfg.ActiveStart == "07:00" && cfg.ActiveEnd == "22:30",
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.ActiveHoursEnabled = true; c.ActiveStart, c.ActiveEnd = "07:00", "22:30"; app.saveCfg(c) },
		},
		{
			Label:    "08:00 – 22:00",
			Checked:  cfg.ActiveHoursEnabled && cfg.ActiveStart == "08:00" && cfg.ActiveEnd == "22:00",
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.ActiveHoursEnabled = true; c.ActiveStart, c.ActiveEnd = "08:00", "22:00"; app.saveCfg(c) },
		},
		{
			Label:    "24/7 (Tắt giới hạn)",
			Checked:  !cfg.ActiveHoursEnabled,
			KeepOpen: true,
			OnClick:  func() { c := app.cfg; c.ActiveHoursEnabled = false; app.saveCfg(c) },
		},
		{Separator: true},
		{Label: "Tùy chỉnh...", KeepOpen: false, OnClick: app.openSettingsDialog},
	}

	// Schedule interval submenu
	schedSub := make([]DarkMenuItem, 0, 7)
	for _, iv := range []int{20, 30, 40, 60, 90} {
		ivCopy := iv
		schedSub = append(schedSub, DarkMenuItem{
			Label:    fmt.Sprintf("%d phút", ivCopy),
			Checked:  cfg.ScheduleIntervalMin == ivCopy,
			KeepOpen: true,
			OnClick: func() {
				c := app.cfg
				c.ScheduleIntervalMin = ivCopy
				if app.saveCfg(c) {
					go func(cc shared.Config) {
						if err := UpdateTaskSchedulerSchedule(app.rootDir, cc); err != nil {
							app.showBalloonAsync("Lỗi đồng bộ Task Scheduler", err.Error())
						} else {
							app.showBalloonAsync("Chu kỳ lịch", fmt.Sprintf("Đã đặt chu kỳ %d phút (bắt đầu %s).", cc.ScheduleIntervalMin, cc.ScheduleStart))
						}
						app.requestPopupRefreshAsync()
					}(c)
				}
			},
		})
	}
	schedSub = append(schedSub, DarkMenuItem{Separator: true}, DarkMenuItem{Label: "Tùy chỉnh...", KeepOpen: false, OnClick: app.openSettingsDialog})

	// Tasks submenu
	tasksSub := []DarkMenuItem{
		{Label: "PC Search", Checked: cfg.EnablePCSearch, KeepOpen: true, OnClick: func() { c := app.cfg; c.EnablePCSearch = !c.EnablePCSearch; app.saveCfg(c) }},
		{Label: "Mobile Search", Checked: cfg.EnableMobileSearch, KeepOpen: true, OnClick: func() { c := app.cfg; c.EnableMobileSearch = !c.EnableMobileSearch; app.saveCfg(c) }},
		{Label: "Visual Search", Checked: cfg.EnableVisualSearch, KeepOpen: true, OnClick: func() { c := app.cfg; c.EnableVisualSearch = !c.EnableVisualSearch; app.saveCfg(c) }},
		{Label: "Edge Browsing", Checked: cfg.EnableEdgeBrowsing, KeepOpen: true, OnClick: func() { c := app.cfg; c.EnableEdgeBrowsing = !c.EnableEdgeBrowsing; app.saveCfg(c) }},
		{Label: "Rewards App", Checked: cfg.EnableRewardsApp, KeepOpen: true, OnClick: func() { c := app.cfg; c.EnableRewardsApp = !c.EnableRewardsApp; app.saveCfg(c) }},
		{Label: "Startup Jitter", Checked: cfg.StartupJitterEnabled, KeepOpen: true, OnClick: func() { c := app.cfg; c.StartupJitterEnabled = !c.StartupJitterEnabled; app.saveCfg(c) }},
		{Label: "Thông báo", Checked: cfg.NotificationsEnabled, KeepOpen: true, OnClick: func() { c := app.cfg; c.NotificationsEnabled = !c.NotificationsEnabled; app.saveCfg(c) }},
	}

	// Utilities submenu
	utilsSub := []DarkMenuItem{
		{Label: "Mở kho ảnh Visual Search", KeepOpen: false, OnClick: func() { _ = ShellOpen(filepath.Join(app.rootDir, "data", "vs_images")) }},
		{
			Label:    "Reset cờ Visual Search hôm nay",
			KeepOpen: true,
			OnClick: func() {
				go func() {
					if err := ResetVisualSearchToday(app.rootDir); err != nil {
						app.showBalloonAsync("Reset Visual Search lỗi", err.Error())
					} else {
						app.showBalloonAsync("Visual Search", "Đã reset cờ Visual Search hôm nay (0/2).")
						app.requestRefreshAsync()
					}
				}()
			},
		},
		{Separator: true},
		{Label: "Mở Rewards /earn", KeepOpen: false, OnClick: func() { _ = ShellOpen("https://rewards.bing.com/earn") }},
		{Label: "Mở thư mục bot", KeepOpen: false, OnClick: func() { _ = ShellOpen(app.rootDir) }},
	}

	return []DarkMenuItem{
		{Header: true, Label: headerTitle, Subtitle: headerSub, DotARGB: dotARGB, HeaderIconState: iconState, HeaderData: headerData},
		{Separator: true},
		{
			Label:    "Chạy ngay (Bình thường)",
			Hint:     "--manual",
			Disabled: running,
			KeepOpen: false,
			OnClick:  func() { app.runner.StartManual() },
		},
		{
			Label:    "Chạy khẩn cấp (Bỏ anti-bot)",
			Hint:     fmt.Sprintf("tối đa %d vòng", cfg.MaxEmergencyRounds),
			Disabled: running,
			KeepOpen: false,
			OnClick:  func() { app.runner.StartEmergency(cfg.MaxEmergencyRounds) },
		},
		{
			Label:    "Dừng lượt đang chạy",
			Disabled: !running,
			Danger:   true,
			KeepOpen: false,
			OnClick: func() {
				if app.runner.StopCurrentRun() {
					app.showBalloon("MS Rewards Bot", "Đã dừng tiến trình bot đang chạy.")
				}
			},
		},
		{Separator: true},
		{Label: "Tự động ngủ", Hint: sleepHint, Submenu: sleepSub},
		{Label: "App chặn ngủ", Hint: blockHint, Submenu: appBlockSub},
		{Label: "Khung giờ chạy", Hint: hoursHint, Submenu: hoursSub},
		{Label: "Chu kỳ lịch", Hint: fmt.Sprintf("%d phút", cfg.ScheduleIntervalMin), Submenu: schedSub},
		{Label: "Nhiệm vụ đang bật", Submenu: tasksSub},
		{
			Label:    "Tạm dừng lịch tự động",
			Checked:  cfg.BotPaused,
			Hint:     map[bool]string{true: "Bật", false: "Tắt"}[cfg.BotPaused],
			KeepOpen: true,
			OnClick: func() {
				c := app.cfg
				c.BotPaused = !c.BotPaused
				if app.saveCfg(c) {
					go func(paused bool) {
						if err := SetTaskSchedulerPaused(app.rootDir, paused); err != nil {
							app.showBalloonAsync("Lỗi đồng bộ Task Scheduler", err.Error())
						}
						app.requestPopupRefreshAsync()
					}(c.BotPaused)
				}
			},
		},
		{Separator: true},
		{Label: "Mở tệp cấu hình", KeepOpen: false, OnClick: func() { _ = ShellOpen(shared.ConfigPath(app.rootDir)) }},
		{
			Label:    "Tải lại cấu hình",
			KeepOpen: true,
			OnClick: func() {
				if reloaded, err := shared.LoadConfig(app.rootDir); err != nil {
					app.showBalloon("Tải lại cấu hình", err.Error())
				} else {
					app.cfg = reloaded
					app.updateTrayAppearance()
					app.requestRefreshAsync()
					app.showBalloon("MS Rewards Bot", "Đã tải lại data/config.json và cập nhật trạng thái.")
				}
			},
		},
		{
			Label:    "Mở tệp nhật ký",
			KeepOpen: false,
			OnClick: func() {
				logPath := filepath.Join(app.rootDir, "logs", fmt.Sprintf("supervisor_%s.log", time.Now().Format("2006-01-02")))
				if _, err := os.Stat(logPath); err != nil {
					logPath = filepath.Join(app.rootDir, "logs")
				}
				_ = ShellOpen(logPath)
			},
		},
		{Label: "Tiện ích khác", Submenu: utilsSub},
		{Separator: true},
		{
			Label:    "Khởi động cùng hệ thống",
			Checked:  IsAutoStartEnabled(),
			KeepOpen: true,
			OnClick: func() {
				next := !IsAutoStartEnabled()
				if err := SetAutoStartEnabled(next); err != nil {
					app.showBalloon("Lỗi khởi động cùng Windows", err.Error())
				}
			},
		},
		{Label: "Cài đặt chi tiết...", KeepOpen: false, OnClick: app.openSettingsDialog},
		{Label: "Thông tin & đường dẫn", KeepOpen: false, OnClick: func() { ShowInfoDialog(app.hwnd, app.rootDir) }},
		{Label: "Thoát", Danger: true, KeepOpen: false, OnClick: app.quit},
	}
}

func (app *trayApp) showContextMenu(triggerMsg string) {
	switch CheckDarkPopupTrigger(time.Now()) {
	case popupActionIgnore:
		return
	case popupActionCloseOnly:
		CloseActiveDarkPopup("TRAY_TOGGLE")
		return
	}

	// Capture active foreground app right before stealing focus for the popup menu.
	app.captureForegroundApp()

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	var iconRectPtr *RectI
	if ir, ok := getTrayIconRect(app.hwnd, trayIconID); ok {
		iconRectCopy := ir
		iconRectPtr = &iconRectCopy
	}
	items := translateMenuItems(app.buildTrayMenuItemsWithOptions(true), readTrayUILang(app.rootDir))
	ShowDarkPopupMenu(app.hwnd, pt.x, pt.y, items, DarkPopupOptions{
		TriggerMsg:   triggerMsg,
		RebuildItems: func() []DarkMenuItem { return translateMenuItems(app.buildTrayMenuItemsWithOptions(false), readTrayUILang(app.rootDir)) },
		ResolveIcon:  app.icons.ResolveByState,
		IconRect:     iconRectPtr,
		FromTray:     true,
	})
}
