package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/daemon"
	"github.com/DavidVinu/uni-vpn/internal/platform"
	"github.com/DavidVinu/uni-vpn/internal/service"
	"github.com/DavidVinu/uni-vpn/internal/updater"
	"github.com/DavidVinu/uni-vpn/internal/winsys"
)

func versionLine() string {
	if daemon.Commit == "" {
		return "uni-vpn " + daemon.Version
	}
	return "uni-vpn " + daemon.Version + " " + daemon.Commit
}

// executable is the path the program was started from, taken at the start: an update
// renames or replaces the file, and the restart runs the new one from the same path.
func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	return exe
}

// trial counts this start while the version the last update installed is on trial
// (updater.StartTrial). It returns a note for the log, and back when the previous version is
// in place again and this one must start that. While a version is on trial, a crash report
// goes to crashes: the next start tells a crash from a stop by its time.
func trial(u *updater.Updater, now time.Time, crashes string) (note string, back bool) {
	var lastCrash time.Time
	if st, err := os.Stat(crashes); err == nil && st.Size() > 0 {
		lastCrash = st.ModTime()
	}
	bad, err := u.StartTrial(now, lastCrash)
	switch {
	case err != nil:
		return "Update: " + err.Error(), false
	case bad != "":
		return fmt.Sprintf("Version %s failed %d starts (it ended before it was ready or crashed soon after), back to the previous version",
			bad[:7], updater.TrialStarts+1), true
	}
	if u.Disabled() == "" && updater.OnTrial(u.Root) {
		recordCrashes(crashes)
	}
	return "", false
}

// crashFile receives the daemon's crash reports, next to its log.
func crashFile() string { return filepath.Join(platform.StateDir(), "crash.log") }

// recordCrashes sends a crash report of this program to path too (runtime/debug.SetCrashOutput).
func recordCrashes(path string) {
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
}

// stopRecordingCrashes closes the crash file again once the trial is over.
func stopRecordingCrashes() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) }

// selftest reads config.toml as the daemon would, for the updater's test of a new version
// (updater.smokeTest): a problem in the file is the daemon's to show, a crash is not. Read only:
// the version may never be installed.
func selftest(configArg string) {
	_, _ = config.LoadReadOnly(configArg)
}

// selfUpdater is what "uni-vpn update" needs of *updater.Updater.
type selfUpdater interface {
	Disabled() string
	Check(ctx context.Context) (string, error)
	Apply() (string, error)
}

// update is setup.update of uni_vpn/setup.py for an installation without git: fetch the
// current version, install it and restart the service.
type update struct {
	u       selfUpdater
	root    string
	control func(action string) (int, error)
	out     io.Writer
	// needsAdmin: on Windows the program is in Program Files.
	needsAdmin bool
}

func cmdUpdate(dryRun bool) int {
	u := updater.New(daemon.Commit)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return update{u: u, root: u.Root, control: service.New().Control, out: os.Stdout,
		needsAdmin: platform.IsWindows && !winsys.IsAdmin()}.run(ctx, dryRun)
}

func (c update) run(ctx context.Context, dryRun bool) int {
	if dryRun {
		fmt.Fprintf(c.out, "-> would download the current version in %s and restart the service\n", c.root)
		return 0
	}
	if why := c.u.Disabled(); why != "" {
		fmt.Fprintf(c.out, "Update not possible: %s\n", why)
		return 1
	}
	if c.needsAdmin {
		fmt.Fprintln(c.out, "Update not possible: run it as administrator")
		return 1
	}
	commit, err := c.u.Check(ctx)
	if err == nil && commit != "" {
		_, err = c.u.Apply()
	}
	if err != nil {
		fmt.Fprintf(c.out, "Update failed: %s\n", err)
		return 1
	}
	if commit == "" {
		fmt.Fprintln(c.out, "-> This is the current version")
	} else {
		fmt.Fprintf(c.out, "-> Updated to %s\n", commit[:7])
	}
	rc, err := c.control("restart")
	if err != nil {
		fmt.Fprintln(c.out, err)
		rc = 1
	}
	if rc == 0 {
		fmt.Fprintln(c.out, "Service restarted.")
	} else {
		fmt.Fprintln(c.out, "Restarting the service failed, see: uni-vpn log")
	}
	return rc
}
