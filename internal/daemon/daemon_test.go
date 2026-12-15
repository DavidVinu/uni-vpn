//go:build !windows

// The daemon tests drive the POSIX tunnel with the fake openconnect, like tests/test_daemon.py (posix_only).

package daemon

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/credentials"
	"github.com/DavidVinu/uni-vpn/internal/i18n"
	"github.com/DavidVinu/uni-vpn/internal/messages"
	"github.com/DavidVinu/uni-vpn/internal/pac"
	"github.com/DavidVinu/uni-vpn/internal/platform"
	"github.com/DavidVinu/uni-vpn/internal/pyjson"
	"github.com/DavidVinu/uni-vpn/internal/sysproxy"
	"github.com/DavidVinu/uni-vpn/internal/tunnel"
)

func statusValue(t *testing.T, d *Daemon, key string) any {
	t.Helper()
	s, err := d.Status()
	if err != nil {
		t.Fatal(err)
	}
	v, ok := s.Get(key)
	if !ok {
		t.Fatalf("no %q in status", key)
	}
	return v
}

// --- Connect -------------------------------------------------------------------

func TestFirstConnectionStartsTunnelAndEchoes(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	c := h.client()
	echo(t, c, "hello")
	if s, _ := d.snapshot(); s != Connected {
		t.Fatal(s)
	}
	if !slices.Equal(h.pwLines(), []string{"pw-s3cret"}) {
		t.Fatal(h.pwLines())
	}
	if statusValue(t, d, "active_connections") != 1 {
		t.Fatal(statusValue(t, d, "active_connections"))
	}
}

func TestSecondConnectionDoesNotStartSecondProcess(t *testing.T) {
	h := newHarness(t)
	h.start(nil)
	c1, c2 := h.client(), h.client()
	echo(t, c1, "x")
	echo(t, c2, "x")
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
}

func TestClientWaitExceededThenConnected(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "1.2")
	h.cfg.ClientWait = 0.5
	d := h.start(nil)
	c := h.client()
	started := time.Now()
	readEOF(t, c, 3*time.Second)
	if time.Since(started) > 1100*time.Millisecond {
		t.Fatal(time.Since(started))
	}
	waitState(t, d, Connected)
}

func TestDisconnectRequestThenReconnect(t *testing.T) {
	h := newHarness(t)
	// The page waits for the second sign-in, which a busy macOS runner can stall for seconds
	// (the fake openconnect frozen after starting): with the harness's 2 s it is dropped.
	h.cfg.ClientWait, h.cfg.ReadyTimeout = 15, 15
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	d.RequestDisconnect()
	waitState(t, d, Idle)
	readEOF(t, c, 3*time.Second)
	if d.tunnelNow() != nil {
		t.Fatal("tunnel left")
	}
	c2 := h.client()
	echo(t, c2, "y")
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

func TestDisconnectWhileConnectingDoesNotRestart(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "3")
	d := h.start(nil)
	c := h.client()
	waitState(t, d, Connecting)
	// Disconnect only once the process has read the password: `connecting` is set before the start.
	waitFor(3*time.Second, func() bool { return len(h.pwLines()) >= 1 })
	d.RequestDisconnect()
	waitState(t, d, Idle)
	readEOF(t, c, 2*time.Second)
	time.Sleep(500 * time.Millisecond)
	if s, _ := d.snapshot(); s != Idle {
		t.Fatal(s)
	}
	if d.forwarder.Active() != 0 || len(h.pwLines()) != 1 {
		t.Fatal(d.forwarder.Active(), h.pwLines())
	}
}

// stopped: Disconnect ended the loop for good, the page that waited for a tunnel is dropped.
func stopped(t *testing.T, d *Daemon, c net.Conn) {
	t.Helper()
	time.Sleep(500 * time.Millisecond)
	s, m := d.snapshot()
	d.mu.Lock()
	running := d.loopRunning
	d.mu.Unlock()
	if s != Idle || running {
		t.Fatal(s, m, running)
	}
	readEOF(t, c, time.Second)
}

func TestDisconnectWhileWaitingForTheNextCodeDoesNotRestart(t *testing.T) {
	// "Waiting for the next code" has no tunnel yet; the page that asked for it is still waiting.
	h := newHarness(t)
	h.cfg.ClientWait = 5
	d := h.start(nil, func(d *Daemon) { d.otpWait = func(float64) float64 { return 3 } })
	c := h.client()
	if !waitFor(3*time.Second, func() bool { _, m := d.snapshot(); return m == messages.WaitingForCode }) {
		t.Fatal(d.snapshot())
	}
	d.RequestDisconnect()
	stopped(t, d, c)
	if h.pwLines() != nil {
		t.Fatal(h.pwLines())
	}
}

func TestDisconnectWhileOfflineDoesNotRestart(t *testing.T) {
	// A page load looks for the network again (slow while Wi-Fi comes back), then Disconnect.
	h := newHarness(t)
	h.cfg.RetryInterval, h.cfg.ClientWait = 30, 5
	var probes atomic.Int64
	d := h.start(func(o *Options) {
		o.Probe = func(ctx context.Context) bool {
			if probes.Add(1) > 1 {
				select {
				case <-time.After(2 * time.Second):
				case <-ctx.Done():
				}
			}
			return false
		}
	}, func(d *Daemon) { d.offlineRecheck = 0.2 })
	d.RequestConnect()
	waitState(t, d, Offline)
	time.Sleep(300 * time.Millisecond)
	c := h.client()
	if !waitFor(2*time.Second, func() bool { return probes.Load() == 2 }) {
		t.Fatal(probes.Load())
	}
	d.RequestDisconnect()
	stopped(t, d, c)
	if probes.Load() != 2 {
		t.Fatal(probes.Load())
	}
}

func TestExplicitConnectWithoutClient(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
	// The "connect now" request is fulfilled, after that only real use counts.
	d.mu.Lock()
	explicit := d.explicit
	d.mu.Unlock()
	if explicit {
		t.Fatal("still explicit")
	}
}

func TestConnectRequestDuringDisconnectingReconnects(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	done := make(chan struct{})
	go func() { d.RequestDisconnect(); close(done) }()
	// RequestDisconnect has set the state and is waiting for the process.
	waitFor(time.Second, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.disconnects == 1 })
	d.RequestConnect()
	<-done
	waitState(t, d, Connected)
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

// --- Idle --------------------------------------------------------------------

func TestIdleDisconnectsAndClosesClients(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	waitState(t, d, Idle, 10*time.Second) // the harness's 3 s idle timer, on a slow runner too
	if d.tunnelNow() != nil {
		t.Fatal("tunnel left")
	}
	readEOF(t, c, 3*time.Second)
}

func TestIgnoreSigtermIsKilled(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "ignore_sigterm")
	h.cfg.StopGrace = 0.3
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Idle, 10*time.Second)
	if d.tunnelNow() != nil {
		t.Fatal("tunnel left")
	}
}

// Logout, an update's restart or Repair stop the service while openconnect takes a moment to
// sign off. A Connect (or a new password) then must not sign in again with an openconnect that
// outlives the service.
func TestConnectDuringShutdownStartsNoTunnel(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "ignore_sigterm") // killed after stop_grace (1 s)
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	waitState(t, d, Connected)
	before := len(h.pwLines())
	go d.Stop()
	time.Sleep(300 * time.Millisecond) // Run is stopping the tunnel
	d.RequestConnect()
	select {
	case <-h.done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not end")
	}
	time.Sleep(1500 * time.Millisecond)
	if after := len(h.pwLines()); after != before {
		t.Fatalf("sign-ins %d -> %d: an openconnect started while the service stopped", before, after)
	}
}

// --- Failures --------------------------------------------------------------------

func TestAuthFailNoRetryUntilExplicitConnect(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "auth_fail")
	d := h.start(nil)
	c := h.client()
	readEOF(t, c, 4*time.Second)
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m.Action != "password" {
		t.Fatal(m)
	}
	time.Sleep(600 * time.Millisecond)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
	c2 := h.client()
	readEOF(t, c2, 2*time.Second)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
	d.RequestConnect()
	time.Sleep(800 * time.Millisecond)
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

func TestInputRequiredMessage(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "input_required")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m != messages.AuthRejected {
		t.Fatal(m)
	}
}

// openconnect 9.01 at Stanford or UIUC (pass 24): the web sign-in of the default group ends the
// attempt at once with a final message, without Duo's 75 s wait and without another try.
func TestWebSignInIsFinal(t *testing.T) {
	for _, mode := range []string{"sso_browser", "sso_embedded"} {
		t.Run(mode, func(t *testing.T) {
			h, args := profileHarness(t)
			h.cfg.MFA = "duo_push"
			t.Setenv("FAKE_MODE", mode)
			d := h.start(nil)
			d.RequestConnect()
			waitState(t, d, AuthFailed, 5*time.Second)
			if statusValue(t, d, "message_id") != "saml_required" || statusValue(t, d, "action") != nil {
				t.Fatal(statusValue(t, d, "message_id"), statusValue(t, d, "action"))
			}
			time.Sleep(600 * time.Millisecond)
			if data, _ := os.ReadFile(args); strings.Count(string(data), "\n") != 1 {
				t.Fatalf("%d starts", strings.Count(string(data), "\n"))
			}
		})
	}
}

func TestGatewayTroubleIsRetriedNotTakenForAWrongPassword(t *testing.T) {
	// The gateway answered 503 (busy, maintenance), before or after the login: the password was
	// never checked, so no "check your password" that stops all further attempts.
	for _, mode := range []string{"gateway_503", "cstp_503"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			t.Setenv("FAKE_MODE", mode)
			d := h.start(nil)
			d.RequestConnect()
			if !waitFor(4*time.Second, func() bool { return len(h.pwLines()) >= 2 }) {
				s, m := d.snapshot()
				t.Fatal(s, m, h.pwLines())
			}
			if s, _ := d.snapshot(); s == AuthFailed || d.lastErrorMessage() != messages.ConnectFailed.Text {
				t.Fatal(s, d.lastErrorMessage())
			}
		})
	}
}

func TestAClientCertificateRequestIsNoCertificateProblem(t *testing.T) {
	// Gateways that also take device certificates ask for one first; a wrong password after
	// that is still a wrong password, not an untrusted server.
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "clientcert_auth_fail")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m != messages.PasswordRejected {
		t.Fatal(m)
	}
}

func (d *Daemon) lastErrorMessage() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastError == nil {
		return ""
	}
	return d.lastError.message
}

func TestTunnelDiesWithDemandReconnects(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "exit_after_ready")
	t.Setenv("FAKE_EXIT_AFTER", "0.4")
	h.cfg.DemandWindow = 1.5 // demand comes from usage, not from RequestConnect
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	if s, _ := d.snapshot(); s != Connected {
		t.Fatal(s)
	}
	if !waitFor(4*time.Second, func() bool { return len(h.pwLines()) >= 2 }) {
		t.Fatal(h.pwLines())
	}
	if d.lastErrorMessage() != messages.ConnectionLost.Text {
		t.Fatal(d.lastErrorMessage())
	}
}

// Failures from before the tunnel got ready (a gateway answering 503 for a while) do not carry
// into the back-off after a tunnel that ends shortly after it came up: the retry takes the
// first step, not the long one (80 s / 300 s in the defaults).
func TestFailuresBeforeReadyDoNotDelayTheRetryAfterADrop(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "cstp_503")
	t.Setenv("FAKE_EXIT_AFTER", "1")
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	h.cfg.Backoff = []float64{0.2, 0.2, 0.2, 0.2, 8}
	d := h.start(nil)
	d.RequestConnect()
	if !waitFor(10*time.Second, func() bool { return strings.Count(h.logs.String(), "Retrying in") >= 4 }) {
		t.Fatal(h.logs.String())
	}
	os.Setenv("FAKE_MODE", "exit_after_ready") // the gateway works again (restored by t.Setenv)
	waitState(t, d, Connected, 5*time.Second)
	c := h.client() // a page in use
	defer c.Close()
	if !waitFor(5*time.Second, func() bool { return strings.Contains(h.logs.String(), "was lost") }) {
		t.Fatal("no drop")
	}
	last := ""
	for _, l := range strings.Split(h.logs.String(), "\n") {
		if strings.Contains(l, "Retrying in") {
			last = l
		}
	}
	if !strings.Contains(last, "Retrying in 0.") {
		t.Fatalf("after one drop the retry waits a later step: %s", last)
	}
}

// A gateway that ends every session right after it starts (another device of the same account
// signing in) must not get a sign-in (a Duo push) every few seconds while a browser is in use:
// the back-off grows as it does for a sign-in that fails.
func TestTunnelThatDropsRightAfterReadyBacksOff(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "exit_after_ready")
	t.Setenv("FAKE_EXIT_AFTER", "0.3")
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 30, 15
	h.cfg.Backoff = []float64{0.5, 3, 10}
	h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	time.Sleep(6 * time.Second)
	if n := len(h.pwLines()); n > 3 {
		t.Fatalf("%d sign-ins in 6 s with back-off 0.5, 3, 10 s", n)
	}
}

func TestTunnelDiesWithoutDemandGoesIdle(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "exit_after_ready")
	t.Setenv("FAKE_EXIT_AFTER", "0.8")
	h.cfg.IdleMinutes = 1 // the idle timer must not fire first here
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Idle, 4*time.Second)
	time.Sleep(500 * time.Millisecond)
	if len(h.pwLines()) != 1 || d.lastErrorMessage() != messages.ConnectionLost.Text {
		t.Fatal(h.pwLines(), d.lastErrorMessage())
	}
}

func TestPasswordMissing(t *testing.T) {
	h := newHarness(t)
	h.passwordErr = credentials.ErrPasswordMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	if _, m := d.snapshot(); m != messages.PasswordMissing || h.pwLines() != nil {
		t.Fatal(m, h.pwLines())
	}
}

func TestTOTPSecretReachesOpenconnect(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	data, _ := os.ReadFile(h.tokenfile)
	if string(data) != "base32:GEZDGNBVGY3TQOJQ\n" {
		t.Fatalf("%q", data)
	}
	// Only the certificates file and the last used code window stay (tunnel.CAFileName).
	for _, e := range func() []os.DirEntry { entries, _ := os.ReadDir(h.tokenDir); return entries }() {
		if !slices.Contains([]string{tunnel.CAFileName, otpStepName, signedInName, addedDefaultsName, pacSumName, instanceName}, e.Name()) {
			t.Fatal(e.Name())
		}
	}
}

func TestTOTPMissing(t *testing.T) {
	h := newHarness(t)
	h.totpErr = credentials.ErrTotpMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	if _, m := d.snapshot(); m != messages.TOTPMissing {
		t.Fatal(m)
	}
	if h.pwLines() != nil {
		t.Fatal("openconnect must not start without a secret")
	}
}

func TestSetTOTPStoresAndConnects(t *testing.T) {
	h := newHarness(t)
	h.totpErr = credentials.ErrTotpMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	h.mu.Lock()
	h.totpErr, h.totp = nil, []byte("base32:GEZDGNBVGY3TQOJQ")
	h.mu.Unlock()
	if err := d.SetTOTP("base32:GEZDGNBVGY3TQOJQ"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.storedTOTP, []string{"base32:GEZDGNBVGY3TQOJQ"}) {
		t.Fatal(h.storedTOTP)
	}
	waitState(t, d, Connected)
}

func TestRejectedTOTPIsFinalAuthFailure(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m != messages.TOTPRejected {
		t.Fatal(m)
	}
	time.Sleep(500 * time.Millisecond)
	if len(h.pwLines()) != 2 {
		t.Fatal("one more try with the next code, then no automatic attempt", h.pwLines())
	}
}

func TestTOTPUsedByAnotherDeviceIsTriedOnceMoreWithTheNextCode(t *testing.T) {
	// Synced devices share the secret: another one signed in with this window's code a moment
	// before, and LinOTP takes each code only once. The next window's code gets through.
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "totp_replayed")
	t.Setenv("FAKE_ARGS_FILE", filepath.Join(t.TempDir(), "args"))
	d := h.start(nil, func(d *Daemon) {
		waits := []float64{0, 0.8} // the first code is unused here, the second waits for its window
		d.otpWait = func(float64) float64 {
			if len(waits) == 0 {
				return 0
			}
			w := waits[0]
			waits = waits[1:]
			return w
		}
	})
	started := time.Now()
	d.RequestConnect()
	if !waitFor(4*time.Second, func() bool { _, m := d.snapshot(); return m == messages.WaitingForCode }) {
		t.Fatal(d.snapshot())
	}
	waitState(t, d, Connected)
	if time.Since(started) < 800*time.Millisecond || len(h.pwLines()) != 2 {
		t.Fatal(time.Since(started), h.pwLines())
	}
}

// The same as TestTOTPUsedByAnotherDeviceIsTriedOnceMoreWithTheNextCode, for a gateway whose
// code field is in the password's form (secondary_password): ethz, bremen, muenster,
// harvard-fasrc, ugr, w-hs; and marburg's totp_append. This password signed in before; another
// synced device signed in with this window's code a moment ago.
func TestCodeInPasswordFormUsedByAnotherDeviceIsTriedOnceMore(t *testing.T) {
	h := newHarness(t)
	args := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_ARGS_FILE", args)
	d := h.start(nil, func(d *Daemon) {
		waits := []float64{0, 0, 0.8}
		d.otpWait = func(float64) float64 {
			if len(waits) == 0 {
				return 0
			}
			w := waits[0]
			waits = waits[1:]
			return w
		}
	})
	d.RequestConnect()
	waitState(t, d, Connected)
	d.RequestDisconnect()
	waitState(t, d, Idle)
	os.Remove(args)
	d.mu.Lock()
	d.hasOTPStep = false // the last sign-in was in an earlier window (minutes ago)
	d.mu.Unlock()
	t.Setenv("FAKE_MODE", "append_replayed")
	d.RequestConnect()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		st, m := d.snapshot()
		if st == Connected {
			return
		}
		if st == AuthFailed {
			time.Sleep(500 * time.Millisecond)
			t.Fatalf("stranded in %s (%s); the next window's code was never tried", st, m.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(d.snapshot())
}

// A password never accepted here: no second attempt (the account may lock).
func TestCodeInPasswordFormWithoutEarlierSignInIsNotTriedAgain(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "append_rejected")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	time.Sleep(500 * time.Millisecond)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
}

// The iPhone's tunnel extension runs a core of its own on the app's folders, and a service
// restarts after an update: a password that signed in with the core before is tried once more
// with the next code there too.
func TestCodeInPasswordFormRetryAcrossCores(t *testing.T) {
	h := newHarness(t)
	args := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_ARGS_FILE", args)
	app := h.start(nil)
	app.RequestConnect()
	waitState(t, app, Connected)
	app.RequestDisconnect()
	waitState(t, app, Idle)
	h.teardown()
	h.d = nil
	os.Remove(args)
	t.Setenv("FAKE_MODE", "append_replayed")
	ext := h.start(nil, func(d *Daemon) { d.hasOTPStep = false }) // minutes later
	ext.RequestConnect()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		st, m := ext.snapshot()
		if st == Connected {
			return
		}
		if st == AuthFailed {
			time.Sleep(500 * time.Millisecond)
			t.Fatalf("stranded in %s (%s); the next window's code was never tried", st, m.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(ext.snapshot())
}

// A password changed after the last sign-in never signed in: the next core does not try it twice.
func TestChangedPasswordIsNotTriedTwiceByTheNextCore(t *testing.T) {
	h := newHarness(t)
	app := h.start(nil)
	app.RequestConnect()
	waitState(t, app, Connected)
	app.RequestDisconnect()
	waitState(t, app, Idle)
	if err := app.SetPassword("new-pw"); err != nil {
		t.Fatal(err)
	}
	// The new password starts a connection: let it end before the core stops, or an
	// openconnect still being started can hold the ports while the next core binds them.
	app.RequestDisconnect()
	waitState(t, app, Idle)
	h.teardown()
	h.d = nil
	os.Remove(h.pwfile)
	t.Setenv("FAKE_MODE", "append_rejected")
	ext := h.start(nil, func(d *Daemon) { d.hasOTPStep = false })
	ext.RequestConnect()
	waitState(t, ext, AuthFailed)
	time.Sleep(500 * time.Millisecond)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
}

// The password changed at the university after the last sign-in: refused with the next code
// too, it gets no more second attempts, also not from the next core (the account may lock).
func TestPasswordRefusedTwiceGetsNoMoreRetries(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	d.RequestDisconnect()
	waitState(t, d, Idle)
	os.Remove(h.pwfile)
	t.Setenv("FAKE_MODE", "append_rejected")
	d.mu.Lock()
	d.hasOTPStep = false
	d.mu.Unlock()
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	time.Sleep(500 * time.Millisecond)
	if len(h.pwLines()) != 2 {
		t.Fatal("first time", h.pwLines())
	}
	attempt := func(d *Daemon) {
		t.Helper()
		os.Remove(h.pwfile)
		d.mu.Lock()
		d.hasOTPStep = false // minutes later
		d.mu.Unlock()
		d.RequestConnect()
		deadline := time.Now().Add(3 * time.Second)
		for len(h.pwLines()) == 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(time.Second)
		if st, _ := d.snapshot(); st != AuthFailed || len(h.pwLines()) != 1 {
			t.Fatal(st, h.pwLines())
		}
	}
	attempt(d)
	h.teardown()
	h.d = nil
	attempt(h.start(nil))
}

func TestSuccessfulLoginRecordsOTPWindow(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	before := time.Now().Unix() / 30
	d.RequestConnect()
	waitState(t, d, Connected)
	d.mu.Lock()
	step, has := d.lastOTPStep, d.hasOTPStep
	d.mu.Unlock()
	if !has || (step != before && step != before+1) {
		t.Fatal(step, before)
	}
}

func TestOTPWaitOnlyWithinSameWindow(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.realOTPWait(1000) != 0 {
		t.Fatal()
	}
	d.lastOTPStep, d.hasOTPStep = 1000/30, true // window 990..1020
	for now, want := range map[float64]float64{1000: 20.5, 1019: 1.5, 1020: 0, 1100: 0} {
		if got := d.realOTPWait(now); math.Abs(got-want) > 0.05 {
			t.Fatal(now, got, want)
		}
	}
}

// The iPhone's app and its tunnel extension each run a core on the same folders, and a service
// restarts after an update: the next core knows the window whose code was just used (a test code
// typed into the MFA portal, or the last sign-in), since a code is accepted only once.
func TestUsedCodeWindowSurvivesARestart(t *testing.T) {
	h := newHarness(t)
	first := h.start(nil)
	first.NoteCodeShown() // /api/totp/check
	first.mu.Lock()
	step := first.lastOTPStep
	first.mu.Unlock()
	h.teardown()
	h.d = nil
	next := h.start(nil)
	now := float64(time.Now().UnixNano()) / 1e9
	if int64(math.Floor(now/OTPStep)) != step {
		t.Skip("crossed a window boundary")
	}
	next.mu.Lock()
	wait := next.realOTPWait(now)
	next.mu.Unlock()
	if wait == 0 {
		t.Fatal("the next core would sign in with the code just used")
	}
}

func TestReconnectInSameWindowWaitsForNextCode(t *testing.T) {
	// Measured 2026-09-08: the same one-time code is valid only once. Reconnecting 3 s after
	// the login failed with "Login failed". So the daemon waits for the window to pass.
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	d.RequestDisconnect()
	waitState(t, d, Idle)
	d.mu.Lock()
	waits := []float64{0.8}
	d.otpWait = func(float64) float64 {
		if len(waits) == 0 {
			return 0
		}
		w := waits[0]
		waits = waits[1:]
		return w
	}
	d.mu.Unlock()
	started := time.Now()
	d.RequestConnect()
	waitState(t, d, Connecting)
	if _, m := d.snapshot(); !strings.Contains(m.Text, "one-time code") {
		t.Fatal(m)
	}
	waitState(t, d, Connected)
	if time.Since(started) < 800*time.Millisecond || len(h.pwLines()) != 2 {
		t.Fatal(time.Since(started), h.pwLines())
	}
}

func TestNewPasswordWhileConnectingStartsOverWithIt(t *testing.T) {
	// Measured with the assistant: Back, corrected password, Next. The attempt still running
	// used the old password and its result was shown for the new one.
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "3")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connecting)
	waitFor(2*time.Second, func() bool { return len(h.pwLines()) > 0 })
	t.Setenv("FAKE_DELAY", "0.2")
	h.mu.Lock()
	h.password = []byte("second")
	h.mu.Unlock()
	if err := d.SetPassword("second"); err != nil {
		t.Fatal(err)
	}
	waitState(t, d, Connected)
	if lines := h.pwLines(); lines[len(lines)-1] != "second" {
		t.Fatal(lines)
	}
}

func TestNewPasswordDuringTheKeyringReadIsUsed(t *testing.T) {
	// The attempt already read the old password when the new one arrived; its result must not
	// be shown as the result for the new one.
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "auth_fail")
	release := make(chan struct{})
	d := h.start(func(o *Options) {
		o.PasswordGetter = func(ctx context.Context) ([]byte, error) {
			h.mu.Lock()
			value := h.password
			h.mu.Unlock()
			select {
			case <-release:
			case <-ctx.Done():
			}
			return value, nil
		}
	})
	d.RequestConnect()
	time.Sleep(200 * time.Millisecond)
	h.mu.Lock()
	h.password = []byte("second")
	h.mu.Unlock()
	if err := d.SetPassword("second"); err != nil {
		t.Fatal(err)
	}
	close(release)
	// Both attempts are rejected by the fake; only the second one may decide the state.
	waitState(t, d, AuthFailed)
	if !slices.Equal(h.pwLines(), []string{"pw-s3cret", "second"}) {
		t.Fatal(h.pwLines())
	}
}

// TD-2: a refused password is not sent again by the next core (login, update, Repair) until a
// new one is stored or the student tries again.
func TestARefusedPasswordStaysRefusedAfterARestart(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "auth_fail")
	d := h.start(nil)
	readEOF(t, h.client(), 10*time.Second)
	waitState(t, d, AuthFailed)
	n := len(h.pwLines())
	restart := func() *Daemon {
		d.Stop()
		<-h.done
		h.d = nil
		return h.start(nil)
	}
	d = restart()
	readEOF(t, h.client(), 10*time.Second)
	waitState(t, d, AuthFailed)
	if got := len(h.pwLines()); got != n {
		t.Fatalf("the next core sent the refused password again: %d -> %d", n, got)
	}
	// Try again: one sign-in.
	d.RequestConnect()
	if !waitFor(5*time.Second, func() bool { return len(h.pwLines()) == n+1 }) {
		t.Fatal("try again did not sign in", h.pwLines())
	}
	waitState(t, d, AuthFailed)
	// A new password: the next core uses it.
	h.mu.Lock()
	h.password = []byte("second")
	h.mu.Unlock()
	t.Setenv("FAKE_MODE", "ok")
	if err := d.SetPassword("second"); err != nil {
		t.Fatal(err)
	}
	waitState(t, d, Connected)
	d.RequestDisconnect()
	waitState(t, d, Idle)
	d = restart()
	if s, _ := d.snapshot(); s != Idle {
		t.Fatal("a new core with a good password starts in", s)
	}
}

// UA-1: openconnect exits 1 after the password was accepted (the gateway ends the session, or
// a failure no marker knows): the next core still signs in, the password is not filed as refused.
func TestAFailureAfterTheLoginIsNotKeptAsRefused(t *testing.T) {
	for _, c := range []struct {
		mode  string
		state State
	}{{"server_terminated", Error}, {"unknown_exit1", AuthFailed}} {
		t.Run(c.mode, func(t *testing.T) {
			h := newHarness(t)
			t.Setenv("FAKE_MODE", c.mode)
			d := h.start(nil)
			d.RequestConnect()
			waitState(t, d, c.state)
			if _, err := os.Stat(filepath.Join(h.tokenDir, credentials.RefusedName)); err == nil {
				t.Fatal("filed as a refused password")
			}
			n := len(h.pwLines())
			t.Setenv("FAKE_MODE", "ok")
			d.Stop()
			<-h.done
			h.d = nil
			d = h.start(nil)
			readEOF(t, h.client(), 10*time.Second)
			if !waitFor(5*time.Second, func() bool { return len(h.pwLines()) > n }) {
				s, m := d.snapshot()
				t.Fatalf("the next core did not sign in: %s (%s)", s, m.ID)
			}
		})
	}
}

// UB-2: a refusal older than the last sign-in (an older version signed in with a new password
// after it) is not kept.
func TestARefusalOlderThanASignInIsIgnored(t *testing.T) {
	for _, signedInLater := range []bool{true, false} {
		h := newHarness(t)
		refused := filepath.Join(h.tokenDir, credentials.RefusedName)
		signedIn := filepath.Join(h.tokenDir, signedInName)
		os.WriteFile(refused, []byte("u\nvpn.example\n"+messages.PasswordRejected.Text), 0o600)
		os.WriteFile(signedIn, []byte("u\nvpn.example"), 0o600)
		now := time.Now()
		older, newer := refused, signedIn
		if !signedInLater {
			older, newer = signedIn, refused
		}
		os.Chtimes(older, now.Add(-time.Hour), now.Add(-time.Hour))
		os.Chtimes(newer, now, now)
		d := h.start(nil)
		if s, _ := d.snapshot(); (s == AuthFailed) == signedInLater {
			t.Errorf("signed in later %v: the core starts in %s", signedInLater, s)
		}
		d.Stop()
		<-h.done
		h.d = nil
	}
}

func pidOf(tun Tunnel) int {
	if t, ok := tun.(*tunnel.Tunnel); ok {
		return t.Pid()
	}
	return 0
}

func TestDisconnectAfterSecretsChangedWhileConnectingEndsIdle(t *testing.T) {
	// The attempt belongs to old secrets and was stopped by the user: not stuck in disconnecting.
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "3")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connecting)
	waitFor(2*time.Second, func() bool { tun := d.tunnelNow(); return tun != nil && pidOf(tun) > 0 })
	d.mu.Lock()
	d.secretsGen++
	d.mu.Unlock()
	d.RequestDisconnect()
	waitState(t, d, Idle)
}

func TestDisconnectSurvivesTheTunnelGoingAwayMeanwhile(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil, func(d *Daemon) {
		closeAll := d.forwarder.CloseAll
		d.closeAll = func() {
			closeAll()
			d.mu.Lock()
			d.tun = nil
			d.mu.Unlock()
		}
	})
	d.RequestConnect()
	waitState(t, d, Connected)
	d.RequestDisconnect()
	waitState(t, d, Idle)
}

func TestDisconnectDuringASecretsRestartWins(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "3")
	t.Setenv("FAKE_MODE", "ignore_sigterm") // the stop takes stop_grace
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connecting)
	// Not just a pid: before the fake ignores SIGTERM the stop ends at once, the restart is
	// over before the Disconnect and rightly starts a second attempt.
	waitFor(5*time.Second, func() bool { return len(h.pwLines()) > 0 })
	d.mu.Lock()
	gen := d.secretsGen
	d.mu.Unlock()
	saving := make(chan struct{})
	go func() { d.SetPassword("second"); close(saving) }()
	// The Disconnect must land while the restart stops the tunnel, not before it starts.
	waitFor(2*time.Second, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.secretsGen != gen })
	time.Sleep(50 * time.Millisecond)
	d.RequestDisconnect()
	<-saving
	waitState(t, d, Idle)
	time.Sleep(500 * time.Millisecond)
	d.mu.Lock()
	state, count := d.state, d.connectCount
	d.mu.Unlock()
	if state != Idle || count != 1 {
		t.Fatal("no new attempt after the Disconnect", state, count)
	}
}

func TestDisconnectWhileThePortOpensDoesNotReconnect(t *testing.T) {
	// openconnect may open its port while the Disconnect stops it (here SIGTERM waits for the
	// kill): that is no connection, whose demand would sign in again once the tunnel is gone.
	h := newHarness(t)
	t.Setenv("FAKE_MODE", "ignore_sigterm")
	t.Setenv("FAKE_DELAY", "1") // the port opens well after the Disconnect...
	h.cfg.StopGrace = 4         // ...and well before the kill
	h.cfg.ReadyTimeout = 10
	h.cfg.DemandWindow = 60 // a demand from "connected" would outlast the stop
	h.cfg.IdleMinutes = 15  // the idle timer must not end it first
	h.cfg.MFA = "none"      // the fake would read the token file the stop removed
	d := h.start(nil)
	d.RequestConnect()
	waitFor(10*time.Second, func() bool { return len(h.pwLines()) > 0 }) // SIGTERM is handled
	d.RequestDisconnect()
	waitState(t, d, Idle, 15*time.Second) // after the kill, on a slow runner too
	time.Sleep(500 * time.Millisecond)
	d.mu.Lock()
	state, count := d.state, d.connectCount
	d.mu.Unlock()
	if state != Idle || count != 1 || d.tunnelNow() != nil {
		t.Fatal("a new attempt after the Disconnect", state, count)
	}
}

func TestBytesDuringADisconnectAreNoDemand(t *testing.T) {
	// A download passes its last bytes while the Disconnect closes the connections: no new
	// use, which would sign in again (a new Duo push) right after the Disconnect.
	h := newHarness(t)
	h.cfg.DemandWindow = 60
	h.cfg.IdleMinutes = 15
	d := h.start(nil, func(d *Daemon) {
		closeAll := d.closeAll
		d.closeAll = func() {
			d.noteActivity() // what the forwarder does for a chunk in flight
			closeAll()
		}
	})
	echo(t, h.client(), "x")
	d.RequestDisconnect()
	waitState(t, d, Idle)
	time.Sleep(time.Second)
	d.mu.Lock()
	state, count := d.state, d.connectCount
	d.mu.Unlock()
	if state != Idle || count != 1 {
		t.Fatal("signed in again after the Disconnect", state, count)
	}
}

func TestDisconnectWhileThePortOpensBeforeTheStopDoesNotReconnect(t *testing.T) {
	// The port opens after the Disconnect said "disconnecting" but before it stops the tunnel
	// (it closes the connections first): still no connection.
	h := newHarness(t)
	t.Setenv("FAKE_DELAY", "0.5")
	h.cfg.StopGrace = 4
	h.cfg.ReadyTimeout = 10
	h.cfg.DemandWindow = 60
	h.cfg.IdleMinutes = 15
	h.cfg.MFA = "none"
	d := h.start(nil, func(d *Daemon) {
		closeAll := d.closeAll
		d.closeAll = func() {
			time.Sleep(1200 * time.Millisecond) // the port opens meanwhile
			closeAll()
		}
	})
	d.RequestConnect()
	waitFor(10*time.Second, func() bool { return len(h.pwLines()) > 0 })
	d.RequestDisconnect()
	waitState(t, d, Idle, 15*time.Second)
	time.Sleep(1500 * time.Millisecond)
	d.mu.Lock()
	state, count := d.state, d.connectCount
	d.mu.Unlock()
	if state != Idle || count != 1 {
		t.Fatal("a new attempt after the Disconnect", state, count)
	}
}

func TestStaleTokenFilesAreRemovedAtStart(t *testing.T) {
	h := newHarness(t)
	os.WriteFile(filepath.Join(h.tokenDir, "totp-old"), []byte("base32:OLD"), 0o600)
	h.start(nil)
	if _, err := os.Stat(filepath.Join(h.tokenDir, "totp-old")); err == nil {
		t.Fatal("totp-old left")
	}
}

func TestKeyringLocked(t *testing.T) {
	h := newHarness(t)
	h.passwordErr = &credentials.LockedError{Msg: "x"}
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	if _, m := d.snapshot(); m != messages.KeyringLocked {
		t.Fatal(m)
	}
}

// XE-L1: a store that is locked when saving (the Windows package's key not unsealed) says so in
// the user's language.
func TestKeyringLockedWhenSaving(t *testing.T) {
	h := newHarness(t)
	d := h.start(func(o *Options) {
		o.PasswordSetter = func(string) error { return &credentials.LockedError{Msg: "x"} }
	})
	if key, _ := i18n.Of(d.SetPassword("pw")).(pyjson.Object); key == nil || fmt.Sprint(key) != fmt.Sprint(i18n.T("msg.keyring_locked").JSON()) {
		t.Fatal(key)
	}
}

// TD-4: a keyring unlocked after the wait ran out: the next page load reads it once more,
// instead of every page failing until Try again.
func TestKeyringUnlockedLateIsReadAtTheNextPageLoad(t *testing.T) {
	h := newHarness(t)
	h.mu.Lock()
	h.passwordErr = &credentials.LockedError{Msg: "x"}
	h.mu.Unlock()
	var reads atomic.Int64
	d := h.start(func(o *Options) {
		o.PasswordGetter = func(context.Context) ([]byte, error) {
			reads.Add(1)
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.password, h.passwordErr
		}
	})
	readEOF(t, h.client(), 5*time.Second)
	waitState(t, d, Keyring)
	h.mu.Lock()
	h.passwordErr = nil // unlocked now
	h.mu.Unlock()
	echo(t, h.client(), "x")
	waitState(t, d, Connected)
	// Locked twice in a row: it waits for Try again, not one prompt per page load.
	d.RequestDisconnect()
	waitState(t, d, Idle)
	h.mu.Lock()
	h.passwordErr = &credentials.LockedError{Msg: "x"}
	h.mu.Unlock()
	readEOF(t, h.client(), 5*time.Second)
	waitState(t, d, Keyring)
	readEOF(t, h.client(), 5*time.Second)
	waitState(t, d, Keyring)
	n := reads.Load()
	readEOF(t, h.client(), 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	if got := reads.Load(); got != n {
		t.Fatalf("the keyring was asked %d more times", got-n)
	}
}

// No password store at all (Linux without the Secret Service): its own message, which says
// what to install; signing out, as for a locked keyring, would not help.
func TestNoPasswordStore(t *testing.T) {
	h := newHarness(t)
	h.passwordErr = &credentials.NoStoreError{Msg: "secret-tool: The name org.freedesktop.secrets was not provided by any .service files"}
	broken := func(string) error {
		return &credentials.NoStoreError{Msg: "Uni VPN could not be saved: secret-tool: x"}
	}
	d := h.start(func(o *Options) { o.PasswordSetter = broken })
	d.RequestConnect()
	waitState(t, d, Keyring)
	if _, m := d.snapshot(); m != messages.KeyringMissing {
		t.Fatal(m)
	}
	if key, _ := i18n.Of(d.SetPassword("pw")).(pyjson.Object); key == nil || fmt.Sprint(key) != fmt.Sprint(i18n.T("msg.keyring_missing").JSON()) {
		t.Fatal(key)
	}
}

func TestSetPasswordStoresAndConnects(t *testing.T) {
	h := newHarness(t)
	h.passwordErr = credentials.ErrPasswordMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	h.mu.Lock()
	h.passwordErr, h.password = nil, []byte("new")
	h.mu.Unlock()
	d.SetPassword("new")
	if !slices.Equal(h.stored, []string{"new"}) {
		t.Fatal(h.stored)
	}
	waitState(t, d, Connected)
}

func TestCiscoConnectingLaterPausesRunningTunnel(t *testing.T) {
	// Measured 2026-09-08: Cisco was connected while the tunnel was up, and uni-vpn kept
	// running because the check only happened while connecting.
	h := newHarness(t)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	h.cisco.Store(true)
	waitState(t, d, Blocked)
	if _, m := d.snapshot(); m != messages.Blocked {
		t.Fatal(m)
	}
	if !waitFor(3*time.Second, func() bool { return d.tunnelNow() == nil }) {
		t.Fatal("tunnel left")
	}
	time.Sleep(500 * time.Millisecond)
	if s, _ := d.snapshot(); s != Blocked {
		t.Fatal("without demand, blocked stays visible", s)
	}
	if len(h.pwLines()) != 1 {
		t.Fatal("no reconnect while Cisco is connected")
	}
	h.cisco.Store(false)
	waitState(t, d, Idle)
	d.RequestConnect()
	waitState(t, d, Connected)
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

func TestCiscoPauseClosesBrowserConnections(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	h.cisco.Store(true)
	waitState(t, d, Blocked)
	readEOF(t, c, 3*time.Second)
}

// The README suggests the Cisco client for large downloads: while it is connected, the rule
// still sends the listed websites here, and they open through Cisco instead of failing.
func TestListedWebsitesGoThroughCiscoWhileItIsConnected(t *testing.T) {
	h := newHarness(t)
	h.cisco.Store(true)
	if err := pac.WriteDomains(h.domainsPath, []string{"moodle.example.de"}); err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Blocked)
	if hosts := d.forwarder.Direct(); !slices.Contains(hosts, "moodle.example.de") {
		t.Fatal(hosts)
	}
	// Disconnect, then the next page load: Cisco is still there, and the website opens.
	d.RequestDisconnect()
	waitState(t, d, Idle)
	if _, ok := d.acquire(context.Background()); ok {
		t.Fatal("through the VPN")
	}
	if s, _ := d.snapshot(); s != Blocked || !slices.Contains(d.forwarder.Direct(), "moodle.example.de") {
		t.Fatal(s, d.forwarder.Direct())
	}
	h.cisco.Store(false)
	waitState(t, d, Connected)
	if hosts := d.forwarder.Direct(); slices.Contains(hosts, "moodle.example.de") {
		t.Fatal(hosts)
	}
}

func TestWindowsWithoutElevationExplainsInsteadOfStarting(t *testing.T) {
	h := newHarness(t)
	no := false
	d := h.start(func(o *Options) { o.Elevated = func() *bool { return &no } })
	d.RequestConnect()
	waitState(t, d, Error)
	if _, m := d.snapshot(); m != messages.NotElevated || h.pwLines() != nil {
		t.Fatal(m, h.pwLines())
	}
}

// SV-1: a standard account of a Mac without the guard of the proxy rule cannot switch the rule
// off while another account's program holds the port. It connects only after Repair, which sets
// the guard up with an administrator's password.
func TestUnguardedStandardMacAccountAsksForRepairInsteadOfStarting(t *testing.T) {
	h := newHarness(t)
	var unguarded atomic.Bool
	unguarded.Store(true)
	d := h.start(func(o *Options) { o.Unguarded = unguarded.Load })
	d.RequestConnect()
	waitState(t, d, Error)
	if _, m := d.snapshot(); m != messages.GuardMissing || m.Action != "repair" || h.pwLines() != nil {
		t.Fatal(m, h.pwLines())
	}
	unguarded.Store(false)
	d.RequestConnect()
	waitState(t, d, Connected)
}

func TestCiscoBlockedThenReleased(t *testing.T) {
	h := newHarness(t)
	h.cisco.Store(true)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Blocked)
	if h.pwLines() != nil {
		t.Fatal(h.pwLines())
	}
	h.cisco.Store(false)
	waitState(t, d, Connected)
}

func TestOfflineThenOnline(t *testing.T) {
	h := newHarness(t)
	h.probeResult.Store(false)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Offline)
	if h.pwLines() != nil {
		t.Fatal(h.pwLines())
	}
	h.probeResult.Store(true)
	waitState(t, d, Connected)
}

func TestOfflineAPageLoadLooksForTheNetworkAgain(t *testing.T) {
	// Wi-Fi comes back a few seconds after waking the laptop: the next page load gets through
	// instead of failing until the next try (retry_interval, 30 s).
	h := newHarness(t)
	h.cfg.RetryInterval = 30
	h.probeResult.Store(false)
	var probes atomic.Int64
	d := h.start(func(o *Options) {
		o.Probe = func(context.Context) bool { probes.Add(1); return h.probeResult.Load() }
	}, func(d *Daemon) { d.offlineRecheck = 1 })
	readEOF(t, h.client(), 3*time.Second)
	// A page with many requests probes once, not once for each.
	for range 5 {
		readEOF(t, h.client(), time.Second)
	}
	if s, _ := d.snapshot(); s != Offline || probes.Load() != 1 {
		t.Fatal(s, probes.Load())
	}
	time.Sleep(1200 * time.Millisecond)
	h.probeResult.Store(true)
	echo(t, h.client(), "x")
	if probes.Load() != 2 {
		t.Fatal(probes.Load())
	}
}

// Some universities' gateways cannot be reached from their own network (Halle, HS Flensburg):
// there the listed websites open directly instead of failing while the gateway is away.
func TestListedWebsitesGoDirectlyWhileTheGatewayCannotBeReached(t *testing.T) {
	h := newHarness(t)
	h.cfg.RetryInterval, h.cfg.Tick, h.cfg.DemandWindow = 30, 1, 60
	h.probeResult.Store(false)
	if err := pac.WriteDomains(h.domainsPath, []string{"uni-halle.de"}); err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if hosts := d.forwarder.Direct(); slices.Contains(hosts, "uni-halle.de") {
		t.Fatal(hosts)
	}
	d.RequestConnect()
	waitState(t, d, Offline)
	if hosts := d.forwarder.Direct(); !slices.Contains(hosts, "uni-halle.de") {
		t.Fatal(hosts)
	}
	h.probeResult.Store(true)
	sleepThenUse(t, h)
	waitState(t, d, Connected, 3*time.Second)
	if hosts := d.forwarder.Direct(); slices.Contains(hosts, "uni-halle.de") {
		t.Fatal(hosts)
	}
}

// A website opened directly meanwhile goes through the VPN once it is up: the browser would
// otherwise keep its connection and the website's off-campus version.
func TestWebsitesOpenedDirectlyCloseOnceConnected(t *testing.T) {
	h := newHarness(t)
	h.cfg.RetryInterval, h.cfg.Tick, h.cfg.DemandWindow = 30, 1, 60
	h.probeResult.Store(false)
	var closed atomic.Int64
	d := h.start(nil, func(d *Daemon) { d.closeDirect = func() { closed.Add(1) } })
	d.RequestConnect()
	waitState(t, d, Offline)
	if closed.Load() != 0 {
		t.Fatal(closed.Load())
	}
	h.probeResult.Store(true)
	sleepThenUse(t, h)
	waitState(t, d, Connected, 3*time.Second)
	if !waitFor(2*time.Second, func() bool { return closed.Load() == 1 }) {
		t.Fatal(closed.Load())
	}
}

// A campus whose network drops what goes to its own gateway (Halle): once two looks found no
// gateway, the listed websites go directly at once instead of waiting for each new look, also
// after the loop rested for want of use. A resume is a new place, where page loads wait again,
// and so is the time long after the last look.
func TestCampusWithoutItsGatewayDoesNotWaitForEachLook(t *testing.T) {
	h := newHarness(t)
	h.cfg.RetryInterval = 30
	if err := pac.WriteDomains(h.domainsPath, []string{"uni-halle.de"}); err != nil {
		t.Fatal(err)
	}
	var probes atomic.Int64
	d := h.start(func(o *Options) {
		o.Probe = func(ctx context.Context) bool {
			probes.Add(1)
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
			}
			return false
		}
	}, func(d *Daemon) { d.offlineRecheck = 0.2 })
	quick := func() bool {
		t.Helper()
		started := time.Now()
		if _, ok := d.acquire(context.Background()); ok {
			t.Fatal("through the VPN")
		}
		return time.Since(started) < 300*time.Millisecond
	}
	d.RequestConnect()
	waitState(t, d, Offline, 3*time.Second)
	// One look found nothing (Wi-Fi a few seconds after waking the laptop): a page load waits.
	time.Sleep(300 * time.Millisecond)
	if quick() {
		t.Fatal("did not wait for the second look")
	}
	time.Sleep(300 * time.Millisecond)
	if !quick() {
		t.Fatal("waited for the third look")
	}
	if !waitFor(time.Second, func() bool { return probes.Load() == 3 }) {
		t.Fatal(probes.Load()) // it runs meanwhile, and finds the gateway once it answers
	}
	d.RequestDisconnect()
	waitState(t, d, Idle, 3*time.Second)
	if !quick() || !slices.Contains(d.forwarder.Direct(), "uni-halle.de") {
		t.Fatal("waited after resting", d.forwarder.Direct())
	}
	// Long after the last look (a phone, whose screen going off is no resume, carried home):
	// a page load waits for the next.
	d.RequestDisconnect()
	waitState(t, d, Idle, 3*time.Second)
	d.mu.Lock()
	d.awayFor = 0.001
	d.mu.Unlock()
	if hosts := d.forwarder.Direct(); slices.Contains(hosts, "uni-halle.de") || quick() {
		t.Fatal("did not wait long after the last look", hosts)
	}
	d.mu.Lock()
	d.awayFor = 600
	d.mu.Unlock()
	h.wallOffset.Store(120) // the laptop slept
	if !waitFor(3*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.offlineRun == 0
	}) {
		t.Fatal("no resume")
	}
	time.Sleep(1200 * time.Millisecond) // the look the resume started
	if quick() {
		t.Fatal("did not wait after a resume")
	}
}

// A dock or an iPhone plugged in later brings a new network service on macOS: the core looks
// for one at the start and again every few minutes.
func TestNewNetworkServicesGetTheRule(t *testing.T) {
	h := newHarness(t)
	h.start(nil)
	deadline := time.Now().Add(5 * time.Second)
	for h.covered.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := h.covered.Load(); n < 2 {
		t.Fatal(n)
	}
}

// sleepThenUse: the laptop slept for two minutes, and a page load right after the wake asks
// for the tunnel, before the core notices the sleep (h.cfg.Tick 1, a long demand window). A Connect from before the
// sleep no longer counts after it.
func sleepThenUse(t *testing.T, h *harness) {
	h.wallOffset.Store(120)
	readEOF(t, h.client(), 3*time.Second)
}

func TestOfflineResumeLooksForTheNetworkAgain(t *testing.T) {
	h := newHarness(t)
	h.cfg.RetryInterval, h.cfg.Tick, h.cfg.DemandWindow = 30, 1, 60
	h.probeResult.Store(false)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Offline)
	h.probeResult.Store(true)
	sleepThenUse(t, h)
	waitState(t, d, Connected, 3*time.Second)
}

// GW-2: a gateway its university switched off (Texas A&M from 2026-12-23) says so, not
// "No internet" for ever.
func TestRetiredGatewayIsNotNoInternet(t *testing.T) {
	h := newHarness(t)
	h.cfg.Host = "connect.tamu.edu"
	h.probeResult.Store(false)
	h.wallOffset.Store(int64(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Unix() - time.Now().Unix()))
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Error)
	if _, m := d.snapshot(); m != messages.GatewayRetired {
		t.Fatal(m)
	}
}

// ... but not before the day in Texas: at 21:00 on the 22nd there (04:00 on the 23rd in Germany)
// a gateway that does not answer is still "No internet".
func TestRetiringGatewayBeforeItsDayIsNoInternet(t *testing.T) {
	h := newHarness(t)
	h.cfg.Host = "connect.tamu.edu"
	h.probeResult.Store(false)
	h.wallOffset.Store(int64(time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC).Unix() - time.Now().Unix()))
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Offline)
	if _, m := d.snapshot(); m != messages.Offline {
		t.Fatal(m)
	}
}

func TestResumeDuringABackOffTriesAgainNow(t *testing.T) {
	// The gateway failed before the laptop slept: after the resume (another network, maybe) the
	// next attempt is made now, not at the end of the back-off, which the sleep did not shorten.
	h := newHarness(t)
	h.cfg.Backoff, h.cfg.Tick, h.cfg.DemandWindow = []float64{120}, 1, 60
	t.Setenv("FAKE_MODE", "gateway_503")
	d := h.start(nil)
	d.RequestConnect()
	if !waitFor(4*time.Second, func() bool { s, _ := d.snapshot(); return s == Error && len(h.pwLines()) == 1 }) {
		s, m := d.snapshot()
		t.Fatal(s, m, h.pwLines())
	}
	sleepThenUse(t, h)
	if !waitFor(4*time.Second, func() bool { return len(h.pwLines()) >= 2 }) {
		s, m := d.snapshot()
		t.Fatal(s, m, h.pwLines())
	}
}

func TestNonSocksConnectionDoesNotSignIn(t *testing.T) {
	// A web page's <img src="http://127.0.0.1:1080/pixel.gif">.
	h := newHarness(t)
	d := h.start(nil)
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.cfg.SocksPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("GET /pixel.gif HTTP/1.1\r\nHost: 127.0.0.1:1080\r\n\r\n"))
	readEOF(t, c, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	if s, _ := d.snapshot(); s != Idle || h.pwLines() != nil {
		t.Fatal(s, h.pwLines())
	}
	echo(t, h.client(), "x")
}

func TestProbeAsksTheGatewayOfTheCurrentAccount(t *testing.T) {
	// The service started with Heidelberg's defaults, then the assistant set up another one.
	var mu sync.Mutex
	var asked []string
	t.Cleanup(func() { probe = DefaultProbe }) // after the daemon stopped (cleanups run last first)
	probe = func(_ context.Context, host string, _ time.Duration) bool {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, host)
		return true
	}
	h := newHarness(t)
	h.cfg.User = ""
	d := h.start(func(o *Options) {
		o.ConfigError, o.ConfigPath, o.NeedsSetup = "missing", filepath.Join(t.TempDir(), "config.toml"), true
		o.Probe = nil
	})
	if err := d.CompleteSetup("ab123", "pw", "", "other",
		[]config.Setting{{Key: "host", Value: "vpn.example.edu"}, {Key: "mfa", Value: "none"}}); err != nil {
		t.Fatal(err)
	}
	waitState(t, d, Connected)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(asked, []string{"vpn.example.edu"}) {
		t.Fatal(asked)
	}
}

func TestDefaultProbe(t *testing.T) {
	// A "Not listed" gateway on its own port.
	gateway := httptest.NewTLSServer(http.NotFoundHandler())
	defer gateway.Close()
	if DefaultProbe(context.Background(), gateway.Listener.Addr().String(), 3*time.Second) {
		t.Fatal("a certificate nobody trusts (a captive portal's) counts as online")
	}
	probeRoots = x509.NewCertPool()
	probeRoots.AddCert(gateway.Certificate())
	defer func() { probeRoots = nil }()
	if !DefaultProbe(context.Background(), gateway.Listener.Addr().String(), 3*time.Second) {
		t.Fatal(gateway.Listener.Addr())
	}
	// No TLS at all (a captive portal), or nothing there: offline.
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := plain.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("HTTP/1.1 302 Found\r\nLocation: http://portal.example/\r\n\r\n"))
			c.Close()
		}
	}()
	host := plain.Addr().String()
	if DefaultProbe(context.Background(), host, 3*time.Second) {
		t.Fatal(host)
	}
	plain.Close()
	if DefaultProbe(context.Background(), host, 3*time.Second) {
		t.Fatal(host)
	}
}

func TestMissingOpenconnectBinary(t *testing.T) {
	h := newHarness(t)
	h.cfg.OpenConnect = "/nonexistent/openconnect"
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Error)
	if _, m := d.snapshot(); m != messages.ProgramMissing {
		t.Fatal(m)
	}
	if statusValue(t, d, "action") != "repair" {
		t.Fatal(statusValue(t, d, "action"))
	}
}

func TestConfigErrorDaemon(t *testing.T) {
	h := newHarness(t)
	d := h.start(func(o *Options) { o.ConfigError = "config.toml line 2: broken" })
	if s, m := d.snapshot(); s != Error || m != messages.SettingsBroken {
		t.Fatal(s, m)
	}
	if statusValue(t, d, "setup_needed") != true {
		t.Fatal("setup_needed")
	}
	if _, ok := d.acquire(context.Background()); ok {
		t.Fatal("acquired")
	}
}

// --- Self repair ---------------------------------------------------------------------

func TestPortInUseIsRetriedUntilItIsFree(t *testing.T) {
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if s, m := d.snapshot(); s != Error || m != messages.PortInUse {
		blocker.Close()
		t.Fatal(s, m)
	}
	blocker.Close()
	waitState(t, d, Idle)
	if _, m := d.snapshot(); m != messages.NotConnected || d.forwarder.Addr() == nil {
		t.Fatal(m)
	}
	echo(t, h.client(), "hello")
}

func TestStatusPortTakenIsRetriedUntilItIsFree(t *testing.T) {
	// Fast user switching: the other account's uni-vpn holds the port until it signs out.
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if d.HTTP() != nil {
		blocker.Close()
		t.Fatal("bound a taken port")
	}
	blocker.Close()
	if !waitFor(3*time.Second, func() bool { return d.HTTP() != nil }) {
		t.Fatal("status port not bound again")
	}
	if r := h.http("GET", "/status.json", nil, ""); r.status != 200 {
		t.Fatal(r.status)
	}
}

func TestConnectWhileThePortIsTakenStartsNoTunnel(t *testing.T) {
	// Another proxy holds the browsers' port and the user presses Connect anyway: a tunnel
	// nobody can reach, and port_in_use would turn into "not connected" while it runs.
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	d.RequestConnect()
	time.Sleep(500 * time.Millisecond)
	if s, m := d.snapshot(); s != Error || m != messages.PortInUse || h.pwLines() != nil || d.tunnelNow() != nil {
		blocker.Close()
		t.Fatal(s, m, h.pwLines())
	}
	blocker.Close()
	waitState(t, d, Idle)
	d.RequestConnect()
	waitState(t, d, Connected)
	echo(t, h.client(), "hello")
}

func TestSetupAfterABrokenConfigKeepsTheOldFile(t *testing.T) {
	h := newHarness(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(cfgPath, []byte("user = \"ab1\"\nthis is not toml\n"), 0o600)
	d := h.start(func(o *Options) { o.ConfigError, o.ConfigPath = "line 2: broken", cfgPath })
	if statusValue(t, d, "setup_needed") != true {
		t.Fatal("setup_needed")
	}
	if err := d.CompleteSetup("cd234", "pw", "base32:GEZDGNBVGY3TQOJQ", "heidelberg", nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(cfgPath + ".broken"); !strings.Contains(string(data), "this is not toml") {
		t.Fatalf("%q", data)
	}
	written, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// The daemon keeps listening where it did, so the new file names the same ports.
	if written.User != "cd234" || written.SocksPort != h.cfg.SocksPort || written.HTTPPort != h.cfg.HTTPPort {
		t.Fatal(written.User, written.SocksPort, written.HTTPPort)
	}
	if statusValue(t, d, "setup_needed") != false {
		t.Fatal("setup_needed")
	}
	waitState(t, d, Connected)
}

// --- Repair -------------------------------------------------------------------------

type fakeProcess struct {
	done chan struct{}
	code int
}

func newFakeProcess() *fakeProcess { return &fakeProcess{done: make(chan struct{})} }

func (p *fakeProcess) Poll() (int, bool) {
	select {
	case <-p.done:
		return p.code, true
	default:
		return 0, false
	}
}

func (p *fakeProcess) Wait() int {
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
	}
	return p.code
}

func (p *fakeProcess) finish(code int) {
	p.code = code
	close(p.done)
}

func (d *Daemon) forceSet(state State, message messages.Message) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.set(state, message)
}

func TestRepairRunsTheInstallerAndReportsAFailure(t *testing.T) {
	h := newHarness(t)
	process := newFakeProcess()
	starts := 0
	d := h.start(func(o *Options) {
		o.RepairStart = func() (Process, error) { starts++; return process, nil }
	})
	d.forceSet(Error, messages.ProgramMissing)
	if statusValue(t, d, "action") != "repair" {
		t.Fatal()
	}
	d.StartRepair()
	d.StartRepair() // a second click while it runs starts nothing
	if starts != 1 {
		t.Fatal(starts)
	}
	if _, m := d.snapshot(); m != messages.Repairing || statusValue(t, d, "repairing") != true ||
		statusValue(t, d, "action") != nil {
		t.Fatal(m)
	}
	process.finish(1)
	waitFor(3*time.Second, func() bool { _, m := d.snapshot(); return m == messages.RepairFailed })
	if _, m := d.snapshot(); m != messages.RepairFailed || statusValue(t, d, "repairing") != false ||
		statusValue(t, d, "action") != "repair" {
		t.Fatal(m)
	}
}

func TestPackageOffersNoRepair(t *testing.T) {
	platform.Packaged = true
	t.Cleanup(func() { platform.Packaged = false })
	d := newHarness(t).start(nil)
	// Nor a text that says to click it: there a start fails only for want of a free local port.
	for _, m := range []messages.Message{messages.StartFailed, messages.ProgramMissing} {
		d.forceSet(Error, m)
		if statusValue(t, d, "message_id") != "port_in_use" || statusValue(t, d, "action") != nil {
			t.Fatal(m.ID, statusValue(t, d, "message_id"), statusValue(t, d, "action"))
		}
	}
	d.forceSet(Error, messages.PasswordMissing)
	if statusValue(t, d, "action") != "password" {
		t.Fatal(statusValue(t, d, "action"))
	}
}

func TestRepairWithAMissingProgramSaysToDownloadAgain(t *testing.T) {
	// Setup cannot bring back openconnect: no Repair button that would only fail again.
	h := newHarness(t)
	process := newFakeProcess()
	d := h.start(func(o *Options) { o.RepairStart = func() (Process, error) { return process, nil } })
	d.forceSet(Error, messages.ProgramMissing)
	d.StartRepair()
	process.finish(messages.ReinstallNeededExit)
	waitFor(3*time.Second, func() bool { _, m := d.snapshot(); return m != messages.Repairing })
	if state, m := d.snapshot(); state != Error || m != messages.ReinstallNeeded ||
		statusValue(t, d, "message_id") != "reinstall_needed" || statusValue(t, d, "action") != nil {
		t.Fatal(state, m)
	}
}

func TestRepairWithAMissingProgramKeepsSayingSo(t *testing.T) {
	// Until the service restarts, each attempt finds the program missing again (one while
	// Repair runs, Connect after it): still no Repair button.
	h := newHarness(t)
	h.cfg.OpenConnect = "/nonexistent/openconnect"
	process := newFakeProcess()
	d := h.start(func(o *Options) { o.RepairStart = func() (Process, error) { return process, nil } })
	attempt := func() {
		d.RequestConnect()
		waitFor(3*time.Second, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return !d.loopRunning })
	}
	attempt()
	d.StartRepair()
	attempt()
	process.finish(messages.ReinstallNeededExit)
	if !waitFor(3*time.Second, func() bool { _, m := d.snapshot(); return m == messages.ReinstallNeeded }) {
		t.Fatal(d.snapshot())
	}
	attempt()
	if state, m := d.snapshot(); state != Error || m != messages.ReinstallNeeded || statusValue(t, d, "action") != nil {
		t.Fatal(state, m)
	}
}

func TestConnectDuringARepairKeepsRepairingAndItsFailure(t *testing.T) {
	// Connect (or a browser) while Repair runs finds the program missing again: the app still
	// says "Repairing", and a failed Repair is still told.
	h := newHarness(t)
	h.cfg.OpenConnect = "/nonexistent/openconnect"
	process := newFakeProcess()
	d := h.start(func(o *Options) { o.RepairStart = func() (Process, error) { return process, nil } })
	d.forceSet(Error, messages.ProgramMissing)
	d.StartRepair()
	d.RequestConnect()
	waitFor(3*time.Second, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return !d.loopRunning })
	if _, m := d.snapshot(); m != messages.ProgramMissing || statusValue(t, d, "message_id") != "repairing" ||
		statusValue(t, d, "action") != nil {
		t.Fatal(m, statusValue(t, d, "message_id"))
	}
	process.finish(1)
	if !waitFor(3*time.Second, func() bool { _, m := d.snapshot(); return m == messages.RepairFailed }) {
		t.Fatal(d.snapshot())
	}
	if statusValue(t, d, "action") != "repair" {
		t.Fatal(statusValue(t, d, "action"))
	}
}

func TestRepairThatCannotStartSaysSo(t *testing.T) {
	h := newHarness(t)
	d := h.start(func(o *Options) {
		o.RepairStart = func() (Process, error) { return nil, &notFoundError{"powershell.exe"} }
	})
	d.forceSet(Error, messages.ProgramMissing)
	d.StartRepair()
	if _, m := d.snapshot(); m != messages.RepairFailed || statusValue(t, d, "action") != "repair" {
		t.Fatal(m)
	}
}

func TestRepairThatSucceedsWithoutARestartClearsTheError(t *testing.T) {
	h := newHarness(t)
	process := newFakeProcess()
	d := h.start(func(o *Options) { o.RepairStart = func() (Process, error) { return process, nil } })
	d.forceSet(Error, messages.NotElevated)
	d.StartRepair()
	process.finish(0)
	waitState(t, d, Idle)
	if _, m := d.snapshot(); m != messages.NotConnected {
		t.Fatal(m)
	}
}

// --- Profiles ------------------------------------------------------------------------

func profileHarness(t *testing.T) (*harness, string) {
	h := newHarness(t)
	args := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_ARGS_FILE", args)
	return h, args
}

func lastArgs(t *testing.T, path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var args []string
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &args); err != nil {
		t.Fatal(err)
	}
	return args
}

func TestWithoutTOTPNoSecretIsRead(t *testing.T) {
	h, args := profileHarness(t)
	h.cfg.MFA = "none"
	h.totpErr = credentials.ErrTotpMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	if !slices.Equal(h.pwLines(), []string{"pw-s3cret"}) {
		t.Fatal(h.pwLines())
	}
	if _, err := os.Stat(h.tokenfile); err == nil {
		t.Fatal("token file")
	}
	for _, a := range lastArgs(t, args) {
		if strings.HasPrefix(a, "--token") {
			t.Fatal(a)
		}
	}
}

func TestSAMLIsRefusedBeforeAnythingStarts(t *testing.T) {
	h, args := profileHarness(t)
	h.cfg.MFA = "saml"
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m != messages.SAMLRequired || h.pwLines() != nil {
		t.Fatal(m)
	}
	if _, err := os.Stat(args); err == nil {
		t.Fatal("openconnect started")
	}
}

func TestTOTPAppendSendsPasswordAndCodeInOneLine(t *testing.T) {
	h, _ := profileHarness(t)
	h.cfg.MFA = "totp_append"
	var d *Daemon
	d = h.start(func(o *Options) {
		o.TunnelFactory = func() (Tunnel, error) {
			tun, err := d.makeTunnel()
			if err == nil {
				tun.(*tunnel.Tunnel).TOTPCode = func(string, time.Time) (string, error) { return "123456", nil }
			}
			return tun, err
		}
	})
	d.RequestConnect()
	waitState(t, d, Connected)
	if !slices.Equal(h.pwLines(), []string{"pw-s3cret123456"}) {
		t.Fatal(h.pwLines())
	}
	if _, err := os.Stat(h.tokenfile); err == nil {
		t.Fatal("token file")
	}
}

func TestTOTPAppendWithoutASecretIsReportedLikeAMissingOne(t *testing.T) {
	h, _ := profileHarness(t)
	h.cfg.MFA = "totp_append"
	h.totp = []byte("  ")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Keyring)
	if _, m := d.snapshot(); m != messages.TOTPMissing || h.pwLines() != nil {
		t.Fatal(m, h.pwLines())
	}
}

func TestTOTPAppendWithAMalformedSecretIsAFinalAuthFailure(t *testing.T) {
	h, _ := profileHarness(t)
	h.cfg.MFA = "totp_append"
	h.totp = []byte("base32:!!!")
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, AuthFailed)
	if _, m := d.snapshot(); m != messages.TOTPUnusable || d.tunnelNow() != nil || h.pwLines() != nil {
		t.Fatal(m)
	}
}

func TestDuoPushSendsPushAndNeedsNoSecret(t *testing.T) {
	h, args := profileHarness(t)
	h.cfg.MFA = "duo_push"
	h.totpErr = credentials.ErrTotpMissing
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	if !slices.Equal(h.pwLines(), []string{"pw-s3cret", "push"}) {
		t.Fatal(h.pwLines())
	}
	if slices.Contains(lastArgs(t, args), "--non-inter") {
		t.Fatal("--non-inter")
	}
}

func TestProfileFlagsReachOpenconnect(t *testing.T) {
	h, args := profileHarness(t)
	h.cfg.Authgroup, h.cfg.UsernameSuffix = "staff-net", "@staff-net.ethz.ch"
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Connected)
	got := lastArgs(t, args)
	if !slices.Contains(got, "--authgroup=staff-net") || !slices.Contains(got, "--user=u@staff-net.ethz.ch") {
		t.Fatal(got)
	}
}

func TestOTPWaitOnlyWithTOTP(t *testing.T) {
	h, _ := profileHarness(t)
	h.cfg.MFA = "none"
	d := h.start(nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastOTPStep, d.hasOTPStep = 1000/30, true
	if d.realOTPWait(1000) != 0 {
		t.Fatal()
	}
}

func TestStatusNamesUniversityAndSecondFactor(t *testing.T) {
	h, _ := profileHarness(t)
	h.cfg.DefaultDomains = []string{"intranet.example.edu"}
	d := h.start(nil)
	for key, want := range map[string]any{"university": "heidelberg", "university_name": "Heidelberg University",
		"mfa": "totp_field", "mfa_portal_url": "https://mfa.uni-heidelberg.de/"} {
		if got := statusValue(t, d, key); got != want {
			t.Fatal(key, got)
		}
	}
	if len(statusValue(t, d, "mfa_steps").([]string)) == 0 {
		t.Fatal("mfa_steps")
	}
	if got := statusValue(t, d, "domains").([]string); !slices.Equal(got, []string{"intranet.example.edu"}) {
		t.Fatal("no domains.txt: the profile's defaults", got)
	}
	if p, _ := d.PAC(); !strings.Contains(p, "intranet.example.edu") {
		t.Fatal(p)
	}
}

// Settings, Username of a "Not listed" account: the assistant sends back what status.json says
// about the gateway, so the account keeps its second factor and groups.
func TestStatusCarriesTheGatewayOfANotListedAccount(t *testing.T) {
	h := newHarness(t)
	h.cfg.User = ""
	path := filepath.Join(t.TempDir(), "config.toml")
	d := h.start(func(o *Options) { o.ConfigError, o.ConfigPath, o.NeedsSetup = "missing", path, true })
	gateway := []config.Setting{{Key: "host", Value: "vpn.example.edu"}, {Key: "mfa", Value: "totp_field"},
		{Key: "usergroup", Value: "staff"}, {Key: "authgroup", Value: "Staff-2FA"}}
	if err := d.CompleteSetup("ab123", "pw", "base32:GEZDGNBVGY3TQOJQ", "other", gateway); err != nil {
		t.Fatal(err)
	}
	if name := statusValue(t, d, "university_name"); name != "vpn.example.edu" {
		t.Fatal("the gateway, not \"Other university\" in English:", name)
	}
	var again []config.Setting
	for _, s := range gateway {
		again = append(again, config.Setting{Key: s.Key, Value: statusValue(t, d, s.Key)})
	}
	if err := d.CompleteSetup("cd456", "pw", "base32:GEZDGNBVGY3TQOJQ", "other", again); err != nil {
		t.Fatal(err)
	}
	if got, err := config.Overrides(path); err != nil || !slices.Equal(got, gateway) {
		t.Fatal(got, err)
	}
}

// --- Status ------------------------------------------------------------------------

func TestStatusKeys(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	s, _ := d.Status()
	for _, key := range []string{"protocol", "version", "state", "message", "since", "host", "user", "socks_port",
		"http_port", "active_connections", "bytes_in", "bytes_out", "last_error", "log_tail"} {
		if _, ok := s.Get(key); !ok {
			t.Fatal(key)
		}
	}
	if v, _ := s.Get("protocol"); v != 1 {
		t.Fatal(v)
	}
	if v, _ := s.Get("state"); v != "idle" {
		t.Fatal(v)
	}
}

// The keys and their order are those of daemon.py's status(), then the Go core's own (sync, enroll,
// usergroup, authgroup, instance, tries_over); values Python would write the same.
func TestStatusKeyOrderLikePython(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	s, _ := d.Status()
	var keys []string
	for _, m := range s {
		keys = append(keys, m.Key)
	}
	want := []string{"protocol", "version", "commit", "auto_update", "count_setup", "language", "update_pending", "state", "message",
		"message_id", "message_t", "action", "since", "host", "user", "university", "university_name", "mfa", "mfa_portal_url",
		"mfa_steps", "socks_port", "http_port", "idle_minutes", "active_connections", "bytes_in", "bytes_out",
		"connects", "last_error", "domains", "pac_url", "pac_refresh", "log_tail", "setup_needed", "repairing",
		"busy", "error_kind", "platform", "elevated", "sync", "enroll", "usergroup", "authgroup", "instance", "tries_over"}
	if !slices.Equal(keys, want) {
		t.Fatal(keys)
	}
	text := string(pyjson.Marshal(s))
	for _, part := range []string{`"commit": null`, `"update_pending": null`, `"message_id": "not_connected"`,
		`"action": null`, `"idle_minutes": 0.05`, `"last_error": null`, `"error_kind": null`, `"elevated": null`} {
		if !strings.Contains(text, part) {
			t.Fatal(part, text)
		}
	}
}

func TestResumeTriggersReconnect(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	if s, _ := d.snapshot(); s != Connected {
		t.Fatal(s)
	}
	h.wallOffset.Store(120)
	time.Sleep(400 * time.Millisecond)
	if !strings.Contains(h.logs.String(), "Resume detected, reconnecting the tunnel") {
		t.Fatal(h.logs.String())
	}
	// The old tunnel is gone and the browser connection was closed. The use before the sleep
	// does not sign in again ...
	readEOF(t, c, 3*time.Second)
	waitState(t, d, Idle)
	time.Sleep(300 * time.Millisecond)
	if len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines())
	}
	// ... the browser asking again after the wake does.
	echo(t, h.client(), "y")
	waitState(t, d, Connected)
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

// SW-2: a short sleep keeps the tunnel: openconnect reconnects with its session's cookie
// (SIGUSR2), as on the phones, and the next page needs no new sign-in (a Duo push).
func TestResumeReconnectsWithTheSessionsCookie(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.wallOffset.Add(120) // two minutes with the lid closed
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "CSTP connected") }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	echo(t, h.client(), "y")
	if s, _ := d.snapshot(); s != Connected || len(h.pwLines()) != 1 {
		t.Fatal(s, h.pwLines())
	}
}

// ... a reconnect that does not come back in time ends as the old teardown did, and the next
// use signs in again.
func TestResumeTearsDownATunnelThatDoesNotComeBack(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	t.Setenv("FAKE_RECONNECT", "hang")
	defer func(w time.Duration) { resumeWait = w }(resumeWait)
	resumeWait = time.Second
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.wallOffset.Add(120)
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "SIGUSR2 received") }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	waitState(t, d, Idle, 4*time.Second)
	if _, m := d.snapshot(); m != messages.NotConnected || len(h.pwLines()) != 1 {
		t.Fatal(m, h.pwLines())
	}
	echo(t, h.client(), "y")
	if len(h.pwLines()) != 2 {
		t.Fatal(h.pwLines())
	}
}

// ... a wake before the network is back: openconnect's first try fails and it waits 10 s, then
// 20 s. Once the gateway answers again the core asks it to reconnect now, so the session is back
// without a sign-in and without the teardown.
func TestResumeAsksAgainOnceTheNetworkIsBack(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	t.Setenv("FAKE_RECONNECT", "hang_once")
	defer func(w time.Duration) { resumeWait = w }(resumeWait)
	resumeWait = 8 * time.Second
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.probeResult.Store(false) // Wi-Fi not back yet
	h.wallOffset.Add(120)
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "Network is unreachable") }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	time.Sleep(1500 * time.Millisecond)
	h.probeResult.Store(true)
	if !waitFor(4*time.Second, func() bool { return strings.Contains(h.logs.String(), "Tunnel back after the wake") }) {
		t.Fatal("not back once the network was", h.logs.String())
	}
	if strings.Contains(h.logs.String(), "tearing it down") || len(h.pwLines()) != 1 {
		t.Fatal(h.pwLines(), h.logs.String())
	}
	echo(t, h.client(), "y")
	if s, _ := d.snapshot(); s != Connected || len(h.pwLines()) != 1 {
		t.Fatal(s, h.pwLines())
	}
}

// ... a second wake while the first one's reconnect is still pending gets its own resumeWait:
// the first wake's timer does not tear down the tunnel the second wake asked back.
func TestResumeSecondWakeGetsItsOwnWait(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	t.Setenv("FAKE_RECONNECT", "hang")
	defer func(w time.Duration) { resumeWait = w }(resumeWait)
	resumeWait = 3 * time.Second
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.wallOffset.Add(120) // wake 1
	if !waitFor(3*time.Second, func() bool { return strings.Count(h.logs.String(), "SIGUSR2 received") == 1 }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	time.Sleep(2 * time.Second)
	h.wallOffset.Add(120) // wake 2, 2 s later
	wake2 := time.Now()
	if !waitFor(3*time.Second, func() bool { return strings.Count(h.logs.String(), "SIGUSR2 received") == 2 }) {
		t.Fatal("no second reconnect", h.logs.String())
	}
	if !waitFor(6*time.Second, func() bool { return strings.Contains(h.logs.String(), "tearing it down") }) {
		t.Fatal("no teardown")
	}
	if after := time.Since(wake2); after < 2500*time.Millisecond {
		t.Fatalf("torn down %.1f s after the second wake (resumeWait %v)", after.Seconds(), resumeWait)
	}
}

// ... and one whose cookie expired during the sleep goes idle without an error and without a
// sign-in nobody asked for (RA-1).
func TestResumeWithAnExpiredCookieGoesIdle(t *testing.T) {
	h := newHarness(t)
	h.cfg.IdleMinutes = 15
	t.Setenv("FAKE_RECONNECT", "rejected")
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.wallOffset.Add(120)
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "Cookie was rejected") }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	waitState(t, d, Idle, 3*time.Second)
	time.Sleep(500 * time.Millisecond)
	if _, m := d.snapshot(); m != messages.NotConnected || len(h.pwLines()) != 1 {
		t.Fatal(m, h.pwLines())
	}
}

// SW-5: the teardown after a long sleep is not the user's Disconnect click.
func TestResumeTeardownIsNotADisconnectClick(t *testing.T) {
	h := newHarness(t)
	h.cfg.IdleMinutes = 15
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.wallOffset.Add(3600) // longer asleep than the idle limit
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "Resume detected (") }) {
		t.Fatal("resume not seen")
	}
	waitState(t, d, Idle, 3*time.Second)
	if _, m := d.snapshot(); m != messages.NotConnected {
		t.Fatal(m)
	}
}

// RA-1: the demand window left over from before a sleep signs in again on each wake (a Mac's
// dark wakes every hour), and each sign-in renewed it for the next wake.
func TestResumeWithoutUseDoesNotSignInAgain(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	if !waitFor(time.Second, func() bool { return d.forwarder.Active() == 0 }) {
		t.Fatal("active", d.forwarder.Active())
	}
	for i := 1; i <= 3; i++ {
		h.wallOffset.Add(3600) // an hour asleep
		if !waitFor(3*time.Second, func() bool { return strings.Count(h.logs.String(), "Resume detected (") == i }) {
			t.Fatalf("resume %d not seen", i)
		}
		waitState(t, d, Idle)
		time.Sleep(300 * time.Millisecond)
		if n := len(h.pwLines()); n != 1 {
			t.Fatalf("resume %d: %d sign-ins", i, n)
		}
	}
}

// A browser that asks right after the wake, before the core notices the sleep, keeps its
// demand: the tunnel stays, reconnected with its session, without another sign-in (SW-2).
func TestResumeKeepsUseAfterTheWake(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes, h.cfg.Tick = 60, 15, 1
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	time.Sleep(1500 * time.Millisecond) // a tick after the use
	h.wallOffset.Add(3600)
	c = h.client()
	echo(t, c, "y")
	c.Close()
	if !waitFor(3*time.Second, func() bool { return strings.Count(h.logs.String(), "Resume detected (") == 1 }) {
		t.Fatal("resume not seen")
	}
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "CSTP connected") }) {
		t.Fatal("no reconnect", h.logs.String())
	}
	echo(t, h.client(), "z")
	if s, _ := d.snapshot(); s != Connected || len(h.pwLines()) != 1 {
		t.Fatal(s, h.pwLines())
	}
}

// TD-1: a Connect from before the sleep that never reached a verdict (a Duo push not approved
// before the lid closed) does not sign in again at each wake.
func TestResumeDropsAConnectFromBeforeTheSleep(t *testing.T) {
	h := newHarness(t)
	h.cfg.MFA = "duo_push"
	h.cfg.DemandWindow, h.cfg.IdleMinutes, h.cfg.ReadyTimeout = 60, 15, 60
	t.Setenv("FAKE_MODE", "never_ready")
	d := h.start(nil)
	d.RequestConnect()
	if !waitFor(3*time.Second, func() bool { return len(h.pwLines()) >= 1 }) {
		t.Fatal("no sign-in", h.pwLines())
	}
	for i := 1; i <= 3; i++ {
		h.wallOffset.Add(3600) // an hour asleep
		if !waitFor(3*time.Second, func() bool { return strings.Count(h.logs.String(), "Resume detected (") == i }) {
			t.Fatalf("resume %d not seen", i)
		}
		time.Sleep(1500 * time.Millisecond)
		if n := len(h.pwLines()); n != 1 {
			t.Fatalf("wake %d: %d sign-ins, state %s", i, n, d.StateName())
		}
	}
	// A click after the wake still counts.
	d.RequestConnect()
	if !waitFor(3*time.Second, func() bool { return len(h.pwLines()) == 2 }) {
		t.Fatal("a click after the wake did not sign in", h.pwLines())
	}
}

// TD-1: Connect clicked while offline, then the lid closed: the wake in the next place does
// not sign in for it.
func TestResumeDropsAConnectWhileOffline(t *testing.T) {
	h := newHarness(t)
	h.cfg.MFA = "duo_push"
	h.cfg.DemandWindow, h.cfg.IdleMinutes, h.cfg.RetryInterval, h.cfg.ReadyTimeout = 60, 15, 30, 60
	t.Setenv("FAKE_MODE", "never_ready")
	h.probeResult.Store(false)
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Offline)
	h.probeResult.Store(true)
	h.wallOffset.Add(3600)
	if !waitFor(3*time.Second, func() bool { return strings.Contains(h.logs.String(), "Resume detected (") }) {
		t.Fatal("resume not seen")
	}
	time.Sleep(1500 * time.Millisecond)
	if n := len(h.pwLines()); n != 0 {
		t.Fatalf("a wake signed in %d times for a Connect from before the sleep", n)
	}
	// UA-L4: the status does not stay "No internet" on the network that is back.
	waitState(t, d, Idle)
}

// TD-1: one Connect click whose attempts keep failing without a verdict (the gateway refuses
// the tunnel after each good sign-in) ends after the last back-off step.
func TestAConnectClickEndsAfterTheBackoff(t *testing.T) {
	h := newHarness(t)
	h.cfg.MFA = "duo_push"
	// The click's own demand window ends before the last back-off: a fast runner fails the
	// third time within the harness's 0.3 s and would sign in once more.
	h.cfg.DemandWindow = 0.05
	t.Setenv("FAKE_MODE", "cstp_503")
	d := h.start(nil)
	d.RequestConnect()
	time.Sleep(3 * time.Second)
	if n := len(h.pwLines()); n != len(h.cfg.Backoff)+1 {
		t.Fatalf("one Connect click led to %d sign-ins, state %s", n, d.StateName())
	}
	// UA-L4: the status does not stay "Error" once the tries are over.
	waitState(t, d, Idle)
}

// --- Constants shared with the Python core --------------------------------------------

func repoRoot(t *testing.T) string {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestVersionAndProtocolMatchThePythonPackage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "uni_vpn", "__init__.py"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "__version__ = \""+Version+"\"\n") {
		t.Fatal("__version__ differs from", Version)
	}
	if !strings.Contains(text, "PROTOCOL = "+strconv.Itoa(Protocol)+"\n") {
		t.Fatal("PROTOCOL differs from", Protocol)
	}
}

// A keyring that does not save shows the keyring message in the user's language, not the
// keyring tool's English.
func TestSavingIntoABrokenKeyringIsTranslated(t *testing.T) {
	h := newHarness(t)
	broken := func(string) error { return &credentials.KeyringError{Msg: "Uni VPN could not be saved: 5"} }
	d := h.start(func(o *Options) { o.PasswordSetter, o.TOTPSetter = broken, broken })
	for name, err := range map[string]error{"password": d.SetPassword("pw"), "totp": d.SetTOTP("JBSWY3DPEHPK3PXP")} {
		if key, _ := i18n.Of(err).(pyjson.Object); key == nil || fmt.Sprint(key) != fmt.Sprint(i18n.T("msg.keyring_locked").JSON()) {
			t.Errorf("%s: %v %v", name, err, i18n.Of(err))
		}
	}
	if !strings.Contains(h.logs.String(), "could not be saved: 5") {
		t.Error("keyring's own words not logged")
	}
}

// phoneClock is the phone's clock (monoClock) in the harness: it moves on with the wall clock
// while the phone sleeps.
func phoneClock(h *harness) func(*Daemon) {
	return func(d *Daemon) {
		awake := d.mono
		d.mono = func() float64 { return awake() + float64(h.wallOffset.Load()) }
	}
}

// A phone sleeps whenever its screen is off: that is no resume, and the tunnel is still there for
// the next page, without a new sign-in (a Duo push for some universities).
func TestPhoneScreenOffKeepsTheTunnel(t *testing.T) {
	h := newHarness(t)
	h.cfg.IdleMinutes = 5
	d := h.start(nil, phoneClock(h))
	c := h.client()
	echo(t, c, "x")
	h.wallOffset.Store(120) // two minutes with the screen off
	time.Sleep(400 * time.Millisecond)
	echo(t, c, "y")
	if s, _ := d.snapshot(); s != Connected || len(h.pwLines()) != 1 || strings.Contains(h.logs.String(), "Resume detected") {
		t.Fatal(s, h.pwLines(), h.logs.String())
	}
}

// ... but the time asleep counts towards the idle limit.
func TestPhoneScreenOffCountsTowardsIdle(t *testing.T) {
	h := newHarness(t)
	h.cfg.IdleMinutes = 1
	d := h.start(nil, phoneClock(h))
	c := h.client()
	echo(t, c, "x")
	c.Close()
	h.wallOffset.Store(120)
	waitState(t, d, Idle, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	if s, _ := d.snapshot(); s != Idle || len(h.pwLines()) != 1 || !strings.Contains(h.logs.String(), "Idle for") {
		t.Fatal(s, h.pwLines(), h.logs.String())
	}
}

// Another account of this computer holds the status port (its uni-vpn started first, or any
// program of it listens there): the browsers take their rule from that port, so the rule is
// off until this account's uni-vpn has the port, also across a restart. A port this account's
// own program holds changes nothing.
func TestRuleIsOffWhileAnotherAccountHoldsTheStatusPort(t *testing.T) {
	for _, other := range []bool{false, true} {
		t.Run(fmt.Sprint("other account ", other), func(t *testing.T) {
			h := newHarness(t)
			h.otherListens.Store(other)
			blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
			if err != nil {
				t.Fatal(err)
			}
			d := h.start(nil)
			marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
			if d.HTTP() != nil || (h.withdrawn.Load() == 1) != other || exists(marker) != other || h.reinstated.Load() != 0 ||
				(h.knocked.Load() == 1) != other {
				blocker.Close()
				t.Fatal(d.HTTP() != nil, h.withdrawn.Load(), exists(marker), h.reinstated.Load(), h.knocked.Load())
			}
			if !other {
				blocker.Close()
				return
			}
			// Stopped meanwhile: the rule stays off, and the next start puts it back once the
			// port is free.
			h.teardown()
			h.d = nil
			blocker.Close()
			h.otherListens.Store(false)
			d = h.start(nil)
			if !waitFor(3*time.Second, func() bool { return h.reinstated.Load() == 1 }) || exists(marker) || d.HTTP() == nil {
				t.Fatal(h.reinstated.Load(), exists(marker))
			}
		})
	}
}

// UB-5: the marker is written before the rule goes off, so a core ended in between still knows
// at its next start that the rule was withdrawn. Nothing withdrawn: no marker, one written
// before (setup left the rule off) stays.
func TestWithdrawMarkerComesFirst(t *testing.T) {
	for _, before := range []bool{false, true} {
		h := newHarness(t)
		h.otherListens.Store(true)
		marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
		if before {
			os.WriteFile(marker, nil, 0o600)
		}
		blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
		if err != nil {
			t.Fatal(err)
		}
		var first, withdrew atomic.Bool
		h.start(func(o *Options) {
			o.ProxyWithdraw = func(int) bool {
				first.Store(exists(marker))
				withdrew.Store(true)
				return false
			}
		})
		blocker.Close()
		if !withdrew.Load() || !first.Load() || exists(marker) != before {
			t.Fatal(before, withdrew.Load(), first.Load(), exists(marker))
		}
		h.teardown()
		h.d = nil
	}
}

// The program on the status port can change while this account's uni-vpn waits for it: when
// another account's takes it over, the rule goes off then, once.
func TestRuleGoesOffWhenAnotherAccountTakesOverTheStatusPort(t *testing.T) {
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	d := h.start(nil)
	if d.HTTP() != nil || h.withdrawn.Load() != 0 {
		t.Fatal(d.HTTP() != nil, h.withdrawn.Load())
	}
	h.otherListens.Store(true)
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if !waitFor(3*time.Second, func() bool { return h.withdrawn.Load() == 1 && exists(marker) }) {
		t.Fatal(h.withdrawn.Load(), exists(marker))
	}
	time.Sleep(time.Duration(5 * h.cfg.RetryInterval * float64(time.Second)))
	if h.withdrawn.Load() != 1 || h.knocked.Load() != 1 {
		t.Fatal("withdrawn again", h.withdrawn.Load(), h.knocked.Load())
	}
}

func TestRuleIsOnAgainOnceTheStatusPortIsFree(t *testing.T) {
	h := newHarness(t)
	h.otherListens.Store(true)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if h.withdrawn.Load() != 1 {
		blocker.Close()
		t.Fatal(h.withdrawn.Load())
	}
	blocker.Close()
	if !waitFor(3*time.Second, func() bool { return d.HTTP() != nil && h.reinstated.Load() == 1 }) {
		t.Fatal(d.HTTP() != nil, h.reinstated.Load())
	}
	if exists(filepath.Join(h.tokenDir, sysproxy.WithdrawnName)) || h.withdrawn.Load() != 1 {
		t.Fatal("marker left or withdrawn again")
	}
}

// Setup can take a core that does not take connections yet for another account's program, and
// leave the rule off (sockowner.OtherAccountListens): while the port is ours, it goes back on.
func TestARuleSetupLeftOffGoesBackOnWhileThePortIsOurs(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	if d.HTTP() == nil {
		t.Fatal("status port not ours")
	}
	if h.reinstated.Load() != 0 {
		t.Fatal(h.reinstated.Load())
	}
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !waitFor(3*time.Second, func() bool { return h.reinstated.Load() == 1 && !exists(marker) }) {
		t.Fatal(h.reinstated.Load(), exists(marker))
	}
}

// UB-1: a rule Windows did not let on is logged, not reported as on again.
func TestARefusedRuleIsLogged(t *testing.T) {
	h := newHarness(t)
	h.ruleRefused.Store(true)
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(nil)
	if !waitFor(3*time.Second, func() bool { return h.reinstated.Load() >= 1 }) {
		t.Fatal(h.reinstated.Load())
	}
	time.Sleep(200 * time.Millisecond)
	logs := h.logs.String()
	if strings.Contains(logs, "is on again") || !strings.Contains(logs, "Could not put the rule for the websites on") {
		t.Fatal(logs)
	}
}

// Whatever holds the SOCKS port would get the browser's connections: the rule sends everything
// directly until the port is uni-vpn's, and the browsers load it again each time.
func TestRuleIsDirectWhileTheSocksPortIsTaken(t *testing.T) {
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if r := h.http("GET", "/proxy.pac", nil, ""); r.status != 200 || string(r.body) != pac.Direct {
		blocker.Close()
		t.Fatal(r.status, string(r.body))
	}
	if !waitFor(3*time.Second, func() bool { return h.refreshCount() >= 1 }) {
		blocker.Close()
		t.Fatal("the browsers were not told")
	}
	told := h.refreshCount()
	blocker.Close()
	waitState(t, d, Idle)
	if r := h.http("GET", "/proxy.pac", nil, ""); !strings.Contains(string(r.body), "SOCKS5 127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort)) {
		t.Fatal(string(r.body))
	}
	if !waitFor(3*time.Second, func() bool { return h.refreshCount() > told }) {
		t.Fatal("the browsers were not told again")
	}
}

// Another account's browser must not use this account's VPN nor start its sign-in.
func TestSocksPortRefusesOtherAccounts(t *testing.T) {
	h := newHarness(t)
	d := h.start(func(o *Options) { o.OtherAccount = func(net.Conn) (bool, error) { return true, nil } })
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.SocksPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte{5, 1, 0})
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := c.Read(make([]byte, 2)); n != 0 || err == nil {
		t.Fatal(n, err)
	}
	time.Sleep(200 * time.Millisecond)
	if s, _ := d.snapshot(); s != Idle || h.pwLines() != nil {
		t.Fatal(s, h.pwLines())
	}
}

func readInstance(t *testing.T, h *harness) (id, page string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.tokenDir, instanceName))
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ ID, Page string }
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file.ID, file.Page
}

// The app windows show the status port's page only when status.json says the id in the
// instance file, which only this account can read; while another account holds the port,
// the page that says so instead.
func TestInstanceFileTellsTheAppWindowsWhatIsOurs(t *testing.T) {
	h := newHarness(t)
	h.otherListens.Store(true)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	s, _ := d.Status()
	instance, _ := s.Get("instance")
	id, page := readInstance(t, h)
	if id == "" || id != instance || !strings.Contains(page, "another user account") {
		blocker.Close()
		t.Fatal(id, instance, page)
	}
	if info, err := os.Stat(filepath.Join(h.tokenDir, instanceName)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		blocker.Close()
		t.Fatal(info, err)
	}
	blocker.Close()
	if !waitFor(3*time.Second, func() bool { return d.HTTP() != nil }) {
		t.Fatal("the port stays taken")
	}
	if id2, page := readInstance(t, h); id2 != id || page != "" {
		t.Fatal(id2, page)
	}
	// Once it ends, no uni-vpn answers with the id in the file.
	h.teardown()
	h.d = nil
	if id3, page := readInstance(t, h); id3 == id || len(id3) != 32 || page != "" {
		t.Fatal(id3, page)
	}
}

// Chrome on Xfce takes a changed rule only when it starts again (setup's record): the app says
// to restart the browser after a change of the websites.
func TestStatusSaysToRestartTheBrowserWhereChromeTakesTheRuleAtItsStart(t *testing.T) {
	h := newHarness(t)
	d := h.start(nil)
	refresh := func() string {
		s, _ := d.Status()
		v, _ := s.Get("pac_refresh")
		return v.(string)
	}
	if got := refresh(); got != "auto" {
		t.Fatal(got)
	}
	record := filepath.Join(h.tokenDir, sysproxy.RuleAtStartName)
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := refresh(); got != "manual" {
		t.Fatal(got)
	}
	os.Remove(record)
	if got := refresh(); got != "auto" {
		t.Fatal(got)
	}
}

// Its own program on the port is no other account's: nothing says another account has it (the
// app windows show nothing of that program, its status.json has not the id).
func TestInstanceFileHasNoPageForThisAccountsProgram(t *testing.T) {
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	h.start(nil)
	if _, page := readInstance(t, h); page != "" {
		t.Fatal(page)
	}
}

// The uni-vpn of another account switched the computer's rule off (macOS) and asks for the PAC
// file: the rule gets its look 2 s later, not only every 10 retry intervals.
func TestAnotherAccountsRequestBringsTheRulesLookForward(t *testing.T) {
	h := newHarness(t)
	h.cfg.RetryInterval = 1 // the regular look: every 10 s
	d := h.start(nil)
	if !waitFor(3*time.Second, func() bool { return h.covered.Load() == 1 }) {
		t.Fatal("no look at the start", h.covered.Load())
	}
	d.otherAccountSeen()
	time.Sleep(1500 * time.Millisecond)
	if h.covered.Load() != 1 {
		t.Fatal("too early", h.covered.Load())
	}
	if !waitFor(2*time.Second, func() bool { return h.covered.Load() == 2 }) {
		t.Fatal("no look after the request", h.covered.Load())
	}
	time.Sleep(300 * time.Millisecond)
	if h.covered.Load() != 2 {
		t.Fatal("looked again", h.covered.Load())
	}
}

// The Windows package has no setup: its rule goes on once the status port is free, also when
// the port was this account's own program's or nothing was withdrawn.
func TestPackageRuleGoesOnOnceTheStatusPortIsFree(t *testing.T) {
	platform.Packaged = true
	t.Cleanup(func() { platform.Packaged = false })
	h := newHarness(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	if d.HTTP() != nil || h.reinstated.Load() != 0 {
		blocker.Close()
		t.Fatal(d.HTTP() != nil, h.reinstated.Load())
	}
	blocker.Close()
	if !waitFor(3*time.Second, func() bool { return d.HTTP() != nil && h.reinstated.Load() == 1 }) {
		t.Fatal(d.HTTP() != nil, h.reinstated.Load())
	}
}

// SB-5: a manual proxy on our own ports is none: everything would go in a loop.
func TestPACIgnoresAManualProxyOnOurOwnPorts(t *testing.T) {
	h := newHarness(t)
	up := &pac.Upstream{HTTP: "PROXY 127.0.0.1:" + strconv.Itoa(h.cfg.HTTPPort),
		HTTPS: "SOCKS5 localhost:" + strconv.Itoa(h.cfg.SocksPort)}
	d := h.start(func(o *Options) { o.ManualProxy = func() *pac.Upstream { return up } })
	d.mu.Lock()
	want, _ := d.ruleLocked(nil)
	d.mu.Unlock()
	if p, _ := d.PAC(); p != want {
		t.Fatal(p)
	}
}

// SB-1: in the Windows package a rule withdrawn for another account comes back as such (also
// beside a manual proxy, which then is not the user's choice), at the late bind and at the next
// start.
func TestPackageRuleWithdrawnForAnotherAccountComesBack(t *testing.T) {
	platform.Packaged = true
	t.Cleanup(func() { platform.Packaged = false })
	h := newHarness(t)
	h.otherListens.Store(true)
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	d := h.start(nil)
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if h.withdrawn.Load() != 1 || !exists(marker) {
		blocker.Close()
		t.Fatal(h.withdrawn.Load(), exists(marker))
	}
	h.otherListens.Store(false)
	blocker.Close()
	if !waitFor(3*time.Second, func() bool { return d.HTTP() != nil && h.reinstated.Load() == 1 }) {
		t.Fatal(d.HTTP() != nil, h.reinstated.Load())
	}
	if h.afterWithdraw.Load() != 1 || exists(marker) {
		t.Fatal(h.afterWithdraw.Load(), exists(marker))
	}
	// Stopped while withdrawn: the next start puts it back as withdrawn, once.
	h.teardown()
	h.d = nil
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(nil)
	if !waitFor(3*time.Second, func() bool { return !exists(marker) }) {
		t.Fatal("marker left")
	}
	time.Sleep(200 * time.Millisecond)
	if h.reinstated.Load() != 2 || h.afterWithdraw.Load() != 2 {
		t.Fatal(h.reinstated.Load(), h.afterWithdraw.Load())
	}
}

// The user's own proxy server carries everything the rule does not send through Uni VPN, also
// while another program holds the SOCKS port.
func TestPACPassesEverythingElseToTheManualProxy(t *testing.T) {
	h := newHarness(t)
	h.cfg.DefaultDomains = []string{"intranet.example.edu"}
	up := &pac.Upstream{HTTP: "PROXY proxy.corp:8080", HTTPS: "PROXY proxy.corp:8080"}
	d := h.start(func(o *Options) { o.ManualProxy = func() *pac.Upstream { return up } })
	want := pac.BuildPACVia([]string{"intranet.example.edu"}, []string{"mfa.uni-heidelberg.de"}, h.cfg.SocksPort, up)
	if p, _ := d.PAC(); p != want {
		t.Fatal(p)
	}
	d.mu.Lock()
	d.socksTaken = true
	d.mu.Unlock()
	if p, _ := d.PAC(); p != pac.BuildPACVia(nil, nil, h.cfg.SocksPort, up) {
		t.Fatal(p)
	}
	up = nil
	if p, _ := d.PAC(); p != pac.Direct {
		t.Fatal(p)
	}
}

// VB-6: a reinstate the system refused keeps the marker and is tried again at the next tick,
// and the same refusal is logged once.
func TestAFailedReinstateIsTriedAgain(t *testing.T) {
	if platform.IsMacOS {
		t.Skip("macOS: Cover puts the rule back, so a failed reinstate drops the marker (reinstateRule)")
	}
	h := newHarness(t)
	h.ruleRefused.Store(true)
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(nil)
	if !waitFor(3*time.Second, func() bool { return h.reinstated.Load() >= 3 }) || !exists(marker) {
		t.Fatal(h.reinstated.Load(), exists(marker))
	}
	if n := strings.Count(h.logs.String(), "Could not put the rule for the websites on"); n != 1 {
		t.Fatal(n, h.logs.String())
	}
	h.ruleRefused.Store(false)
	if !waitFor(3*time.Second, func() bool { return !exists(marker) }) {
		t.Fatal("the marker stays")
	}
	time.Sleep(100 * time.Millisecond)
	if !strings.Contains(h.logs.String(), "is on again") {
		t.Fatal(h.logs.String())
	}
}

// WA-L3, WD-2: where the system has no proxy setting to write (i3 or sway without gsettings),
// the marker goes at the first reinstate: nothing is put back, and uninstall does not read it
// as withdrawn.
func TestAnUnavailableReinstateDropsTheMarker(t *testing.T) {
	h := newHarness(t)
	h.ruleAnswer.Store("unavailable")
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(nil)
	if !waitFor(3*time.Second, func() bool { return !exists(marker) }) {
		t.Fatal("the marker stays", h.reinstated.Load())
	}
	time.Sleep(500 * time.Millisecond)
	if n := h.reinstated.Load(); n != 1 || strings.Contains(h.logs.String(), "is on again") {
		t.Fatal(n, h.logs.String())
	}
}

// WD-3: the Store package kept another rule the user chose since: the marker goes, and the
// log does not say ours is on again.
func TestAKeptRuleIsNotLoggedAsOnAgain(t *testing.T) {
	h := newHarness(t)
	h.ruleAnswer.Store("kept")
	marker := filepath.Join(h.tokenDir, sysproxy.WithdrawnName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(nil)
	if !waitFor(3*time.Second, func() bool { return !exists(marker) }) {
		t.Fatal("the marker stays")
	}
	time.Sleep(100 * time.Millisecond)
	if logs := h.logs.String(); strings.Contains(logs, "is on again") || !strings.Contains(logs, "another rule") {
		t.Fatal(logs)
	}
}
