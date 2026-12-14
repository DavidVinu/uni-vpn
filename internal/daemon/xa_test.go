//go:build !windows

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/messages"
)

// restartLater: a new core some minutes later (a reboot, a login), in a later code window.
func (h *harness) restartLater() *Daemon {
	h.t.Helper()
	h.d.Stop()
	<-h.done
	h.d = nil
	h.wallOffset.Add(60)
	return h.start(nil)
}

// refusedAfterUse: a page load ends refused, with no sign-in still running.
func (h *harness) refusedAfterUse(d *Daemon) {
	h.t.Helper()
	readEOF(h.t, h.client(), 10*time.Second)
	if !waitFor(5*time.Second, func() bool { s, _ := d.snapshot(); return s == AuthFailed }) {
		h.t.Fatal(d.StateName())
	}
	time.Sleep(300 * time.Millisecond)
}

// XA-1: a dead code secret (a new token in the portal) costs the first core its try and the
// retry with the next code, the next core one try, and then no more until the secret changes.
func TestADeadCodeSecretStopsAfterTheSecondCore(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	h.refusedAfterUse(d)
	counts := []int{len(h.pwLines())}
	for i := 0; i < 4; i++ {
		d = h.restartLater()
		h.refusedAfterUse(d)
		counts = append(counts, len(h.pwLines()))
	}
	if _, m := d.snapshot(); m != messages.TOTPRejected {
		t.Fatal(m.ID)
	}
	if counts[1] > counts[0]+1 || counts[4] != counts[1] {
		t.Fatalf("refused sign-ins after each core: %v", counts)
	}
	if b, _ := os.ReadFile(filepath.Join(h.tokenDir, codeRefusedName)); len(b) == 0 ||
		strings.Contains(string(b), "GEZDGNBVGY3TQOJQ") {
		t.Fatalf("note %q", b)
	}
}

// XA-1: the note never blocks a working secret. Another secret (stored by the phone app while
// the core was away) signs in at once, and the sign-in removes the note.
func TestANewCodeSecretSignsInAfterTheNote(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	h.refusedAfterUse(d)
	d = h.restartLater()
	h.refusedAfterUse(d)
	n := len(h.pwLines())
	t.Setenv("FAKE_MODE", "ok")
	h.mu.Lock()
	h.totp = []byte("base32:JBSWY3DPEHPK3PXP")
	h.mu.Unlock()
	d = h.restartLater()
	readEOF(t, h.client(), 10*time.Second)
	if !waitFor(5*time.Second, func() bool { return strings.Contains(h.logs.String(), "Tunnel ready") }) {
		s, m := d.snapshot()
		t.Fatalf("%s (%s)", s, m.ID)
	}
	if len(h.pwLines()) != n+1 {
		t.Fatal(len(h.pwLines()) - n)
	}
	if exists(filepath.Join(h.tokenDir, codeRefusedName)) {
		t.Fatal("note left")
	}
}

// XA-1: Try again after the code was filed as refused sends one code, not two.
func TestTryAgainAfterARefusedCodeTriesOnce(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	h.refusedAfterUse(d)
	d = h.restartLater()
	h.refusedAfterUse(d)
	n := len(h.pwLines())
	h.wallOffset.Add(60)
	d.RequestConnect()
	if !waitFor(5*time.Second, func() bool { return len(h.pwLines()) > n }) {
		t.Fatal("not tried")
	}
	if !waitFor(5*time.Second, func() bool { s, _ := d.snapshot(); return s == AuthFailed }) {
		t.Fatal(d.StateName())
	}
	time.Sleep(300 * time.Millisecond)
	if got := len(h.pwLines()); got != n+1 {
		t.Fatal(got - n)
	}
	// A correct code then signs in.
	t.Setenv("FAKE_MODE", "ok")
	h.wallOffset.Add(60)
	d.RequestConnect()
	waitState(t, d, Connected)
}

// XD-4: once a click's tries are over and nothing else wants the tunnel, the core does not
// wait out the last back-off in Error ("tries again"): it stops at once, with the reason kept.
func TestTriesOverStopsWithoutTheLastWait(t *testing.T) {
	h := newHarness(t)
	h.cfg.Backoff = []float64{0.1, 0.1, 0.1}
	t.Setenv("FAKE_MODE", "gateway_503")
	d := h.start(nil)
	d.RequestConnect()
	if !waitFor(8*time.Second, func() bool {
		return h.http("GET", "/status.json", nil, "").json(t)["tries_over"] == true
	}) {
		t.Fatal(d.StateName())
	}
	data := h.http("GET", "/status.json", nil, "").json(t)
	last, _ := data["last_error"].(map[string]any)
	// The reason without "Uni VPN tries again.": nothing tries until a click (R9C-L1).
	if data["state"] != "idle" || last == nil || last["message"] != "Could not connect to your university." {
		t.Fatal(data["state"], data["last_error"])
	}
	if n := strings.Count(h.logs.String(), "Retrying in"); n != len(h.cfg.Backoff) {
		t.Fatalf("%d waits for %d retries", n, len(h.cfg.Backoff))
	}
}

// YF-L2: the setup screen's automatic ask-again ({"auto": true}) is not a click: after two
// cores in a row had the code refused, it sends nothing either.
func TestAutoAgainRespectsTheCodeRefusedNote(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	h.refusedAfterUse(d)
	d = h.restartLater()
	h.refusedAfterUse(d)
	d = h.restartLater()
	n := len(h.pwLines())
	d.RequestConnectAgain()
	waitState(t, d, AuthFailed)
	time.Sleep(300 * time.Millisecond)
	if got := len(h.pwLines()); got != n {
		t.Fatalf("automatic ask-again sent %d more refused sign-ins", got-n)
	}
	// A click still gets its one try.
	d.RequestConnect()
	if !waitFor(5*time.Second, func() bool { return len(h.pwLines()) == n+1 }) {
		t.Fatal(len(h.pwLines()) - n)
	}
}

// R9C-L3: a sign-in after the note, by a version that does not know it (one a rollback went
// back to), means the secret works again: the note is void, like the password note.
func TestASignInAfterTheCodeNoteVoidsIt(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	h.refusedAfterUse(d)
	d = h.restartLater()
	h.refusedAfterUse(d)
	h.d.Stop()
	<-h.done
	h.d = nil
	now := time.Now()
	note := filepath.Join(h.tokenDir, codeRefusedName)
	if err := os.Chtimes(note, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.tokenDir, signedInName), []byte(h.cfg.User+"\n"+h.cfg.Host), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_MODE", "ok")
	h.wallOffset.Add(60)
	d = h.start(nil)
	h.client() // a page load
	waitState(t, d, Connected)
}

// R9C-L3: a sign-in with a typed code keeps the note: the stored secret is still the refused one.
func TestATypedCodeSignInKeepsTheCodeNote(t *testing.T) {
	h, _, d := enrollHarness(t)
	note := filepath.Join(h.tokenDir, codeRefusedName)
	d.noteCodeRefused(string(h.totp), 2)
	now := time.Now()
	if err := os.Chtimes(note, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	d.Enroll("123456", false)
	waitState(t, d, Connected)
	d.mu.Lock()
	n := d.codeRefusedBefore(string(h.totp))
	d.mu.Unlock()
	if n != 2 {
		t.Fatal(n)
	}
}
