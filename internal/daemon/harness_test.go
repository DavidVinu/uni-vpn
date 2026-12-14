//go:build !windows

// The daemon tests drive the POSIX tunnel with the fake openconnect, like tests/test_daemon.py (posix_only).

package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/messages"
	"github.com/DavidVinu/uni-vpn/internal/pac"
	"github.com/DavidVinu/uni-vpn/internal/tunnel"
	"github.com/DavidVinu/uni-vpn/internal/tunnel/fakeoc"
)

// The tests are a port of tests/test_daemon.py and tests/test_httpapi.py: the same harness
// (fake openconnect, injected keyring, probe and Cisco check) and the same cases.

func TestMain(m *testing.M) {
	fakeoc.MaybeRun()
	SyncRelay = "" // tests never reach the real relay; sync_test.go starts its own
	os.Exit(m.Run())
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	t           *testing.T
	cfg         *config.Config
	pwfile      string
	tokenfile   string
	tokenDir    string
	domainsPath string
	logs        *syncBuffer
	wallOffset  atomic.Int64 // seconds added to the wall clock (Python mocks time.time)
	monoOffset  atomic.Int64 // seconds added to the monotonic clock
	probeResult atomic.Bool
	unversioned atomic.Bool
	covered     atomic.Int64 // ProxyCover calls
	// otherListens: another account holds the status port (OtherAccountListens).
	otherListens  atomic.Bool
	withdrawn     atomic.Int64 // ProxyWithdraw calls
	reinstated    atomic.Int64 // ProxyInstall calls
	ruleRefused   atomic.Bool  // ProxyInstall fails, as Windows refusing reg.exe
	ruleAnswer    atomic.Value // ProxyInstall's result when set ("unavailable", "kept")
	afterWithdraw atomic.Int64 // of them, after a withdraw
	knocked       atomic.Int64 // Knock calls
	cisco         atomic.Bool

	mu          sync.Mutex
	password    []byte
	passwordErr error
	totp        []byte
	totpErr     error
	stored      []string
	storedTOTP  []string
	// deletedSecrets: the accounts whose secrets SecretsDeleter removed.
	deletedSecrets []string
	refreshed      []int
	totpSetter     func(string) error

	d    *Daemon
	done chan struct{}
}

func freePort(t *testing.T) int {
	p, err := tunnel.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newHarness(t *testing.T) *harness {
	tmp := t.TempDir()
	h := &harness{t: t, pwfile: filepath.Join(tmp, "pw"), tokenfile: filepath.Join(tmp, "token"),
		tokenDir: filepath.Join(tmp, "state"), domainsPath: filepath.Join(tmp, "domains.txt"), logs: &syncBuffer{},
		password: []byte("pw-s3cret"), totp: []byte("base32:GEZDGNBVGY3TQOJQ")}
	if err := os.Mkdir(h.tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeoc.EnvVar, "openconnect")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("FAKE_PASSWORD_FILE", h.pwfile)
	t.Setenv("FAKE_TOKEN_FILE", h.tokenfile)
	t.Setenv("FAKE_MODE", "ok")
	t.Setenv("FAKE_DELAY", "0.2")
	t.Setenv("FAKE_ARGS_FILE", "")
	h.probeResult.Store(true)
	// ocproxy: any executable path will do, the fake never starts the wrapper.
	cfg := config.Default()
	cfg.User, cfg.Host, cfg.OpenConnect, cfg.OCProxy = "u", "vpn.example", exe, exe
	cfg.SocksPort, cfg.HTTPPort = freePort(t), freePort(t)
	for cfg.HTTPPort == cfg.SocksPort { // the system may hand out a just freed port again
		cfg.HTTPPort = freePort(t)
	}
	// Idle after 3 s: a slow CI runner can take more than half a second from "connected" to a
	// waiting connection's first byte, and an idle stop then resets that connection.
	cfg.IdleMinutes, cfg.ReadyTimeout, cfg.ClientWait, cfg.StopGrace = 0.05, 4, 2, 1
	cfg.HalfcloseGrace, cfg.DemandWindow, cfg.RetryInterval, cfg.Tick = 0.5, 0.3, 0.2, 0.1
	cfg.Backoff = []float64{0.1, 0.1}
	h.cfg = &cfg
	t.Cleanup(h.teardown)
	return h
}

func (h *harness) teardown() {
	if h.d == nil {
		return
	}
	h.d.Stop()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Error("daemon did not stop")
	}
	if h.t.Failed() { // what the daemon did, for a failure seen only in CI
		h.t.Logf("daemon log:\n%s", h.logs.String())
	}
}

// start is start_daemon; edit adjusts options or the daemon before it runs.
func (h *harness) start(edit func(*Options), before ...func(*Daemon)) *Daemon {
	opts := Options{
		PasswordGetter: func(context.Context) ([]byte, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.password, h.passwordErr
		},
		PasswordSetter: func(pw string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.stored = append(h.stored, pw)
			return nil
		},
		TOTPGetter: func(context.Context) ([]byte, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.totp, h.totpErr
		},
		TOTPSetter: func(token string) error {
			h.mu.Lock()
			setter := h.totpSetter
			h.mu.Unlock()
			if setter != nil {
				return setter(token)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			h.storedTOTP = append(h.storedTOTP, token)
			return nil
		},
		SecretsDeleter: func(user string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.deletedSecrets = append(h.deletedSecrets, user)
		},
		Probe:      func(context.Context) bool { return h.probeResult.Load() },
		CiscoCheck: func() bool { return h.cisco.Load() },
		TokenDir:   h.tokenDir, DomainsPath: h.domainsPath,
		ProxyRefresh: func(port int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.refreshed = append(h.refreshed, port)
		},
		ProxyUnversioned: func(int) bool { return h.unversioned.Load() },
		ProxyCover:       func(int) { h.covered.Add(1) },
		ProxyWithdraw:    func(int) bool { h.withdrawn.Add(1); return true },
		ProxyInstall: func(_ int, withdrawn bool) (string, error) {
			if withdrawn {
				h.afterWithdraw.Add(1)
			}
			h.reinstated.Add(1)
			if h.ruleRefused.Load() {
				return "failed", nil
			}
			if answer, ok := h.ruleAnswer.Load().(string); ok {
				return answer, nil
			}
			return "ok", nil
		},
		ManualProxy:         func() *pac.Upstream { return nil },
		OtherAccountListens: func(int) bool { return h.otherListens.Load() },
		Knock:               func(int) { h.knocked.Add(1) },
		RepairStart:         func() (Process, error) { panic("no repair in tests") },
		Elevated:            func() *bool { return nil },
		Unguarded:           func() bool { return false },
	}
	if edit != nil {
		edit(&opts)
	}
	log := slog.New(slog.NewTextHandler(io.MultiWriter(h.logs), &slog.HandlerOptions{Level: slog.LevelInfo}))
	d := New(h.cfg, log, opts)
	d.wall = func() float64 { return float64(time.Now().UnixNano())/1e9 + float64(h.wallOffset.Load()) }
	mono := d.mono
	d.mono = func() float64 { return mono() + float64(h.monoOffset.Load()) }
	// The tests reconnect every second; really waiting for the next one-time code window
	// (up to 30 s) would slow them down. Only the OTP tests use the original.
	d.otpWait = func(float64) float64 { return 0 }
	// As after the first start of this version: what a start does once (an update's new default
	// websites, the browsers told about the rule) is not what the tests count. firstStart undoes it.
	if marker := filepath.Join(h.tokenDir, addedDefaultsName); !exists(marker) {
		_ = os.WriteFile(marker, []byte(strings.Join(slices.Concat(slices.Collect(maps.Values(addedDefaults))...), "\n")), 0o600)
	}
	if sum, err := d.pacSum(); err == nil && !exists(filepath.Join(h.tokenDir, pacSumName)) {
		_ = os.WriteFile(filepath.Join(h.tokenDir, pacSumName), []byte(sum), 0o600)
	}
	// A real openconnect takes longer to exit than the handlers of the connections Disconnect
	// closed take to end; the fake one exits at once, so a handler still ending on a busy runner
	// would count as demand and sign in again right after the disconnect.
	closeAll := d.closeAll
	d.closeAll = func() {
		closeAll()
		for deadline := time.Now().Add(time.Second); d.forwarder.Active() > 0 && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
	}
	for _, f := range before {
		f(d)
	}
	h.d = d
	h.done = make(chan struct{})
	covered := h.covered.Load()
	go func() { d.Run(); close(h.done) }()
	select {
	case <-d.Started():
	case <-time.After(3 * time.Second):
		h.t.Fatal("daemon did not start")
	}
	// The start's look at the rule (refreshIfRuleChanged, then ProxyCover) runs on its own: a
	// test that changes the rule at once (a setup) would race it and count a second refresh.
	d.mu.Lock()
	bound := d.http != nil
	d.mu.Unlock()
	for deadline := time.Now().Add(3 * time.Second); bound && h.covered.Load() == covered && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	return d
}

func (h *harness) refreshCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.refreshed)
}

func (h *harness) pwLines() []string {
	data, err := os.ReadFile(h.pwfile)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// client is a browser connection: it starts with the SOCKS version, like a browser's
// greeting. The fake openconnect echoes it back; Read skips it.
func (h *harness) client() net.Conn {
	h.t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.cfg.SocksPort)))
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	if _, err := c.Write([]byte{5}); err != nil {
		h.t.Fatal(err)
	}
	return &browserConn{Conn: c}
}

type browserConn struct {
	net.Conn
	echoed bool // the version byte came back
}

func (c *browserConn) Read(p []byte) (int, error) {
	if !c.echoed {
		version := make([]byte, 1)
		if n, err := c.Conn.Read(version); n == 0 {
			return 0, err
		}
		c.echoed = true
	}
	return c.Conn.Read(p)
}

func (d *Daemon) snapshot() (State, messages.Message) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state, d.message
}

func (d *Daemon) tunnelNow() Tunnel {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tun
}

func waitState(t *testing.T, d *Daemon, want State, timeout ...time.Duration) {
	t.Helper()
	limit := 6 * time.Second
	if len(timeout) > 0 {
		limit = timeout[0]
	}
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if s, _ := d.snapshot(); s == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s, m := d.snapshot()
	t.Fatalf("state is %s (%s), expected %s", s, m.Text, want)
}

// echo writes data and reads it back through the tunnel.
func echo(t *testing.T, c net.Conn, data string) {
	t.Helper()
	if _, err := c.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	// Longer than a test's ClientWait: a slow sign-in is not a lost echo.
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	buf := make([]byte, len(data))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != data {
		t.Fatalf("%q %v", buf, err)
	}
}

// readEOF expects the connection to be closed without data within timeout.
func readEOF(t *testing.T, c net.Conn, timeout time.Duration) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 10)
	n, err := c.Read(buf)
	if n != 0 || err == nil {
		t.Fatalf("read %q %v, expected EOF", buf[:n], err)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("connection not closed in time")
	}
}

func waitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}
