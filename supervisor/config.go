package main

import "ms-rewards-supervisor/internal/shared"

type SleepBlockApp = shared.SleepBlockApp
type Config = shared.Config
type RuntimeState = shared.RuntimeState
type DailyStatus = shared.DailyStatus

func DefaultConfig() Config {
	return shared.DefaultConfig()
}

func LoadConfig(rootDir string) (Config, error) {
	return shared.LoadConfig(rootDir)
}

func SaveConfig(rootDir string, cfg Config) error {
	return shared.SaveConfig(rootDir, cfg)
}

func WriteRuntimeState(rootDir string, st RuntimeState) error {
	return shared.WriteRuntimeState(rootDir, st)
}

func RemoveRuntimeState(rootDir string) {
	shared.RemoveRuntimeState(rootDir)
}

func readDailyStatus(rootDir string, today string) (DailyStatus, bool) {
	return shared.ReadDailyStatus(rootDir, today)
}

func FindBlockedAppForConfig(cfg Config) string {
	return shared.FindBlockedAppForConfig(cfg)
}

func MatchEnabledSleepBlockApp(runningExes []string, apps []SleepBlockApp) string {
	return shared.MatchEnabledSleepBlockApp(runningExes, apps)
}
