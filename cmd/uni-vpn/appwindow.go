package main

import (
	"log/slog"
	"sync"
	"time"
)

// appWindows deals with an app window of an earlier version, which cannot restart itself after
// an update (it does not say "shell=1"):
//   - while the updated window runs too (it asked for the status lately, or on macOS its process
//     runs: App Nap can slow its polls), the old one is a copy
//     the user opened (on macOS the one in /Applications, also through Launchpad, Spotlight or a
//     uni-vpn:// link): only that copy ends and the updated window shows (desktop.HandOverStaleCopy);
//   - otherwise it is the menu bar or tray item from before the update: it is switched to the one
//     the updates installed (desktop.RestartApp), once per start of the service.
type appWindows struct {
	restart  func(port int) bool
	handOver func() bool
	// updatedRunning reports whether the updated window's process runs (macOS; nil elsewhere).
	updatedRunning func() bool
	log            *slog.Logger
	now            func() time.Time
	// wait gives the updated window, which asks every 3 s, the time to show up after the
	// service started.
	wait time.Duration

	mu       sync.Mutex
	tried    bool
	deciding bool
	current  time.Time // the updated window's last request
	handed   time.Time // the last hand-over that found no copy to end
}

const currentWindowFresh = 8 * time.Second

func (a *appWindows) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *appWindows) polled(port int, restartsItself bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if restartsItself {
		a.current = a.clock()
		return
	}
	if a.deciding {
		return
	}
	a.deciding = true
	go a.decide(port)
}

func (a *appWindows) decide(port int) {
	time.Sleep(a.wait)
	a.mu.Lock()
	fresh := !a.current.IsZero() && a.clock().Sub(a.current) < currentWindowFresh
	a.mu.Unlock()
	if !fresh && a.updatedRunning != nil {
		fresh = a.updatedRunning() // a pgrep, without the lock
	}
	a.mu.Lock()
	switchOnce := !fresh && !a.tried
	if switchOnce {
		a.tried = true
	}
	a.mu.Unlock()
	switch {
	case fresh:
		a.mu.Lock()
		again := a.handed.IsZero() || a.clock().Sub(a.handed) > time.Minute
		a.mu.Unlock()
		if a.handOver != nil && again {
			if a.handOver() {
				a.log.Info("An app window from before the updates was opened: showed the updated one instead")
			} else {
				// A copy somewhere else, which pkill does not match: do not try every 3 s.
				a.mu.Lock()
				a.handed = a.clock()
				a.mu.Unlock()
			}
		}
	case switchOnce:
		if a.restart(port) {
			a.log.Info("App window switched to the updated version")
		}
	}
	// The next request of an old copy is decided anew (each open of the copy in /Applications).
	a.mu.Lock()
	a.deciding = false
	a.mu.Unlock()
}
