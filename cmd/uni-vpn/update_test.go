package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/daemon"
	"github.com/DavidVinu/uni-vpn/internal/updater"
)

const commitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestVersionLineCarriesTheCommit(t *testing.T) {
	old := daemon.Commit
	defer func() { daemon.Commit = old }()
	daemon.Commit = ""
	if versionLine() != "uni-vpn "+daemon.Version {
		t.Fatal(versionLine())
	}
	daemon.Commit = commitB
	if versionLine() != "uni-vpn "+daemon.Version+" "+commitB {
		t.Fatal(versionLine())
	}
}

// The cases of RestartTests in tests/test_updater.py.

func TestWindowsSupervisesTheNewProgram(t *testing.T) {
	codes := []int{updater.RestartExit, updater.RestartExit, 0}
	var envs [][]string
	rc := supervise(func(string) string { return "" }, []string{"PATH=/bin"}, func() bool { return false }, func(env []string) int {
		envs = append(envs, env)
		code := codes[0]
		codes = codes[1:]
		return code
	})
	if rc != 0 || len(envs) != 3 || !slices.Equal(envs[0], []string{"PATH=/bin", "UNI_VPN_SUPERVISED=1"}) {
		t.Fatal(rc, envs)
	}
}

func TestWindowsChildHandsBackToItsSupervisor(t *testing.T) {
	rc := supervise(func(key string) string {
		if key == "UNI_VPN_SUPERVISED" {
			return "1"
		}
		return ""
	}, nil, func() bool { return true }, func([]string) int { t.Fatal("nested"); return 0 })
	if rc != updater.RestartExit {
		t.Fatal(rc)
	}
}

// A new version on trial that fails is started again until it goes back (exit 75 for the
// restart) and the previous one runs; a failure outside a trial ends the supervisor as before.
func TestWindowsSupervisorStartsAVersionOnTrialAgain(t *testing.T) {
	onTrial := true
	runs := 0
	rc := supervise(func(string) string { return "" }, nil, func() bool { return onTrial }, func([]string) int {
		runs++
		switch {
		case runs <= updater.TrialStarts:
			return 2 // panic
		case runs == updater.TrialStarts+1:
			onTrial = false // went back
			return updater.RestartExit
		}
		return 1 // the previous version, failing for another reason
	})
	if rc != 1 || runs != updater.TrialStarts+2 {
		t.Fatal(rc, runs)
	}
	// One that never goes back is not started for ever.
	runs = 0
	rc = supervise(func(string) string { return "" }, nil, func() bool { return true }, func([]string) int { runs++; return 2 })
	if rc != 2 || runs != updater.TrialStarts+2 {
		t.Fatal(rc, runs)
	}
}

// The smoke test of a new version: --version --selftest reads config.toml and prints the
// version, also for a config.toml the daemon would show as broken.
func TestSelftestReadsTheConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("university = 3\n"), 0o600)
	if rc := run([]string{"--config", path, "--version", "--selftest"}); rc != 0 {
		t.Fatal(rc)
	}
	if rc := run([]string{"--version", "--selftest"}); rc != 0 {
		t.Fatal(rc)
	}
}

// WD-4: the smoke test runs a version that is not installed yet, so it never writes the file,
// also where Load would write a retired university as "other".
func TestSelftestLeavesTheConfigAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "university = \"tu-dresden\"\nuser = \"ab12cdef\"\n"
	os.WriteFile(path, []byte(text), 0o600)
	if rc := run([]string{"--config", path, "--version", "--selftest"}); rc != 0 {
		t.Fatal(rc)
	}
	if b, _ := os.ReadFile(path); string(b) != text {
		t.Fatalf("%q", b)
	}
}

func TestTrialNoteForTheLog(t *testing.T) {
	root := filepath.Join(t.TempDir(), "app")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	u := &updater.Updater{Root: root, Commit: commitB}
	crashes := filepath.Join(t.TempDir(), "crash.log")
	t.Cleanup(stopRecordingCrashes)
	if note, back := trial(u, time.Now(), crashes); note != "" || back {
		t.Fatal(note, back)
	}
	os.WriteFile(filepath.Join(root, updater.TrialFile), []byte(`{"commit":"`+commitB+`","starts":3,"since":`+
		fmt.Sprint(time.Now().Unix())+`}`), 0o644)
	if note, back := trial(u, time.Now(), crashes); back || !strings.Contains(note, "no copy of the previous version") {
		t.Fatal(note, back)
	}
}

// A run that got ready and was stopped ends the trial at the next start; one that crashed
// after it (its report in the crash file) counts.
func TestTrialTellsACrashFromAStop(t *testing.T) {
	root := filepath.Join(t.TempDir(), "app")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	u := &updater.Updater{Root: root, Commit: commitB}
	crashes := filepath.Join(t.TempDir(), "logs", "crash.log")
	// trial keeps the crash file open; Windows cannot remove an open file.
	t.Cleanup(stopRecordingCrashes)
	now := time.Now()
	writeTrial := func() {
		os.WriteFile(filepath.Join(root, updater.TrialFile), []byte(`{"commit":"`+commitB+`","starts":2,"since":`+
			fmt.Sprint(now.Unix()-60)+`,"ready":`+fmt.Sprint(now.Unix()-30)+`}`), 0o644)
	}
	writeTrial()
	if note, back := trial(u, now, crashes); note != "" || back || updater.OnTrial(root) {
		t.Fatal("a stop after ready counted", note, back)
	}
	writeTrial()
	os.MkdirAll(filepath.Dir(crashes), 0o700)
	os.WriteFile(crashes, []byte("panic: sync\n"), 0o600)
	os.Chtimes(crashes, now.Add(-20*time.Second), now.Add(-20*time.Second))
	if note, back := trial(u, now, crashes); note != "" || back || !updater.OnTrial(root) {
		t.Fatal("a crash after ready did not count", note, back)
	}
	data, _ := os.ReadFile(filepath.Join(root, updater.TrialFile))
	if !strings.Contains(string(data), `"starts":3`) || strings.Contains(string(data), `"ready"`) {
		t.Fatal(string(data))
	}
	if !holdsOpen(crashes) && runtime.GOOS == "linux" {
		t.Fatal("the crash file is not recorded to")
	}
	stopRecordingCrashes()
	if holdsOpen(crashes) {
		t.Fatal("the crash file stays open after the trial")
	}
}

// holdsOpen tells whether this process has path open (Linux only).
func holdsOpen(path string) bool {
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && target == path {
			return true
		}
	}
	return false
}

// The supervisor gives every version on trial its retries: one that went back used them up.
func TestWindowsSupervisorRetriesPerVersion(t *testing.T) {
	// Y fails 4 times and goes back (75); X installs Z (75); Z fails 4 times and goes back.
	codes := []int{1, 1, 1, 1, updater.RestartExit, updater.RestartExit, 1, 1, 1, 1, updater.RestartExit, 0}
	runs := 0
	rc := supervise(func(string) string { return "" }, nil, func() bool { return true }, func([]string) int {
		c := codes[runs]
		runs++
		return c
	})
	if rc != 0 || runs != len(codes) {
		t.Fatal(rc, runs)
	}
}

type fakeSelfUpdater struct {
	disabled string
	commit   string
	err      error
	applied  int
}

func (f *fakeSelfUpdater) Disabled() string                      { return f.disabled }
func (f *fakeSelfUpdater) Check(context.Context) (string, error) { return f.commit, f.err }
func (f *fakeSelfUpdater) Apply() (string, error)                { f.applied++; return f.commit, nil }

func runUpdate(u *fakeSelfUpdater, dryRun bool, controlRC int) (int, string, []string) {
	var out strings.Builder
	var actions []string
	rc := update{u: u, root: "/app", out: &out, control: func(action string) (int, error) {
		actions = append(actions, action)
		return controlRC, nil
	}}.run(context.Background(), dryRun)
	return rc, out.String(), actions
}

func TestUpdateInstallsAndRestartsTheService(t *testing.T) {
	u := &fakeSelfUpdater{commit: commitB}
	rc, out, actions := runUpdate(u, false, 0)
	if rc != 0 || u.applied != 1 || !slices.Equal(actions, []string{"restart"}) ||
		out != "-> Updated to bbbbbbb\nService restarted.\n" {
		t.Fatal(rc, out, actions)
	}
	rc, out, _ = runUpdate(&fakeSelfUpdater{}, false, 1)
	if rc != 1 || out != "-> This is the current version\nRestarting the service failed, see: uni-vpn log\n" {
		t.Fatal(rc, out)
	}
}

func TestUpdateFailuresAndDryRun(t *testing.T) {
	rc, out, actions := runUpdate(&fakeSelfUpdater{err: errors.New("checking for updates failed: offline")}, false, 0)
	if rc != 1 || out != "Update failed: checking for updates failed: offline\n" || actions != nil {
		t.Fatal(rc, out, actions)
	}
	rc, out, actions = runUpdate(&fakeSelfUpdater{disabled: "this copy is a git checkout, update it with git pull"}, false, 0)
	if rc != 1 || !strings.Contains(out, "git pull") || actions != nil {
		t.Fatal(rc, out, actions)
	}
	u := &fakeSelfUpdater{commit: commitB}
	rc, out, actions = runUpdate(u, true, 0)
	if rc != 0 || u.applied != 0 || actions != nil ||
		out != "-> would download the current version in /app and restart the service\n" {
		t.Fatal(rc, out, actions)
	}
}

// A crash of a version on trial leaves its report, with a fresh time, in the crash file.
func TestACrashOnTrialIsRecorded(t *testing.T) {
	if path := os.Getenv("UNI_VPN_TEST_CRASH"); path != "" {
		recordCrashes(path)
		panic("sync")
	}
	crashes := filepath.Join(t.TempDir(), "logs", "crash.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestACrashOnTrialIsRecorded$")
	cmd.Env = append(os.Environ(), "UNI_VPN_TEST_CRASH="+crashes)
	start := time.Now().Add(-time.Second)
	if err := cmd.Run(); err == nil {
		t.Fatal("did not crash")
	}
	data, _ := os.ReadFile(crashes)
	st, err := os.Stat(crashes)
	if err != nil || !strings.Contains(string(data), "panic: sync") || st.ModTime().Before(start) {
		t.Fatalf("%q %v", data, err)
	}
}
