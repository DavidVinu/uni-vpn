package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/httpapi"
	"github.com/DavidVinu/uni-vpn/internal/i18n"
	"github.com/DavidVinu/uni-vpn/internal/platform"
)

// SetupCountURL counts one finished setup of the system named at its end, on the download
// site's server (packaging/site-server, docs/stats.md). The request carries nothing else: no
// account, university or ID. coremain sets Options.SetupCountURL to it; "" (tests) sends nothing.
const SetupCountURL = "https://vpn.davidvinu.de/ping/setup/"

// setupCountedName: this device's finished setup was counted, it is not sent again.
const setupCountedName = "setup-counted"

// setupSystem names the system in SetupCountURL.
func setupSystem() string {
	switch {
	case platform.IsMacOS:
		return "mac"
	case platform.IsWindows:
		return "windows"
	case platform.IsAndroid:
		return "android"
	case platform.IsIOS:
		return "ios"
	}
	return runtime.GOOS
}

// countSetupLocked: the VPN connected. The first time on this device, unless Settings switched
// it off, the download site learns that one more setup is finished. A failed request is tried
// again at the next connection.
func (d *Daemon) countSetupLocked() {
	if d.opts.SetupCountURL == "" || !d.cfg.CountSetup || d.countingSetup {
		return
	}
	marker := filepath.Join(d.opts.TokenDir, setupCountedName)
	if exists(marker) {
		return
	}
	d.countingSetup = true
	url, agent := d.opts.SetupCountURL+setupSystem(), "uni-vpn/"+Version+" ("+setupSystem()+")"
	go func() {
		ok := sendSetupCount(url, agent)
		if ok {
			_ = os.WriteFile(marker, nil, 0o600)
			d.logf(slog.LevelInfo, "Setup counted")
		}
		d.mu.Lock()
		d.countingSetup = false
		d.mu.Unlock()
	}()
}

func sendSetupCount(url, agent string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", agent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// SetCountSetup stores Settings' switch for counting this device's finished setup.
func (d *Daemon) SetCountSetup(enabled bool) error {
	d.mu.Lock()
	path, needsSetup := d.configPath, d.needsSetup
	d.mu.Unlock()
	if needsSetup || path == "" || !exists(path) {
		return httpapi.TextValueError(i18n.T("setup.finish_first"))
	}
	if err := config.SetValues(path, []config.Setting{{Key: "count_setup", Value: enabled}}); err != nil {
		var ce *config.ConfigError
		if errors.As(err, &ce) {
			return err
		}
		return errors.New(pyErr(err))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg.CountSetup = enabled
	if enabled && d.state == Connected {
		d.countSetupLocked()
	}
	return nil
}
