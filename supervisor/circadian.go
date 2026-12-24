package main

import (
	"time"

	"ms-rewards-supervisor/internal/shared"
)

const (
	CircadianStartHour   = 7
	CircadianStartMinute = 0
	CircadianEndHour     = 22
	CircadianEndMinute   = 30
)

// IsWithinCircadianWindow returns true when local time is between 07:00 and 22:30 inclusive.
func IsWithinCircadianWindow(now time.Time) bool {
	return IsWithinActiveHours(now, shared.DefaultActiveStart, shared.DefaultActiveEnd)
}

// IsWithinActiveHours returns true when local time falls within [startHHMM, endHHMM] inclusive.
// Supports overnight windows (e.g., 22:00 - 06:00). Invalid strings fall back to 07:00 - 22:30.
func IsWithinActiveHours(now time.Time, startHHMM, endHHMM string) bool {
	sh, sm, okS := shared.ValidateHHMM(startHHMM)
	if !okS {
		sh, sm = CircadianStartHour, CircadianStartMinute
	}
	eh, em, okE := shared.ValidateHHMM(endHHMM)
	if !okE {
		eh, em = CircadianEndHour, CircadianEndMinute
	}
	mins := now.Hour()*60 + now.Minute()
	startMins := sh*60 + sm
	endMins := eh*60 + em
	if startMins <= endMins {
		return mins >= startMins && mins <= endMins
	}
	return mins >= startMins || mins <= endMins
}
