//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32Icon   = windows.NewLazySystemDLL("user32.dll")
	procDestroyIcon = modUser32Icon.NewProc("DestroyIcon")
)

type trayIcons struct {
	done    windows.Handle
	pending windows.Handle
	running windows.Handle
	paused  windows.Handle
}

func (ti *trayIcons) Destroy() {
	if ti == nil {
		return
	}
	for _, h := range []*windows.Handle{&ti.done, &ti.pending, &ti.running, &ti.paused} {
		if *h != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(*h))
			*h = 0
		}
	}
}

type iconGlyph int

const (
	glyphCheck iconGlyph = iota
	glyphStar
	glyphRun
	glyphPause
)

// createBadgeIcon creates a high-contrast 32x32 antialiased rounded-badge HICON via GDI+.
func createBadgeIcon(bgARGB, rimARGB, glyphARGB uint32, glyph iconGlyph) windows.Handle {
	const size = 32
	var bmp uintptr
	st, _, _ := procGdipCreateBitmapFromScan0.Call(
		size, size, 0,
		gpPixelFormat32bppARGB,
		0,
		uintptr(unsafe.Pointer(&bmp)),
	)
	if st != 0 || bmp == 0 {
		logTrayf("GdipCreateBitmapFromScan0 failed: status=%d", st)
		return 0
	}
	defer procGdipDisposeImage.Call(bmp)

	var g uintptr
	st, _, _ = procGdipGetImageGraphicsCtx.Call(bmp, uintptr(unsafe.Pointer(&g)))
	if st != 0 || g == 0 {
		logTrayf("GdipGetImageGraphicsContext failed: status=%d", st)
		return 0
	}
	defer procGdipDeleteGraphics.Call(g)

	_, _, _ = procGdipSetSmoothingMode.Call(g, gpSmoothingAntiAlias)
	_, _, _ = procGdipSetPixelOffsetMode.Call(g, gpPixelOffsetHalf)
	_, _, _ = procGdipGraphicsClear.Call(g, 0x00000000)

	// High-contrast Windows 11 rounded square badge (28x28 centered, radius 8)
	gpDrawRoundedRectBorder(g, bgARGB, rimARGB, 2, 2, 28, 28, 8)

	switch glyph {
	case glyphCheck:
		drawCheckmarkVector(g, glyphARGB, 7, 7, 18, 3.4)
	case glyphStar:
		// Bold 4-point diamond/star silhouette (high contrast on dark overflow)
		pts := []gpPointI{
			{X: 16, Y: 6},
			{X: 19, Y: 13},
			{X: 26, Y: 16},
			{X: 19, Y: 19},
			{X: 16, Y: 26},
			{X: 13, Y: 19},
			{X: 6, Y: 16},
			{X: 13, Y: 13},
		}
		gpFillPolygon(g, glyphARGB, pts)
	case glyphRun:
		// Bold play triangle
		pts := []gpPointI{
			{X: 12, Y: 8},
			{X: 24, Y: 16},
			{X: 12, Y: 24},
		}
		gpFillPolygon(g, glyphARGB, pts)
	case glyphPause:
		// Dual rounded pause bars
		gpFillRoundedRect(g, glyphARGB, 10, 9, 4, 14, 2)
		gpFillRoundedRect(g, glyphARGB, 18, 9, 4, 14, 2)
	}

	var hIcon uintptr
	st, _, _ = procGdipCreateHICONFromBitmap.Call(bmp, uintptr(unsafe.Pointer(&hIcon)))
	if st != 0 || hIcon == 0 {
		logTrayf("GdipCreateHICONFromBitmap failed: status=%d", st)
		return 0
	}
	return windows.Handle(hIcon)
}

func loadTrayIcons() trayIcons {
	return trayIcons{
		done:    createBadgeIcon(0xFF34D399, 0xFF6EE7B7, 0xFF064E3B, glyphCheck), // Green #34D399
		pending: createBadgeIcon(0xFF60A5FA, 0xFF93C5FD, 0xFFFFFFFF, glyphStar),  // Blue #60A5FA
		running: createBadgeIcon(0xFFFB923C, 0xFFFDBA74, 0xFFFFFFFF, glyphRun),   // Orange #FB923C
		paused:  createBadgeIcon(0xFF9CA3AF, 0xFFD1D5DB, 0xFF1F2937, glyphPause), // Gray #9CA3AF
	}
}
