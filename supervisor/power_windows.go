//go:build windows

package main

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"ms-rewards-supervisor/internal/shared"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modPowrProf = windows.NewLazySystemDLL("powrprof.dll")

	procGetLastInputInfo         = modUser32.NewProc("GetLastInputInfo")
	procGetTickCount64           = modKernel32.NewProc("GetTickCount64")
	procSetThreadExecutionState  = modKernel32.NewProc("SetThreadExecutionState")
	procSetSuspendState          = modPowrProf.NewProc("SetSuspendState")
)

const (
	esContinuous     uintptr = 0x80000000
	esSystemRequired uintptr = 0x00000001

	defaultAutoSleepIdleWait          = 10 * time.Second
	defaultAutoHibernateIdleWait      = 30 * time.Second
	defaultCircadianHibernateIdleWait = 15 * time.Second
)

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

// SetSystemAwake keeps Windows awake while the supervisor runs Stage 1-3.
// MUST only be called from rewards-supervisor.exe, never from rewards-tray.exe.
func SetSystemAwake() error {
	ret, _, callErr := procSetThreadExecutionState.Call(esContinuous | esSystemRequired)
	if ret == 0 {
		return fmt.Errorf("SetThreadExecutionState(ES_CONTINUOUS|ES_SYSTEM_REQUIRED) failed: %w", callErr)
	}
	return nil
}

// ClearSystemAwake restores normal Windows sleep behavior.
func ClearSystemAwake() error {
	ret, _, callErr := procSetThreadExecutionState.Call(esContinuous)
	if ret == 0 {
		return fmt.Errorf("SetThreadExecutionState(ES_CONTINUOUS) failed: %w", callErr)
	}
	return nil
}

// GetSystemIdleDuration returns elapsed duration since the last mouse or keyboard input.
func GetSystemIdleDuration() (time.Duration, error) {
	var li lastInputInfo
	li.cbSize = uint32(unsafe.Sizeof(li))

	ret, _, callErr := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li)))
	if ret == 0 {
		return 0, fmt.Errorf("GetLastInputInfo failed: %w", callErr)
	}
	tick64, _, _ := procGetTickCount64.Call()
	elapsedMs := uint32(tick64) - li.dwTime
	return time.Duration(elapsedMs) * time.Millisecond, nil
}

func setSuspendState(hibernate bool) error {
	var hibernateFlag uintptr
	if hibernate {
		hibernateFlag = 1
	}
	ret, _, callErr := procSetSuspendState.Call(hibernateFlag, 0, 0)
	if ret == 0 {
		return fmt.Errorf("SetSuspendState(hibernate=%v) failed: %w", hibernate, callErr)
	}
	return nil
}

// SuspendSystem puts Windows into Sleep (S3) mode while keeping wake timers enabled (disableWakeEvent=0).
func SuspendSystem() error {
	return setSuspendState(false)
}

// HibernateSystem puts Windows into Hibernate (S4) mode while keeping wake timers enabled (disableWakeEvent=0).
func HibernateSystem() error {
	return setSuspendState(true)
}

var hibernateSystemFn = HibernateSystem

// AutoSleepDeps injects dependencies so Smart Auto-Sleep and Auto-Hibernate decision logic can be unit tested cleanly.
type AutoSleepDeps struct {
	FindBlockedProc func() string
	GetIdle         func() (time.Duration, error)
	SleepWait       func(time.Duration)
	Suspend         func() error
	Hibernate       func() error
	IdleWindow      time.Duration
	HibernateWindow time.Duration
	CircadianWindow time.Duration
}

// DefaultAutoSleepDeps returns the production Win32 dependencies without any hardcoded blocked apps.
func DefaultAutoSleepDeps() AutoSleepDeps {
	return DefaultAutoSleepDepsForConfig(DefaultConfig())
}

// DefaultAutoSleepDepsForConfig builds Win32 dependencies driven strictly by data/config.json.
func DefaultAutoSleepDepsForConfig(cfg Config) AutoSleepDeps {
	wait := time.Duration(cfg.AutoSleepWaitSec) * time.Second
	if wait <= 0 {
		wait = defaultAutoSleepIdleWait
	}
	return AutoSleepDeps{
		FindBlockedProc: func() string {
			return shared.FindBlockedAppForConfig(cfg)
		},
		GetIdle:         GetSystemIdleDuration,
		SleepWait:       time.Sleep,
		Suspend:         SuspendSystem,
		Hibernate:       hibernateSystemFn,
		IdleWindow:      wait,
		HibernateWindow: wait,
		CircadianWindow: wait,
	}
}

// ShouldAttemptAutoSleep gates Smart Auto-Sleep strictly on exitCode == 0 and neither --no-sleep nor --dry-run.
func ShouldAttemptAutoSleep(exitCode int, noSleep bool, dryRun bool) bool {
	return exitCode == 0 && !noSleep && !dryRun
}

// PostRunPowerOptions controls power transitions after a supervisor run.
type PostRunPowerOptions struct {
	NoSleep   bool
	DryRun    bool
	Manual    bool
	Emergency bool
}

type powerTransitionConfig struct {
	tag           string
	verb          string
	actionLabel   string
	idleWindow    time.Duration
	readyLog      string
	action        func() error
	successReason string
	errorReason   string
}

// runIdlePowerTransition enforces configured selected-app blocking (if any) and >= idleWindow input idle
// before executing the requested power state transition (Sleep S3 or Hibernate S4).
func runIdlePowerTransition(deps AutoSleepDeps, cfg powerTransitionConfig, logf func(string, ...any)) (bool, string) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	findProc := deps.FindBlockedProc
	if findProc == nil {
		findProc = func() string { return "" }
	}
	getIdle := deps.GetIdle
	if getIdle == nil {
		getIdle = GetSystemIdleDuration
	}
	sleepWait := deps.SleepWait
	if sleepWait == nil {
		sleepWait = time.Sleep
	}

	if proc := findProc(); proc != "" {
		logf("%s Skipping %s because selected app is running: %s", cfg.tag, cfg.verb, proc)
		return false, proc
	}

	logf("%s No blocking app running. Waiting %s to monitor mouse/keyboard input...", cfg.tag, cfg.idleWindow)
	sleepWait(cfg.idleWindow)

	idleDur, err := getIdle()
	if err != nil {
		logf("%s Aborting %s: failed to query input idle duration (%v).", cfg.tag, cfg.verb, err)
		return false, "idle-query-error"
	}
	if idleDur < cfg.idleWindow {
		logf("%s Aborting %s: user mouse/keyboard input detected during wait (idle=%s < %s).",
			cfg.tag, cfg.verb, idleDur.Round(time.Millisecond), cfg.idleWindow)
		return false, "user-input-detected"
	}

	if proc := findProc(); proc != "" {
		logf("%s Aborting %s: selected app started during wait: %s", cfg.tag, cfg.verb, proc)
		return false, proc
	}

	logf("%s", cfg.readyLog)
	if err := cfg.action(); err != nil {
		logf("%s Failed to enter %s mode: %v", cfg.tag, cfg.actionLabel, err)
		return false, cfg.errorReason
	}
	return true, cfg.successReason
}

// RunAutoSleep enforces selected-app blocking (via deps.FindBlockedProc) and >= IdleWindow idle before sleeping.
func RunAutoSleep(deps AutoSleepDeps, logf func(string, ...any)) (bool, string) {
	idleWindow := deps.IdleWindow
	if idleWindow <= 0 {
		idleWindow = defaultAutoSleepIdleWait
	}
	suspendFn := deps.Suspend
	if suspendFn == nil {
		suspendFn = SuspendSystem
	}
	return runIdlePowerTransition(deps, powerTransitionConfig{
		tag:           "[Auto-Sleep]",
		verb:          "sleep",
		actionLabel:   "Sleep",
		idleWindow:    idleWindow,
		readyLog:      "[Auto-Sleep] System completely idle -> Putting machine to Sleep...",
		action:        suspendFn,
		successReason: "slept",
		errorReason:   "suspend-error",
	}, logf)
}

func resolveHibernateFn(deps AutoSleepDeps) func() error {
	if deps.Hibernate != nil {
		return deps.Hibernate
	}
	return hibernateSystemFn
}

// RunAutoHibernate enforces selected-app blocking and >= HibernateWindow idle before hibernating (S4).
func RunAutoHibernate(deps AutoSleepDeps, logf func(string, ...any)) (bool, string) {
	idleWindow := deps.HibernateWindow
	if idleWindow <= 0 {
		idleWindow = defaultAutoHibernateIdleWait
	}
	return runIdlePowerTransition(deps, powerTransitionConfig{
		tag:           "[Auto-Hibernate]",
		verb:          "hibernate",
		actionLabel:   "Hibernate",
		idleWindow:    idleWindow,
		readyLog:      "[Auto-Hibernate] System idle -> Putting machine into Hibernate (S4)...",
		action:        resolveHibernateFn(deps),
		successReason: "hibernated",
		errorReason:   "hibernate-error",
	}, logf)
}

// RunCircadianHibernate enforces selected-app blocking and >= CircadianWindow idle before hibernating outside active hours.
func RunCircadianHibernate(deps AutoSleepDeps, logf func(string, ...any)) (bool, string) {
	idleWindow := deps.CircadianWindow
	if idleWindow <= 0 {
		idleWindow = defaultCircadianHibernateIdleWait
	}
	return runIdlePowerTransition(deps, powerTransitionConfig{
		tag:           "[Auto-Hibernate]",
		verb:          "hibernate",
		actionLabel:   "Hibernate",
		idleWindow:    idleWindow,
		readyLog:      "[Auto-Hibernate] Circadian Guard active (outside active hours) & system idle -> Putting machine into Hibernate (S4)...",
		action:        resolveHibernateFn(deps),
		successReason: "hibernated",
		errorReason:   "hibernate-error",
	}, logf)
}

// HandlePostRunPowerWithConfig applies the configured Auto-Sleep / Auto-Hibernate policy from data/config.json.
func HandlePostRunPowerWithConfig(
	cfg Config,
	exitCode int,
	opts PostRunPowerOptions,
	deps AutoSleepDeps,
	logf func(string, ...any),
) (bool, string) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if opts.Manual || opts.Emergency || opts.DryRun || opts.NoSleep || !cfg.AutoSleepEnabled {
		return false, "power-policy-skipped"
	}
	if exitCode != 0 && exitCode != 10 {
		return false, "power-policy-skipped"
	}

	waitDur := time.Duration(cfg.AutoSleepWaitSec) * time.Second
	if waitDur <= 0 {
		waitDur = defaultAutoSleepIdleWait
	}
	deps.IdleWindow = waitDur
	deps.HibernateWindow = waitDur
	deps.CircadianWindow = waitDur

	mode := strings.ToLower(strings.TrimSpace(cfg.AutoSleepMode))
	if mode == "hibernate" {
		if exitCode == 10 {
			return RunCircadianHibernate(deps, logf)
		}
		return RunAutoHibernate(deps, logf)
	}
	return RunAutoSleep(deps, logf)
}

// HandlePostRunPower preserves compatibility with legacy tests while delegating to config-free power rules.
func HandlePostRunPower(
	rootDir string,
	exitCode int,
	noSleep bool,
	noHibernate bool,
	dryRun bool,
	now time.Time,
	deps AutoSleepDeps,
	logf func(string, ...any),
) (bool, string) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if exitCode == 10 {
		if noHibernate || dryRun {
			return false, "hibernate-disabled"
		}
		return RunCircadianHibernate(deps, logf)
	}
	if !ShouldAttemptAutoSleep(exitCode, noSleep, dryRun) {
		return false, "power-policy-skipped"
	}

	today := now.Format("2006-01-02")
	status, matchedToday := readDailyStatus(rootDir, today)
	if matchedToday && status.AllDone && !noHibernate {
		return RunAutoHibernate(deps, logf)
	}
	return RunAutoSleep(deps, logf)
}
