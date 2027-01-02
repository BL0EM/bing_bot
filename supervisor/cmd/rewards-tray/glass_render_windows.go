//go:build windows

package main

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win64 ABI SAFETY NOTE:
// Every Win32 GDI call in this file uses ONLY integer and pointer parameters.
// Zero float arguments ever cross syscall.Proc.Call.

var procCreateDIBSection = modGdi32UI.NewProc("CreateDIBSection")

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type bitmapInfo struct {
	bmiHeader bitmapInfoHeader
	bmiColors [1]uint32
}

// bgraSurface wraps a top-down 32-bit premultiplied BGRA DIB section.
type bgraSurface struct {
	hdc    uintptr
	hBmp   uintptr
	oldBmp uintptr
	w      int32
	h      int32
	pixels []byte
}

func newBGRASurface(w, h int32) *bgraSurface {
	s := &bgraSurface{}
	s.EnsureSize(w, h)
	return s
}

func (s *bgraSurface) EnsureSize(w, h int32) bool {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	if s.hdc != 0 && s.hBmp != 0 && s.w == w && s.h == h {
		return true
	}
	s.Destroy()

	hdc, _, _ := procCreateCompatibleDC.Call(0)
	if hdc == 0 {
		return false
	}
	bmi := bitmapInfo{
		bmiHeader: bitmapInfoHeader{
			biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
			biWidth:       w,
			biHeight:      -h, // top-down DIB
			biPlanes:      1,
			biBitCount:    32,
			biCompression: 0, // BI_RGB
		},
	}
	var bits unsafe.Pointer
	hBmp, _, _ := procCreateDIBSection.Call(
		hdc,
		uintptr(unsafe.Pointer(&bmi)),
		0, // DIB_RGB_COLORS
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hBmp == 0 || bits == nil {
		_, _, _ = procDeleteDC.Call(hdc)
		return false
	}
	oldBmp, _, _ := procSelectObject.Call(hdc, hBmp)
	size := int(w) * int(h) * 4
	s.hdc = hdc
	s.hBmp = hBmp
	s.oldBmp = oldBmp
	s.w = w
	s.h = h
	s.pixels = unsafe.Slice((*byte)(bits), size)
	return true
}

func (s *bgraSurface) Destroy() {
	if s == nil {
		return
	}
	if s.hdc != 0 {
		if s.oldBmp != 0 {
			_, _, _ = procSelectObject.Call(s.hdc, s.oldBmp)
			s.oldBmp = 0
		}
		if s.hBmp != 0 {
			_, _, _ = procDeleteObject.Call(s.hBmp)
			s.hBmp = 0
		}
		_, _, _ = procDeleteDC.Call(s.hdc)
		s.hdc = 0
	}
	s.w = 0
	s.h = 0
	s.pixels = nil
}

func (s *bgraSurface) Clear() {
	clear(s.pixels)
}

func (s *bgraSurface) BlitTo(dstHDC uintptr) {
	if s == nil || s.hdc == 0 || dstHDC == 0 {
		return
	}
	_, _, _ = procBitBlt.Call(dstHDC, 0, 0, uintptr(uint32(s.w)), uintptr(uint32(s.h)), s.hdc, 0, 0, 0x00CC0020)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerpF(a, b, t float64) float64 {
	return a + (b-a)*t
}

func lerpU8(a, b uint8, t float64) uint8 {
	return uint8(math.Round(lerpF(float64(a), float64(b), clamp01(t))))
}

// blendPixelPremul composites straight (r,g,b,a) onto a premultiplied BGRA pixel using Source-Over.
func (s *bgraSurface) blendPixelPremul(x, y int32, r, g, b, a uint8) {
	if a == 0 || x < 0 || y < 0 || x >= s.w || y >= s.h {
		return
	}
	idx := (int(y)*int(s.w) + int(x)) * 4
	sa := uint32(a)
	sr := (uint32(r)*sa + 127) / 255
	sg := (uint32(g)*sa + 127) / 255
	sb := (uint32(b)*sa + 127) / 255

	if a == 255 {
		s.pixels[idx] = uint8(sb)
		s.pixels[idx+1] = uint8(sg)
		s.pixels[idx+2] = uint8(sr)
		s.pixels[idx+3] = 255
		return
	}

	inv := 255 - sa
	db := sb + (uint32(s.pixels[idx])*inv+127)/255
	dg := sg + (uint32(s.pixels[idx+1])*inv+127)/255
	dr := sr + (uint32(s.pixels[idx+2])*inv+127)/255
	da := sa + (uint32(s.pixels[idx+3])*inv+127)/255
	if da > 255 {
		da = 255
	}
	if db > da {
		db = da
	}
	if dg > da {
		dg = da
	}
	if dr > da {
		dr = da
	}
	s.pixels[idx] = uint8(db)
	s.pixels[idx+1] = uint8(dg)
	s.pixels[idx+2] = uint8(dr)
	s.pixels[idx+3] = uint8(da)
}

// fillGlassBackground writes a vertical translucent frosted tint directly into the premultiplied BGRA buffer.
func (s *bgraSurface) fillGlassBackground(topR, topG, topB, topA, botR, botG, botB, botA uint8) {
	if s.w <= 0 || s.h <= 0 {
		return
	}
	denom := float64(s.h - 1)
	if denom <= 0 {
		denom = 1
	}
	for y := int32(0); y < s.h; y++ {
		t := float64(y) / denom
		r := lerpU8(topR, botR, t)
		g := lerpU8(topG, botG, t)
		b := lerpU8(topB, botB, t)
		a := lerpU8(topA, botA, t)
		pr := uint8((uint32(r)*uint32(a) + 127) / 255)
		pg := uint8((uint32(g)*uint32(a) + 127) / 255)
		pb := uint8((uint32(b)*uint32(a) + 127) / 255)

		rowOff := int(y) * int(s.w) * 4
		for x := int32(0); x < s.w; x++ {
			i := rowOff + int(x)*4
			s.pixels[i] = pb
			s.pixels[i+1] = pg
			s.pixels[i+2] = pr
			s.pixels[i+3] = a
		}
	}
}

// signedDistRoundedRect returns the signed distance from (px, py) to the rounded rect boundary (<0 inside).
func signedDistRoundedRect(px, py, cx, cy, halfW, halfH, radius float64) float64 {
	dx := math.Abs(px-cx) - (halfW - radius)
	dy := math.Abs(py-cy) - (halfH - radius)
	ox := math.Max(dx, 0)
	oy := math.Max(dy, 0)
	outside := math.Hypot(ox, oy)
	inside := math.Min(math.Max(dx, dy), 0)
	return outside + inside - radius
}

// drawSpecularOuterBorder paints a crisp 1px rounded specular rim fading from topAlpha to botAlpha.
func (s *bgraSurface) drawSpecularOuterBorder(radius float64, topAlpha, botAlpha uint8) {
	if s.w <= 2 || s.h <= 2 {
		return
	}
	cx := float64(s.w) * 0.5
	cy := float64(s.h) * 0.5
	hw := cx - 0.5
	hh := cy - 0.5
	denom := float64(s.h - 1)
	if denom <= 0 {
		denom = 1
	}
	for y := int32(0); y < s.h; y++ {
		t := float64(y) / denom
		baseA := lerpF(float64(topAlpha), float64(botAlpha), t)
		py := float64(y) + 0.5
		for x := int32(0); x < s.w; x++ {
			// Skip interior center pixels quickly
			if y > int32(radius)+2 && y < s.h-int32(radius)-3 && x > 2 && x < s.w-3 {
				x = s.w - 3
			}
			px := float64(x) + 0.5
			d := signedDistRoundedRect(px, py, cx, cy, hw, hh, radius)
			cov := clamp01(0.75 - math.Abs(d))
			if cov > 0.005 {
				a := uint8(math.Round(baseA * cov))
				s.blendPixelPremul(x, y, 255, 255, 255, a)
			}
		}
	}
}

func (s *bgraSurface) fillRoundedRect(rc RectI, radius float64, r, g, b, a uint8) {
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top || a == 0 {
		return
	}
	x0 := rc.Left - 1
	if x0 < 0 {
		x0 = 0
	}
	y0 := rc.Top - 1
	if y0 < 0 {
		y0 = 0
	}
	x1 := rc.Right + 1
	if x1 > s.w {
		x1 = s.w
	}
	y1 := rc.Bottom + 1
	if y1 > s.h {
		y1 = s.h
	}
	hw := float64(rc.Right-rc.Left) * 0.5
	hh := float64(rc.Bottom-rc.Top) * 0.5
	cx := float64(rc.Left) + hw
	cy := float64(rc.Top) + hh
	maxR := math.Min(hw, hh)
	if radius > maxR {
		radius = maxR
	}
	for y := y0; y < y1; y++ {
		py := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			px := float64(x) + 0.5
			d := signedDistRoundedRect(px, py, cx, cy, hw, hh, radius)
			cov := clamp01(0.5 - d)
			if cov > 0.004 {
				s.blendPixelPremul(x, y, r, g, b, uint8(math.Round(float64(a)*cov)))
			}
		}
	}
}

func (s *bgraSurface) drawRoundedRectBorder(rc RectI, radius float64, strokePx float64, r, g, b, a uint8) {
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top || a == 0 {
		return
	}
	x0 := rc.Left - 1
	if x0 < 0 {
		x0 = 0
	}
	y0 := rc.Top - 1
	if y0 < 0 {
		y0 = 0
	}
	x1 := rc.Right + 1
	if x1 > s.w {
		x1 = s.w
	}
	y1 := rc.Bottom + 1
	if y1 > s.h {
		y1 = s.h
	}
	hw := float64(rc.Right-rc.Left)*0.5 - strokePx*0.5
	hh := float64(rc.Bottom-rc.Top)*0.5 - strokePx*0.5
	cx := float64(rc.Left+rc.Right) * 0.5
	cy := float64(rc.Top+rc.Bottom) * 0.5
	maxR := math.Min(hw, hh)
	if radius > maxR {
		radius = maxR
	}
	halfStroke := strokePx * 0.5
	for y := y0; y < y1; y++ {
		py := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			px := float64(x) + 0.5
			d := signedDistRoundedRect(px, py, cx, cy, hw, hh, radius)
			cov := clamp01(halfStroke + 0.5 - math.Abs(d))
			if cov > 0.004 {
				s.blendPixelPremul(x, y, r, g, b, uint8(math.Round(float64(a)*cov)))
			}
		}
	}
}

// drawGlassPill draws the sliding cartoon hover capsule with integer bounds.
func (s *bgraSurface) drawGlassPill(rc RectI, radius float64, cursorX float64, alphaMul float64, dangerMix float64) {
	s.drawGlassPillF(float64(rc.Left), float64(rc.Top), float64(rc.Right), float64(rc.Bottom), radius, cursorX, alphaMul, dangerMix)
}

// drawGlassPillF draws the sliding cartoon hover capsule using sub-pixel floating-point bounds
// matching app_web_server.py (.liquid-pill): subtle 2px bottom shadow, warm butter-yellow fill
// (#FFF3BF -> coral #FFD6D6 on danger), radial cursor specular glow, and a crisp 2px bold dark
// ink border (#2B2D42) anti-aliased at sub-pixel precision for silky smooth animation.
func (s *bgraSurface) drawGlassPillF(left, top, right, bottom, radius, cursorX, alphaMul, dangerMix float64) {
	if right <= left || bottom <= top || alphaMul <= 0.005 {
		return
	}
	alphaMul = clamp01(alphaMul)
	dangerMix = clamp01(dangerMix)

	const strokePx = 2.0
	const halfStroke = strokePx * 0.5
	const shadowOffY = 2.0

	hw := (right - left) * 0.5
	hh := (bottom - top) * 0.5
	cx := left + hw
	cy := top + hh
	maxR := math.Min(hw, hh)
	if radius > maxR {
		radius = maxR
	}

	// Bounding box covers both the pill (+1px AA) and the 2px bottom shadow.
	x0 := int32(math.Floor(left)) - 1
	if x0 < 0 {
		x0 = 0
	}
	y0 := int32(math.Floor(top)) - 1
	if y0 < 0 {
		y0 = 0
	}
	x1 := int32(math.Ceil(right)) + 1
	if x1 > s.w {
		x1 = s.w
	}
	y1 := int32(math.Ceil(bottom+shadowOffY)) + 1
	if y1 > s.h {
		y1 = s.h
	}

	// Matching cartoon hover pill: warm butter yellow (#FFF3BF) -> soft coral (#FFD6D6) on danger
	baseR := lerpF(0xFF, 0xFF, dangerMix)
	baseG := lerpF(0xF3, 0xD6, dangerMix)
	baseB := lerpF(0xBF, 0xD6, dangerMix)
	baseRU8 := uint8(math.Round(baseR))
	baseGU8 := uint8(math.Round(baseG))
	baseBU8 := uint8(math.Round(baseB))

	topFillA := lerpF(0.98, 0.98, dangerMix)
	botFillA := lerpF(0.94, 0.94, dangerMix)
	glowR := math.Max(68.0, (right-left)*0.30)

	hSpan := bottom - top
	if hSpan <= 0 {
		hSpan = 1
	}

	strokeHW := hw - halfStroke
	strokeHH := hh - halfStroke
	strokeR := radius
	if maxSR := math.Min(strokeHW, strokeHH); strokeR > maxSR {
		strokeR = maxSR
	}

	for y := y0; y < y1; y++ {
		py := float64(y) + 0.5
		vy := clamp01((py - top) / hSpan)
		fillA := lerpF(topFillA, botFillA, vy)

		for x := x0; x < x1; x++ {
			px := float64(x) + 0.5

			// 1. Subtle cartoon drop shadow matching box-shadow: 0 2px 0 rgba(43, 45, 66, 0.2)
			ds := signedDistRoundedRect(px, py-shadowOffY, cx, cy, hw, hh, radius)
			scov := clamp01(0.5 - ds)
			if scov > 0.004 {
				sa := uint8(math.Round(51.0 * alphaMul * scov))
				if sa > 0 {
					s.blendPixelPremul(x, y, 0x2B, 0x2D, 0x42, sa)
				}
			}

			// 2. Pill fill + cursor-trailing radial specular glow
			d := signedDistRoundedRect(px, py, cx, cy, hw, hh, radius)
			insideCov := clamp01(0.5 - d)
			if insideCov > 0.004 {
				dist := math.Hypot(px-cursorX, (py-cy)*1.4)
				glow := 0.0
				if dist < glowR {
					u := 1.0 - dist/glowR
					glow = u * u * lerpF(0.105, 0.09, dangerMix)
				}
				totalFillA := (fillA + glow) * alphaMul * insideCov
				if totalFillA > 0.002 {
					s.blendPixelPremul(x, y, baseRU8, baseGU8, baseBU8, uint8(math.Round(clamp01(totalFillA)*255)))
				}
			}

			// 3. Bold dark ink border (#2B2D42, 2px) anti-aliased at sub-pixel precision
			db := signedDistRoundedRect(px, py, cx, cy, strokeHW, strokeHH, strokeR)
			bcov := clamp01(halfStroke + 0.5 - math.Abs(db))
			if bcov > 0.004 {
				ba := uint8(math.Round(255.0 * alphaMul * bcov))
				if ba > 0 {
					s.blendPixelPremul(x, y, 0x2B, 0x2D, 0x42, ba)
				}
			}
		}
	}
}

func (s *bgraSurface) drawSeparatorLine(x1, x2, y int32) {
	if y < 0 || y >= s.h {
		return
	}
	if x1 < 0 {
		x1 = 0
	}
	if x2 > s.w {
		x2 = s.w
	}
	for x := x1; x < x2; x++ {
		s.blendPixelPremul(x, y, 255, 255, 255, 21) // ~0.08 alpha
	}
}

func (s *bgraSurface) fillProgressBar(rc RectI, pct float64) {
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return
	}
	r := float64(rc.Bottom-rc.Top) * 0.5
	s.fillRoundedRect(rc, r, 255, 255, 255, 26) // rgba(255,255,255,0.10)
	pct = clamp01(pct)
	if pct <= 0.001 {
		return
	}
	fw := int32(math.Round(float64(rc.Right-rc.Left) * pct))
	if fw < rc.Bottom-rc.Top {
		fw = rc.Bottom - rc.Top
	}
	fillRc := RectI{Left: rc.Left, Top: rc.Top, Right: rc.Left + fw, Bottom: rc.Bottom}
	if fillRc.Right > rc.Right {
		fillRc.Right = rc.Right
	}
	hw := float64(fillRc.Right-fillRc.Left) * 0.5
	hh := float64(fillRc.Bottom-fillRc.Top) * 0.5
	cx := float64(fillRc.Left) + hw
	cy := float64(fillRc.Top) + hh
	span := float64(rc.Right - rc.Left)
	if span <= 0 {
		span = 1
	}
	for y := fillRc.Top - 1; y <= fillRc.Bottom+1; y++ {
		py := float64(y) + 0.5
		for x := fillRc.Left - 1; x <= fillRc.Right+1; x++ {
			px := float64(x) + 0.5
			d := signedDistRoundedRect(px, py, cx, cy, hw, hh, r)
			cov := clamp01(0.5 - d)
			if cov > 0.004 {
				t := clamp01((px - float64(rc.Left)) / span)
				// Cyan #38BDF8 -> Emerald #34D399
				cr := lerpU8(0x38, 0x34, t)
				cg := lerpU8(0xBD, 0xD3, t)
				cb := lerpU8(0xF8, 0x99, t)
				s.blendPixelPremul(x, y, cr, cg, cb, uint8(math.Round(245*cov)))
			}
		}
	}
}

func distToSegment(px, py, ax, ay, bx, by float64) float64 {
	abx, aby := bx-ax, by-ay
	apx, apy := px-ax, py-ay
	ab2 := abx*abx + aby*aby
	if ab2 <= 1e-6 {
		return math.Hypot(px-ax, py-ay)
	}
	t := clamp01((apx*abx + apy*aby) / ab2)
	return math.Hypot(px-(ax+abx*t), py-(ay+aby*t))
}

func (s *bgraSurface) drawCheckmarkAA(x, y, size int32, r, g, b, a uint8) {
	fx, fy, fs := float64(x), float64(y), float64(size)
	ax, ay := fx+fs*0.16, fy+fs*0.52
	bx, by := fx+fs*0.41, fy+fs*0.77
	cx, cy := fx+fs*0.86, fy+fs*0.24
	halfT := math.Max(0.8, fs*0.085)
	for py := y - 2; py <= y+size+2; py++ {
		for px := x - 2; px <= x+size+2; px++ {
			d1 := distToSegment(float64(px)+0.5, float64(py)+0.5, ax, ay, bx, by)
			d2 := distToSegment(float64(px)+0.5, float64(py)+0.5, bx, by, cx, cy)
			d := math.Min(d1, d2)
			cov := clamp01(halfT + 0.5 - d)
			if cov > 0.01 {
				s.blendPixelPremul(px, py, r, g, b, uint8(math.Round(float64(a)*cov)))
			}
		}
	}
}

func (s *bgraSurface) drawChevronRightAA(x, y, size int32, r, g, b, a uint8) {
	fx, fy, fs := float64(x), float64(y), float64(size)
	ax, ay := fx+fs*0.32, fy+fs*0.20
	bx, by := fx+fs*0.66, fy+fs*0.50
	cx, cy := fx+fs*0.32, fy+fs*0.80
	halfT := math.Max(0.7, fs*0.072)
	for py := y - 2; py <= y+size+2; py++ {
		for px := x - 2; px <= x+size+2; px++ {
			d1 := distToSegment(float64(px)+0.5, float64(py)+0.5, ax, ay, bx, by)
			d2 := distToSegment(float64(px)+0.5, float64(py)+0.5, bx, by, cx, cy)
			d := math.Min(d1, d2)
			cov := clamp01(halfT + 0.5 - d)
			if cov > 0.01 {
				s.blendPixelPremul(px, py, r, g, b, uint8(math.Round(float64(a)*cov)))
			}
		}
	}
}

// =====================================================================
// Embedded Bing ICO -> crisp cached premultiplied BGRA sprite blitter
// =====================================================================

type spriteKey struct {
	state string
	size  int32
}

type bgraSprite struct {
	w, h   int32
	pixels []byte // premultiplied BGRA
}

var (
	spriteMu    sync.Mutex
	spriteCache = map[spriteKey]*bgraSprite{}
)

func icoBytesForState(state string) []byte {
	switch state {
	case "running":
		return bingRunningICO
	case "paused":
		return bingPausedICO
	case "done":
		return bingDoneICO
	default:
		return bingPendingICO
	}
}

func resampleImageToBGRAMult(src image.Image, dstSize int) *bgraSprite {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 || dstSize <= 0 {
		return nil
	}
	out := &bgraSprite{
		w:      int32(dstSize),
		h:      int32(dstSize),
		pixels: make([]byte, dstSize*dstSize*4),
	}

	// Area/bilinear sampling in premultiplied RGBA space to avoid dark fringes
	sxScale := float64(sw) / float64(dstSize)
	syScale := float64(sh) / float64(dstSize)

	for dy := 0; dy < dstSize; dy++ {
		y0 := float64(dy) * syScale
		y1 := y0 + syScale
		iy0 := int(math.Floor(y0))
		iy1 := int(math.Ceil(y1))
		if iy1 > sh {
			iy1 = sh
		}
		for dx := 0; dx < dstSize; dx++ {
			x0 := float64(dx) * sxScale
			x1 := x0 + sxScale
			ix0 := int(math.Floor(x0))
			ix1 := int(math.Ceil(x1))
			if ix1 > sw {
				ix1 = sw
			}

			var sumR, sumG, sumB, sumA, sumW float64
			for sy := iy0; sy < iy1; sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := ix0; sx < ix1; sx++ {
					wx := math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					rr, gg, bb, aa := src.At(sb.Min.X+sx, sb.Min.Y+sy).RGBA()
					// RGBA() already returns alpha-premultiplied 16-bit values
					sumR += float64(rr) / 257.0 * w
					sumG += float64(gg) / 257.0 * w
					sumB += float64(bb) / 257.0 * w
					sumA += float64(aa) / 257.0 * w
					sumW += w
				}
			}
			if sumW > 0 {
				a := uint8(math.Round(clamp01(sumA/sumW/255.0) * 255))
				r := uint8(math.Round(clamp01(sumR/sumW/255.0) * 255))
				g := uint8(math.Round(clamp01(sumG/sumW/255.0) * 255))
				b := uint8(math.Round(clamp01(sumB/sumW/255.0) * 255))
				if r > a {
					r = a
				}
				if g > a {
					g = a
				}
				if b > a {
					b = a
				}
				i := (dy*dstSize + dx) * 4
				out.pixels[i] = b
				out.pixels[i+1] = g
				out.pixels[i+2] = r
				out.pixels[i+3] = a
			}
		}
	}
	return out
}

func getBingLogoSprite(state string, sizePx int32) *bgraSprite {
	if sizePx <= 0 {
		return nil
	}
	key := spriteKey{state: state, size: sizePx}
	spriteMu.Lock()
	if sp, ok := spriteCache[key]; ok {
		spriteMu.Unlock()
		return sp
	}
	spriteMu.Unlock()

	raw := icoBytesForState(state)
	frames, err := parseICOFrames(raw)
	if err != nil {
		return nil
	}
	// Prefer a high-res frame >= sizePx for crisp downsampling (e.g. 32/48/64 for 26-28px logo)
	pickTarget := int(sizePx)
	if pickTarget < 32 {
		pickTarget = 48
	}
	f, err := selectBestICOFrame(frames, pickTarget)
	if err != nil {
		return nil
	}
	payload := raw[f.Offset : f.Offset+f.Size]
	img, err := png.Decode(bytes.NewReader(payload))
	if err != nil {
		return nil
	}
	sp := resampleImageToBGRAMult(img, int(sizePx))
	if sp == nil {
		return nil
	}
	spriteMu.Lock()
	spriteCache[key] = sp
	spriteMu.Unlock()
	return sp
}

func (s *bgraSurface) blitSpritePremul(sp *bgraSprite, dstX, dstY int32, alphaScale float64) {
	if sp == nil || alphaScale <= 0.005 {
		return
	}
	am := clamp01(alphaScale)
	for sy := int32(0); sy < sp.h; sy++ {
		dy := dstY + sy
		if dy < 0 || dy >= s.h {
			continue
		}
		for sx := int32(0); sx < sp.w; sx++ {
			dx := dstX + sx
			if dx < 0 || dx >= s.w {
				continue
			}
			si := (int(sy)*int(sp.w) + int(sx)) * 4
			sa := float64(sp.pixels[si+3]) * am
			if sa <= 0.4 {
				continue
			}
			sb := uint32(math.Round(float64(sp.pixels[si]) * am))
			sg := uint32(math.Round(float64(sp.pixels[si+1]) * am))
			sr := uint32(math.Round(float64(sp.pixels[si+2]) * am))
			sai := uint32(math.Round(sa))
			inv := 255 - sai

			di := (int(dy)*int(s.w) + int(dx)) * 4
			db := sb + (uint32(s.pixels[di])*inv+127)/255
			dg := sg + (uint32(s.pixels[di+1])*inv+127)/255
			dr := sr + (uint32(s.pixels[di+2])*inv+127)/255
			da := sai + (uint32(s.pixels[di+3])*inv+127)/255
			if da > 255 {
				da = 255
			}
			if db > da {
				db = da
			}
			if dg > da {
				dg = da
			}
			if dr > da {
				dr = da
			}
			s.pixels[di] = uint8(db)
			s.pixels[di+1] = uint8(dg)
			s.pixels[di+2] = uint8(dr)
			s.pixels[di+3] = uint8(da)
		}
	}
}

// =====================================================================
// 2x Supersampled Grayscale Vietnamese Typography (zero ClearType fringes)
// =====================================================================

type textCacheKey struct {
	font   string
	pxH    int32
	weight int32
	maxW   int32
	maxH   int32
	align  uint32
	text   string
}

type textMask struct {
	w, h  int32
	alpha []byte
}

type fontCacheKey struct {
	face   string
	pxH    int32
	weight int32
}

type textMaskCache struct {
	masks   map[textCacheKey]*textMask
	fonts2x map[fontCacheKey]uintptr
	scratch *bgraSurface
}

func newTextMaskCache() *textMaskCache {
	return &textMaskCache{
		masks:   map[textCacheKey]*textMask{},
		fonts2x: map[fontCacheKey]uintptr{},
		scratch: newBGRASurface(256, 64),
	}
}

func (c *textMaskCache) Destroy() {
	if c == nil {
		return
	}
	for k, h := range c.fonts2x {
		if h != 0 {
			_, _, _ = procDeleteObject.Call(h)
		}
		delete(c.fonts2x, k)
	}
	clear(c.masks)
	if c.scratch != nil {
		c.scratch.Destroy()
		c.scratch = nil
	}
}

func (c *textMaskCache) getFont2x(face string, pxH, weight int32) uintptr {
	key := fontCacheKey{face: face, pxH: pxH, weight: weight}
	if h, ok := c.fonts2x[key]; ok {
		return h
	}
	h := createAntialiasedFont(face, pxH*2, weight)
	c.fonts2x[key] = h
	return h
}

func (c *textMaskCache) measureWidth(face string, pxH, weight int32, text string) int32 {
	if text == "" || c == nil || c.scratch == nil || c.scratch.hdc == 0 {
		return 0
	}
	f2 := c.getFont2x(face, pxH, weight)
	if f2 == 0 {
		return 0
	}
	old, _, _ := procSelectObject.Call(c.scratch.hdc, f2)
	var rc RectI
	ptr, _ := windows.UTF16PtrFromString(text)
	// DT_CALCRECT = 0x400
	_, _, _ = procDrawTextW.Call(c.scratch.hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), 0x400|dtSingleLine|dtNoPrefix)
	_, _, _ = procSelectObject.Call(c.scratch.hdc, old)
	w2 := rc.Right - rc.Left
	if w2 <= 0 {
		return 0
	}
	return (w2 + 1) / 2
}

func (c *textMaskCache) renderMask(face string, pxH, weight, maxW, maxH int32, align uint32, text string) *textMask {
	if text == "" || maxW <= 0 || maxH <= 0 {
		return nil
	}
	key := textCacheKey{
		font:   face,
		pxH:    pxH,
		weight: weight,
		maxW:   maxW,
		maxH:   maxH,
		align:  align,
		text:   text,
	}
	if m, ok := c.masks[key]; ok {
		return m
	}

	w2 := maxW * 2
	h2 := maxH * 2
	if c.scratch == nil {
		c.scratch = newBGRASurface(w2, h2)
	}
	if w2 > c.scratch.w || h2 > c.scratch.h {
		nw, nh := c.scratch.w, c.scratch.h
		if w2 > nw {
			nw = w2
		}
		if h2 > nh {
			nh = h2
		}
		c.scratch.EnsureSize(nw, nh)
	}

	// Clear only the active 2x region to pure black (RGB=0)
	strideBytes := int(c.scratch.w) * 4
	clearBytes := int(w2) * 4
	for y := 0; y < int(h2); y++ {
		off := y * strideBytes
		clear(c.scratch.pixels[off : off+clearBytes])
	}

	f2 := c.getFont2x(face, pxH, weight)
	if f2 == 0 {
		return nil
	}
	old, _, _ := procSelectObject.Call(c.scratch.hdc, f2)
	_, _, _ = procSetBkMode.Call(c.scratch.hdc, transparentBk)
	_, _, _ = procSetTextColor.Call(c.scratch.hdc, 0x00FFFFFF) // pure white glyph on black
	ptr, _ := windows.UTF16PtrFromString(text)
	rc2 := RectI{Left: 0, Top: 0, Right: w2, Bottom: h2}
	_, _, _ = procDrawTextW.Call(c.scratch.hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rc2)), uintptr(align)|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	_, _, _ = procSelectObject.Call(c.scratch.hdc, old)

	// 2x2 box downsample into crisp grayscale alpha coverage mask (0..255)
	alpha := make([]byte, int(maxW)*int(maxH))
	for y := int32(0); y < maxH; y++ {
		r0 := int(y*2) * strideBytes
		r1 := int(y*2+1) * strideBytes
		dstRow := int(y) * int(maxW)
		for x := int32(0); x < maxW; x++ {
			c0 := int(x*2) * 4
			c1 := c0 + 4
			// Average green channel (or max luminance) across 2x2 block
			s := int(c.scratch.pixels[r0+c0+1]) +
				int(c.scratch.pixels[r0+c1+1]) +
				int(c.scratch.pixels[r1+c0+1]) +
				int(c.scratch.pixels[r1+c1+1])
			alpha[dstRow+int(x)] = uint8((s + 2) / 4)
		}
	}

	m := &textMask{w: maxW, h: maxH, alpha: alpha}
	if len(c.masks) > 512 {
		clear(c.masks)
	}
	c.masks[key] = m
	return m
}

// drawCrispTextBGRA renders antialiased 2x-supersampled text onto the premultiplied BGRA surface.
func drawCrispTextBGRA(surf *bgraSurface, cache *textMaskCache, face string, pxH, weight int32, text string, rc RectI, align uint32, r, g, b, a uint8) {
	if surf == nil || cache == nil || text == "" || a == 0 {
		return
	}
	w := rc.Right - rc.Left
	h := rc.Bottom - rc.Top
	if w <= 0 || h <= 0 {
		return
	}
	m := cache.renderMask(face, pxH, weight, w, h, align, text)
	if m == nil {
		return
	}
	for y := int32(0); y < m.h; y++ {
		dy := rc.Top + y
		if dy < 0 || dy >= surf.h {
			continue
		}
		row := int(y) * int(m.w)
		for x := int32(0); x < m.w; x++ {
			cov := m.alpha[row+int(x)]
			if cov == 0 {
				continue
			}
			effA := uint8((uint32(cov)*uint32(a) + 127) / 255)
			if effA > 0 {
				surf.blendPixelPremul(rc.Left+x, dy, r, g, b, effA)
			}
		}
	}
}
