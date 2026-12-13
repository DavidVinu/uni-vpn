// Package pac holds the domain list and the PAC file (Proxy Auto-Config) for the browsers.
// It mirrors uni_vpn/pac.py; file format and PAC text must stay identical.
//
// The browsers fetch the rule from the daemon (/proxy.pac): listed hosts and their
// subdomains go via SOCKS5 127.0.0.1:<socks_port>, everything else direct or via the proxy
// server the user set by hand (Upstream).
//
// Each proxy is given twice, "SOCKS5 127.0.0.1:<port>; SOCKS 127.0.0.1:<port>": Safari (and
// everything else on CFNetwork, also on iPhone) drops the SOCKS5 keyword without a word and
// would connect directly, but speaks SOCKS5 behind plain SOCKS. Chrome and Firefox take
// SOCKS5; their SOCKS is SOCKS4, which Uni VPN refuses, so they never fall back to it.
package pac

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/DavidVinu/uni-vpn/internal/atomicfile"
	"github.com/DavidVinu/uni-vpn/internal/i18n"
	"github.com/DavidVinu/uni-vpn/internal/platform"
)

// DefaultDomains are Heidelberg's defaults. Callers must not modify the slice.
var DefaultDomains = []string{
	"sogo.uni-heidelberg.de",
	"elearning-med.uni-heidelberg.de",
	// elearning-med embeds matomo.js from there; the host is reachable only on the university
	// network, and otherwise the browser waits until the connection times out (Chrome: 136 s).
	"cip.dmed.uni-heidelberg.de",
	// heiCO login uses the UHDLOGINTERNAL realm, which answers 403 "Nur intern zugaenglich"
	// outside the university network.
	"heico.uni-heidelberg.de",
	// Moodle (and exam.moodle) open only on the university network or over the VPN since
	// July 2024 (URZ).
	"moodle.uni-heidelberg.de",
	// YoKI (the AI platform) and the Microsoft 365 license portal open only on the university
	// network or over the VPN (URZ).
	"yoki.urz.uni-heidelberg.de",
	"m365.urz.uni-heidelberg.de",
	// The people, institutions and rooms search and the phone book ("auf Campusnetz
	// beschränkt") in the search panel of every university page, and URZ's IT chatbot in every
	// URZ page's footer: they open only on the university network or over the VPN.
	"lsf.uni-heidelberg.de",
	"telefonbuch.uni-heidelberg.de",
	"heibot-it.urz.uni-heidelberg.de",
	// heiDOCS, the doctoral candidates' online file: behind the same campus-only proxy as LSF.
	"doktoranden.uni-heidelberg.de",
	// The web print portal (Ricoh myPrint) on URZ's printing page, where students upload a job to
	// print at any campus printer: it opens only on the university network.
	"myprint.uni-heidelberg.de",
}

const label = `[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?`

// hostRE is HOST_RE without its length lookahead (RE2 has none); validHost checks the length.
var hostRE = regexp.MustCompile(`^` + label + `(?:\.` + label + `)+$`)

// Header is the first line written to domains.txt.
const Header = "# uni-vpn: domains that go through the university. One per line, also covers subdomains, # starts a comment.\n"

func validHost(s string) bool {
	return len(s) >= 1 && len(s) <= 253 && hostRE.MatchString(s)
}

// NormalizeHost trims whitespace, lowercases and drops trailing dots.
func NormalizeHost(value string) string {
	return strings.TrimRight(pyLower(strings.TrimFunc(value, pyIsSpace)), ".")
}

// ParseDomainList returns (domains, errors). Errors name the line so the status page can
// show them. Both slices are non-nil.
func ParseDomainList(text string) (domains []string, errs []i18n.Text) {
	domains, errs = []string{}, []i18n.Text{}
	seen := map[string]bool{}
	for i, raw := range splitLines(text) {
		before, _, _ := strings.Cut(raw, "#")
		line := NormalizeHost(before)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(NormalizeHost(hostOf(line)), "*.")
		if !validHost(line) {
			errs = append(errs, i18n.T("domains.not_hostname", "line", i+1, "text", strings.TrimFunc(raw, pyIsSpace)))
			continue
		}
		if !seen[line] {
			seen[line] = true
			domains = append(domains, line)
		}
	}
	return domains, errs
}

// hostOf is the host of an address copied from the browser's address bar
// ("https://user@sogo.uni-heidelberg.de:443/SOGo/?x"); anything else stays as it is.
func hostOf(value string) string {
	_, rest, scheme := strings.Cut(value, "://")
	if scheme {
		value = rest
	}
	if end := strings.IndexAny(value, "/?"); end >= 0 {
		value = value[:end]
	}
	if scheme {
		// Only behind a scheme: "name@uni.de" alone is a mail address, not a website.
		value = value[strings.LastIndex(value, "@")+1:]
	}
	if host, port, ok := strings.Cut(value, ":"); ok && port != "" && strings.Trim(port, "0123456789") == "" {
		value = host
	}
	return value
}

// Matches reports whether host is one of domains or a subdomain of one.
func Matches(host string, domains []string) bool {
	h := NormalizeHost(host)
	if h == "" {
		return false
	}
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// Direct is the rule that sends everything directly: for another account of this computer,
// whose browser must not use this account's VPN, and while another program holds the SOCKS
// port.
const Direct = "function FindProxyForURL(url, host) {\n  return \"DIRECT\";\n}\n"

// BuildPAC returns the PAC script for domains via SOCKS5 127.0.0.1:port.
func BuildPAC(domains []string, port int) string { return BuildPACOrDirect(domains, nil, port) }

// BuildPACOrDirect is BuildPAC plus hosts that go via the port or, when it refuses, directly
// ("SOCKS5 127.0.0.1:port; SOCKS 127.0.0.1:port; DIRECT").
func BuildPACOrDirect(domains, orDirect []string, port int) string {
	return BuildPACVia(domains, orDirect, port, nil)
}

// Upstream is the proxy server the user set by hand (a company proxy, Clash, v2rayN). Our rule
// takes precedence over it, so everything not listed goes there instead of directly.
type Upstream struct {
	// HTTP and HTTPS are the rule's answers for http: and https: addresses, such as
	// "PROXY proxy:8080"; "" goes directly.
	HTTP, HTTPS string
	// Bypass goes directly: "<local>" (names without a dot) and hosts, "*" a wildcard.
	Bypass []string
}

// WithoutLoops drops the answers that point at one of ports on this computer (Uni VPN's own:
// set there by mistake, everything would go in a loop). nil when none is left.
func (up *Upstream) WithoutLoops(ports ...int) *Upstream {
	if up == nil {
		return nil
	}
	loops := func(answer string) bool {
		for _, part := range strings.Split(answer, ";") {
			f := strings.Fields(part)
			if len(f) != 2 {
				continue
			}
			host, port, err := net.SplitHostPort(f[1])
			if err != nil {
				// No port: the default of the kind.
				host, port = strings.Trim(f[1], "[]"), "80"
				if strings.HasPrefix(strings.ToUpper(f[0]), "SOCKS") {
					port = "1080"
				}
			}
			n, _ := strconv.Atoi(port)
			ip := net.ParseIP(host)
			name := strings.ToLower(strings.TrimSuffix(host, "."))
			local := slices.Contains([]string{"localhost", "ip6-localhost", "ip6-loopback"}, name) ||
				(ip != nil && (ip.IsLoopback() || ip.IsUnspecified()))
			if slices.Contains(ports, n) && local {
				return true
			}
		}
		return false
	}
	c := *up
	if loops(c.HTTP) {
		c.HTTP = ""
	}
	if loops(c.HTTPS) {
		c.HTTPS = ""
	}
	if c.HTTP == "" && c.HTTPS == "" {
		return nil
	}
	return &c
}

// bypassRE: a bypass entry as a regular expression, "" for one that is no host pattern (an
// address range like 10.0.0.0/8, which would need a DNS lookup).
func bypassRE(entry string) string {
	e := strings.ToLower(strings.TrimSpace(entry))
	if _, rest, ok := strings.Cut(e, "://"); ok {
		e = rest
	}
	if strings.HasPrefix(e, ".") {
		e = "*" + e
	}
	if e == "" || strings.ContainsAny(e, "/ <>") {
		return ""
	}
	return "^" + strings.ReplaceAll(regexp.QuoteMeta(e), `\*`, ".*") + "$"
}

// upstreamLines ends the rule: past the bypass list to the user's proxy, else directly.
func upstreamLines(up *Upstream) []string {
	local := false
	// This computer itself: Uni VPN's own page and other local programs.
	patterns := []string{bypassRE("localhost"), bypassRE("127.*"), bypassRE("::1"), bypassRE("[::1]")}
	for _, e := range up.Bypass {
		if strings.EqualFold(strings.TrimSpace(e), "<local>") {
			local = true
		} else if re := bypassRE(e); re != "" && !slices.Contains(patterns, re) {
			patterns = append(patterns, re)
		}
	}
	answer := func(proxy string) string {
		if proxy == "" {
			return "DIRECT"
		}
		return proxy + "; DIRECT"
	}
	lines := []string{"  var bypass = " + jsonList(patterns) + ";"}
	if local {
		lines = append(lines, `  if (host.indexOf(".") < 0 && host.indexOf(":") < 0) return "DIRECT";`)
	}
	return append(lines,
		"  for (var j = 0; j < bypass.length; j++) {",
		`    if (new RegExp(bypass[j]).test(host)) return "DIRECT";`,
		"  }",
		"  var scheme = url.slice(0, 6).toLowerCase();",
		`  if (scheme === "https:" || scheme.slice(0, 4) === "wss:") return `+jsonString(answer(up.HTTPS))+";",
		"  return "+jsonString(answer(up.HTTP))+";")
}

// BuildPACVia is BuildPACOrDirect where everything else goes via the user's own proxy, when
// up is not nil.
func BuildPACVia(domains, orDirect []string, port int, up *Upstream) string {
	address := "127.0.0.1:" + strconv.Itoa(port)
	socks := "SOCKS5 " + address + "; SOCKS " + address
	lines := []string{"function FindProxyForURL(url, host) {"}
	if len(orDirect) > 0 {
		lines = append(lines, "  var orDirect = "+jsonList(orDirect)+";")
	}
	lines = append(lines,
		"  var domains = "+jsonList(domains)+";",
		"  host = host.toLowerCase();",
		`  if (host.charAt(host.length - 1) === ".") host = host.slice(0, -1);`)
	loop := func(list, result string) {
		lines = append(lines,
			"  for (var i = 0; i < "+list+".length; i++) {",
			"    var d = "+list+"[i];",
			`    if (host === d || (host.length > d.length && host.slice(-(d.length + 1)) === "." + d)) {`,
			`      return "`+result+`";`,
			"    }",
			"  }")
	}
	if len(orDirect) > 0 {
		loop("orDirect", socks+"; DIRECT")
	}
	loop("domains", socks)
	if up != nil {
		lines = append(lines, upstreamLines(up)...)
	} else {
		lines = append(lines, `  return "DIRECT";`)
	}
	lines = append(lines, "}", "")
	return strings.Join(lines, "\n")
}

// DomainsPath is domains.txt in the config directory.
func DomainsPath() string {
	return filepath.Join(platform.ConfigDir(), "domains.txt")
}

// ReadDomains reads the domain list; invalid lines are skipped. If the file is missing,
// defaults apply (a copy). Python's read_domains(path) without defaults is
// ReadDomains(path, DefaultDomains); an empty defaults slice means no domains.
func ReadDomains(path string, defaults []string) ([]string, error) {
	data, err := atomicfile.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return append([]string{}, defaults...), nil
	}
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s: not valid UTF-8", path)
	}
	domains, _ := ParseDomainList(string(data))
	return domains, nil
}

// WriteDomains writes the header and one domain per line. A missing directory is created
// with mode 0700 (its missing parents with default permissions, like Python's mkdir).
func WriteDomains(path string, domains []string) error {
	if err := mkdirParents(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(Header)
	for _, d := range domains {
		b.WriteString(d)
		b.WriteString("\n")
	}
	text := b.String()
	if runtime.GOOS == "windows" {
		// Python's write_text translates newlines in text mode.
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	// In one step: the status page and the browsers read the list while it is saved.
	return atomicfile.Write(path, []byte(text))
}

func mkdirParents(dir string, mode os.FileMode) error {
	err := os.Mkdir(dir, mode)
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return err
		}
		if err := mkdirParents(parent, 0o777); err != nil {
			return err
		}
		err = os.Mkdir(dir, mode)
		if err == nil {
			return nil
		}
	}
	if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
		return nil
	}
	return err
}

// pyIsSpace matches Python's str.isspace().
func pyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// pyLower is str.lower(): simple mappings plus the one unconditional special mapping.
func pyLower(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\u0130' {
			b.WriteString("i\u0307")
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// splitLines is str.splitlines(): the same line boundaries, no trailing empty line.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, s[start:i])
			start = i + size
		case '\r':
			lines = append(lines, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				size++
			}
			start = i + size
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// jsonString is one string as jsonList writes it.
func jsonString(s string) string {
	list := jsonList([]string{s})
	return list[1 : len(list)-1]
}

// jsonList is json.dumps(list_of_str) with Python's defaults (ensure_ascii, ", ").
func jsonList(items []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('"')
		for _, r := range s {
			switch {
			case r == '"':
				b.WriteString(`\"`)
			case r == '\\':
				b.WriteString(`\\`)
			case r == '\n':
				b.WriteString(`\n`)
			case r == '\r':
				b.WriteString(`\r`)
			case r == '\t':
				b.WriteString(`\t`)
			case r == '\b':
				b.WriteString(`\b`)
			case r == '\f':
				b.WriteString(`\f`)
			case r >= ' ' && r <= '~':
				b.WriteRune(r)
			case r > 0xFFFF:
				r -= 0x10000
				fmt.Fprintf(&b, `\u%04x\u%04x`, 0xD800+(r>>10), 0xDC00+(r&0x3FF))
			default:
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		}
		b.WriteByte('"')
	}
	b.WriteByte(']')
	return b.String()
}
