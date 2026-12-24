//go:build windows

package shared

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32Proc   = windows.NewLazySystemDLL("user32.dll")
	modKernel32Proc = windows.NewLazySystemDLL("kernel32.dll")

	procEnumWindows              = modUser32Proc.NewProc("EnumWindows")
	procIsWindowVisible          = modUser32Proc.NewProc("IsWindowVisible")
	procGetForegroundWindow      = modUser32Proc.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = modUser32Proc.NewProc("GetWindowThreadProcessId")
	procQueryFullProcessImgNameW = modKernel32Proc.NewProc("QueryFullProcessImageNameW")
)

var systemNoiseApps = map[string]struct{}{
	"explorer.exe":             {},
	"textinputhost.exe":        {},
	"applicationframehost.exe": {},
	"shellexperiencehost.exe":  {},
	"searchhost.exe":           {},
	"rewards-tray.exe":         {},
	"rewards-supervisor.exe":   {},
}

// IsSystemNoiseApp reports whether exe is a Windows shell/tray host process to ignore.
func IsSystemNoiseApp(exe string) bool {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(exe))))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return true
	}
	_, noisy := systemNoiseApps[base]
	return noisy
}

// GetForegroundAppExe returns the executable basename of the current foreground window.
func GetForegroundAppExe() string {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return ""
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	return QueryProcessExeName(pid)
}

// FilterWindowAppNames strips whitespace, extracts basename, removes system noise,
// deduplicates case-insensitively, and sorts A-Z.
func FilterWindowAppNames(rawExes []string) []string {
	seen := make(map[string]struct{}, len(rawExes))
	out := make([]string, 0, len(rawExes))
	for _, raw := range rawExes {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		base := strings.TrimSpace(filepath.Base(trimmed))
		if base == "" || base == "." || base == string(filepath.Separator) {
			continue
		}
		lower := strings.ToLower(base)
		if _, noisy := systemNoiseApps[lower]; noisy {
			continue
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, base)
	}
	sort.Slice(out, func(i, j int) bool {
		li := strings.ToLower(out[i])
		lj := strings.ToLower(out[j])
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

// MatchEnabledSleepBlockApp matches runningExes against enabled entries in apps
// case-insensitively after trimming whitespace.
func MatchEnabledSleepBlockApp(runningExes []string, apps []SleepBlockApp) string {
	enabled := make([]string, 0, len(apps))
	for _, a := range apps {
		if !a.Enabled {
			continue
		}
		exe := strings.TrimSpace(a.Exe)
		if exe == "" {
			continue
		}
		enabled = append(enabled, filepath.Base(exe))
	}
	if len(enabled) == 0 {
		return ""
	}
	for _, proc := range runningExes {
		p := strings.TrimSpace(proc)
		if p == "" {
			continue
		}
		pBase := filepath.Base(p)
		for _, target := range enabled {
			if strings.EqualFold(pBase, target) {
				return pBase
			}
		}
	}
	return ""
}

// ListRunningProcessNames returns executable names of all running processes.
func ListRunningProcessNames() []string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil || snap == windows.InvalidHandle {
		return nil
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil
	}
	var names []string
	for {
		exeName := strings.TrimSpace(windows.UTF16ToString(pe.ExeFile[:]))
		if exeName != "" {
			names = append(names, exeName)
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return names
}

// FindBlockedAppForConfig checks running processes ONLY when
// AutoSleepEnabled && RespectRunningApps && at least one SleepBlockApp is enabled.
func FindBlockedAppForConfig(cfg Config) string {
	if !cfg.AutoSleepEnabled || !cfg.RespectRunningApps {
		return ""
	}
	if !HasEnabledSleepBlockApp(cfg) {
		return ""
	}
	return MatchEnabledSleepBlockApp(ListRunningProcessNames(), cfg.SleepBlockApps)
}

// QueryProcessExeName returns the basename of the executable for pid, or "".
func QueryProcessExeName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || h == 0 {
		return ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r1, _, _ := procQueryFullProcessImgNameW.Call(
		uintptr(h),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r1 == 0 || size == 0 {
		return ""
	}
	fullPath := windows.UTF16ToString(buf[:size])
	return strings.TrimSpace(filepath.Base(fullPath))
}

// IsProcessAlive reports whether pid is currently alive and optionally matches expectedExe (case-insensitive).
func IsProcessAlive(pid int, expectedExe string) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil || h == 0 {
		return false
	}
	defer windows.CloseHandle(h)

	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	const stillActive = 259
	if exitCode != stillActive {
		return false
	}
	if strings.TrimSpace(expectedExe) != "" {
		name := QueryProcessExeName(uint32(pid))
		if !strings.EqualFold(name, strings.TrimSpace(expectedExe)) {
			return false
		}
	}
	return true
}

var (
	enumWindowsMu       sync.Mutex
	enumWindowsResults  []string
	enumWindowsCallback = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		visible, _, _ := procIsWindowVisible.Call(hwnd)
		if visible == 0 {
			return 1
		}
		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == 0 {
			return 1
		}
		exe := QueryProcessExeName(pid)
		if exe != "" {
			enumWindowsResults = append(enumWindowsResults, exe)
		}
		return 1
	})
)

// ListVisibleWindowApps enumerates visible top-level windows, resolves their process exe names,
// filters system noise, deduplicates case-insensitively, and sorts A-Z.
func ListVisibleWindowApps() []string {
	enumWindowsMu.Lock()
	defer enumWindowsMu.Unlock()

	enumWindowsResults = enumWindowsResults[:0]
	_, _, _ = procEnumWindows.Call(enumWindowsCallback, 0)
	raw := make([]string, len(enumWindowsResults))
	copy(raw, enumWindowsResults)
	return FilterWindowAppNames(raw)
}
