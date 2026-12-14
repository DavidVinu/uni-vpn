//go:build !windows

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/devsync/relaytest"
	"github.com/DavidVinu/uni-vpn/internal/pyjson"
)

// UE-1/UA-2: a device whose config.toml names a retired university (FAU, TU Dresden) offers
// its settings; the device that enters the code is set up with that university's gateway.
func TestRetiredUniversitySyncsItsGateway(t *testing.T) {
	for _, c := range []struct{ id, host string }{{"fau", "vpn.fau.de"}, {"tu-dresden", "vpn2.zih.tu-dresden.de"}} {
		t.Run(c.id, func(t *testing.T) {
			_, url := relaytest.Start(t)
			laptopH := newHarness(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			os.WriteFile(path, []byte("university = \""+c.id+"\"\nuser = \"ab123\"\n"), 0o600)
			loaded, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			laptopH.cfg.User, laptopH.cfg.University, laptopH.cfg.Host = loaded.User, loaded.University, loaded.Host
			laptopH.cfg.Authgroup, laptopH.cfg.UsernameSuffix = loaded.Authgroup, loaded.UsernameSuffix
			laptop := laptopH.start(syncOptions(url, dir, func(o *Options) { o.ConfigPath = path }))
			snap, _ := syncLocal{laptop}.Snapshot(context.Background(), false)
			if !strings.Contains(string(snap["account"]), c.host) {
				t.Errorf("account the laptop sends: %s", snap["account"])
			}

			desktopH := newHarness(t)
			desktopDir := t.TempDir()
			desktopPath := filepath.Join(desktopDir, "config.toml")
			desktop := desktopH.start(syncOptions(url, desktopDir, func(o *Options) {
				o.NeedsSetup, o.ConfigPath = true, desktopPath
			}))
			offer, err := laptop.Sync("offer", pyjson.O())
			if err != nil {
				t.Fatal(err)
			}
			pairing, _ := offer.Get("pairing")
			code, _ := pairing.(pyjson.Object).Get("code")
			if _, err := desktop.Sync("enter", pyjson.O("code", code)); err != nil {
				t.Fatal(err)
			}
			if statusValue(t, desktop, "setup_needed") != false {
				s, _ := statusValue(t, desktop, "sync").(pyjson.Object).Get("error")
				t.Fatalf("the joining device was not set up (sync error %v)", s)
			}
			b, _ := os.ReadFile(desktopPath)
			if !strings.Contains(string(b), c.host) {
				t.Fatalf("desktop config without the gateway: %s", b)
			}
		})
	}
}
