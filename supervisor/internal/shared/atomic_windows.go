//go:build windows

package shared

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	moveFileReplaceExisting = 0x00000001
	moveFileWriteThrough    = 0x00000008
	atomicMoveMaxRetries    = 3
	atomicMoveRetryDelay    = 50 * time.Millisecond
)

var (
	modKernel32Atomic = windows.NewLazySystemDLL("kernel32.dll")
	procMoveFileExW   = modKernel32Atomic.NewProc("MoveFileExW")
)

// MoveFileReplaceAtomic replaces dstPath with srcPath using Win32 MoveFileExW
// (MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH), retrying up to 3 times
// (50ms apart) if temporarily locked by security software.
func MoveFileReplaceAtomic(srcPath, dstPath string) error {
	srcPtr, err := windows.UTF16PtrFromString(srcPath)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dstPath)
	if err != nil {
		return err
	}
	flags := uintptr(moveFileReplaceExisting | moveFileWriteThrough)

	var lastErr error
	for attempt := 0; attempt < atomicMoveMaxRetries; attempt++ {
		r1, _, callErr := procMoveFileExW.Call(
			uintptr(unsafe.Pointer(srcPtr)),
			uintptr(unsafe.Pointer(dstPtr)),
			flags,
		)
		if r1 != 0 {
			return nil
		}
		lastErr = callErr
		if attempt < atomicMoveMaxRetries-1 {
			time.Sleep(atomicMoveRetryDelay)
		}
	}
	return fmt.Errorf("MoveFileExW(%s -> %s) failed after %d attempts: %w", srcPath, dstPath, atomicMoveMaxRetries, lastErr)
}

func copyFileSynced(srcPath, dstPath string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	tmpPath := dstPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := MoveFileReplaceAtomic(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// WriteAtomicFileWithBackup writes data to <path>.tmp, Sync(), closes,
// backs up an existing valid JSON file to <path>.bak (when validateJSON is true),
// and atomically replaces <path> with MoveFileExW.
func WriteAtomicFileWithBackup(targetPath string, data []byte, backupValidJSON bool) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmpPath := targetPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	if backupValidJSON {
		if existing, err := os.ReadFile(targetPath); err == nil && len(existing) > 0 && json.Valid(existing) {
			_ = copyFileSynced(targetPath, targetPath+".bak")
		}
	}

	if err := MoveFileReplaceAtomic(tmpPath, targetPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// WriteAtomicJSON encodes v as indented UTF-8 JSON and persists it safely.
func WriteAtomicJSON(targetPath string, v any, backupValidJSON bool) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return WriteAtomicFileWithBackup(targetPath, raw, backupValidJSON)
}
