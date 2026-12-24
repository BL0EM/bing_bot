//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
	"unsafe"
)

var (
	trayLogMu   sync.Mutex
	trayLogFile *os.File
	trayLogPath string

	procProcessIdToSessionId = modKernel32Main.NewProc("ProcessIdToSessionId")
)

func getCurrentSessionID() uint32 {
	var sid uint32
	pid := uint32(os.Getpid())
	r1, _, _ := procProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sid)))
	if r1 == 0 {
		return 0
	}
	return sid
}

func initTrayLogger(rootDir string) {
	trayLogMu.Lock()
	defer trayLogMu.Unlock()

	logsDir := filepath.Join(rootDir, "logs")
	_ = os.MkdirAll(logsDir, 0755)
	trayLogPath = filepath.Join(logsDir, "tray.log")
	f, err := os.OpenFile(trayLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err == nil {
		trayLogFile = f
	}
}

func closeTrayLogger() {
	trayLogMu.Lock()
	defer trayLogMu.Unlock()
	if trayLogFile != nil {
		_ = trayLogFile.Close()
		trayLogFile = nil
	}
}

func logTrayf(format string, args ...any) {
	trayLogMu.Lock()
	defer trayLogMu.Unlock()
	if trayLogFile == nil {
		return
	}
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("[%s] [TRAY] %s\n", ts, fmt.Sprintf(format, args...))
	_, _ = trayLogFile.WriteString(line)
}

func logPanicRecover(contextName string) {
	if r := recover(); r != nil {
		logTrayf("PANIC in %s: %v\n%s", contextName, r, string(debug.Stack()))
	}
}
