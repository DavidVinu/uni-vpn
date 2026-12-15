//go:build !windows

package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/messages"
)

// after its date a retired gateway host that still answers TLS but no longer speaks
// AnyConnect (a web page, 404) never says "switched off": it says "tries again" for ever.
func TestRetiredGatewayThatStillAnswersSaysSo(t *testing.T) {
	h := newHarness(t)
	h.cfg.Host = "connect.tamu.edu"
	h.cfg.Backoff = []float64{0.2, 0.2}
	h.probeResult.Store(true)
	t.Setenv("FAKE_MODE", "gateway_503")
	h.wallOffset.Store(int64(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Unix() - time.Now().Unix()))
	d := h.start(nil)
	d.RequestConnect()
	waitState(t, d, Error)
	time.Sleep(time.Second)
	if _, m := d.snapshot(); m != messages.GatewayRetired {
		t.Fatalf("message %q, want gateway_retired", m.Text)
	}
}

// the network comes back before the core's first look (under 1 s after the SIGUSR2), but
// after openconnect's first try failed: openconnect itself tries again only 10 s later. The core
// never saw the network down, so it never asks again: the tunnel stays paused ("Connected", pages
// hang) until openconnect's own retry, or the 20 s teardown and a new sign-in.
func TestNetworkBackBeforeTheFirstLookStillAsksAgain(t *testing.T) {
	h := newHarness(t)
	h.cfg.DemandWindow, h.cfg.IdleMinutes = 60, 15
	t.Setenv("FAKE_RECONNECT", "hang_once") // the first reconnect fails, the fake does not retry itself
	defer func(w time.Duration) { resumeWait = w }(resumeWait)
	resumeWait = 6 * time.Second
	d := h.start(nil)
	c := h.client()
	echo(t, c, "x")
	c.Close()
	waitState(t, d, Connected)
	h.probeResult.Store(true) // back before the first look
	h.wallOffset.Add(120)
	if !waitFor(5*time.Second, func() bool { return strings.Contains(h.logs.String(), "Tunnel back after the wake") }) {
		t.Fatal("not back within 5 s although the network was back:", h.logs.String())
	}
	if s, _ := d.snapshot(); s != Connected || len(h.pwLines()) != 1 {
		t.Fatal(s, h.pwLines())
	}
}
