//go:build !windows

package daemon

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/config"
	unis "github.com/DavidVinu/uni-vpn/internal/universities"
)

type countServer struct {
	mu     sync.Mutex
	hits   []string // path and User-Agent of each request
	status int
}

func newCountServer(t *testing.T, status int) (*countServer, string) {
	c := &countServer{status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits = append(c.hits, r.URL.Path+" "+r.UserAgent())
		code := c.status
		c.mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return c, srv.URL + "/ping/setup/"
}

func (c *countServer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.hits)
}

func (c *countServer) setStatus(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = code
}

func reconnect(t *testing.T, d *Daemon) {
	t.Helper()
	d.RequestDisconnect()
	waitState(t, d, Idle)
	d.RequestConnect()
	waitState(t, d, Connected)
}

func TestFirstConnectionCountsTheSetupOnce(t *testing.T) {
	h := newHarness(t)
	server, url := newCountServer(t, http.StatusNoContent)
	d := h.start(func(o *Options) { o.SetupCountURL = url })
	d.RequestConnect()
	waitState(t, d, Connected)
	marker := filepath.Join(h.tokenDir, setupCountedName)
	if !waitFor(5*time.Second, func() bool { return exists(marker) }) {
		t.Fatal("not counted")
	}
	server.mu.Lock()
	hit := server.hits[0]
	server.mu.Unlock()
	system := setupSystem()
	if hit != "/ping/setup/"+system+" uni-vpn/"+Version+" ("+system+")" {
		t.Fatalf("request %q", hit)
	}
	reconnect(t, d)
	time.Sleep(300 * time.Millisecond)
	if n := server.count(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestSetupCountIsTriedAgainAfterAFailure(t *testing.T) {
	h := newHarness(t)
	server, url := newCountServer(t, http.StatusBadGateway)
	d := h.start(func(o *Options) { o.SetupCountURL = url })
	d.RequestConnect()
	waitState(t, d, Connected)
	if !waitFor(5*time.Second, func() bool { return server.count() == 1 }) {
		t.Fatal("no request")
	}
	marker := filepath.Join(h.tokenDir, setupCountedName)
	waitFor(5*time.Second, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return !d.countingSetup })
	if exists(marker) {
		t.Fatal("marked although the server refused")
	}
	server.setStatus(http.StatusNoContent)
	reconnect(t, d)
	if !waitFor(5*time.Second, func() bool { return exists(marker) }) {
		t.Fatalf("not counted on the second connection, %d requests", server.count())
	}
}

func TestSwitchedOffSetupCountSendsNothing(t *testing.T) {
	h := newHarness(t)
	server, url := newCountServer(t, http.StatusNoContent)
	h.cfg.CountSetup = false
	d := h.start(func(o *Options) { o.SetupCountURL = url })
	d.RequestConnect()
	waitState(t, d, Connected)
	time.Sleep(300 * time.Millisecond)
	if n := server.count(); n != 0 {
		t.Fatalf("%d requests while switched off", n)
	}
}

func TestSwitchInSettingsStoresTheSetupCount(t *testing.T) {
	h := newHarness(t)
	_, url := newCountServer(t, http.StatusNoContent)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := config.WriteInitial(path, "u", unis.DefaultID, nil); err != nil {
		t.Fatal(err)
	}
	d := h.start(func(o *Options) { o.SetupCountURL, o.ConfigPath = url, path })
	if r := h.post("/api/count-setup", `{"enabled": false}`); r.status != 200 {
		t.Fatal(r.status, string(r.body))
	}
	if cfg, err := config.Load(path); err != nil || cfg.CountSetup {
		t.Fatal("not stored")
	}
	if v := statusValue(t, d, "count_setup"); v != false {
		t.Fatalf("status count_setup %v", v)
	}
	if r := h.post("/api/count-setup", `{"enabled": "no"}`); r.status != 400 {
		t.Fatal(r.status)
	}
	if r := h.post("/api/count-setup", `{"enabled": true}`); r.status != 200 {
		t.Fatal(r.status)
	}
	if cfg, err := config.Load(path); err != nil || !cfg.CountSetup {
		t.Fatal("not stored")
	}
}
