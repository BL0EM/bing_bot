package shared

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	ConfigSchemaVersion = 1
	DefaultActiveStart  = "07:00"
	DefaultActiveEnd    = "22:30"
	DefaultSchedStart   = "07:05"
	DefaultSchedMin     = 40
	DefaultSleepWaitSec = 10
	DefaultJitterMinSec = 15
	DefaultJitterMaxSec = 30
	DefaultMaxEmerg     = 10
)

// SleepBlockApp represents a user-selectable process that blocks Auto-Sleep/Hibernate when enabled.
type SleepBlockApp struct {
	Exe     string `json:"exe"`
	Enabled bool   `json:"enabled"`
}

// Config is the shared persistent schema stored in data/config.json.
type Config struct {
	SchemaVersion        int             `json:"schema_version"`
	ActiveHoursEnabled   bool            `json:"active_hours_enabled"`
	ActiveStart          string          `json:"active_start"`
	ActiveEnd            string          `json:"active_end"`
	ScheduleStart        string          `json:"schedule_start"`
	ScheduleIntervalMin  int             `json:"schedule_interval_min"`
	BotPaused            bool            `json:"bot_paused"`
	AutoSleepEnabled     bool            `json:"auto_sleep_enabled"`
	AutoSleepMode        string          `json:"auto_sleep_mode"`
	AutoSleepWaitSec     int             `json:"auto_sleep_wait_sec"`
	RespectRunningApps   bool            `json:"respect_running_apps"`
	SleepBlockApps       []SleepBlockApp `json:"sleep_block_apps"`
	StartupJitterEnabled bool            `json:"startup_jitter_enabled"`
	StartupJitterMinSec  int             `json:"startup_jitter_min_sec"`
	StartupJitterMaxSec  int             `json:"startup_jitter_max_sec"`
	EnablePCSearch       bool            `json:"enable_pc_search"`
	EnableMobileSearch   bool            `json:"enable_mobile_search"`
	EnableVisualSearch   bool            `json:"enable_visual_search"`
	EnableEdgeBrowsing   bool            `json:"enable_edge_browsing"`
	EnableRewardsApp     bool            `json:"enable_rewards_app"`
	MaxEmergencyRounds   int             `json:"max_emergency_rounds"`
	NotificationsEnabled bool            `json:"notifications_enabled"`
}

// DefaultConfig returns the default persistent configuration.
// Legacy hardcoded dev apps are seeded with enabled=false and respect_running_apps=false.
func DefaultConfig() Config {
	return Config{
		SchemaVersion:       ConfigSchemaVersion,
		ActiveHoursEnabled:  true,
		ActiveStart:         DefaultActiveStart,
		ActiveEnd:           DefaultActiveEnd,
		ScheduleStart:       DefaultSchedStart,
		ScheduleIntervalMin: DefaultSchedMin,
		BotPaused:           false,
		AutoSleepEnabled:    true,
		AutoSleepMode:       "sleep",
		AutoSleepWaitSec:    DefaultSleepWaitSec,
		RespectRunningApps:  false,
		SleepBlockApps: []SleepBlockApp{
			{Exe: "Antigravity.exe", Enabled: false},
			{Exe: "Code.exe", Enabled: false},
			{Exe: "Code - Insiders.exe", Enabled: false},
		},
		StartupJitterEnabled: true,
		StartupJitterMinSec:  DefaultJitterMinSec,
		StartupJitterMaxSec:  DefaultJitterMaxSec,
		EnablePCSearch:       true,
		EnableMobileSearch:   true,
		EnableVisualSearch:   true,
		EnableEdgeBrowsing:   true,
		EnableRewardsApp:     true,
		MaxEmergencyRounds:   DefaultMaxEmerg,
		NotificationsEnabled: true,
	}
}

// ConfigPath returns the absolute/joined path to data/config.json under rootDir.
func ConfigPath(rootDir string) string {
	return filepath.Join(rootDir, "data", "config.json")
}

// ValidateHHMM validates strict HH:MM 24-hour format and returns (hour, min, ok).
func ValidateHHMM(raw string) (int, int, bool) {
	s := strings.TrimSpace(raw)
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(s[:2])
	m, err2 := strconv.Atoi(s[3:])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// NormalizeSleepBlockApps trims whitespace, drops empty entries, and deduplicates case-insensitively.
func NormalizeSleepBlockApps(apps []SleepBlockApp) []SleepBlockApp {
	out := make([]SleepBlockApp, 0, len(apps))
	for _, a := range apps {
		exe := strings.TrimSpace(a.Exe)
		if exe == "" {
			continue
		}
		exe = filepath.Base(exe)
		if exe == "" || exe == "." || exe == string(filepath.Separator) {
			continue
		}
		foundIdx := -1
		for i := range out {
			if strings.EqualFold(out[i].Exe, exe) {
				foundIdx = i
				break
			}
		}
		if foundIdx >= 0 {
			if a.Enabled {
				out[foundIdx].Enabled = true
			}
			continue
		}
		out = append(out, SleepBlockApp{
			Exe:     exe,
			Enabled: a.Enabled,
		})
	}
	return out
}

// MergeSleepBlockAppNames updates SleepBlockApps from a comma-separated list of exe names
// while preserving the existing Enabled flag of previously configured entries.
func MergeSleepBlockAppNames(existing []SleepBlockApp, csv string) []SleepBlockApp {
	enabledMap := make(map[string]bool, len(existing))
	for _, a := range existing {
		exe := strings.TrimSpace(a.Exe)
		if exe != "" {
			enabledMap[strings.ToLower(exe)] = a.Enabled
		}
	}
	parts := strings.Split(csv, ",")
	merged := make([]SleepBlockApp, 0, len(parts))
	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		name = filepath.Base(name)
		if name == "" || name == "." || name == string(filepath.Separator) {
			continue
		}
		merged = append(merged, SleepBlockApp{
			Exe:     name,
			Enabled: enabledMap[strings.ToLower(name)],
		})
	}
	return NormalizeSleepBlockApps(merged)
}

// FormatSleepBlockAppsCSV renders SleepBlockApps as a comma-separated exe list.
func FormatSleepBlockAppsCSV(apps []SleepBlockApp) string {
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		name := strings.TrimSpace(a.Exe)
		if name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

// NormalizeConfig clamps invalid fields safely without discarding valid user choices.
func NormalizeConfig(cfg Config) Config {
	if cfg.SchemaVersion <= 0 {
		cfg.SchemaVersion = ConfigSchemaVersion
	}
	if _, _, ok := ValidateHHMM(cfg.ActiveStart); !ok {
		cfg.ActiveStart = DefaultActiveStart
	} else {
		cfg.ActiveStart = strings.TrimSpace(cfg.ActiveStart)
	}
	if _, _, ok := ValidateHHMM(cfg.ActiveEnd); !ok {
		cfg.ActiveEnd = DefaultActiveEnd
	} else {
		cfg.ActiveEnd = strings.TrimSpace(cfg.ActiveEnd)
	}
	if _, _, ok := ValidateHHMM(cfg.ScheduleStart); !ok {
		cfg.ScheduleStart = DefaultSchedStart
	} else {
		cfg.ScheduleStart = strings.TrimSpace(cfg.ScheduleStart)
	}
	if cfg.ScheduleIntervalMin < 5 {
		cfg.ScheduleIntervalMin = DefaultSchedMin
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.AutoSleepMode))
	if mode != "hibernate" && mode != "sleep" {
		mode = "sleep"
	}
	cfg.AutoSleepMode = mode
	if cfg.AutoSleepWaitSec <= 0 {
		cfg.AutoSleepWaitSec = DefaultSleepWaitSec
	}
	if cfg.StartupJitterMinSec < 0 {
		cfg.StartupJitterMinSec = 0
	}
	if cfg.StartupJitterMaxSec < 0 {
		cfg.StartupJitterMaxSec = 0
	}
	if cfg.StartupJitterMaxSec < cfg.StartupJitterMinSec {
		cfg.StartupJitterMaxSec = cfg.StartupJitterMinSec
	}
	if cfg.MaxEmergencyRounds <= 0 {
		cfg.MaxEmergencyRounds = DefaultMaxEmerg
	}
	if cfg.SleepBlockApps == nil {
		cfg.SleepBlockApps = []SleepBlockApp{}
	} else {
		cfg.SleepBlockApps = NormalizeSleepBlockApps(cfg.SleepBlockApps)
	}
	return cfg
}

func quarantineCorruptConfig(cfgPath string) string {
	stamp := time.Now().Format("20060102_150405")
	corruptPath := fmt.Sprintf("%s.corrupt.%s", cfgPath, stamp)
	if _, err := os.Stat(corruptPath); err == nil {
		corruptPath = fmt.Sprintf("%s.corrupt.%s_%03d", cfgPath, stamp, time.Now().Nanosecond()/1e6)
	}
	if err := os.Rename(cfgPath, corruptPath); err != nil {
		if raw, rErr := os.ReadFile(cfgPath); rErr == nil {
			_ = os.WriteFile(corruptPath, raw, 0644)
		}
	}
	return corruptPath
}

func parseConfigOntoDefaults(raw []byte) (Config, error) {
	cfg := DefaultConfig()
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, fmt.Errorf("empty config json")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return cfg, err
	}
	if probe == nil {
		return cfg, fmt.Errorf("config json is not an object")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	if rawApps, exists := probe["sleep_block_apps"]; exists {
		trimmed := strings.TrimSpace(string(rawApps))
		if trimmed == "null" {
			cfg.SleepBlockApps = []SleepBlockApp{}
		}
	}
	return NormalizeConfig(cfg), nil
}

// SaveConfig atomically saves cfg to data/config.json with .bak backup.
func SaveConfig(rootDir string, cfg Config) error {
	normalized := NormalizeConfig(cfg)
	return WriteAtomicJSON(ConfigPath(rootDir), normalized, true)
}

// LoadConfig safely loads data/config.json, creating defaults if missing,
// merging missing fields for forward compatibility, and quarantining corrupt JSON
// with automatic fallback to data/config.json.bak before defaults.
func LoadConfig(rootDir string) (Config, error) {
	cfgPath := ConfigPath(rootDir)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			def := DefaultConfig()
			saveErr := SaveConfig(rootDir, def)
			return def, saveErr
		}
		return DefaultConfig(), err
	}

	cfg, parseErr := parseConfigOntoDefaults(raw)
	if parseErr == nil {
		return cfg, nil
	}

	corruptPath := quarantineCorruptConfig(cfgPath)
	bakPath := cfgPath + ".bak"
	if bakRaw, bakErr := os.ReadFile(bakPath); bakErr == nil {
		if recovered, recErr := parseConfigOntoDefaults(bakRaw); recErr == nil {
			_ = SaveConfig(rootDir, recovered)
			return recovered, fmt.Errorf("config.json corrupted (moved to %s); recovered from .bak: %w", filepath.Base(corruptPath), parseErr)
		}
	}

	def := DefaultConfig()
	_ = SaveConfig(rootDir, def)
	return def, fmt.Errorf("config.json corrupted (moved to %s); reset to defaults: %w", filepath.Base(corruptPath), parseErr)
}

// HasEnabledSleepBlockApp reports whether at least one SleepBlockApp is enabled.
func HasEnabledSleepBlockApp(cfg Config) bool {
	for _, a := range cfg.SleepBlockApps {
		if a.Enabled && strings.TrimSpace(a.Exe) != "" {
			return true
		}
	}
	return false
}
