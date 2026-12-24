package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"ms-rewards-supervisor/internal/shared"
)

// EmergencyLoopResult summarizes the outcome of an emergency multi-round run.
type EmergencyLoopResult struct {
	RoundsExecuted int
	StopReason     string // "all_done", "no_progress", "max_rounds", "canceled"
	LastExitCode   int
	FinalSnap      ProgressSnapshot
}

// HasProgressImproved reports whether any tracked daily metric advanced between before and after.
func HasProgressImproved(before, after ProgressSnapshot) bool {
	if after.AllDone && !before.AllDone {
		return true
	}
	if after.Points > before.Points {
		return true
	}
	if after.PCCur > before.PCCur {
		return true
	}
	if after.MobileCur > before.MobileCur {
		return true
	}
	if after.EdgeBrowsingMinutes > before.EdgeBrowsingMinutes {
		return true
	}
	if after.VisualSearchDone && !before.VisualSearchDone {
		return true
	}
	if after.RewardsAppDone && !before.RewardsAppDone {
		return true
	}
	if after.AttemptedOffersCount > before.AttemptedOffersCount {
		return true
	}
	if after.AttemptedAppOffersCount > before.AttemptedAppOffersCount {
		return true
	}
	return false
}

// RunEmergencyLoop invokes runRound repeatedly up to maxRounds, stopping when:
//   - all_done == true
//   - 2 consecutive rounds make zero progress (points / PC / Mobile / Edge / VS / App / offers)
//   - ctx is canceled
//   - maxRounds is reached
func RunEmergencyLoop(
	ctx context.Context,
	maxRounds int,
	readSnap func() ProgressSnapshot,
	runRound func(ctx context.Context, round int) int,
) EmergencyLoopResult {
	if maxRounds <= 0 {
		maxRounds = shared.DefaultMaxEmerg
	}
	res := EmergencyLoopResult{}
	if readSnap != nil {
		res.FinalSnap = readSnap()
		if res.FinalSnap.AllDone {
			res.StopReason = "all_done"
			return res
		}
	}

	staleStreak := 0
	for round := 1; round <= maxRounds; round++ {
		if ctx.Err() != nil {
			res.StopReason = "canceled"
			return res
		}
		before := res.FinalSnap
		exitCode := runRound(ctx, round)
		res.RoundsExecuted = round
		res.LastExitCode = exitCode

		if ctx.Err() != nil {
			res.StopReason = "canceled"
			return res
		}
		if readSnap != nil {
			res.FinalSnap = readSnap()
		}
		if res.FinalSnap.AllDone {
			res.StopReason = "all_done"
			return res
		}
		if HasProgressImproved(before, res.FinalSnap) {
			staleStreak = 0
		} else {
			staleStreak++
			if staleStreak >= 2 {
				res.StopReason = "no_progress"
				return res
			}
		}
	}
	res.StopReason = "max_rounds"
	return res
}

// SupervisorRunner coordinates manual and emergency supervisor executions from the tray.
type SupervisorRunner struct {
	mu           sync.Mutex
	rootDir      string
	active       bool
	mode         string
	currentRound int
	maxRounds    int
	cancel       context.CancelFunc
	notify       func(title, msg string)
	refresh      func()
}

func NewSupervisorRunner(rootDir string, notify func(title, msg string), refresh func()) *SupervisorRunner {
	return &SupervisorRunner{
		rootDir: rootDir,
		notify:  notify,
		refresh: refresh,
	}
}

func (r *SupervisorRunner) ActiveStatus() (running bool, mode string) {
	running, mode, _, _ = r.ActiveProgress()
	return running, mode
}

func (r *SupervisorRunner) ActiveProgress() (running bool, mode string, curRound int, maxRounds int) {
	r.mu.Lock()
	localActive := r.active
	localMode := r.mode
	localRound := r.currentRound
	localMax := r.maxRounds
	r.mu.Unlock()

	if localActive {
		return true, localMode, localRound, localMax
	}
	if rt, ok := shared.ReadRuntimeState(r.rootDir); ok {
		if shared.IsProcessAlive(rt.PID, "rewards-supervisor.exe") {
			return true, rt.Mode, 0, 0
		}
		// Clean up stale runtime_state.json left by a crashed process
		shared.RemoveRuntimeState(r.rootDir)
	}
	return false, "", 0, 0
}

func (r *SupervisorRunner) emitNotify(title, msg string) {
	if r.notify != nil {
		r.notify(title, msg)
	}
}

func (r *SupervisorRunner) emitRefresh() {
	if r.refresh != nil {
		r.refresh()
	}
}

func (r *SupervisorRunner) supervisorExe() string {
	return filepath.Join(r.rootDir, "rewards-supervisor.exe")
}

// StartManual launches `rewards-supervisor.exe --manual` in a background goroutine.
func (r *SupervisorRunner) StartManual() bool {
	if running, _ := r.ActiveStatus(); running {
		r.emitNotify("MS Rewards Bot", "Bot đang chạy một lượt khác.")
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	if r.active {
		r.mu.Unlock()
		cancel()
		return false
	}
	r.active = true
	r.mode = "manual"
	r.cancel = cancel
	r.mu.Unlock()
	r.emitRefresh()

	go func() {
		defer func() {
			r.mu.Lock()
			r.active = false
			r.mode = ""
			r.cancel = nil
			r.mu.Unlock()
			cancel()
			r.emitRefresh()
		}()
		r.emitNotify("MS Rewards Bot", "Đang bắt đầu chạy thủ công (--manual)...")
		code, err := runHiddenCommandContext(ctx, r.supervisorExe(), r.rootDir, nil, "--manual")
		if ctx.Err() != nil {
			r.emitNotify("MS Rewards Bot", "Đã dừng lượt chạy thủ công.")
			return
		}
		if err != nil {
			r.emitNotify("MS Rewards Bot", fmt.Sprintf("Lượt chạy thủ công lỗi (mã %d): %v", code, err))
			return
		}
		r.emitNotify("MS Rewards Bot", fmt.Sprintf("Đã xong lượt chạy thủ công (mã %d).", code))
	}()
	return true
}

// StartEmergency launches the multi-round emergency loop in a background goroutine.
func (r *SupervisorRunner) StartEmergency(maxRounds int) bool {
	if running, _ := r.ActiveStatus(); running {
		r.emitNotify("MS Rewards Bot", "Bot đang chạy một lượt khác.")
		return false
	}
	if maxRounds <= 0 {
		maxRounds = shared.DefaultMaxEmerg
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	if r.active {
		r.mu.Unlock()
		cancel()
		return false
	}
	r.active = true
	r.mode = "emergency"
	r.currentRound = 1
	r.maxRounds = maxRounds
	r.cancel = cancel
	r.mu.Unlock()
	r.emitRefresh()

	go func() {
		defer func() {
			r.mu.Lock()
			r.active = false
			r.mode = ""
			r.currentRound = 0
			r.maxRounds = 0
			r.cancel = nil
			r.mu.Unlock()
			cancel()
			r.emitRefresh()
		}()

		r.emitNotify("Chạy khẩn cấp", fmt.Sprintf("Bắt đầu chế độ khẩn cấp (tối đa %d vòng)...", maxRounds))
		env := append(os.Environ(), "MS_REWARDS_EMERGENCY=1")
		res := RunEmergencyLoop(
			ctx,
			maxRounds,
			func() ProgressSnapshot {
				return ReadProgressSnapshot(r.rootDir)
			},
			func(roundCtx context.Context, round int) int {
				r.mu.Lock()
				r.currentRound = round
				r.mu.Unlock()
				r.emitRefresh()
				code, _ := runHiddenCommandContext(roundCtx, r.supervisorExe(), r.rootDir, env, "--emergency")
				r.emitRefresh()
				return code
			},
		)

		switch res.StopReason {
		case "all_done":
			r.emitNotify("Chạy khẩn cấp hoàn tất", fmt.Sprintf("Đã đạt 100%% mục tiêu hôm nay (%d vòng, %d pts).", res.RoundsExecuted, res.FinalSnap.Points))
		case "no_progress":
			r.emitNotify("Chạy khẩn cấp đã dừng", fmt.Sprintf("Dừng sau %d vòng do 2 vòng liên tiếp không tăng điểm/tiến độ.", res.RoundsExecuted))
		case "canceled":
			r.emitNotify("Chạy khẩn cấp", "Đã dừng chế độ khẩn cấp theo yêu cầu.")
		default:
			r.emitNotify("Chạy khẩn cấp kết thúc", fmt.Sprintf("Đã chạy đủ %d/%d vòng (%d pts).", res.RoundsExecuted, maxRounds, res.FinalSnap.Points))
		}
	}()
	return true
}

// StopCurrentRun cancels any tray-managed loop and kills ONLY rewards-supervisor.exe's process tree
// (identified via data/runtime_state.json). Never touches chrome.exe.
func (r *SupervisorRunner) StopCurrentRun() bool {
	r.mu.Lock()
	cancelFn := r.cancel
	r.mu.Unlock()

	stopped := false
	if cancelFn != nil {
		cancelFn()
		stopped = true
	}

	if rt, ok := shared.ReadRuntimeState(r.rootDir); ok && shared.IsProcessAlive(rt.PID, "rewards-supervisor.exe") {
		_, _ = runHiddenCommandOutput("taskkill", r.rootDir, "/PID", strconv.Itoa(rt.PID), "/T", "/F")
		shared.RemoveRuntimeState(r.rootDir)
		stopped = true
	}
	r.emitRefresh()
	return stopped
}
