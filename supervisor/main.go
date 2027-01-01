package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// safeMultiWriter writes to logFile first and then attempts to write to stdout,
// ignoring any error from stdout (e.g., invalid handle under -H=windowsgui).
type safeMultiWriter struct {
	mu      sync.Mutex
	logFile io.Writer
	stdout  io.Writer
}

func newSafeMultiWriter(logFile, stdout io.Writer) *safeMultiWriter {
	return &safeMultiWriter{
		logFile: logFile,
		stdout:  stdout,
	}
}

func (w *safeMultiWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.logFile != nil {
		n, err := w.logFile.Write(p)
		if err != nil {
			return n, err
		}
		if n != len(p) {
			return n, io.ErrShortWrite
		}
	}

	if w.stdout != nil {
		_, _ = w.stdout.Write(p)
	}

	return len(p), nil
}

const (
	stage2Timeout          = 1200 * time.Second
	emergencyStage2Timeout = 1800 * time.Second
)

type batchPlanSummary struct {
	HasBrowserTasks bool     `json:"has_browser_tasks"`
	RunActivities   bool     `json:"run_activities"`
	RunVisualSearch bool     `json:"run_visual_search"`
	RunEdgeBrowsing bool     `json:"run_edge_browsing"`
	RunRewardsApp   bool     `json:"run_rewards_app"`
	PCQueries       []string `json:"pc_queries"`
	MobileQueries   []string `json:"mobile_queries"`
	KnownPoints     int      `json:"known_points_before"`
	KnownBingStar   int      `json:"known_bing_star_before"`
}

func resolveRootDir() string {
	exe, err := os.Executable()
	if err == nil {
		exeDir := filepath.Dir(exe)
		if _, statErr := os.Stat(filepath.Join(exeDir, "core", "main.py")); statErr == nil {
			return exeDir
		}
	}
	wd, err := os.Getwd()
	if err == nil {
		return wd
	}
	return "."
}

func resolvePythonExe(rootDir string) string {
	venvPy := filepath.Join(rootDir, ".venv", "Scripts", "python.exe")
	if _, err := os.Stat(venvPy); err == nil {
		return venvPy
	}
	if p, err := exec.LookPath("python"); err == nil {
		return p
	}
	return "python"
}

func resolveNodeExe() (string, error) {
	return exec.LookPath("node")
}

func checkNetwork(hostPort string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", hostPort, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func writeTimeoutWorkerResult(rootDir, account string, plan batchPlanSummary, timeoutDur ...time.Duration) {
	effTimeout := stage2Timeout
	if len(timeoutDur) > 0 && timeoutDur[0] > 0 {
		effTimeout = timeoutDur[0]
	}
	timeoutMsg := fmt.Sprintf("Worker exceeded %ds timeout and was terminated by Go Job Object", int(effTimeout/time.Second))

	resultPath := filepath.Join(rootDir, "data", "worker_result.json")
	if raw, err := os.ReadFile(resultPath); err == nil && len(raw) > 0 {
		var existing map[string]any
		if json.Unmarshal(raw, &existing) == nil {
			existing["status"] = "timeout"
			existing["finished_at"] = time.Now().Format(time.RFC3339)
			if errs, ok := existing["errors"].([]any); ok {
				existing["errors"] = append(errs, timeoutMsg)
			} else {
				existing["errors"] = []string{timeoutMsg}
			}
			if b, mErr := json.MarshalIndent(existing, "", "  "); mErr == nil {
				_ = os.WriteFile(resultPath, b, 0644)
				return
			}
		}
	}

	fallback := map[string]any{
		"schema_version":              "1.0",
		"finished_at":                 time.Now().Format(time.RFC3339),
		"account":                     account,
		"status":                      "timeout",
		"activities_done":             false,
		"daily_set_done":              false,
		"keep_earning_done":           false,
		"edge_browsing_done":          false,
		"edge_browsing_minutes":       -1,
		"visual_search_done":          false,
		"visual_search_attempted":     false,
		"pc_completed":                0,
		"mobile_completed":            0,
		"pc_queries_used":             []string{},
		"mobile_queries_used":         []string{},
		"pc_cur":                      0,
		"pc_max":                      90,
		"mobile_cur":                  0,
		"mobile_max":                  60,
		"points_before":               plan.KnownPoints,
		"points_after":                plan.KnownPoints,
		"bing_star_points":            plan.KnownBingStar,
		"cooldown_detected":           false,
		"rewards_app_ran":             false,
		"rewards_app_done":            false,
		"attempted_offers_added":      []string{},
		"attempted_quest_tasks_added": []string{},
		"attempted_app_offers_added":  []string{},
		"rewards_app_points":          0,
		"errors":                      []string{timeoutMsg},
	}
	if b, err := json.MarshalIndent(fallback, "", "  "); err == nil {
		_ = os.WriteFile(resultPath, b, 0644)
	}
}

func resolveRunMode(manualFlag bool, emergencyFlag bool, emergencyEnv string) (isManual bool, isEmergency bool, mode string) {
	isEmergency = emergencyFlag || strings.TrimSpace(emergencyEnv) == "1"
	isManual = manualFlag && !isEmergency
	switch {
	case isEmergency:
		return false, true, "emergency"
	case isManual:
		return true, false, "manual"
	default:
		return false, false, "scheduled"
	}
}

func shouldSkipForPaused(cfg Config, isManual bool, isEmergency bool) bool {
	return cfg.BotPaused && !isManual && !isEmergency
}

func shouldEnforceActiveHours(cfg Config, forceHours bool, isManual bool, isEmergency bool) bool {
	return !forceHours && !isManual && !isEmergency && cfg.ActiveHoursEnabled
}

func computeStage2Timeout(isEmergency bool) time.Duration {
	if isEmergency {
		return emergencyStage2Timeout
	}
	return stage2Timeout
}

func computeStartupJitterSeconds(cfg Config, skipJitter bool, isManual bool, isEmergency bool, alreadyAllDone bool, rnd *rand.Rand) int {
	if skipJitter || isManual || isEmergency || alreadyAllDone || !cfg.StartupJitterEnabled {
		return 0
	}
	minS := cfg.StartupJitterMinSec
	maxS := cfg.StartupJitterMaxSec
	if minS < 0 {
		minS = 0
	}
	if maxS < minS {
		maxS = minS
	}
	if maxS == minS {
		return minS
	}
	if rnd == nil {
		return minS + rand.Intn(maxS-minS+1)
	}
	return minS + rnd.Intn(maxS-minS+1)
}

func main() {
	os.Exit(run())
}

func run() int {
	account := flag.String("account", "default", "Account ID")
	forceHours := flag.Bool("force-hours", false, "Bypass Circadian Guard")
	noExitOnCooldown := flag.Bool("no-exit-on-cooldown", false, "Disable Stateless Burst cooldown exit")
	skipJitter := flag.Bool("skip-jitter", false, "Skip startup jitter")
	dryRun := flag.Bool("dry-run", false, "Run Tier-2 planner only and skip Tier-3 browser worker")
	noSleep := flag.Bool("no-sleep", false, "Disable Smart Auto-Sleep after successful completion")
	noHibernate := flag.Bool("no-hibernate", false, "Accepted for backward compatibility; auto_sleep_mode in data/config.json controls sleep/hibernate")
	manual := flag.Bool("manual", false, "Manual run from tray (bypasses Circadian Guard, jitter, and Auto-Sleep)")
	emergency := flag.Bool("emergency", false, "Emergency run (sets MS_REWARDS_EMERGENCY=1, bypasses guard/jitter/sleep, 30m worker timeout)")
	flag.Parse()
	_ = noHibernate

	cleanAccount := strings.TrimSpace(*account)
	if cleanAccount == "" {
		cleanAccount = "default"
	}

	rootDir := resolveRootDir()
	logsDir := filepath.Join(rootDir, "logs")
	_ = os.MkdirAll(logsDir, 0755)
	logPath := filepath.Join(logsDir, fmt.Sprintf("supervisor_%s.log", time.Now().Format("2006-01-02")))

	var logWriter io.Writer
	if logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		defer logFile.Close()
		logWriter = logFile
	}
	outWriter := newSafeMultiWriter(logWriter, os.Stdout)

	logf := func(format string, args ...any) {
		ts := time.Now().Format("2006-01-02 15:04:05")
		msg := fmt.Sprintf(format, args...)
		_, _ = fmt.Fprintf(outWriter, "[%s] [SUPERVISOR] %s\n", ts, msg)
	}

	// Reload fresh data/config.json at the start of every run.
	cfg, cfgErr := LoadConfig(rootDir)
	if cfgErr != nil {
		logf("[Config] Warning while loading data/config.json: %v", cfgErr)
	}

	isManual, isEmergency, runMode := resolveRunMode(*manual, *emergency, os.Getenv("MS_REWARDS_EMERGENCY"))
	if isEmergency {
		_ = os.Setenv("MS_REWARDS_EMERGENCY", "1")
	}

	logf("=== MS Rewards Polyglot Supervisor starting (account=%s, mode=%s, emergency=%v) ===",
		cleanAccount, runMode, isEmergency)

	// 1. Paused check (skipped for --manual and --emergency)
	if shouldSkipForPaused(cfg, isManual, isEmergency) {
		logf("[Config] Bot paused from tray -> exiting 0")
		return 0
	}

	powerOpts := PostRunPowerOptions{
		NoSleep:   *noSleep,
		DryRun:    *dryRun,
		Manual:    isManual,
		Emergency: isEmergency,
	}
	powerDeps := DefaultAutoSleepDepsForConfig(cfg)

	// 2. Circadian Guard (configurable via data/config.json)
	if shouldEnforceActiveHours(cfg, *forceHours, isManual, isEmergency) && !IsWithinActiveHours(time.Now(), cfg.ActiveStart, cfg.ActiveEnd) {
		logf("[Circadian Guard] Outside active hours (%s - %s). Skipping Auto-Sleep and exiting with code 10.", cfg.ActiveStart, cfg.ActiveEnd)
		return 10
	}

	// 3. Windows Named Mutex (replaces PID lockfile permanently)
	mtx, acquired, mtxErr := AcquireAccountMutex(cleanAccount)
	if mtxErr != nil {
		logf("[Mutex] Failed to acquire Windows Named Mutex: %v (exit 1)", mtxErr)
		return 1
	}
	if !acquired {
		logf("[Mutex] Another supervisor instance is already running for account '%s'. Exiting with code 11.", cleanAccount)
		return 11
	}
	mutexReleased := false
	releaseMutex := func() {
		if !mutexReleased {
			mtx.Release()
			mutexReleased = true
		}
	}
	defer releaseMutex()

	// 4. Runtime state tracking for rewards-tray.exe
	rtState := RuntimeState{
		PID:       os.Getpid(),
		Mode:      runMode,
		Account:   cleanAccount,
		StartedAt: time.Now().Format(time.RFC3339),
		Stage:     "starting",
	}
	updateStage := func(stage string) {
		rtState.Stage = stage
		_ = WriteRuntimeState(rootDir, rtState)
	}
	rtRemoved := false
	removeRuntime := func() {
		if !rtRemoved {
			RemoveRuntimeState(rootDir)
			rtRemoved = true
		}
	}
	updateStage("starting")
	defer removeRuntime()

	// 5. Fast-exit check for already completed day + Startup Jitter
	todayStatus, matchedToday := readDailyStatus(rootDir, time.Now().Format("2006-01-02"))
	alreadyAllDone := matchedToday && todayStatus.AllDone
	jitterSec := computeStartupJitterSeconds(cfg, *skipJitter, isManual, isEmergency, alreadyAllDone, nil)
	if alreadyAllDone && !isManual && !isEmergency && !*skipJitter && cfg.StartupJitterEnabled {
		logf("[Stealth] Daily tasks already all_done=true -> skipping startup jitter.")
	} else if jitterSec > 0 {
		updateStage("jitter")
		logf("[Stealth] Startup jitter: waiting %ds...", jitterSec)
		time.Sleep(time.Duration(jitterSec) * time.Second)
	} else if isEmergency {
		logf("[Emergency] Bypassing Circadian Guard, Startup jitter (0s), and Auto-Sleep.")
	} else if isManual {
		logf("[Manual] Bypassing Circadian Guard, Startup jitter, and Auto-Sleep.")
	}

	// 6. Pre-run Orphan Guard (only cleans bot's own profile Edge processes)
	updateStage("orphan_guard")
	profileDir := filepath.Join(rootDir, "profiles", cleanAccount)
	CleanupOrphanBotEdges(profileDir, logf)

	// 7. Network Guard
	if !checkNetwork("www.bing.com:443", 5*time.Second) {
		logf("[Network Guard] Cannot reach www.bing.com:443 within 5s. Exiting with code 1.")
		return 1
	}

	pythonExe := resolvePythonExe(rootDir)
	nodeExe, nodeErr := resolveNodeExe()
	if nodeErr != nil {
		logf("[Config] Cannot locate 'node' executable in PATH: %v (exit 1)", nodeErr)
		return 1
	}

	// 8. Keep Windows awake strictly while Stage 1-3 execute.
	awakeActive := false
	clearAwake := func() {
		if awakeActive {
			_ = ClearSystemAwake()
			awakeActive = false
		}
	}
	if err := SetSystemAwake(); err != nil {
		logf("[Power] Warning: SetSystemAwake failed: %v", err)
	} else {
		awakeActive = true
	}
	defer clearAwake()

	ctx := context.Background()

	// Stage 1: Tier 2 Python API & Planner (120s hard timeout in Job Object)
	updateStage("stage1_planner")
	planArgs := []string{
		filepath.Join(rootDir, "core", "main.py"),
		"--phase", "api-and-plan",
		"--account", cleanAccount,
	}
	if *noExitOnCooldown || isEmergency {
		planArgs = append(planArgs, "--no-exit-on-cooldown")
	}

	logf("[Stage 1/3] Running Python API & Planner (timeout=120s)...")
	code, err := RunInJob(ctx, pythonExe, planArgs, rootDir, 120*time.Second, outWriter)
	if err != nil || code != 0 {
		logf("[Stage 1/3] Failed (code=%d, err=%v). Exiting.", code, err)
		if code == 30 {
			return 30
		}
		return 1
	}

	planPath := filepath.Join(rootDir, "data", "batch_plan.json")
	planBytes, err := os.ReadFile(planPath)
	if err != nil {
		logf("[Stage 1/3] Failed to read %s: %v (exit 1)", planPath, err)
		return 1
	}
	var plan batchPlanSummary
	if err := json.Unmarshal(planBytes, &plan); err != nil {
		logf("[Stage 1/3] Invalid batch_plan.json: %v (exit 1)", err)
		return 1
	}

	if !plan.HasBrowserTasks {
		logf("[Pipeline] has_browser_tasks=false -> all daily tasks & searches done. Skipping TS worker (exit 0).")
		if !*dryRun {
			RunDailyCleanup(rootDir, cleanAccount, time.Now(), logf)
		}
		clearAwake()
		removeRuntime()
		releaseMutex()
		HandlePostRunPowerWithConfig(cfg, 0, powerOpts, powerDeps, logf)
		return 0
	}
	if *dryRun {
		logf("[Dry-Run] Stopping after batch_plan.json generation (pc=%d, mobile=%d, activities=%v, vs=%v, edge=%v, rewards_app=%v). Exit 0.",
			len(plan.PCQueries), len(plan.MobileQueries), plan.RunActivities, plan.RunVisualSearch, plan.RunEdgeBrowsing, plan.RunRewardsApp)
		return 0
	}

	// Stage 2: Tier 3 TypeScript Browser Worker (1200s normal, 1800s emergency)
	currentStage2Timeout := computeStage2Timeout(isEmergency)
	updateStage("stage2_worker")
	workerScript := filepath.Join(rootDir, "browser-worker", "dist", "index.js")
	logf("[Stage 2/3] Running TypeScript Browser Worker in Windows Job Object (timeout=%ds, emergency=%v)...",
		int(currentStage2Timeout/time.Second), isEmergency)
	workerCode, workerErr := RunInJob(ctx, nodeExe, []string{workerScript}, rootDir, currentStage2Timeout, outWriter)
	workerTimedOut := workerCode == 30 || errIsTimeout(workerErr)
	if workerTimedOut {
		logf("[Stage 2/3] WATCHDOG: Worker exceeded %ds -> TerminateJobObject killed entire process tree (code 30).",
			int(currentStage2Timeout/time.Second))
		writeTimeoutWorkerResult(rootDir, cleanAccount, plan, currentStage2Timeout)
	} else if workerErr != nil || workerCode != 0 {
		logf("[Stage 2/3] Worker exited with code=%d, err=%v", workerCode, workerErr)
	}

	// Stage 3: Tier 2 Python Ingester (30s hard timeout in Job Object)
	updateStage("stage3_ingester")
	ingestArgs := []string{
		filepath.Join(rootDir, "core", "main.py"),
		"--phase", "ingest-result",
		"--account", cleanAccount,
	}
	if *noExitOnCooldown || isEmergency {
		ingestArgs = append(ingestArgs, "--no-exit-on-cooldown")
	}

	logf("[Stage 3/3] Running Python Result Ingester (timeout=30s)...")
	ingestCode, ingestErr := RunInJob(ctx, pythonExe, ingestArgs, rootDir, 30*time.Second, outWriter)
	if ingestErr != nil {
		logf("[Stage 3/3] Ingester error: %v", ingestErr)
	}

	updateStage("cleanup")
	if !*dryRun {
		RunDailyCleanup(rootDir, cleanAccount, time.Now(), logf)
	}

	if workerTimedOut {
		logf("=== Supervisor finished with exit code 30 (worker timeout) ===")
		return 30
	}
	logf("=== Supervisor finished with exit code %d ===", ingestCode)
	clearAwake()
	removeRuntime()
	releaseMutex()
	if ingestCode == 0 || ingestCode == 20 {
		HandlePostRunPowerWithConfig(cfg, ingestCode, powerOpts, powerDeps, logf)
	}
	return ingestCode
}

func errIsTimeout(err error) bool {
	return err != nil && err == ErrJobTimeout
}
