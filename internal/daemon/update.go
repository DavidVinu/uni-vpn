package daemon

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/platform"
)

// Updater is the self-updater (*updater.Updater); tests replace it.
type Updater interface {
	// Installed is the running program's commit, "" when unknown.
	Installed() string
	// Pending is the commit that is ready to install, "" when there is none.
	Pending() string
	// Check looks for a new version and prepares it; "" when this one is current.
	Check(ctx context.Context) (string, error)
	// FromPackage prepares the version in the app folder dir of the package this copy came
	// from, when it is newer than version; "" when it is not.
	FromPackage(ctx context.Context, dir, version string) (string, error)
	// Apply installs the pending version.
	Apply() (string, error)
	// Discard forgets the pending version.
	Discard()
}

// idleForUpdateLocked: nothing uses or wants the tunnel, no website is open directly and no
// Repair runs, so replacing the program and restarting goes unnoticed. mu must be held.
func (d *Daemon) idleForUpdateLocked() bool {
	return d.tun == nil && !d.hasDemand() && !d.loopRunning && !d.directOpen() && !d.repairingLocked() &&
		d.state != Connecting && d.state != Connected && d.state != Disconnecting
}

// stopping reports whether Stop was called. ctx of autoUpdate is cancelled a moment later, by
// another goroutine, so ctx.Err() may still be nil.
func (d *Daemon) stopping() bool {
	select {
	case <-d.stop:
		return true
	default:
		return false
	}
}

// check runs Updater.Check, or with pkg Updater.FromPackage for the package's app folder pkg;
// an update problem must never stop the service.
func (d *Daemon) check(ctx context.Context, pkg string) (commit string, err error, crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			d.logf(slog.LevelError, "Update check failed\n%v\n%s", r, debug.Stack())
			commit, err, crashed = "", nil, true
		}
	}()
	if pkg != "" {
		commit, err = d.opts.Updater.FromPackage(ctx, pkg, Version)
	} else {
		commit, err = d.opts.Updater.Check(ctx)
	}
	return commit, err, false
}

// packageApp is the app folder of the .deb or .rpm the copy at root came from, "" for none.
// Automatic updates off, a newer version the user installed there is the only one this copy
// gets (on Mac and Windows the installers install theirs).
func packageApp(root string) string {
	if platform.IsMacOS || platform.IsWindows || PackageDir(root) == "" {
		return ""
	}
	return filepath.Join(PackageDir(root), "app")
}

// autoUpdateShown is the status' "auto_update": null in the Windows package, which the Store
// updates (the app then shows no switch).
func autoUpdateShown(enabled bool) any {
	if platform.Packaged {
		return nil
	}
	return enabled
}

// autoUpdate is _auto_update: it ends when the daemon stops, or after installing an update,
// with RestartRequested set.
func (d *Daemon) autoUpdate() {
	if platform.Packaged {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-d.stop
		cancel()
	}()
	delay := d.updateFirstCheck
	for {
		select {
		case <-d.stop:
			return
		case <-d.updateNow:
		case <-d.after(delay):
		}
		// Woken by the timer while the switch was flipped: one check covers both.
		select {
		case <-d.updateNow:
		default:
		}
		delay = d.updateInterval + time.Duration(rand.Float64()*float64(d.updateJitter))
		d.mu.Lock()
		enabled := d.cfg.AutoUpdate
		d.mu.Unlock()
		root := d.opts.PackageWatch.root()
		pkg := ""
		if !enabled {
			pkg = packageApp(root)
		}
		// An app moved to the Trash is not updated: its service removes itself (removal.go).
		if (!enabled && pkg == "") || PackageGone(root) {
			continue
		}
		commit, err, crashed := d.check(ctx, pkg)
		if d.stopping() {
			// Stopped while checking.
			d.opts.Updater.Discard()
			return
		}
		if crashed {
			continue
		}
		if err != nil {
			d.logf(slog.LevelWarn, "Update: %s", err)
			continue
		}
		if commit == "" {
			continue
		}
		d.logf(slog.LevelInfo, "Update %s ready, installing once the tunnel is idle", short(commit))
		if !d.installWhenIdle(commit, pkg != "") {
			if d.stopping() {
				// Logout or shutdown while the tunnel was in use: the unpacked files must not
				// stay next to the installation.
				d.opts.Updater.Discard()
				return
			}
			continue
		}
		return
	}
}

// installWhenIdle waits until the tunnel is idle and installs the update, fromPackage the
// package's. The check and the install happen under mu, so no connection can start in between;
// then the daemon stops and the caller starts the new program. False if the update was not
// installed.
func (d *Daemon) installWhenIdle(commit string, fromPackage bool) bool {
	for {
		d.mu.Lock()
		if (!d.cfg.AutoUpdate && !fromPackage) || d.removing {
			d.mu.Unlock()
			d.opts.Updater.Discard()
			return false
		}
		if d.idleForUpdateLocked() {
			break
		}
		tick := seconds(d.cfg.Tick)
		d.mu.Unlock()
		select {
		case <-d.stop:
			return false
		case <-time.After(tick):
		}
	}
	defer d.mu.Unlock()
	if _, err := d.opts.Updater.Apply(); err != nil {
		d.logf(slog.LevelWarn, "Update: %s", err)
		return false
	}
	d.logf(slog.LevelInfo, "Updated to %s, restarting", short(commit))
	d.RestartRequested = true
	d.Stop()
	return true
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
