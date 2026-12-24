package shared

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfig_DefaultsAndRoundTrip(t *testing.T) {
	rootDir := t.TempDir()

	// Missing file -> creates defaults with respect_running_apps=false and seeded apps enabled=false.
	cfg, err := LoadConfig(rootDir)
	if err != nil {
		t.Fatalf("LoadConfig default create failed: %v", err)
	}
	if cfg.SchemaVersion != 1 || cfg.RespectRunningApps {
		t.Fatalf("unexpected defaults: schema=%d respect=%v", cfg.SchemaVersion, cfg.RespectRunningApps)
	}
	if len(cfg.SleepBlockApps) == 0 {
		t.Fatalf("expected legacy dev apps seeded with enabled=false")
	}
	for _, a := range cfg.SleepBlockApps {
		if a.Enabled {
			t.Fatalf("seeded app %s must default to enabled=false", a.Exe)
		}
	}

	// Modify values, save twice to verify .bak creation, then reload.
	cfg.ActiveStart = "08:15"
	cfg.ActiveEnd = "21:45"
	cfg.AutoSleepMode = "hibernate"
	cfg.AutoSleepWaitSec = 30
	cfg.BotPaused = true
	cfg.RespectRunningApps = true
	cfg.EnableVisualSearch = false
	cfg.SleepBlockApps = []SleepBlockApp{
		{Exe: "Photoshop.exe", Enabled: true},
		{Exe: "Antigravity.exe", Enabled: false},
	}
	if err := SaveConfig(rootDir, cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	if _, err := os.Stat(ConfigPath(rootDir) + ".bak"); err != nil {
		t.Fatalf("expected .bak file after overwrite save: %v", err)
	}

	reloaded, err := LoadConfig(rootDir)
	if err != nil {
		t.Fatalf("LoadConfig reload failed: %v", err)
	}
	if reloaded.ActiveStart != "08:15" || reloaded.ActiveEnd != "21:45" ||
		reloaded.AutoSleepMode != "hibernate" || reloaded.AutoSleepWaitSec != 30 ||
		!reloaded.BotPaused || !reloaded.RespectRunningApps || reloaded.EnableVisualSearch {
		t.Fatalf("round-trip mismatch: %+v", reloaded)
	}
	if len(reloaded.SleepBlockApps) != 2 || reloaded.SleepBlockApps[0].Exe != "Photoshop.exe" || !reloaded.SleepBlockApps[0].Enabled {
		t.Fatalf("sleep_block_apps round-trip mismatch: %+v", reloaded.SleepBlockApps)
	}

	// Explicitly empty sleep_block_apps must stay [] on reload (not re-seed defaults).
	reloaded.SleepBlockApps = []SleepBlockApp{}
	if err := SaveConfig(rootDir, reloaded); err != nil {
		t.Fatalf("SaveConfig empty apps failed: %v", err)
	}
	reloadedEmpty, err := LoadConfig(rootDir)
	if err != nil {
		t.Fatalf("LoadConfig empty reload failed: %v", err)
	}
	if len(reloadedEmpty.SleepBlockApps) != 0 {
		t.Fatalf("expected empty sleep_block_apps to stay empty, got %+v", reloadedEmpty.SleepBlockApps)
	}
}

func TestConfig_PartialMergePreservesUserChoices(t *testing.T) {
	rootDir := t.TempDir()
	dataDir := filepath.Join(rootDir, "data")
	_ = os.MkdirAll(dataDir, 0755)
	partial := `{
  "active_start": "09:00",
  "bot_paused": true,
  "enable_pc_search": false,
  "auto_sleep_wait_sec": 60
}`
	if err := os.WriteFile(ConfigPath(rootDir), []byte(partial), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(rootDir)
	if err != nil {
		t.Fatalf("LoadConfig partial failed: %v", err)
	}
	if cfg.ActiveStart != "09:00" || !cfg.BotPaused || cfg.EnablePCSearch || cfg.AutoSleepWaitSec != 60 {
		t.Fatalf("saved user fields overwritten: %+v", cfg)
	}
	if cfg.ActiveEnd != DefaultActiveEnd || cfg.MaxEmergencyRounds != DefaultMaxEmerg || !cfg.EnableMobileSearch {
		t.Fatalf("missing fields did not get defaults: %+v", cfg)
	}
}

func TestConfig_CorruptRecoveryFromBackup(t *testing.T) {
	rootDir := t.TempDir()
	valid := DefaultConfig()
	valid.ScheduleIntervalMin = 60
	valid.AutoSleepMode = "hibernate"
	if err := SaveConfig(rootDir, valid); err != nil {
		t.Fatal(err)
	}
	// Second save produces .bak containing 60 / hibernate.
	if err := SaveConfig(rootDir, valid); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ConfigPath(rootDir), []byte("{corrupt json"), 0644); err != nil {
		t.Fatal(err)
	}

	recovered, err := LoadConfig(rootDir)
	if err == nil {
		t.Fatalf("expected warning error on corrupt config recovery")
	}
	if recovered.ScheduleIntervalMin != 60 || recovered.AutoSleepMode != "hibernate" {
		t.Fatalf("did not recover from .bak: %+v", recovered)
	}

	entries, _ := os.ReadDir(filepath.Join(rootDir, "data"))
	foundCorrupt := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "config.json.corrupt.") {
			foundCorrupt = true
		}
	}
	if !foundCorrupt {
		t.Fatalf("expected corrupt config file quarantined as config.json.corrupt.*")
	}
}

func TestMatchEnabledSleepBlockAppAndMerge(t *testing.T) {
	apps := []SleepBlockApp{
		{Exe: "Antigravity.exe", Enabled: false},
		{Exe: "  MyGame.exe  ", Enabled: true},
	}
	if got := MatchEnabledSleepBlockApp([]string{"antigravity.exe", "notepad.exe"}, apps); got != "" {
		t.Fatalf("disabled app must not block sleep, got %q", got)
	}
	if got := MatchEnabledSleepBlockApp([]string{"notepad.exe", "MYGAME.EXE"}, apps); !strings.EqualFold(got, "mygame.exe") {
		t.Fatalf("expected case-insensitive match for MyGame.exe, got %q", got)
	}

	merged := MergeSleepBlockAppNames(apps, "antigravity.exe, mygame.exe, NewApp.exe")
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged apps, got %+v", merged)
	}
	if merged[0].Enabled || !merged[1].Enabled || merged[2].Enabled {
		t.Fatalf("MergeSleepBlockAppNames did not preserve existing enabled flags: %+v", merged)
	}
}
