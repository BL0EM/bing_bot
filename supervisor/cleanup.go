package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const cleanupLogRetentionDays = 14
const cleanupTempRetentionDays = 7

var protectedDataFiles = map[string]struct{}{
	"config.json":        {},
	"config.json.bak":    {},
	"runtime_state.json": {},
}

func isProtectedDataFile(name string) bool {
	_, ok := protectedDataFiles[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

var allowlistedProfileCacheSubpaths = []string{
	"Default/Cache",
	"Default/Code Cache",
	"Default/GPUCache",
	"Default/Service Worker/CacheStorage",
	"Default/Service Worker/ScriptCache",
	"GrShaderCache",
	"GraphiteDawnCache",
	"ShaderCache",
	"Crashpad",
	"BrowserMetrics",
	"OptGuideOnDeviceModel",
}

// CleanupSummary reports the result of a RunDailyCleanup invocation.
type CleanupSummary struct {
	DateKey     string
	Skipped     bool
	RemovedDirs int
	RemovedLogs int
}

// RunDailyCleanup runs at most once per calendar day (guarded by data/last_cleanup_date.txt):
//   - Removes only the 11 allowlisted Chromium/Edge cache directories under profiles/<account>/{desktop,mobile}
//   - Prunes logs/supervisor_*.log files strictly older than 14 days (never deleting today's log)
//   - Atomically records today's date in data/last_cleanup_date.txt
func RunDailyCleanup(rootDir, account string, now time.Time, logf func(string, ...any)) CleanupSummary {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	today := now.Format("2006-01-02")
	summary := CleanupSummary{DateKey: today}

	markerPath := filepath.Join(rootDir, "data", "last_cleanup_date.txt")
	if raw, err := os.ReadFile(markerPath); err == nil {
		if strings.TrimSpace(string(raw)) == today {
			summary.Skipped = true
			return summary
		}
	}

	cleanAccount := strings.TrimSpace(account)
	if cleanAccount != "" {
		summary.RemovedDirs = cleanupProfileCaches(rootDir, cleanAccount)
	}
	summary.RemovedLogs = pruneOldSupervisorLogs(filepath.Join(rootDir, "logs"), now)
	_ = pruneStaleVsTempFiles(filepath.Join(rootDir, "data", "vs_images"), now)

	if err := writeAtomicFile(markerPath, []byte(today+"\n")); err != nil {
		logf("[Cleanup] Warning: failed to write %s: %v", markerPath, err)
	}

	logf("[Cleanup] Daily cleanup complete (date=%s, removed_dirs=%d, removed_logs=%d)",
		today, summary.RemovedDirs, summary.RemovedLogs)
	return summary
}

func cleanupProfileCaches(rootDir, account string) int {
	profilesRoot := filepath.Join(rootDir, "profiles")
	removed := 0

	for _, kind := range []string{"desktop", "mobile"} {
		profileSubdir := filepath.Join(profilesRoot, account, kind)
		if !isWithinDir(profilesRoot, profileSubdir) {
			continue
		}
		info, err := os.Stat(profileSubdir)
		if err != nil || !info.IsDir() {
			continue
		}
		resolvedBase, baseErr := filepath.EvalSymlinks(profileSubdir)

		for _, relSubpath := range allowlistedProfileCacheSubpaths {
			target := filepath.Join(profileSubdir, filepath.FromSlash(relSubpath))
			if !isWithinDir(profileSubdir, target) {
				continue
			}
			if _, statErr := os.Lstat(target); statErr != nil {
				continue
			}
			if baseErr == nil {
				resolvedParent, parentErr := filepath.EvalSymlinks(filepath.Dir(target))
				if parentErr != nil || (resolvedParent != resolvedBase && !isWithinDir(resolvedBase, resolvedParent)) {
					continue
				}
			}
			if rmErr := os.RemoveAll(target); rmErr == nil {
				removed++
			}
		}
	}

	return removed
}

func pruneOldSupervisorLogs(logsDir string, now time.Time) int {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return 0
	}

	todayStr := now.Format("2006-01-02")
	todayLogName := fmt.Sprintf("supervisor_%s.log", todayStr)
	todayDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	cutoffDate := todayDate.AddDate(0, 0, -cleanupLogRetentionDays)
	cutoffTime := now.Add(-time.Duration(cleanupLogRetentionDays) * 24 * time.Hour)

	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "supervisor_") || !strings.HasSuffix(name, ".log") {
			continue
		}
		if name == todayLogName {
			continue
		}

		isOlder := false
		dateStr := strings.TrimSuffix(strings.TrimPrefix(name, "supervisor_"), ".log")
		if len(dateStr) == len("2006-01-02") {
			if parsedDate, parseErr := time.ParseInLocation("2006-01-02", dateStr, now.Location()); parseErr == nil {
				isOlder = parsedDate.Before(cutoffDate)
			} else if info, infoErr := entry.Info(); infoErr == nil {
				isOlder = info.ModTime().Before(cutoffTime)
			}
		} else if info, infoErr := entry.Info(); infoErr == nil {
			isOlder = info.ModTime().Before(cutoffTime)
		}

		if !isOlder {
			continue
		}
		if rmErr := os.Remove(filepath.Join(logsDir, name)); rmErr == nil {
			removed++
		}
	}

	return removed
}

// pruneStaleVsTempFiles removes only stuck temporary (*.tmp) files older than 7 days
// inside data/vs_images/, never deleting unused image files.
func pruneStaleVsTempFiles(vsImagesDir string, now time.Time) int {
	entries, err := os.ReadDir(vsImagesDir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-time.Duration(cleanupTempRetentionDays) * 24 * time.Hour)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if rmErr := os.Remove(filepath.Join(vsImagesDir, entry.Name())); rmErr == nil {
			removed++
		}
	}
	return removed
}

func isWithinDir(baseDir, targetPath string) bool {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}
