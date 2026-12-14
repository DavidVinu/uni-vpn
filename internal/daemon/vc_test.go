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

// VC-4: a one-time code refused for good (the secret is dead after a new token in the portal)
// is kept like a refused password: a new core does not send it again. A new secret clears it.
func TestRejectedCodeKeptAcrossRestarts(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	readEOF(t, h.client(), 10*time.Second)
	waitState(t, d, AuthFailed)
	time.Sleep(300 * time.Millisecond)
	if _, m := d.snapshot(); m != messages.TOTPRejected {
		t.Fatal(m.ID)
	}
	n := len(h.pwLines())
	for i := 0; i < 3; i++ {
		d.Stop()
		<-h.done
		h.d = nil
		d = h.start(nil)
		if s, m := d.snapshot(); s != AuthFailed || m != messages.TOTPRejected {
			t.Fatal(s, m.ID)
		}
		readEOF(t, h.client(), 10*time.Second)
		time.Sleep(300 * time.Millisecond)
	}
	if got := len(h.pwLines()); got != n {
		t.Fatalf("first core %d sign-ins, after 3 restarts %d", n, got)
	}
	// A new secret is tried.
	t.Setenv("FAKE_MODE", "ok")
	if err := d.SetTOTP("JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	waitState(t, d, Connected)
	if _, err := os.Stat(filepath.Join(h.tokenDir, credentials.RefusedName)); err == nil {
		t.Fatal("refusal left")
	}
}
