package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsWithinCircadianWindow(t *testing.T) {
	loc := time.Local
	cases := []struct {
		hour int
		min  int
		want bool
	}{
		{0, 15, false},
		{6, 59, false},
		{7, 0, true},
		{12, 30, true},
		{22, 30, true},
		{22, 31, false},
		{23, 55, false},
	}

	for _, tc := range cases {
		tm := time.Date(2026, 11, 27, tc.hour, tc.min, 0, 0, loc)
		got := IsWithinCircadianWindow(tm)
		if got != tc.want {
			t.Errorf("IsWithinCircadianWindow(%02d:%02d) = %v, want %v", tc.hour, tc.min, got, tc.want)
		}
	}
}

func TestAcquireAccountMutex(t *testing.T) {
	testAccount := "unit_test_mutex_acc"

	m1, ok1, err1 := AcquireAccountMutex(testAccount)
	if err1 != nil {
		t.Fatalf("first AcquireAccountMutex returned error: %v", err1)
	}
	if !ok1 || m1 == nil {
		t.Fatalf("expected first mutex acquire to succeed")
	}

	// Second acquire while first is held must fail cleanly (equivalent to exit 11)
	m2, ok2, err2 := AcquireAccountMutex(testAccount)
	if err2 != nil {
		t.Fatalf("second AcquireAccountMutex returned unexpected error: %v", err2)
	}
	if ok2 || m2 != nil {
		if m2 != nil {
			m2.Release()
		}
		m1.Release()
		t.Fatalf("expected second acquire to fail while mutex is held")
	}

	// After Release(), acquiring again must succeed
	m1.Release()
	m3, ok3, err3 := AcquireAccountMutex(testAccount)
	if err3 != nil || !ok3 || m3 == nil {
		t.Fatalf("expected re-acquire after Release() to succeed, got ok=%v err=%v", ok3, err3)
	}
	m3.Release()
}

func TestShouldAttemptAutoSleep(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		noSleep  bool
		dryRun   bool
		want     bool
	}{
		{"exit0_enabled", 0, false, false, true},
		{"exit0_no_sleep", 0, true, false, false},
		{"exit0_dry_run", 0, false, true, false},
		{"exit1_error", 1, false, false, false},
		{"exit10_circadian", 10, false, false, false},
		{"exit11_mutex", 11, false, false, false},
		{"exit20_cooldown", 20, false, false, false},
		{"exit30_timeout", 30, false, false, false},
	}
	for _, tc := range cases {
		got := ShouldAttemptAutoSleep(tc.exitCode, tc.noSleep, tc.dryRun)
		if got != tc.want {
			t.Errorf("%s: ShouldAttemptAutoSleep(%d, %v, %v) = %v, want %v",
				tc.name, tc.exitCode, tc.noSleep, tc.dryRun, got, tc.want)
		}
	}
}

func TestRunAutoSleep_SkipsWhenTargetAppRunning(t *testing.T) {
	waited := false
	suspended := false
	var logs []string
	logf := func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return "Antigravity.exe"
		},
		GetIdle: func() (time.Duration, error) {
			return 30 * time.Second, nil
		},
		SleepWait: func(time.Duration) {
			waited = true
		},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, logf)
	if slept {
		t.Fatalf("expected slept=false when target app is running")
	}
	if reason != "Antigravity.exe" {
		t.Fatalf("expected reason Antigravity.exe, got %q", reason)
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "[Auto-Sleep] Skipping sleep because target app is running: Antigravity.exe") {
		t.Fatalf("expected exact skip log, got %v", logs)
	}
	if waited {
		t.Fatalf("SleepWait must not be called when target app is running")
	}
	if suspended {
		t.Fatalf("Suspend must not be called when target app is running")
	}
}

func TestRunAutoSleep_AbortsOnInputDuringWait(t *testing.T) {
	waited := false
	suspended := false
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return ""
		},
		GetIdle: func() (time.Duration, error) {
			return 2500 * time.Millisecond, nil
		},
		SleepWait: func(d time.Duration) {
			if d != 10*time.Second {
				t.Errorf("expected 10s wait, got %v", d)
			}
			waited = true
		},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if slept || reason != "user-input-detected" {
		t.Fatalf("expected abort due to user input, got slept=%v reason=%q", slept, reason)
	}
	if !waited {
		t.Fatalf("expected SleepWait to be called")
	}
	if suspended {
		t.Fatalf("Suspend must not be called when mouse/keyboard input occurred during wait")
	}
}

func TestRunAutoSleep_AbortsWhenTargetAppStartsDuringWait(t *testing.T) {
	calls := 0
	suspended := false
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			calls++
			if calls == 1 {
				return ""
			}
			return "Code.exe"
		},
		GetIdle: func() (time.Duration, error) {
			return 12 * time.Second, nil
		},
		SleepWait: func(time.Duration) {},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if slept || reason != "Code.exe" {
		t.Fatalf("expected abort due to post-wait Code.exe, got slept=%v reason=%q", slept, reason)
	}
	if suspended {
		t.Fatalf("Suspend must not be called when second process check finds Code.exe")
	}
}

func TestRunAutoSleep_SuspendsWhenIdleAndNoTargetApp(t *testing.T) {
	var waitedDur time.Duration
	suspendCalls := 0
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return ""
		},
		GetIdle: func() (time.Duration, error) {
			return 10*time.Second + 150*time.Millisecond, nil
		},
		SleepWait: func(d time.Duration) {
			waitedDur = d
		},
		Suspend: func() error {
			suspendCalls++
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if !slept || reason != "slept" {
		t.Fatalf("expected slept=true reason=slept, got slept=%v reason=%q", slept, reason)
	}
	if waitedDur != 10*time.Second {
		t.Fatalf("expected 10s wait, got %v", waitedDur)
	}
	if suspendCalls != 1 {
		t.Fatalf("expected 1 Suspend call, got %d", suspendCalls)
	}

	// Verify Suspend error is handled cleanly
	deps.Suspend = func() error { return errors.New("access denied") }
	slept2, reason2 := RunAutoSleep(deps, nil)
	if slept2 || reason2 != "suspend-error" {
		t.Fatalf("expected suspend-error, got slept=%v reason=%q", slept2, reason2)
	}
}

func TestIsTargetDevProcess(t *testing.T) {
	cases := []struct {
		exe  string
		want bool
	}{
		{"Antigravity.exe", true},
		{"antigravity.exe", true},
		{"antigravity-ide.exe", true},
		{"Code.exe", true},
		{"code.exe", true},
		{"Code - Insiders.exe", true},
		{"code - insiders.exe", true},
		{"Gemini.exe", false},
		{"msedge.exe", false},
		{"WindowsTerminal.exe", false},
		{"explorer.exe", false},
		{"", false},
		{"   ", false},
	}
	for _, tc := range cases {
		if got := isTargetDevProcess(tc.exe); got != tc.want {
			t.Errorf("isTargetDevProcess(%q) = %v, want %v", tc.exe, got, tc.want)
		}
	}
}

type failingWriter struct {
	err error
}

func (f failingWriter) Write([]byte) (int, error) {
	return 0, f.err
}

type recordingWriter struct {
	name  string
	buf   bytes.Buffer
	order *[]string
}

func (r *recordingWriter) Write(p []byte) (int, error) {
	if r.order != nil {
		*r.order = append(*r.order, r.name)
	}
	return r.buf.Write(p)
}

func TestSafeMultiWriter_WritesLogFileEvenWhenStdoutFails(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "supervisor_test.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("failed to open temp log file: %v", err)
	}
	defer logFile.Close()

	w := newSafeMultiWriter(logFile, failingWriter{err: errors.New("The handle is invalid")})
	payload := "[2026-12-02 08:45:00] [SUPERVISOR] hello windowsgui\n"
	n, err := w.Write([]byte(payload))
	if err != nil {
		t.Fatalf("expected nil error when stdout fails, got: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("expected %d bytes written, got %d", len(payload), n)
	}

	got, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("failed to read temp log file: %v", readErr)
	}
	if string(got) != payload {
		t.Fatalf("log file content = %q, want %q", string(got), payload)
	}
}

func TestSafeMultiWriter_WritesLogFileFirstThenStdout(t *testing.T) {
	var order []string
	logW := &recordingWriter{name: "logFile", order: &order}
	stdoutW := &recordingWriter{name: "stdout", order: &order}

	w := newSafeMultiWriter(logW, stdoutW)
	payload := "python and node output\n"
	n, err := w.Write([]byte(payload))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("expected %d bytes written, got %d", len(payload), n)
	}
	if len(order) != 2 || order[0] != "logFile" || order[1] != "stdout" {
		t.Fatalf("expected write order [logFile stdout], got %v", order)
	}
	if logW.buf.String() != payload || stdoutW.buf.String() != payload {
		t.Fatalf("unexpected buffer contents: log=%q stdout=%q", logW.buf.String(), stdoutW.buf.String())
	}
}

func TestSafeMultiWriter_PropagatesLogFileErrorAndHandlesNilLogFile(t *testing.T) {
	logErr := errors.New("disk full")
	wErr := newSafeMultiWriter(failingWriter{err: logErr}, &bytes.Buffer{})
	if _, err := wErr.Write([]byte("abc")); !errors.Is(err, logErr) {
		t.Fatalf("expected logFile error %v, got %v", logErr, err)
	}

	wNil := newSafeMultiWriter(nil, failingWriter{err: errors.New("invalid handle")})
	n, err := wNil.Write([]byte("abc"))
	if err != nil || n != 3 {
		t.Fatalf("expected (3, nil) when logFile is nil and stdout fails, got (%d, %v)", n, err)
	}
}

func TestSafeMultiWriterIgnoresBrokenStdout(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "supervisor_hidden.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("failed to open temp log file: %v", err)
	}
	defer logFile.Close()

	brokenStdout := failingWriter{err: errors.New("The handle is invalid.")}
	w := newSafeMultiWriter(logFile, brokenStdout)

	lines := []string{
		"[2026-12-02 12:00:00] [SUPERVISOR] Starting hidden windowsgui run\n",
		"[2026-12-02 12:00:01] [Stage 1/3] Planner complete\n",
	}
	for _, line := range lines {
		n, writeErr := w.Write([]byte(line))
		if writeErr != nil {
			t.Fatalf("Write returned unexpected error with broken stdout: %v", writeErr)
		}
		if n != len(line) {
			t.Fatalf("Write wrote %d bytes, want %d", n, len(line))
		}
	}

	got, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("failed to read log file: %v", readErr)
	}
	want := strings.Join(lines, "")
	if string(got) != want {
		t.Fatalf("log content mismatch: got %q, want %q", string(got), want)
	}
}

func writeTestDailyStatus(t *testing.T, rootDir string, dateKey string, allDone bool) {
	t.Helper()
	dataDir := filepath.Join(rootDir, "data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatalf("failed to create data dir: %v", err)
	}
	payload := fmt.Sprintf(`{"date_key": %q, "all_done": %v, "updated_at": "2026-12-03T20:00:00"}`, dateKey, allDone)
	if err := os.WriteFile(filepath.Join(dataDir, "daily_status.json"), []byte(payload), 0644); err != nil {
		t.Fatalf("failed to write daily_status.json: %v", err)
	}
}

func TestHandlePostRunPower_AllDone_HibernatesWhenIdle(t *testing.T) {
	rootDir := t.TempDir()
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	writeTestDailyStatus(t, rootDir, "2026-12-03", true)

	origHibernate := hibernateSystemFn
	defer func() { hibernateSystemFn = origHibernate }()

	hibernateCalls := 0
	hibernateSystemFn = func() error {
		hibernateCalls++
		return nil
	}

	var waitedDur time.Duration
	suspendCalls := 0
	var logs []string
	logf := func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	deps := AutoSleepDeps{
		FindBlockedProc: func() string { return "" },
		GetIdle:         func() (time.Duration, error) { return 31 * time.Second, nil },
		SleepWait:       func(d time.Duration) { waitedDur = d },
		Suspend: func() error {
			suspendCalls++
			return nil
		},
		IdleWindow:      10 * time.Second,
		HibernateWindow: 30 * time.Second,
		CircadianWindow: 15 * time.Second,
	}

	ok, reason := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, logf)
	if !ok || reason != "hibernated" {
		t.Fatalf("expected (true, hibernated), got (%v, %q)", ok, reason)
	}
	if waitedDur != 30*time.Second {
		t.Fatalf("expected 30s idle wait for hibernate, got %v", waitedDur)
	}
	if hibernateCalls != 1 {
		t.Fatalf("expected 1 hibernateSystemFn call, got %d", hibernateCalls)
	}
	if suspendCalls != 0 {
		t.Fatalf("expected 0 Suspend calls when all_done=true, got %d", suspendCalls)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "[Auto-Hibernate] All daily tasks 100% complete & system idle -> Putting machine into Hibernate (S4)...") {
		t.Fatalf("expected Auto-Hibernate log message, got:\n%s", joined)
	}

	// Verify hibernate error is handled cleanly
	hibernateSystemFn = func() error { return errors.New("privilege not held") }
	okErr, reasonErr := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, logf)
	if okErr || reasonErr != "hibernate-error" {
		t.Fatalf("expected (false, hibernate-error), got (%v, %q)", okErr, reasonErr)
	}
}

func TestHandlePostRunPower_AllDone_AbortsOnDevProcessOrInput(t *testing.T) {
	rootDir := t.TempDir()
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	writeTestDailyStatus(t, rootDir, "2026-12-03", true)

	t.Run("skips when Antigravity is running", func(t *testing.T) {
		hibernateCalls := 0
		waited := false
		var logs []string
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "Antigravity.exe" },
			GetIdle:         func() (time.Duration, error) { return 45 * time.Second, nil },
			SleepWait:       func(time.Duration) { waited = true },
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			HibernateWindow: 30 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, func(f string, a ...any) {
			logs = append(logs, fmt.Sprintf(f, a...))
		})
		if ok || reason != "Antigravity.exe" {
			t.Fatalf("expected (false, Antigravity.exe), got (%v, %q)", ok, reason)
		}
		if waited || hibernateCalls != 0 {
			t.Fatalf("expected no wait and no hibernate call, waited=%v calls=%d", waited, hibernateCalls)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], "Skipping hibernate because target app is running: Antigravity.exe") {
			t.Fatalf("expected skip reason log, got %v", logs)
		}
	})

	t.Run("aborts when VS Code starts during wait", func(t *testing.T) {
		calls := 0
		hibernateCalls := 0
		var logs []string
		deps := AutoSleepDeps{
			FindBlockedProc: func() string {
				calls++
				if calls == 1 {
					return ""
				}
				return "Code.exe"
			},
			GetIdle:   func() (time.Duration, error) { return 35 * time.Second, nil },
			SleepWait: func(time.Duration) {},
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			HibernateWindow: 30 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, func(f string, a ...any) {
			logs = append(logs, fmt.Sprintf(f, a...))
		})
		if ok || reason != "Code.exe" || hibernateCalls != 0 {
			t.Fatalf("expected abort on Code.exe, got ok=%v reason=%q calls=%d", ok, reason, hibernateCalls)
		}
		joined := strings.Join(logs, "\n")
		if !strings.Contains(joined, "Aborting hibernate: target app started during wait: Code.exe") {
			t.Fatalf("expected abort log for Code.exe, got:\n%s", joined)
		}
	})

	t.Run("aborts on mouse or keyboard input during 30s wait", func(t *testing.T) {
		hibernateCalls := 0
		var logs []string
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "" },
			GetIdle:         func() (time.Duration, error) { return 5 * time.Second, nil },
			SleepWait:       func(time.Duration) {},
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			HibernateWindow: 30 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, func(f string, a ...any) {
			logs = append(logs, fmt.Sprintf(f, a...))
		})
		if ok || reason != "user-input-detected" || hibernateCalls != 0 {
			t.Fatalf("expected abort on user input, got ok=%v reason=%q calls=%d", ok, reason, hibernateCalls)
		}
		joined := strings.Join(logs, "\n")
		if !strings.Contains(joined, "Aborting hibernate: user mouse/keyboard input detected during wait") {
			t.Fatalf("expected user-input abort log, got:\n%s", joined)
		}
	})

	t.Run("falls back to Sleep S3 when --no-hibernate is set", func(t *testing.T) {
		suspendCalls := 0
		hibernateCalls := 0
		var waitedDur time.Duration
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "" },
			GetIdle:         func() (time.Duration, error) { return 12 * time.Second, nil },
			SleepWait:       func(d time.Duration) { waitedDur = d },
			Suspend: func() error {
				suspendCalls++
				return nil
			},
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			IdleWindow:      10 * time.Second,
			HibernateWindow: 30 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 0, false, true, false, now, deps, nil)
		if !ok || reason != "slept" || waitedDur != 10*time.Second || suspendCalls != 1 || hibernateCalls != 0 {
			t.Fatalf("expected Sleep S3 fallback, got ok=%v reason=%q wait=%v suspend=%d hibernate=%d",
				ok, reason, waitedDur, suspendCalls, hibernateCalls)
		}
	})
}

func TestHandlePostRunPower_NotAllDone_CallsSuspendSystem(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.Local)

	cases := []struct {
		name      string
		setupFunc func(t *testing.T, dir string)
	}{
		{
			name: "all_done false for today",
			setupFunc: func(t *testing.T, dir string) {
				writeTestDailyStatus(t, dir, "2026-12-03", false)
			},
		},
		{
			name: "stale date_key from yesterday even with all_done true",
			setupFunc: func(t *testing.T, dir string) {
				writeTestDailyStatus(t, dir, "2026-12-02", true)
			},
		},
		{
			name:      "missing daily_status.json",
			setupFunc: func(t *testing.T, dir string) {},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := t.TempDir()
			tc.setupFunc(t, rootDir)

			suspendCalls := 0
			hibernateCalls := 0
			var waitedDur time.Duration
			deps := AutoSleepDeps{
				FindBlockedProc: func() string { return "" },
				GetIdle:         func() (time.Duration, error) { return 15 * time.Second, nil },
				SleepWait:       func(d time.Duration) { waitedDur = d },
				Suspend: func() error {
					suspendCalls++
					return nil
				},
				Hibernate: func() error {
					hibernateCalls++
					return nil
				},
				IdleWindow:      10 * time.Second,
				HibernateWindow: 30 * time.Second,
			}

			ok, reason := HandlePostRunPower(rootDir, 0, false, false, false, now, deps, nil)
			if !ok || reason != "slept" {
				t.Fatalf("expected (true, slept), got (%v, %q)", ok, reason)
			}
			if waitedDur != 10*time.Second {
				t.Fatalf("expected 10s wait for Sleep S3, got %v", waitedDur)
			}
			if suspendCalls != 1 || hibernateCalls != 0 {
				t.Fatalf("expected Suspend=1 and Hibernate=0, got Suspend=%d Hibernate=%d", suspendCalls, hibernateCalls)
			}
		})
	}
}

func TestHandlePostRunPower_CircadianExit10_HibernatesWhenIdle(t *testing.T) {
	rootDir := t.TempDir()
	now := time.Date(2026, 12, 3, 23, 15, 0, 0, time.Local)

	t.Run("hibernates after 15s idle on exit code 10", func(t *testing.T) {
		origHibernate := hibernateSystemFn
		defer func() { hibernateSystemFn = origHibernate }()

		hibernateCalls := 0
		hibernateSystemFn = func() error {
			hibernateCalls++
			return nil
		}

		suspendCalls := 0
		var waitedDur time.Duration
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "" },
			GetIdle:         func() (time.Duration, error) { return 16 * time.Second, nil },
			SleepWait:       func(d time.Duration) { waitedDur = d },
			Suspend: func() error {
				suspendCalls++
				return nil
			},
			CircadianWindow: 15 * time.Second,
		}

		ok, reason := HandlePostRunPower(rootDir, 10, false, false, false, now, deps, nil)
		if !ok || reason != "hibernated" {
			t.Fatalf("expected (true, hibernated), got (%v, %q)", ok, reason)
		}
		if waitedDur != 15*time.Second {
			t.Fatalf("expected 15s idle wait on exit code 10, got %v", waitedDur)
		}
		if hibernateCalls != 1 || suspendCalls != 0 {
			t.Fatalf("expected Hibernate=1 Suspend=0, got Hibernate=%d Suspend=%d", hibernateCalls, suspendCalls)
		}
	})

	t.Run("aborts circadian hibernate on user input or dev app", func(t *testing.T) {
		hibernateCalls := 0
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "" },
			GetIdle:         func() (time.Duration, error) { return 4 * time.Second, nil },
			SleepWait:       func(time.Duration) {},
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			CircadianWindow: 15 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 10, false, false, false, now, deps, nil)
		if ok || reason != "user-input-detected" || hibernateCalls != 0 {
			t.Fatalf("expected abort on user input, got ok=%v reason=%q calls=%d", ok, reason, hibernateCalls)
		}

		deps.FindBlockedProc = func() string { return "Antigravity.exe" }
		ok2, reason2 := HandlePostRunPower(rootDir, 10, false, false, false, now, deps, nil)
		if ok2 || reason2 != "Antigravity.exe" || hibernateCalls != 0 {
			t.Fatalf("expected abort on Antigravity.exe, got ok=%v reason=%q calls=%d", ok2, reason2, hibernateCalls)
		}
	})

	t.Run("skips circadian hibernate when --no-hibernate is set", func(t *testing.T) {
		hibernateCalls := 0
		deps := AutoSleepDeps{
			FindBlockedProc: func() string { return "" },
			GetIdle:         func() (time.Duration, error) { return 30 * time.Second, nil },
			SleepWait:       func(time.Duration) {},
			Hibernate: func() error {
				hibernateCalls++
				return nil
			},
			CircadianWindow: 15 * time.Second,
		}
		ok, reason := HandlePostRunPower(rootDir, 10, false, true, false, now, deps, nil)
		if ok || reason != "hibernate-disabled" || hibernateCalls != 0 {
			t.Fatalf("expected hibernate-disabled, got ok=%v reason=%q calls=%d", ok, reason, hibernateCalls)
		}
	})
}

func TestStage2TimeoutConstantAndFallbackResult(t *testing.T) {
	if stage2Timeout != 620*time.Second {
		t.Fatalf("stage2Timeout = %v, want 620s", stage2Timeout)
	}

	rootDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootDir, "data"), 0755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	writeTimeoutWorkerResult(rootDir, "test_acc", batchPlanSummary{
		KnownPoints:   1234,
		KnownBingStar: 56,
	})
	raw, err := os.ReadFile(filepath.Join(rootDir, "data", "worker_result.json"))
	if err != nil {
		t.Fatalf("read worker_result.json: %v", err)
	}
	body := string(raw)
	for _, want := range []string{
		`"rewards_app_ran": false`,
		`"rewards_app_done": false`,
		`"attempted_app_offers_added": []`,
		`"rewards_app_points": 0`,
		"Worker exceeded 620s timeout and was terminated by Go Job Object",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("worker_result.json missing %q\nbody:\n%s", want, body)
		}
	}
}

func TestRunDailyCleanup_DeletesOnlyAllowlistedCachesAndPreservesAuthFiles(t *testing.T) {
	rootDir := t.TempDir()
	account := "main_acc"
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.Local)

	allowlisted := []string{
		"Default/Cache",
		"Default/Code Cache",
		"Default/GPUCache",
		"Default/Service Worker/CacheStorage",
		"Default/Service Worker/ScriptCache",
		"GrShaderCache",
		"GraphiteDawnCache",
		"ShaderCache",
		"Crashpad",
		"BrowserMetrics",
		"OptGuideOnDeviceModel",
	}
	preservedFiles := []string{
		"Default/Cookies",
		"Default/Network/Cookies",
		"Default/Local Storage/leveldb/000003.log",
		"Default/IndexedDB/db/000001.ldb",
		"Default/Preferences",
		"Local State",
	}

	for _, kind := range []string{"desktop", "mobile"} {
		base := filepath.Join(rootDir, "profiles", account, kind)
		for _, rel := range allowlisted {
			p := filepath.Join(base, filepath.FromSlash(rel))
			if err := os.MkdirAll(p, 0755); err != nil {
				t.Fatalf("mkdir %s: %v", p, err)
			}
			if err := os.WriteFile(filepath.Join(p, "dummy.bin"), []byte("cache"), 0644); err != nil {
				t.Fatalf("write dummy cache file: %v", err)
			}
		}
		for _, rel := range preservedFiles {
			p := filepath.Join(base, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatalf("mkdir parent %s: %v", p, err)
			}
			if err := os.WriteFile(p, []byte("keep-auth-"+kind), 0644); err != nil {
				t.Fatalf("write preserved file %s: %v", p, err)
			}
		}
	}

	var logs []string
	summary := RunDailyCleanup(rootDir, account, now, func(f string, a ...any) {
		logs = append(logs, fmt.Sprintf(f, a...))
	})

	if summary.Skipped {
		t.Fatalf("expected Skipped=false on first run")
	}
	if summary.RemovedDirs != 22 {
		t.Fatalf("RemovedDirs = %d, want 22 (11 in desktop + 11 in mobile)", summary.RemovedDirs)
	}

	for _, kind := range []string{"desktop", "mobile"} {
		base := filepath.Join(rootDir, "profiles", account, kind)
		for _, rel := range allowlisted {
			p := filepath.Join(base, filepath.FromSlash(rel))
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected allowlisted cache dir %s to be removed, stat err=%v", p, err)
			}
		}
		for _, rel := range preservedFiles {
			p := filepath.Join(base, filepath.FromSlash(rel))
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("expected preserved auth file %s to remain intact: %v", p, err)
			}
			if string(data) != "keep-auth-"+kind {
				t.Fatalf("preserved file %s content mutated: %q", p, string(data))
			}
		}
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "removed_dirs=22") {
		t.Fatalf("expected summary log with removed_dirs=22, got %v", logs)
	}
}

func TestRunDailyCleanup_RunsAtMostOncePerDay(t *testing.T) {
	rootDir := t.TempDir()
	account := "acc1"
	day1 := time.Date(2026, 12, 9, 9, 0, 0, 0, time.Local)

	cacheDir := filepath.Join(rootDir, "profiles", account, "desktop", "Default", "Cache")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	first := RunDailyCleanup(rootDir, account, day1, nil)
	if first.Skipped || first.RemovedDirs != 1 {
		t.Fatalf("first run = %+v, want Skipped=false RemovedDirs=1", first)
	}

	marker, err := os.ReadFile(filepath.Join(rootDir, "data", "last_cleanup_date.txt"))
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if strings.TrimSpace(string(marker)) != "2026-12-09" {
		t.Fatalf("marker = %q, want 2026-12-09", strings.TrimSpace(string(marker)))
	}

	// Recreate cache dir; second run on the same calendar day must skip without deleting it.
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatalf("recreate cache dir: %v", err)
	}
	second := RunDailyCleanup(rootDir, account, day1.Add(4*time.Hour), nil)
	if !second.Skipped || second.RemovedDirs != 0 {
		t.Fatalf("second same-day run = %+v, want Skipped=true RemovedDirs=0", second)
	}
	if _, err := os.Stat(cacheDir); err != nil {
		t.Fatalf("expected cacheDir not to be removed when cleanup skipped same day: %v", err)
	}

	// Next day should run again.
	nextDay := day1.AddDate(0, 0, 1)
	third := RunDailyCleanup(rootDir, account, nextDay, nil)
	if third.Skipped || third.RemovedDirs != 1 {
		t.Fatalf("next-day run = %+v, want Skipped=false RemovedDirs=1", third)
	}
}

func TestRunDailyCleanup_PrunesOldSupervisorLogsOnly(t *testing.T) {
	rootDir := t.TempDir()
	logsDir := filepath.Join(rootDir, "logs")
	if err := os.MkdirAll(logsDir, 0755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	now := time.Date(2026, 12, 15, 14, 0, 0, 0, time.Local)

	shouldDelete := []string{
		"supervisor_2026-11-30.log", // 15 days old (strictly > 14)
		"supervisor_2026-11-01.log", // 44 days old
		"supervisor_legacy.log",     // ModTime fallback > 14 days
	}
	shouldKeep := []string{
		"supervisor_2026-12-15.log", // today
		"supervisor_2026-12-01.log", // exactly 14 days old (not strictly > 14)
		"supervisor_2026-12-14.log", // yesterday
		"supervisor_recent.log",     // ModTime fallback <= 14 days
		"worker_2026-11-01.log",     // non-supervisor log
		"supervisor_2026-11-01.txt", // non-.log file
	}

	for _, name := range append(append([]string{}, shouldDelete...), shouldKeep...) {
		p := filepath.Join(logsDir, name)
		if err := os.WriteFile(p, []byte("log"), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	// Set explicit ModTime for fallback-named logs
	oldMod := now.Add(-15 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(logsDir, "supervisor_legacy.log"), oldMod, oldMod); err != nil {
		t.Fatalf("chtimes old: %v", err)
	}
	recentMod := now.Add(-3 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(logsDir, "supervisor_recent.log"), recentMod, recentMod); err != nil {
		t.Fatalf("chtimes recent: %v", err)
	}

	summary := RunDailyCleanup(rootDir, "acc1", now, nil)
	if summary.RemovedLogs != len(shouldDelete) {
		t.Fatalf("RemovedLogs = %d, want %d", summary.RemovedLogs, len(shouldDelete))
	}

	for _, name := range shouldDelete {
		if _, err := os.Stat(filepath.Join(logsDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected old log %s to be deleted", name)
		}
	}
	for _, name := range shouldKeep {
		if _, err := os.Stat(filepath.Join(logsDir, name)); err != nil {
			t.Fatalf("expected log %s to be kept: %v", name, err)
		}
	}
}

func TestRunDailyCleanup_PreservesVsImagesAndPrunesOldTempFiles(t *testing.T) {
	rootDir := t.TempDir()
	vsDir := filepath.Join(rootDir, "data", "vs_images")
	if err := os.MkdirAll(vsDir, 0755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 4, 2, 9, 0, 0, 0, time.Local)
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-2 * 24 * time.Hour)

	unusedImg := filepath.Join(vsDir, "bing_vs_0_12345678.jpg")
	stuckTmp := filepath.Join(vsDir, "stuck_download.tmp")
	freshTmp := filepath.Join(vsDir, "fresh_download.tmp")

	for _, p := range []string{unusedImg, stuckTmp, freshTmp} {
		if err := os.WriteFile(p, []byte("data"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(unusedImg, oldTime, oldTime)
	_ = os.Chtimes(stuckTmp, oldTime, oldTime)
	_ = os.Chtimes(freshTmp, recentTime, recentTime)

	RunDailyCleanup(rootDir, "acc1", now, nil)

	if _, err := os.Stat(unusedImg); err != nil {
		t.Fatalf("expected unused image in data/vs_images to be preserved: %v", err)
	}
	if _, err := os.Stat(stuckTmp); !os.IsNotExist(err) {
		t.Fatalf("expected old .tmp file in data/vs_images to be pruned")
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected recent .tmp file in data/vs_images to be kept: %v", err)
	}
}
