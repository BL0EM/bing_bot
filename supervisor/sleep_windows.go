//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modPowrProf = windows.NewLazySystemDLL("powrprof.dll")

	procGetLastInputInfo = modUser32.NewProc("GetLastInputInfo")
	procGetTickCount64   = modKernel32.NewProc("GetTickCount64")
	procSetSuspendState  = modPowrProf.NewProc("SetSuspendState")
)

const (
	defaultAutoSleepIdleWait          = 10 * time.Second
	defaultAutoHibernateIdleWait      = 30 * time.Second
	defaultCircadianHibernateIdleWait = 15 * time.Second
)

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

// isTargetDevProcess returns true only for Antigravity / Antigravity IDE or VS Code executables.
func isTargetDevProcess(exeName string) bool {
	trimmed := strings.TrimSpace(exeName)
	if trimmed == "" {
		return false
	}
	base := strings.ToLower(strings.TrimSpace(filepath.Base(trimmed)))
	if strings.Contains(base, "antigravity") {
		return true
	}
	return base == "code.exe" || base == "code - insiders.exe"
}

// FindBlockedDevProcess scans all running OS processes via CreateToolhelp32Snapshot
// and returns the executable name if Antigravity / Antigravity IDE or VS Code is running.
func FindBlockedDevProcess() string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil || snap == windows.InvalidHandle {
		return ""
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))

	if err := windows.Process32First(snap, &pe); err != nil {
		return ""
	}
	for {
		exeName := windows.UTF16ToString(pe.ExeFile[:])
		if isTargetDevProcess(exeName) {
			return exeName
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return ""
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

// DefaultAutoSleepDeps returns the production Win32 dependencies for Smart Auto-Sleep and Auto-Hibernate.
func DefaultAutoSleepDeps() AutoSleepDeps {
	return AutoSleepDeps{
		FindBlockedProc: FindBlockedDevProcess,
		GetIdle:         GetSystemIdleDuration,
		SleepWait:       time.Sleep,
		Suspend:         SuspendSystem,
		Hibernate:       hibernateSystemFn,
		IdleWindow:      defaultAutoSleepIdleWait,
		HibernateWindow: defaultAutoHibernateIdleWait,
		CircadianWindow: defaultCircadianHibernateIdleWait,
	}
}

// ShouldAttemptAutoSleep gates Smart Auto-Sleep strictly on exitCode == 0 and neither --no-sleep nor --dry-run.
func ShouldAttemptAutoSleep(exitCode int, noSleep bool, dryRun bool) bool {
	return exitCode == 0 && !noSleep && !dryRun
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

// runIdlePowerTransition enforces the dual condition (no Antigravity/VS Code process AND >= idleWindow mouse/keyboard idle)
// before executing the requested power state transition (Sleep S3 or Hibernate S4).
func runIdlePowerTransition(deps AutoSleepDeps, cfg powerTransitionConfig, logf func(string, ...any)) (bool, string) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	findProc := deps.FindBlockedProc
	if findProc == nil {
		findProc = FindBlockedDevProcess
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
		logf("%s Skipping %s because target app is running: %s", cfg.tag, cfg.verb, proc)
		return false, proc
	}

	logf("%s No target dev apps running. Waiting %s to monitor mouse/keyboard input...", cfg.tag, cfg.idleWindow)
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
		logf("%s Aborting %s: target app started during wait: %s", cfg.tag, cfg.verb, proc)
		return false, proc
	}

	logf("%s", cfg.readyLog)
	if err := cfg.action(); err != nil {
		logf("%s Failed to enter %s mode: %v", cfg.tag, cfg.actionLabel, err)
		return false, cfg.errorReason
	}
	return true, cfg.successReason
}

// RunAutoSleep enforces the dual condition (no Antigravity/VS Code process AND >= 10s mouse/keyboard idle) before sleeping.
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

// RunAutoHibernate enforces the dual condition (no Antigravity/VS Code process AND >= 30s mouse/keyboard idle)
// before putting the machine into Hibernate (S4) after 100% daily completion.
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
		readyLog:      "[Auto-Hibernate] All daily tasks 100% complete & system idle -> Putting machine into Hibernate (S4)...",
		action:        resolveHibernateFn(deps),
		successReason: "hibernated",
		errorReason:   "hibernate-error",
	}, logf)
}

// RunCircadianHibernate enforces the dual condition (no Antigravity/VS Code process AND >= 15s mouse/keyboard idle)
// before putting the machine back into Hibernate (S4) when woken outside active hours (07:00-22:30).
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
		readyLog:      "[Auto-Hibernate] Circadian Guard active (outside 07:00 - 22:30) & system idle -> Putting machine into Hibernate (S4)...",
		action:        resolveHibernateFn(deps),
		successReason: "hibernated",
		errorReason:   "hibernate-error",
	}, logf)
}
