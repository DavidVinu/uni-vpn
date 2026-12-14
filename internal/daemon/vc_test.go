//go:build !windows

package daemon

import (
	"testing"
	"time"
)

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
