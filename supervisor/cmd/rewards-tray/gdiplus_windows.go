//go:build windows

package main

import (
	"fmt"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win64 ABI SAFETY NOTE:
// Every GDI+ flat API call in this file uses ONLY integer and pointer parameters.
// No float32/REAL values are ever passed through syscall.Proc.Call.

const (
	gpPixelFormat32bppPARGB = 0x000E200B // PixelFormat32bppPARGB (premultiplied ARGB for crisp icons)
	gpPixelFormat32bppARGB  = 0x0026200A
	gpSmoothingAntiAlias    = 4
	gpPixelOffsetHalf       = 4
	gpFillModeAlternate     = 0
)

var (
	modGdiplus = windows.NewLazySystemDLL("gdiplus.dll")

	procGdiplusStartup             = modGdiplus.NewProc("GdiplusStartup")
	procGdiplusShutdown            = modGdiplus.NewProc("GdiplusShutdown")
	procGdipCreateBitmapFromScan0  = modGdiplus.NewProc("GdipCreateBitmapFromScan0")
	procGdipGetImageGraphicsCtx    = modGdiplus.NewProc("GdipGetImageGraphicsContext")
	procGdipCreateFromHDC          = modGdiplus.NewProc("GdipCreateFromHDC")
	procGdipDeleteGraphics         = modGdiplus.NewProc("GdipDeleteGraphics")
	procGdipDisposeImage           = modGdiplus.NewProc("GdipDisposeImage")
	procGdipSetSmoothingMode       = modGdiplus.NewProc("GdipSetSmoothingMode")
	procGdipSetPixelOffsetMode     = modGdiplus.NewProc("GdipSetPixelOffsetMode")
	procGdipGraphicsClear          = modGdiplus.NewProc("GdipGraphicsClear")
	procGdipCreateSolidFill        = modGdiplus.NewProc("GdipCreateSolidFill")
	procGdipDeleteBrush            = modGdiplus.NewProc("GdipDeleteBrush")
	procGdipCreatePath             = modGdiplus.NewProc("GdipCreatePath")
	procGdipDeletePath             = modGdiplus.NewProc("GdipDeletePath")
	procGdipClosePathFigure        = modGdiplus.NewProc("GdipClosePathFigure")
	procGdipAddPathLineI           = modGdiplus.NewProc("GdipAddPathLineI")
	procGdipAddPathBezierI         = modGdiplus.NewProc("GdipAddPathBezierI")
	procGdipFillPath               = modGdiplus.NewProc("GdipFillPath")
	procGdipFillRectangleI         = modGdiplus.NewProc("GdipFillRectangleI")
	procGdipFillEllipseI           = modGdiplus.NewProc("GdipFillEllipseI")
	procGdipFillPolygonI           = modGdiplus.NewProc("GdipFillPolygonI")
	procGdipCreateHICONFromBitmap  = modGdiplus.NewProc("GdipCreateHICONFromBitmap")
	procGdipCreateFontFamilyFromNm = modGdiplus.NewProc("GdipCreateFontFamilyFromName")
	procGdipDeleteFontFamily       = modGdiplus.NewProc("GdipDeleteFontFamily")
)

type gdiplusStartupInput struct {
	GdiplusVersion           uint32
	DebugEventCallback       uintptr
	SuppressBackgroundThread int32
	SuppressExternalCodecs   int32
}

type gpPointI struct {
	X int32
	Y int32
}

func initGdiplus() (uintptr, error) {
	in := gdiplusStartupInput{GdiplusVersion: 1}
	var token uintptr
	st, _, _ := procGdiplusStartup.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&in)), 0)
	if st != 0 {
		return 0, fmt.Errorf("GdiplusStartup failed with status %d", st)
	}
	return token, nil
}

func shutdownGdiplus(token uintptr) {
	if token != 0 {
		_, _, _ = procGdiplusShutdown.Call(token)
	}
}

func resolveUIFontName() string {
	namePtr, _ := windows.UTF16PtrFromString("Segoe UI Variable Text")
	var fam uintptr
	st, _, _ := procGdipCreateFontFamilyFromNm.Call(uintptr(unsafe.Pointer(namePtr)), 0, uintptr(unsafe.Pointer(&fam)))
	if st == 0 && fam != 0 {
		_, _, _ = procGdipDeleteFontFamily.Call(fam)
		return "Segoe UI Variable Text"
	}
	return "Segoe UI"
}

func gpAddRoundedRectPath(path uintptr, x, y, w, h, r int32) {
	if w <= 0 || h <= 0 {
		return
	}
	if r < 0 {
		r = 0
	}
	maxR := w / 2
	if h/2 < maxR {
		maxR = h / 2
	}
	if r > maxR {
		r = maxR
	}
	if r == 0 {
		x2, y2 := x+w, y+h
		_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x)), uintptr(uint32(y)), uintptr(uint32(x2)), uintptr(uint32(y)))
		_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x2)), uintptr(uint32(y)), uintptr(uint32(x2)), uintptr(uint32(y2)))
		_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x2)), uintptr(uint32(y2)), uintptr(uint32(x)), uintptr(uint32(y2)))
		_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x)), uintptr(uint32(y2)), uintptr(uint32(x)), uintptr(uint32(y)))
		_, _, _ = procGdipClosePathFigure.Call(path)
		return
	}

	// Cubic Bezier approximation of a circular arc: control offset = r * 0.55228475
	k := int32(math.Round(float64(r) * 0.55228475))
	x1, y1 := x, y
	x2, y2 := x+w, y+h

	// Top edge
	_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x1+r)), uintptr(uint32(y1)), uintptr(uint32(x2-r)), uintptr(uint32(y1)))
	// Top-right corner
	_, _, _ = procGdipAddPathBezierI.Call(path,
		uintptr(uint32(x2-r)), uintptr(uint32(y1)),
		uintptr(uint32(x2-r+k)), uintptr(uint32(y1)),
		uintptr(uint32(x2)), uintptr(uint32(y1+r-k)),
		uintptr(uint32(x2)), uintptr(uint32(y1+r)))
	// Right edge
	_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x2)), uintptr(uint32(y1+r)), uintptr(uint32(x2)), uintptr(uint32(y2-r)))
	// Bottom-right corner
	_, _, _ = procGdipAddPathBezierI.Call(path,
		uintptr(uint32(x2)), uintptr(uint32(y2-r)),
		uintptr(uint32(x2)), uintptr(uint32(y2-r+k)),
		uintptr(uint32(x2-r+k)), uintptr(uint32(y2)),
		uintptr(uint32(x2-r)), uintptr(uint32(y2)))
	// Bottom edge
	_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x2-r)), uintptr(uint32(y2)), uintptr(uint32(x1+r)), uintptr(uint32(y2)))
	// Bottom-left corner
	_, _, _ = procGdipAddPathBezierI.Call(path,
		uintptr(uint32(x1+r)), uintptr(uint32(y2)),
		uintptr(uint32(x1+r-k)), uintptr(uint32(y2)),
		uintptr(uint32(x1)), uintptr(uint32(y2-r+k)),
		uintptr(uint32(x1)), uintptr(uint32(y2-r)))
	// Left edge
	_, _, _ = procGdipAddPathLineI.Call(path, uintptr(uint32(x1)), uintptr(uint32(y2-r)), uintptr(uint32(x1)), uintptr(uint32(y1+r)))
	// Top-left corner
	_, _, _ = procGdipAddPathBezierI.Call(path,
		uintptr(uint32(x1)), uintptr(uint32(y1+r)),
		uintptr(uint32(x1)), uintptr(uint32(y1+r-k)),
		uintptr(uint32(x1+r-k)), uintptr(uint32(y1)),
		uintptr(uint32(x1+r)), uintptr(uint32(y1)))
	_, _, _ = procGdipClosePathFigure.Call(path)
}

func gpFillRoundedRect(g uintptr, argb uint32, x, y, w, h, r int32) {
	var path uintptr
	if st, _, _ := procGdipCreatePath.Call(gpFillModeAlternate, uintptr(unsafe.Pointer(&path))); st != 0 || path == 0 {
		return
	}
	defer procGdipDeletePath.Call(path)
	gpAddRoundedRectPath(path, x, y, w, h, r)

	var brush uintptr
	if st, _, _ := procGdipCreateSolidFill.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush))); st != 0 || brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)
	_, _, _ = procGdipFillPath.Call(g, brush, path)
}

func gpDrawRoundedRectBorder(g uintptr, fillARGB, borderARGB uint32, x, y, w, h, r int32) {
	gpFillRoundedRect(g, borderARGB, x, y, w, h, r)
	innerR := r - 1
	if innerR < 0 {
		innerR = 0
	}
	gpFillRoundedRect(g, fillARGB, x+1, y+1, w-2, h-2, innerR)
}

func gpFillRect(g uintptr, argb uint32, x, y, w, h int32) {
	var brush uintptr
	if st, _, _ := procGdipCreateSolidFill.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush))); st != 0 || brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)
	_, _, _ = procGdipFillRectangleI.Call(g, brush, uintptr(uint32(x)), uintptr(uint32(y)), uintptr(uint32(w)), uintptr(uint32(h)))
}

func gpFillCircle(g uintptr, argb uint32, cx, cy, r int32) {
	var brush uintptr
	if st, _, _ := procGdipCreateSolidFill.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush))); st != 0 || brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)
	_, _, _ = procGdipFillEllipseI.Call(
		g, brush,
		uintptr(uint32(cx-r)),
		uintptr(uint32(cy-r)),
		uintptr(uint32(r*2)),
		uintptr(uint32(r*2)),
	)
}

func gpFillPolygon(g uintptr, argb uint32, pts []gpPointI) {
	if len(pts) < 3 {
		return
	}
	var brush uintptr
	if st, _, _ := procGdipCreateSolidFill.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush))); st != 0 || brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)
	_, _, _ = procGdipFillPolygonI.Call(g, brush, uintptr(unsafe.Pointer(&pts[0])), uintptr(uint32(len(pts))), gpFillModeAlternate)
}

func gpFillThickSegment(g uintptr, argb uint32, x1, y1, x2, y2, thickness float64) {
	dx, dy := x2-x1, y2-y1
	length := math.Hypot(dx, dy)
	if length == 0 {
		return
	}
	nx := -dy / length * (thickness / 2.0)
	ny := dx / length * (thickness / 2.0)
	// Use 2x supersampled integer coordinates? Direct rounded vertices look crisp with AA.
	pts := []gpPointI{
		{X: int32(math.Round(x1 + nx)), Y: int32(math.Round(y1 + ny))},
		{X: int32(math.Round(x2 + nx)), Y: int32(math.Round(y2 + ny))},
		{X: int32(math.Round(x2 - nx)), Y: int32(math.Round(y2 - ny))},
		{X: int32(math.Round(x1 - nx)), Y: int32(math.Round(y1 - ny))},
	}
	gpFillPolygon(g, argb, pts)
}

func drawCheckmarkVector(g uintptr, argb uint32, x, y, size int32, thick float64) {
	fx, fy, fs := float64(x), float64(y), float64(size)
	ax, ay := fx+fs*0.14, fy+fs*0.52
	bx, by := fx+fs*0.40, fy+fs*0.78
	cx, cy := fx+fs*0.88, fy+fs*0.24
	gpFillThickSegment(g, argb, ax, ay, bx, by, thick)
	gpFillThickSegment(g, argb, bx, by, cx, cy, thick)
}

func drawChevronRightVector(g uintptr, argb uint32, x, y, size int32, thick float64) {
	fx, fy, fs := float64(x), float64(y), float64(size)
	ax, ay := fx+fs*0.30, fy+fs*0.20
	bx, by := fx+fs*0.66, fy+fs*0.50
	cx, cy := fx+fs*0.30, fy+fs*0.80
	gpFillThickSegment(g, argb, ax, ay, bx, by, thick)
	gpFillThickSegment(g, argb, bx, by, cx, cy, thick)
}

func drawCloseXVector(g uintptr, argb uint32, cx, cy, half int32, thick float64) {
	fcx, fcy, fh := float64(cx), float64(cy), float64(half)
	gpFillThickSegment(g, argb, fcx-fh, fcy-fh, fcx+fh, fcy+fh, thick)
	gpFillThickSegment(g, argb, fcx+fh, fcy-fh, fcx-fh, fcy+fh, thick)
}

// rgbToColorRef converts 0xRRGGBB to Win32 COLORREF (0x00BBGGRR).
func rgbToColorRef(rgb uint32) uintptr {
	r := (rgb >> 16) & 0xFF
	g := (rgb >> 8) & 0xFF
	b := rgb & 0xFF
	return uintptr((b << 16) | (g << 8) | r)
}
