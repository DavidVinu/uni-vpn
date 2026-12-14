package sysproxy

import (
	"bufio"
	"errors"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GuardSocket is where the Mac's guard of the proxy rule answers (internal/guard,
// docs/mac-guard.md): a program of root that switches our rule on only for the account at the
// screen, and only while that account's program holds the status port.
const GuardSocket = "/var/run/de.davidvinu.uni-vpn.guard.sock"

// GuardVersion is what the guard does: raise it with every change to internal/guard, so that
// setup and Repair put the newer guard in place (it comes only with the .pkg or an
// administrator's password, never with the automatic updates). 2: another local tool's
// address switched off gets ours.
const GuardVersion = 2

// GuardSafeVersion is the oldest guard a standard account connects with (daemon Unguarded):
// raise it only when an older guard lets another account's program take the rule.
const GuardSafeVersion = 1

// GuardClient sends one request to the guard and returns its answer ("on V", "off", "held").
type GuardClient func(request string) (string, error)

// GuardState: running, the guard answers; current, it is at least GuardVersion. One that does
// not know "version" is older.
func GuardState(ask GuardClient) (running, current bool) {
	running, n := guardNumber(ask)
	return running, n >= GuardVersion
}

// GuardSafe: the guard runs and is at least GuardSafeVersion.
func GuardSafe(ask GuardClient) bool {
	_, n := guardNumber(ask)
	return n >= GuardSafeVersion
}

// guardNumber is 0 for a guard that does not know "version" (or does not run).
func guardNumber(ask GuardClient) (running bool, n int) {
	if ask == nil {
		return false, 0
	}
	if v, err := ask("version"); err == nil {
		n, err := strconv.Atoi(v)
		if err != nil {
			n = 0
		}
		return true, n
	}
	_, err := ask("state")
	return err == nil, 0
}

// AskGuard is the GuardClient of this Mac.
func AskGuard(request string) (string, error) {
	c, err := net.DialTimeout("unix", GuardSocket, 2*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	// It runs networksetup for each service before it answers.
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := c.Write([]byte(request + "\n")); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return "", err
	}
	answer := strings.TrimSpace(line)
	if answer == "" || answer == "error" {
		return "", errors.New("the guard refused " + strconv.Quote(request))
	}
	return answer, nil
}

// guardOnMac is the guard where it runs: Default leaves it nil without one, and everything
// works as before.
func guardOnMac() GuardClient {
	if _, err := os.Stat(GuardSocket); err != nil {
		return nil
	}
	return AskGuard
}

// guarded: the guard decides about our rule on this Mac.
func (s *System) guarded() bool { return s.macOS() && s.Guard != nil }

// guardVersion is V of "on V", else 0.
func guardVersion(answer string) int64 {
	if v, ok := strings.CutPrefix(answer, "on "); ok {
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

var reOurs = regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+/proxy\.pac\?v=[0-9]+$`)

// defaultHTTPPort is the status port of a config.toml without http_port.
const defaultHTTPPort = 1081

// LooksOurs: url is the address of a uni-vpn rule: one with a version (only uni-vpn writes
// ?v=) at any port, or the plain one at 1081. Another local tool's rule
// (http://127.0.0.1:1089/proxy.pac of a proxy app) is not.
func LooksOurs(url string) bool { return reOurs.MatchString(url) || url == PacURL(defaultHTTPPort) }

// OtherLocal: rule is the address of another program of this computer (Clash Verge Rev's
// http://127.0.0.1:33331/commands/pac), not one of ours. Such a tool leaves it switched off when
// it switches the system proxy off; a company's PAC switched off is the user's choice.
func OtherLocal(rule string) bool {
	u, err := url.Parse(rule)
	return err == nil && loopback(u.Hostname()) && !LooksOurs(rule)
}

// installGuarded is Install where the guard runs: it switches our rule on and off itself, so
// only a setting that is not ours is replaced here (as Apply did, with an administrator's
// password where macOS asks). ok is false when the guard did not answer: then Install goes on
// as before.
func (s *System) installGuarded(httpPort int, before *Snapshot) (result string, ok bool) {
	want := "want " + strconv.Itoa(httpPort)
	answer, err := s.Guard(want)
	if err != nil {
		return "", false
	}
	version := guardVersion(answer)
	if version == 0 {
		version = s.Now().Unix()
	}
	var cmds [][]string
	for _, svc := range before.Mac.Services {
		if svc.URL != "" && !IsOurs(svc.URL, httpPort) {
			cmds = append(cmds, []string{"networksetup", "-setautoproxyurl", svc.Name, PacURLVersion(httpPort, version)})
		}
	}
	if len(cmds) > 0 {
		if err := s.macSet(cmds); err != nil {
			return "failed", true
		}
		// Ours now: off again at once where the guard says so.
		_, _ = s.Guard(want)
	}
	if s.isForeign(before, httpPort) {
		return "replaced", true
	}
	return "ok", true
}

// uninstallGuarded is Restore where the guard runs: it switches our rule off once this account
// no longer wants it, so only what was not ours is put back, and only where ours is still set.
// ok is false when the guard did not answer.
func (s *System) uninstallGuarded(saved *Snapshot) (err error, ok bool) {
	if _, err := s.Guard("unwant"); err != nil {
		return nil, false
	}
	if saved.Mac == nil {
		return nil, true
	}
	names, err := s.listServices(true)
	known := err == nil && len(names) > 0
	now := map[string]Service{}
	if snap := s.Current(); snap != nil && snap.Mac != nil {
		for _, svc := range snap.Mac.Services {
			now[svc.Name] = svc
		}
	}
	var cmds [][]string
	for _, e := range saved.Mac.Services {
		if e.URL == "" || LooksOurs(e.URL) || (known && !slices.Contains(names, e.Name)) {
			continue
		}
		// Only while the service still has our address, on or off: a PAC the user chose since stays.
		if svc, ok := now[e.Name]; ok && !LooksOurs(svc.URL) {
			continue
		}
		cmds = append(cmds, []string{"networksetup", "-setautoproxyurl", e.Name, e.URL})
		if !e.Enabled {
			cmds = append(cmds, []string{"networksetup", "-setautoproxystate", e.Name, "off"})
		}
	}
	return s.macSet(cmds), true
}
