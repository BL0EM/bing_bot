package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"ms-rewards-supervisor/internal/shared"
)

// ProgressSnapshot holds today's MS Rewards progress for menu/tooltip rendering and emergency loop checks.
type ProgressSnapshot struct {
	DateKey                 string `json:"date_key"`
	AllDone                 bool   `json:"all_done"`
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
	HasData                 bool   `json:"has_data"`
}

func dbIsNewerThanStatus(rootDir string) bool {
	statusInfo, err := os.Stat(shared.DailyStatusPath(rootDir))
	if err != nil {
		return true
	}
	statusMod := statusInfo.ModTime()
	for _, rel := range []string{filepath.Join("data", "rewards.db"), filepath.Join("data", "rewards.db-wal")} {
		if info, err := os.Stat(filepath.Join(rootDir, rel)); err == nil && info.ModTime().After(statusMod) {
			return true
		}
	}
	return false
}

// ReadProgressSnapshot reads today's snapshot from data/daily_status.json when fresh and enriched,
// falling back to a hidden read-only Python SQLite query against data/rewards.db.
func ReadProgressSnapshot(rootDir string) ProgressSnapshot {
	today := time.Now().Format("2006-01-02")
	st, matched := shared.ReadDailyStatus(rootDir, today)
	if matched && st.PCMax > 0 && !dbIsNewerThanStatus(rootDir) {
		return ProgressSnapshot{
			DateKey:                 st.DateKey,
			AllDone:                 st.AllDone,
			Points:                  st.Points,
			PCCur:                   st.PCCur,
			PCMax:                   st.PCMax,
			MobileCur:               st.MobileCur,
			MobileMax:               st.MobileMax,
			EdgeBrowsingMinutes:     st.EdgeBrowsingMinutes,
			VisualSearchDone:        st.VisualSearchDone,
			RewardsAppDone:          st.RewardsAppDone,
			AttemptedOffersCount:    st.AttemptedOffersCount,
			AttemptedAppOffersCount: st.AttemptedAppOffersCount,
			HasData:                 true,
		}
	}

	if snap, ok := queryProgressFromSQLite(rootDir, today); ok {
		return snap
	}

	if matched {
		return ProgressSnapshot{
			DateKey:             st.DateKey,
			AllDone:             st.AllDone,
			Points:              st.Points,
			PCCur:               st.PCCur,
			PCMax:               maxInt(st.PCMax, 90),
			MobileCur:           st.MobileCur,
			MobileMax:           maxInt(st.MobileMax, 60),
			EdgeBrowsingMinutes: st.EdgeBrowsingMinutes,
			VisualSearchDone:    st.VisualSearchDone,
			RewardsAppDone:      st.RewardsAppDone,
			HasData:             true,
		}
	}

	return ProgressSnapshot{
		DateKey:   today,
		PCMax:     90,
		MobileMax: 60,
	}
}

func queryProgressFromSQLite(rootDir string, today string) (ProgressSnapshot, bool) {
	dbPath := filepath.Join(rootDir, "data", "rewards.db")
	if _, err := os.Stat(dbPath); err != nil {
		return ProgressSnapshot{}, false
	}
	pyExe := resolvePythonExe(rootDir)
	script := strings.TrimSpace(`
import json, sqlite3, sys
db_path, date_key = sys.argv[1], sys.argv[2]
conn = sqlite3.connect(db_path, timeout=3.0)
conn.row_factory = sqlite3.Row
row = conn.execute("SELECT * FROM daily_progress WHERE date_key=? AND account='default'", (date_key,)).fetchone()
if row is None:
    last = conn.execute("SELECT last_points FROM daily_progress WHERE account='default' AND last_points>0 ORDER BY date_key DESC LIMIT 1").fetchone()
    print(json.dumps({"date_key": date_key, "points": int(last["last_points"]) if last else 0, "pc_max": 90, "mobile_max": 60, "has_data": False}))
else:
    d = dict(row)
    def count_json(v):
        try:
            p = json.loads(v or "[]")
            return len(p) if isinstance(p, list) else 0
        except Exception:
            return 0
    pc_cur = int(d.get("pc_cur") or 0)
    pc_max = int(d.get("pc_max") or 90) or 90
    mob_cur = int(d.get("mobile_cur") or 0)
    mob_max = int(d.get("mobile_max") or 60) or 60
    edge_min = max(0, int(d.get("edge_browsing_minutes") or 0))
    vs_done = bool(d.get("visual_search_done"))
    app_done = bool(d.get("rewards_app_done"))
    all_done = (
        pc_cur >= pc_max
        and mob_cur >= mob_max
        and bool(d.get("daily_activities_done"))
        and bool(d.get("checkin_done"))
        and bool(d.get("read_to_earn_done"))
        and vs_done
        and (edge_min >= 30 or bool(d.get("edge_browsing_done")))
        and (app_done or int(d.get("rewards_app_attempts") or 0) >= 2)
    )
    print(json.dumps({
        "date_key": date_key,
        "all_done": all_done,
        "points": int(d.get("last_points") or 0),
        "pc_cur": pc_cur,
        "pc_max": pc_max,
        "mobile_cur": mob_cur,
        "mobile_max": mob_max,
        "edge_browsing_minutes": edge_min,
        "visual_search_done": vs_done,
        "rewards_app_done": app_done,
        "attempted_offers_count": count_json(d.get("attempted_offers")),
        "attempted_app_offers_count": count_json(d.get("attempted_app_offers")),
        "has_data": True,
    }))
conn.close()
`)
	out, err := runHiddenCommandOutput(pyExe, rootDir, "-c", script, dbPath, today)
	if err != nil {
		return ProgressSnapshot{}, false
	}
	var snap ProgressSnapshot
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &snap); err != nil {
		return ProgressSnapshot{}, false
	}
	if snap.PCMax <= 0 {
		snap.PCMax = 90
	}
	if snap.MobileMax <= 0 {
		snap.MobileMax = 60
	}
	return snap, true
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func formatSleepSummary(cfg shared.Config) string {
	if !cfg.AutoSleepEnabled {
		return "Ngủ:Tắt"
	}
	mode := "Sleep"
	if strings.EqualFold(cfg.AutoSleepMode, "hibernate") {
		mode = "Hib"
	}
	if cfg.RespectRunningApps {
		enabledCount := 0
		for _, a := range cfg.SleepBlockApps {
			if a.Enabled && strings.TrimSpace(a.Exe) != "" {
				enabledCount++
			}
		}
		if enabledCount > 0 {
			return fmt.Sprintf("Ngủ:%s(chặn %d app)", mode, enabledCount)
		}
	}
	return fmt.Sprintf("Ngủ:%s(%ds)", mode, cfg.AutoSleepWaitSec)
}

func formatStateLabel(cfg shared.Config, snap ProgressSnapshot, running bool, mode string) string {
	if running {
		if strings.EqualFold(mode, "emergency") {
			return "Đang chạy khẩn cấp"
		}
		if strings.EqualFold(mode, "manual") {
			return "Đang chạy thủ công"
		}
		return "Đang chạy theo lịch"
	}
	if cfg.BotPaused {
		return "Đã tạm dừng"
	}
	if snap.AllDone {
		return "Hoàn tất hôm nay"
	}
	return "Sẵn sàng"
}

func boolFlag(v bool) string {
	if v {
		return "✓"
	}
	return "✗"
}

// TruncateUTF16 trims s so its UTF-16 encoding fits within maxUnits code units (without splitting surrogate pairs).
func TruncateUTF16(s string, maxUnits int) string {
	if maxUnits <= 0 {
		return ""
	}
	if len(utf16.Encode([]rune(s))) <= maxUnits {
		return s
	}
	units := 0
	var b strings.Builder
	for _, r := range s {
		encodedLen := utf16.RuneLen(r)
		if encodedLen < 0 {
			encodedLen = 1
		}
		if units+encodedLen > maxUnits {
			break
		}
		b.WriteRune(r)
		units += encodedLen
	}
	return b.String()
}

// FormatTooltip builds a concise tray tooltip strictly <= 127 UTF-16 code units.
func FormatTooltip(cfg shared.Config, snap ProgressSnapshot, running bool, mode string) string {
	state := formatStateLabel(cfg, snap, running, mode)
	sleepText := formatSleepSummary(cfg)
	tip := fmt.Sprintf("MS Rewards • %s | %d pts\nPC:%d/%d M:%d/%d E:%d/30 VS:%s App:%s\n%s",
		state,
		snap.Points,
		snap.PCCur, snap.PCMax,
		snap.MobileCur, snap.MobileMax,
		snap.EdgeBrowsingMinutes,
		boolFlag(snap.VisualSearchDone),
		boolFlag(snap.RewardsAppDone),
		sleepText,
	)
	return TruncateUTF16(tip, 127)
}
