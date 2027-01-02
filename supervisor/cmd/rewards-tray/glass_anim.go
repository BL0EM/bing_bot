package main

import (
	"fmt"
	"math"
)

// GlassAnimState holds per-window sliding liquid-glass pill and submenu reveal animation state.
type GlassAnimState struct {
	Initialized    bool
	CurY           float64
	CurH           float64
	VelY           float64
	VelH           float64
	CurAlpha       float64
	CurX           float64
	CurDangerMix   float64
	TargetY        float64
	TargetH        float64
	TargetAlpha    float64
	TargetX        float64
	TargetDanger   float64
	RevealProgress float64 // 0..1 (1 = fully revealed)
	RevealDir      float64 // -1 slide left, +1 slide right
}

// stepGlassAnim advances the sliding glass capsule using damped spring physics
// and advances submenu reveal animation by dtMs milliseconds.
// Returns true while any value is still moving so the caller can stop the timer at 0% idle CPU.
func stepGlassAnim(st *GlassAnimState, dtMs float64) bool {
	if st == nil {
		return false
	}
	if dtMs < 4.0 {
		dtMs = 4.0
	}
	if dtMs > 50.0 {
		dtMs = 50.0
	}

	dt := dtMs / 1000.0
	const stiffness = 360.0
	const damping = 26.0
	k := 1.0 - math.Pow(1.0-0.30, dtMs/15.0)
	kx := 1.0 - math.Pow(1.0-0.30*0.85, dtMs/15.0)

	if !st.Initialized && st.TargetAlpha > 0 {
		st.CurY = st.TargetY
		st.CurH = st.TargetH
		st.VelY = 0
		st.VelH = 0
		st.CurX = st.TargetX
		st.CurDangerMix = st.TargetDanger
		st.CurAlpha = 0
		st.Initialized = true
	}

	active := false

	if st.Initialized {
		ay := (st.TargetY-st.CurY)*stiffness - st.VelY*damping
		st.VelY += ay * dt
		st.CurY += st.VelY * dt

		ah := (st.TargetH-st.CurH)*stiffness - st.VelH*damping
		st.VelH += ah * dt
		st.CurH += st.VelH * dt

		st.CurAlpha += (st.TargetAlpha - st.CurAlpha) * k
		st.CurX += (st.TargetX - st.CurX) * kx
		st.CurDangerMix += (st.TargetDanger - st.CurDangerMix) * k

		if math.Abs(st.TargetY-st.CurY) < 0.4 && math.Abs(st.VelY) < 4.0 {
			st.CurY = st.TargetY
			st.VelY = 0
		} else {
			active = true
		}
		if math.Abs(st.TargetH-st.CurH) < 0.4 && math.Abs(st.VelH) < 4.0 {
			st.CurH = st.TargetH
			st.VelH = 0
		} else {
			active = true
		}
		if math.Abs(st.TargetX-st.CurX) < 0.5 {
			st.CurX = st.TargetX
		} else {
			active = true
		}
		if math.Abs(st.TargetAlpha-st.CurAlpha) < 0.015 {
			st.CurAlpha = st.TargetAlpha
		} else {
			active = true
		}
		if math.Abs(st.TargetDanger-st.CurDangerMix) < 0.015 {
			st.CurDangerMix = st.TargetDanger
		} else {
			active = true
		}

		if st.TargetAlpha == 0 && st.CurAlpha == 0 {
			st.Initialized = false
			st.VelY = 0
			st.VelH = 0
		}
	}

	if st.RevealProgress < 1.0 {
		st.RevealProgress += dtMs / 120.0
		if st.RevealProgress >= 1.0 {
			st.RevealProgress = 1.0
		} else {
			active = true
		}
	}

	return active
}

func revealEaseCubic(p float64) float64 {
	if p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	u := 1.0 - p
	return 1.0 - u*u*u
}

// ComputeParentPillVisualState enforces a single sliding glass pill source per menu window.
// When hovering another row on the parent menu (hoverIdx >= 0), the sliding pill moves strictly
// to hoverIdx at full alpha (1.0) — never leaving a second static glass box on openSubIdx.
// When cursor moves into the open child submenu (hoverIdx < 0 && childHasCursor), the parent
// pill softly rests at openSubIdx with dimmed alpha (0.45).
func ComputeParentPillVisualState(hoverIdx, openSubIdx int, childHasCursor bool) (pillTargetIdx int, pillTargetAlpha float64, accentChevronIdx int) {
	accentChevronIdx = -1
	if openSubIdx >= 0 {
		accentChevronIdx = openSubIdx
	}
	if hoverIdx >= 0 {
		return hoverIdx, 1.0, accentChevronIdx
	}
	if openSubIdx >= 0 && childHasCursor {
		return openSubIdx, 0.45, accentChevronIdx
	}
	return -1, 0.0, accentChevronIdx
}

func formatPointsComma(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var out []byte
	if neg {
		out = append(out, '-')
	}
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
		if len(s) > rem {
			out = append(out, ',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		out = append(out, s[i:i+3]...)
		if i+3 < len(s) {
			out = append(out, ',')
		}
	}
	return string(out)
}
