package sysproxy

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DavidVinu/uni-vpn/internal/pac"
	"github.com/DavidVinu/uni-vpn/internal/platform"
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
// An IPv6 address alone gets brackets; one with a port and no brackets is taken as the host.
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

// hostPort joins a host and a port; port 0 or none leaves the browser's default. The host may
// be typed with a scheme ("http://proxy.corp") or with its own port, as GNOME and macOS accept.
func hostPort(host, port string) string {
	if f := strings.Fields(port); len(f) > 0 {
		port = f[len(f)-1] // gsettings may print the type first ("uint32 8080")
	}
	host = strings.TrimSpace(host)
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	host = strings.TrimSuffix(host, "/")
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 {
		return address(host)
	}
	if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6
	} else if _, _, err := net.SplitHostPort(host); err == nil {
		return address(host) // the host holds its own port
	}
	return address(host + ":" + strconv.Itoa(n))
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
// whether they were in use. Else the proxy from the environment where the browsers read it.
func (s *System) linuxManual(backup string) *pac.Upstream {
	if kde := s.kdeGet(); kde != nil {
		kdeWas := func(typ string) bool {
			return kde.Type == typ || (kde.Type == KDEPAC && wasManual(backup, func(saved *Snapshot) bool {
				return saved.KDE != nil && saved.KDE.Type == typ
			}))
		}
		if kdeWas("1") {
			return s.kdeManual(true)
		}
		if kdeWas(KDEEnv) {
			return s.envManual()
		}
		return nil
	}
	mode, ok := s.gsettingsGet("mode")
	if !ok || (mode != "manual" && !(mode == "auto" && wasManual(backup, func(saved *Snapshot) bool {
		return saved.GNOME != nil && saved.GNOME.Mode == "manual"
	}))) {
		if s.browsersReadEnv() {
			return s.envManual()
		}
		return nil
	}
	return s.gnomeServers()
}

// gnomeServers: GNOME's manual servers, in use or not.
func (s *System) gnomeServers() *pac.Upstream {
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

// browsersReadEnv: Chrome, Edge and Brave in this account's sessions read the proxy from the
// environment (Xfce, LXQt and others). A service may not know the desktop: setup recorded it
// then (RuleAtStartName).
func (s *System) browsersReadEnv() bool {
	if NamesDesktop(s.Getenv) {
		return !ChromeReadsSettings(s.Getenv)
	}
	_, err := os.Stat(filepath.Join(platform.StateDir(), RuleAtStartName))
	return err == nil
}

// etcEnvironment gives every login session its variables (pam_env).
var etcEnvironment = "/etc/environment"

var envProxyVars = [...]string{"http_proxy", "https_proxy", "all_proxy"}

// envManual is the proxy of http_proxy, https_proxy, all_proxy and no_proxy (also in capitals),
// as Chrome reads them: from the core's own environment, else the user's service manager's
// (the session may give it its variables after the core started), else /etc/environment.
// auto_proxy, our rule in the session files, is no server.
func (s *System) envManual() *pac.Upstream {
	get := s.Getenv
	for _, source := range []func() map[string]string{
		func() map[string]string {
			r, err := s.read("systemctl", "--user", "show-environment")
			if err != nil || r.Code != 0 {
				return nil
			}
			return envVars(r.Stdout)
		},
		func() map[string]string {
			data, _ := os.ReadFile(etcEnvironment)
			return envVars(string(data))
		},
	} {
		if hasProxyVar(get) {
			break
		}
		vars := source()
		get = func(name string) string { return vars[name] }
	}
	// Chrome reads these through base::Environment::GetVar, which falls back to the name in
	// capitals when the lower case one is unset.
	value := func(name string) string {
		if v := strings.TrimSpace(get(name)); v != "" {
			return v
		}
		return strings.TrimSpace(get(strings.ToUpper(name)))
	}
	http, https := envProxy(value("http_proxy")), envProxy(value("https_proxy"))
	if all := envProxy(value("all_proxy")); all != "" {
		http, https = all, all
	}
	var bypass []string
	for _, e := range strings.FieldsFunc(value("no_proxy"), func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		switch {
		case e == "*":
			return nil
		case strings.HasPrefix(e, ".") || strings.HasPrefix(e, "*"):
			bypass = append(bypass, e)
		default:
			// A name covers its subdomains too.
			bypass = append(bypass, e, "*."+e)
		}
	}
	return upstream(http, https, "", bypass)
}

func hasProxyVar(get func(string) string) bool {
	for _, name := range envProxyVars {
		if get(name) != "" || get(strings.ToUpper(name)) != "" {
			return true
		}
	}
	return false
}

// envProxy is the rule's answer for a variable's value ("http://host:port/", "host:port",
// "socks5://host:port").
func envProxy(value string) string {
	addr := address(value)
	if addr == "" {
		return ""
	}
	scheme, _, ok := strings.Cut(strings.ToLower(value), "://")
	if !ok {
		scheme = "http"
	}
	switch scheme {
	case "socks", "socks5", "socks5h":
		return socksTo(addr)
	case "socks4", "socks4a":
		return "SOCKS " + addr
	case "https":
		return "HTTPS " + addr
	case "http":
		return proxyTo(addr)
	}
	return ""
}

// envVars reads NAME=value lines (/etc/environment, systemctl show-environment); quotes around
// a value go.
func envVars(text string) map[string]string {
	vars := map[string]string{}
	for _, line := range splitLines(text) {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(name, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "$'") {
			value = value[1:] // systemctl's quoting of special characters
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		vars[strings.TrimSpace(name)] = value
	}
	return vars
}

func wasManual(backup string, manual func(*Snapshot) bool) bool {
	saved := loadBackup(backup)
	return saved != nil && manual(saved)
}

// kdeManual reads kioslaverc's servers ("http://host 8080" or "http://host:8080"), outside a
// KDE desktop too unless desktopOnly.
func (s *System) kdeManual(desktopOnly bool) *pac.Upstream {
	read, _, ok := s.kdeTools(desktopOnly)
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

// loopback: host is this computer: localhost, 127.0.0.0/8 (also short forms like 127.1),
// ::1, or 0.0.0.0 and ::, which connect here too.
func loopback(host string) bool { return localIP(host) != "" }

// localIP: host as an address to dial when it is this computer, else "".
func localIP(host string) string {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return host
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return ip.String()
		}
		return ""
	}
	// 127.1 and 127.0.1, which browsers read as 127.0.0.1: the last part fills the rest.
	parts := strings.Split(host, ".")
	if len(parts) < 2 || len(parts) > 3 || parts[0] != "127" {
		return ""
	}
	ip := net.IPv4(127, 0, 0, 0).To4()
	for i, p := range parts[1:] {
		last := i == len(parts)-2
		bits := 8
		if last {
			bits = 8 * (4 - len(parts) + 1)
		}
		n, err := strconv.ParseUint(p, 10, bits)
		if err != nil {
			return ""
		}
		if !last {
			ip[1+i] = byte(n)
			continue
		}
		for j := 3; j > i; j-- {
			ip[j] = byte(n)
			n >>= 8
		}
	}
	return ip.String()
}

// listening: something takes connections at addr ("host:port").
func (s *System) listening(addr string) bool {
	if s.Listening != nil {
		return s.Listening(addr)
	}
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// deadLocal: every server of up is at this computer and none takes connections: a proxy app
// that is gone (Clash Verge Rev's 127.0.0.1:7897). Put back, such a manual proxy would leave the
// browsers without internet.
func (s *System) deadLocal(up *pac.Upstream) bool {
	addrs := localServers(up)
	for _, addr := range addrs {
		if s.listening(addr) {
			return false
		}
	}
	return len(addrs) > 0
}

// localServers: the addresses to dial of up's servers when every one is at this computer, else
// none.
func localServers(up *pac.Upstream) []string {
	if up == nil {
		return nil
	}
	var addrs []string
	for _, answer := range []string{up.HTTP, up.HTTPS} {
		for _, part := range strings.Split(answer, ";") {
			f := strings.Fields(part)
			if len(f) != 2 {
				continue
			}
			host, port, err := net.SplitHostPort(f[1])
			if err != nil || localIP(host) == "" {
				return nil
			}
			if addr := net.JoinHostPort(localIP(host), port); !slices.Contains(addrs, addr) {
				addrs = append(addrs, addr)
			}
		}
	}
	return addrs
}
