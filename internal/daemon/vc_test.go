//go:build !windows

package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/credentials"
	"github.com/DavidVinu/uni-vpn/internal/messages"
)

// VC-1: a refusal kept from the last core, and the SOCKS port busy at the start (the last core
// still ending, another proxy): once the port is free the refusal stays, and a page load does
// not send the refused password again.
func TestRefusalSurvivesABusySocksPort(t *testing.T) {
	h := newHarness(t)
	os.WriteFile(filepath.Join(h.tokenDir, credentials.RefusedName),
		[]byte(h.cfg.User+"\n"+h.cfg.Host+"\n"+messages.PasswordRejected.Text), 0o600)
	t.Setenv("FAKE_MODE", "auth_fail")
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if _, m := d.snapshot(); m != messages.PortInUse {
		t.Fatal(m.ID)
	}
	blocker.Close()
	if !waitFor(5*time.Second, func() bool { _, m := d.snapshot(); return m != messages.PortInUse }) {
		t.Fatal("port not bound")
	}
	if s, m := d.snapshot(); s != AuthFailed || m != messages.PasswordRejected {
		t.Fatal(s, m.ID)
	}
	readEOF(t, h.client(), 10*time.Second)
	time.Sleep(300 * time.Millisecond)
	if n := len(h.pwLines()); n != 0 {
		t.Fatalf("the refused password was sent again: %d sign-ins, state %s", n, d.StateName())
	}
}

// VC-2: the setup screen posts /api/connect with "auto" whenever nothing is trying. Once a
// click's tries are over it does not start another series; a click still does.
func TestSetupScreenKeepsTheRetryBound(t *testing.T) {
	h := newHarness(t)
	h.cfg.MFA = "duo_push"
	// The click's own demand window ends before the last back-off, as in
	// TestAConnectClickEndsAfterTheBackoff: a fast runner would sign in once more.
	h.cfg.DemandWindow = 0.05
	t.Setenv("FAKE_MODE", "cstp_503")
	d := h.start(nil)
	d.RequestConnect()
	sent := time.Now()
	auto := 0
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		state, busy := d.state, d.loopRunning
		d.mu.Unlock()
		if state == Idle && !busy && time.Since(sent) > 300*time.Millisecond {
			if r := h.post("/api/connect", `{"auto": true}`); r.status != 200 {
				t.Fatal(r.status)
			}
			sent = time.Now()
			auto++
		}
		time.Sleep(50 * time.Millisecond)
	}
	tries := len(h.cfg.Backoff) + 1
	if n := len(h.pwLines()); n != tries || auto == 0 {
		t.Fatalf("%d sign-ins (Duo pushes) for a bound of %d, %d page posts", n, tries, auto)
	}
	if data := h.http("GET", "/status.json", nil, "").json(t); data["tries_over"] != true || data["state"] != "idle" {
		t.Fatal(data["tries_over"], data["state"])
	}
	// The user's own click starts a new series.
	t.Setenv("FAKE_MODE", "ok")
	if r := h.post("/api/connect", ""); r.status != 200 {
		t.Fatal(r.status)
	}
	waitState(t, d, Connected)
	if data := h.http("GET", "/status.json", nil, "").json(t); data["tries_over"] != false {
		t.Fatal(data["tries_over"])
	}
}

// VC-2: the setup screen's post still connects when nothing tried yet (a new core).
func TestSetupScreenConnectsANewCore(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	if r := h.post("/api/connect", `{"auto": true}`); r.status != 200 {
		t.Fatal(r.status)
	}
	waitState(t, d, Connected)
}

// VC-3: lid closed while connecting: after the wake the status says not connected, not
// "Disconnected" (there was no connection).
func TestSleepDuringConnectIsNotADisconnect(t *testing.T) {
	h := newHarness(t)
	h.cfg.MFA = "duo_push"
	h.cfg.DemandWindow, h.cfg.IdleMinutes, h.cfg.ReadyTimeout = 60, 15, 60
	t.Setenv("FAKE_MODE", "never_ready")
	d := h.start(nil)
	d.RequestConnect()
	if !waitFor(3*time.Second, func() bool { return len(h.pwLines()) >= 1 }) {
		t.Fatal("no sign-in")
	}
	h.wallOffset.Add(3600)
	if !waitFor(5*time.Second, func() bool { s, _ := d.snapshot(); return s == Idle }) {
		t.Fatal(d.StateName())
	}
	if s, m := d.snapshot(); s != Idle || m != messages.NotConnected {
		t.Fatal(s, m.ID)
	}
}

// WD-1: a refused code from the stored secret is not kept for the next core. The cause may
// pass (a clock not yet set at boot, another device that took the window), so a new core tries
// again by itself, unlike a refused password.
func TestARejectedCodeIsTriedAgainByTheNextCore(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	readEOF(t, h.client(), 10*time.Second)
	waitState(t, d, AuthFailed)
	time.Sleep(300 * time.Millisecond)
	if _, m := d.snapshot(); m != messages.TOTPRejected {
		t.Fatal(m.ID)
	}
	if _, err := os.Stat(filepath.Join(h.tokenDir, credentials.RefusedName)); err == nil {
		t.Fatal("filed as refused")
	}
	n := len(h.pwLines())
	t.Setenv("FAKE_MODE", "ok")
	d.Stop()
	<-h.done
	h.d = nil
	d = h.start(nil)
	if s, _ := d.snapshot(); s == AuthFailed {
		t.Fatal("the next core starts refused")
	}
	readEOF(t, h.client(), 10*time.Second)
	if !waitFor(5*time.Second, func() bool { return len(h.pwLines()) > n }) {
		s, m := d.snapshot()
		t.Fatalf("the next core did not sign in: %s (%s)", s, m.ID)
	}
}
