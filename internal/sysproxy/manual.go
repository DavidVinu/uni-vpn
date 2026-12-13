package sysproxy

import (
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DavidVinu/uni-vpn/internal/pac"
)

// The proxy server the user set by hand (a company proxy, Clash or v2rayN in "system proxy"
// mode). The system and the browsers use our rule before it, so the rule passes everything it
// does not send through Uni VPN to that server (pac.Upstream). Read at the browsers' request,
// never written.
//
// Not covered: a change of the manual server while the core runs reaches the browsers only when
// they load the rule again (the core announces a changed rule at its next start); address
// ranges in the bypass list (10.0.0.0/8), KDE's reversed list and proxies that need a
// password.

// manualTimeout is short: a browser waits for the rule meanwhile.
const manualTimeout = 5 * time.Second

func (s *System) read(args ...string) (Result, error) { return s.Run(args, manualTimeout) }

// Manual returns the proxy server set by hand, or nil. backup "" means BackupPath(): on Linux
// our rule replaced the manual mode, which the backup knows.
func (s *System) Manual(backup string) *pac.Upstream {
	if s.windows() {
		if s.WinManual == nil {
			return nil
		}
		server, override, err := s.WinManual()
		if err != nil {
			return nil
		}
		return winUpstream(server, override)
	}
	if s.macOS() {
		return s.macManual()
	}
	return s.linuxManual(backupOr(backup))
}

var manualCache struct {
	sync.Mutex
	at time.Time
	up *pac.Upstream
}

// ManualProxy is Manual of this machine, read again at most every 10 seconds.
func ManualProxy() *pac.Upstream {
	manualCache.Lock()
	defer manualCache.Unlock()
	if manualCache.at.IsZero() || time.Since(manualCache.at) > 10*time.Second {
		manualCache.up, manualCache.at = Default().Manual(""), time.Now()
	}
	return manualCache.up
}

var reAddress = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]{1,5})?$`)

// address is "host:port" of a setting's value ("http://host:port/" too), "" when it is none.
// An IPv6 address alone gets brackets.
func address(value string) string {
	value = strings.TrimSpace(value)
	if _, rest, ok := strings.Cut(value, "://"); ok {
		value = rest
	}
	value = strings.TrimSuffix(value, "/")
	if ip := net.ParseIP(value); ip != nil && strings.Contains(value, ":") {
		value = "[" + value + "]"
	}
	if !reAddress.MatchString(value) {
		return ""
	}
	return value
}

// hostPort joins a host and a port; port 0 or none leaves the browser's default.
func hostPort(host, port string) string {
	if f := strings.Fields(port); len(f) > 0 {
		port = f[len(f)-1] // gsettings may print the type first ("uint32 8080")
	}
	host = strings.TrimSpace(host)
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // IPv6
	}
	if n, err := strconv.Atoi(port); err == nil && n > 0 {
		return address(host + ":" + strconv.Itoa(n))
	}
	return address(host)
}

// upstream: a server per scheme; one missing goes via the SOCKS server where there is one.
func upstream(http, https, socks string, bypass []string) *pac.Upstream {
	if http == "" {
		http = socks
	}
	if https == "" {
		https = socks
	}
	if http == "" && https == "" {
		return nil
	}
	return &pac.Upstream{HTTP: http, HTTPS: https, Bypass: bypass}
}

func proxyTo(addr string) string {
	if addr == "" {
		return ""
	}
	return "PROXY " + addr
}

// socksTo: SOCKS5 for the browsers, plain SOCKS for Safari, which speaks SOCKS5 behind it.
func socksTo(addr string) string {
	if addr == "" {
		return ""
	}
	return "SOCKS5 " + addr + "; SOCKS " + addr
}

// winUpstream reads ProxyServer ("host:port" for all, or "http=h:p;https=h:p;socks=h:p") and
// ProxyOverride ("<local>;*.corp.example").
func winUpstream(server, override string) *pac.Upstream {
	var http, https, socks string
	for _, part := range strings.FieldsFunc(server, func(r rune) bool { return r == ';' || unicode.IsSpace(r) }) {
		kind, addr, typed := strings.Cut(part, "=")
		if !typed {
			http, https = proxyTo(address(part)), proxyTo(address(part))
			continue
		}
		switch strings.ToLower(kind) {
		case "http":
			http = proxyTo(address(addr))
		case "https":
			https = proxyTo(address(addr))
		case "socks":
			// SOCKS4, as Windows and Chrome read it there.
			if a := address(addr); a != "" {
				socks = "SOCKS " + a
			}
		}
	}
	return upstream(http, https, socks, strings.Split(override, ";"))
}

// macManual: the proxies macOS uses now, those of the network service in use (scutil --proxy,
// one fast call). Our automatic proxy setting is among them; it is not a server.
func (s *System) macManual() *pac.Upstream {
	r, err := s.read("scutil", "--proxy")
	if err != nil || r.Code != 0 {
		return nil
	}
	keys, exceptions := scutilProxy(r.Stdout)
	server := func(kind string) string {
		if keys[kind+"Enable"] != "1" {
			return ""
		}
		return hostPort(keys[kind+"Proxy"], keys[kind+"Port"])
	}
	up := upstream(proxyTo(server("HTTP")), proxyTo(server("HTTPS")), socksTo(server("SOCKS")), exceptions)
	if up != nil && keys["ExcludeSimpleHostnames"] == "1" {
		up.Bypass = append(up.Bypass, "<local>")
	}
	return up
}

// scutilProxy reads the top level of scutil --proxy's dictionary: its keys and ExceptionsList.
// The copies per interface under __SCOPED__ are left out.
func scutilProxy(text string) (map[string]string, []string) {
	keys := map[string]string{}
	var exceptions []string
	depth, inList := 0, false
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line == "}" {
			depth--
			if depth <= 1 {
				inList = false
			}
			continue
		}
		key, value, _ := strings.Cut(line, " : ")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		opens := strings.HasSuffix(line, "{")
		switch {
		case depth == 1 && opens:
			inList = key == "ExceptionsList"
		case depth == 1:
			keys[key] = value
		case depth == 2 && inList && value != "":
			exceptions = append(exceptions, value)
		}
		if opens {
			depth++
		}
	}
	return keys, exceptions
}

// loadBackup is the snapshot in the backup file, nil when there is none.
func loadBackup(path string) *Snapshot {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var saved Snapshot
	if saved.UnmarshalJSON(data) != nil {
		return nil
	}
	return &saved
}

var reQuoted = regexp.MustCompile(`'((?:[^'\\]|\\.)*)'`)

// linuxManual: the manual mode of KDE on a KDE desktop, else GNOME's. Our rule replaced it
// (Install sets the automatic mode); its servers stay in the settings, and the backup says
// whether they were in use.
func (s *System) linuxManual(backup string) *pac.Upstream {
	if kde := s.kdeGet(); kde != nil {
		if kde.Type == "1" || (kde.Type == KDEPAC && wasManual(backup, func(saved *Snapshot) bool {
			return saved.KDE != nil && saved.KDE.Type == "1"
		})) {
			return s.kdeManual()
		}
		return nil
	}
	mode, ok := s.gsettingsGet("mode")
	if !ok || (mode != "manual" && !(mode == "auto" && wasManual(backup, func(saved *Snapshot) bool {
		return saved.GNOME != nil && saved.GNOME.Mode == "manual"
	}))) {
		return nil
	}
	get := func(scheme, key string) string {
		r, err := s.read("gsettings", "get", Schema+"."+scheme, key)
		if err != nil || r.Code != 0 {
			return ""
		}
		return strings.Trim(strings.TrimSpace(r.Stdout), "'")
	}
	server := func(scheme string) string { return hostPort(get(scheme, "host"), get(scheme, "port")) }
	var bypass []string
	if r, err := s.read("gsettings", "get", Schema, "ignore-hosts"); err == nil && r.Code == 0 {
		for _, m := range reQuoted.FindAllStringSubmatch(r.Stdout, -1) {
			bypass = append(bypass, m[1])
		}
	}
	return upstream(proxyTo(server("http")), proxyTo(server("https")), socksTo(server("socks")), bypass)
}

func wasManual(backup string, manual func(*Snapshot) bool) bool {
	saved := loadBackup(backup)
	return saved != nil && manual(saved)
}

// kdeManual reads kioslaverc's servers ("http://host 8080" or "http://host:8080").
func (s *System) kdeManual() *pac.Upstream {
	read, _, ok := s.kdeTools(true)
	if !ok {
		return nil
	}
	get := func(key string) string {
		r, err := s.read(read, "--file", "kioslaverc", "--group", KDEGroup, "--key", key)
		if err != nil || r.Code != 0 {
			return ""
		}
		return strings.TrimSpace(r.Stdout)
	}
	if strings.EqualFold(get("ReversedException"), "true") {
		// Only the listed hosts use the proxy: not covered, everything else goes directly.
		return nil
	}
	server := func(key string) string {
		value := get(key)
		if _, rest, ok := strings.Cut(value, "://"); ok {
			value = rest
		}
		host, port, _ := strings.Cut(value, " ")
		if port == "" {
			return address(host)
		}
		return hostPort(host, port)
	}
	return upstream(proxyTo(server("httpProxy")), proxyTo(server("httpsProxy")), socksTo(server("socksProxy")),
		strings.Split(get("NoProxyFor"), ","))
}
