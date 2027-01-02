//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"ms-rewards-supervisor/internal/shared"
)

const (
	createNoWindow = 0x08000000
	runRegPath     = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValue    = "MSRewardsTray"
	taskSchedName  = "MicrosoftRewardsAutoPilot"
)

var (
	modShell32Sys     = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteW = modShell32Sys.NewProc("ShellExecuteW")
)

func resolveRootDir() string {
	exe, err := os.Executable()
	if err == nil {
		exeDir := filepath.Dir(exe)
		if _, statErr := os.Stat(filepath.Join(exeDir, "core", "main.py")); statErr == nil {
			return exeDir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

func resolvePythonExe(rootDir string) string {
	venvPy := filepath.Join(rootDir, ".venv", "Scripts", "python.exe")
	if _, err := os.Stat(venvPy); err == nil {
		return venvPy
	}
	if p, err := exec.LookPath("python"); err == nil {
		return p
	}
	return "python"
}

func hiddenSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}

func runHiddenCommandOutput(name string, workDir string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = hiddenSysProcAttr()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func runHiddenCommandContext(ctx context.Context, name string, workDir string, env []string, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = workDir
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.SysProcAttr = hiddenSysProcAttr()
	err := cmd.Run()
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode(), err
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// ShellOpen opens a file, folder, or URL via Win32 ShellExecuteW with no console flash.
func ShellOpen(target string) error {
	verbPtr, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	targetPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(targetPtr)),
		0,
		0,
		uintptr(windows.SW_SHOWNORMAL),
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW(%s) failed (code=%d): %v", target, ret, callErr)
	}
	return nil
}

// IsAutoStartEnabled reports whether HKCU\...\Run\MSRewardsTray points to the current executable.
func IsAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()

	val, _, err := k.GetStringValue(runRegValue)
	if err != nil {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return strings.TrimSpace(val) != ""
	}
	cleanVal := strings.Trim(strings.TrimSpace(val), `"`)
	return strings.EqualFold(cleanVal, exe)
}

// SetAutoStartEnabled toggles HKCU\Software\Microsoft\Windows\CurrentVersion\Run\MSRewardsTray.
func SetAutoStartEnabled(enabled bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if !enabled {
		err := k.DeleteValue(runRegValue)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(runRegValue, fmt.Sprintf(`"%s"`, exe))
}

// SetTaskSchedulerPaused enables or disables MicrosoftRewardsAutoPilot via PowerShell.
func SetTaskSchedulerPaused(rootDir string, paused bool) error {
	psCmd := fmt.Sprintf(`$ErrorActionPreference='Stop'; Enable-ScheduledTask -TaskName '%s' | Out-Null`, taskSchedName)
	if paused {
		psCmd = fmt.Sprintf(`$ErrorActionPreference='Stop'; Disable-ScheduledTask -TaskName '%s' | Out-Null`, taskSchedName)
	}
	out, err := runHiddenCommandOutput("powershell", rootDir, "-NoProfile", "-NonInteractive", "-Command", psCmd)
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s", out)
		}
		return err
	}
	return nil
}

// UpdateTaskSchedulerSchedule updates MicrosoftRewardsAutoPilot triggers using New-ScheduledTaskTrigger
// while keeping WakeToRun=$true, StopIfGoingOnBatteries=$false, DisallowStartIfOnBatteries=$false.
func UpdateTaskSchedulerSchedule(rootDir string, cfg shared.Config) error {
	sh, sm, ok := shared.ValidateHHMM(cfg.ScheduleStart)
	if !ok {
		sh, sm = 7, 5
	}
	interval := cfg.ScheduleIntervalMin
	if interval < 5 {
		interval = 40
	}

	psScript := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$taskName = '%s'
$task = Get-ScheduledTask -TaskName $taskName
$startTime = (Get-Date).Date.AddHours(%d).AddMinutes(%d)
$daily = New-ScheduledTaskTrigger -Daily -At $startTime
$rep = New-ScheduledTaskTrigger -Once -At $startTime -RepetitionInterval (New-TimeSpan -Minutes %d) -RepetitionDuration (New-TimeSpan -Hours 15 -Minutes 30)
$daily.Repetition = $rep.Repetition
$daily.Repetition.StopAtDurationEnd = $true
$daily.Enabled = $true
$logon = $task.Triggers | Where-Object { $_.CimClass.CimClassName -eq 'MSFT_TaskLogonTrigger' } | Select-Object -First 1
if (-not $logon) {
    $logon = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
}
$logon.Enabled = $true
$settings = New-ScheduledTaskSettingsSet -WakeToRun -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -RunOnlyIfNetworkAvailable -ExecutionTimeLimit (New-TimeSpan -Minutes 35) -MultipleInstances IgnoreNew
Set-ScheduledTask -TaskName $taskName -Trigger @($daily, $logon) -Settings $settings | Out-Null
`, taskSchedName, sh, sm, interval)

	out, err := runHiddenCommandOutput("powershell", rootDir, "-NoProfile", "-NonInteractive", "-Command", psScript)
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s", out)
		}
		return err
	}
	return nil
}

// ResetVisualSearchToday resets visual_search_done=0 and visual_search_attempts=0 for today in data/rewards.db.
func ResetVisualSearchToday(rootDir string) error {
	pyExe := resolvePythonExe(rootDir)
	today := time.Now().Format("2006-01-02")
	script := strings.TrimSpace(`
import datetime, json, os, sqlite3, sys
root_dir, date_key = sys.argv[1], sys.argv[2]
sys.path.insert(0, root_dir)
db_path = os.path.join(root_dir, "data", "rewards.db")
conn = sqlite3.connect(db_path, timeout=5.0)
conn.execute("PRAGMA journal_mode=WAL;")
conn.execute(
    "UPDATE daily_progress SET visual_search_done=0, visual_search_attempts=0, updated_at=? WHERE date_key=? AND account='default'",
    (datetime.datetime.now().isoformat(), date_key),
)
conn.commit()
conn.close()
from core.planner import write_daily_status
from core.state_db import StateDB
from core.config import load_config
from pathlib import Path
data_dir = Path(root_dir) / "data"
db = StateDB(data_dir / "rewards.db")
prog = db.get_daily_progress(date_key, "default")
cfg = load_config(data_dir, create_if_missing=False)
write_daily_status(data_dir, date_key, prog, cfg=cfg)
print("OK")
`)
	out, err := runHiddenCommandOutput(pyExe, rootDir, "-c", script, rootDir, today)
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s", out)
		}
		return err
	}
	return nil
}
