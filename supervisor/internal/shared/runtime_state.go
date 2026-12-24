package shared

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// RuntimeState tracks the active rewards-supervisor.exe run in data/runtime_state.json.
type RuntimeState struct {
	PID       int    `json:"pid"`
	Mode      string `json:"mode"`
	Account   string `json:"account"`
	StartedAt string `json:"started_at"`
	Stage     string `json:"stage"`
}

// DailyStatus mirrors data/daily_status.json written by core/planner.py.
type DailyStatus struct {
	DateKey                 string `json:"date_key"`
	AllDone                 bool   `json:"all_done"`
	UpdatedAt               string `json:"updated_at"`
	Points                  int    `json:"points"`
	PCCur                   int    `json:"pc_cur"`
	PCMax                   int    `json:"pc_max"`
	MobileCur               int    `json:"mobile_cur"`
	MobileMax               int    `json:"mobile_max"`
	EdgeBrowsingMinutes     int    `json:"edge_browsing_minutes"`
	VisualSearchDone        bool   `json:"visual_search_done"`
	RewardsAppDone          bool   `json:"rewards_app_done"`
	AttemptedOffersCount    int    `json:"attempted_offers_count"`
	AttemptedAppOffersCount int    `json:"attempted_app_offers_count"`
}

// RuntimeStatePath returns data/runtime_state.json under rootDir.
func RuntimeStatePath(rootDir string) string {
	return filepath.Join(rootDir, "data", "runtime_state.json")
}

// DailyStatusPath returns data/daily_status.json under rootDir.
func DailyStatusPath(rootDir string) string {
	return filepath.Join(rootDir, "data", "daily_status.json")
}

// WriteRuntimeState atomically writes data/runtime_state.json.
func WriteRuntimeState(rootDir string, st RuntimeState) error {
	return WriteAtomicJSON(RuntimeStatePath(rootDir), st, false)
}

// ReadRuntimeState reads data/runtime_state.json.
func ReadRuntimeState(rootDir string) (RuntimeState, bool) {
	raw, err := os.ReadFile(RuntimeStatePath(rootDir))
	if err != nil {
		return RuntimeState{}, false
	}
	var st RuntimeState
	if err := json.Unmarshal(raw, &st); err != nil {
		return RuntimeState{}, false
	}
	if st.PID <= 0 {
		return st, false
	}
	return st, true
}

// RemoveRuntimeState removes data/runtime_state.json cleanly.
func RemoveRuntimeState(rootDir string) {
	_ = os.Remove(RuntimeStatePath(rootDir))
}

// ReadDailyStatus reads data/daily_status.json and reports whether DateKey matches today.
func ReadDailyStatus(rootDir string, today string) (DailyStatus, bool) {
	raw, err := os.ReadFile(DailyStatusPath(rootDir))
	if err != nil {
		return DailyStatus{}, false
	}
	var st DailyStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return DailyStatus{}, false
	}
	if strings.TrimSpace(st.DateKey) != today {
		return st, false
	}
	return st, true
}
