package pac

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/pyjson"
)

func TestDefaults(t *testing.T) {
	want := []string{"sogo.uni-heidelberg.de", "elearning-med.uni-heidelberg.de", "cip.dmed.uni-heidelberg.de",
		"heico.uni-heidelberg.de", "moodle.uni-heidelberg.de", "yoki.urz.uni-heidelberg.de", "m365.urz.uni-heidelberg.de",
		"lsf.uni-heidelberg.de", "telefonbuch.uni-heidelberg.de", "heibot-it.urz.uni-heidelberg.de",
		"doktoranden.uni-heidelberg.de", "myprint.uni-heidelberg.de"}
	if !reflect.DeepEqual(DefaultDomains, want) {
		t.Fatal(DefaultDomains)
	}
}

func TestDefaultsRouteMoodle(t *testing.T) {
	for _, host := range []string{"moodle.uni-heidelberg.de", "exam.moodle.uni-heidelberg.de"} {
		if !Matches(host, DefaultDomains) {
			t.Error(host)
		}
	}
}

func TestDefaultsRouteHeicoLogin(t *testing.T) {
	if !Matches("heico.uni-heidelberg.de", DefaultDomains) {
		t.Fatal()
	}
}

func TestParseNormalizesAndReportsErrorsWithLineNumbers(t *testing.T) {
	text := "Sogo.Uni-Heidelberg.DE\n# comment\n\n*.example.org  # wildcard\nsogo.uni-heidelberg.de\nnot valid\nhttp://\n"
	domains, errs := ParseDomainList(text)
	if !reflect.DeepEqual(domains, []string{"sogo.uni-heidelberg.de", "example.org"}) {
		t.Fatal(domains)
	}
	if len(errs) != 2 || errs[1].String() != `Line 7: "http://" is not a website` {
		t.Fatal(errs)
	}
	if errs[0].String() != `Line 6: "not valid" is not a website` || errs[0].JSON()[1].Value.(pyjson.Object)[0].Value != 6 {
		t.Fatal(errs[0])
	}
}

func TestParseTakesTheHostOfAPastedAddress(t *testing.T) {
	// Copied from the address bar: scheme, sign-in name, port, path, query and anchor go.
	text := "https://sogo.uni-heidelberg.de/SOGo/\nHTTP://Moodle.Uni-X.de\nheico.uni-heidelberg.de:443/\n" +
		"https://user:pw@lsf.uni-x.de:8443/qisserver?state=user#top\nwww.uni-y.de/a/b?c=d\n"
	domains, errs := ParseDomainList(text)
	want := []string{"sogo.uni-heidelberg.de", "moodle.uni-x.de", "heico.uni-heidelberg.de", "lsf.uni-x.de", "www.uni-y.de"}
	if !reflect.DeepEqual(domains, want) || len(errs) != 0 {
		t.Fatal(domains, errs)
	}
	// Still not websites: no host, a mail address, a port that is no number, one word.
	for _, line := range []string{"https://", "name@uni-x.de", "uni-x.de:abc", "https://intranet/", "ftp://x y.de"} {
		if domains, errs := ParseDomainList(line); len(domains) != 0 || len(errs) != 1 {
			t.Fatal(line, domains, errs)
		}
	}
}

func TestParseRejectsSingleLabelAndTooLong(t *testing.T) {
	domains, errs := ParseDomainList("localhost\n" + strings.Repeat("a", 64) + ".de\n")
	if len(domains) != 0 || domains == nil || len(errs) != 2 {
		t.Fatal(domains, errs)
	}
}

// Edge cases checked against the Python implementation.
func TestParsePythonCompatibility(t *testing.T) {
	long := strings.Repeat(strings.Repeat("a", 63)+".", 4)[:254]
	text := "a.b\r\nc.d\re.f\x0bg.h\x1ci.j\u2028\u0130.de\n" + long + "\n " + long[:253] + " \n"
	domains, errs := ParseDomainList(text)
	if !reflect.DeepEqual(domains, []string{"a.b", "c.d", "e.f", "g.h", "i.j", long[:253]}) {
		t.Fatal(domains)
	}
	if len(errs) != 2 || errs[0].String() != "Line 6: \"\u0130.de\" is not a website" ||
		!strings.HasPrefix(errs[1].String(), "Line 7: ") {
		t.Fatal(errs)
	}
	if Matches("\u0130ntra.example", []string{"intra.example"}) {
		t.Fatal("Python lowercases \u0130 to i + combining dot")
	}
}

func TestMatchesHostAndSubdomainsOnly(t *testing.T) {
	d := []string{"sogo.uni-heidelberg.de", "example.org"}
	for host, want := range map[string]bool{
		"sogo.uni-heidelberg.de":    true,
		"SOGO.uni-heidelberg.de.":   true,
		"mail.example.org":          true,
		"notsogo.uni-heidelberg.de": false,
		"uni-heidelberg.de":         false,
		"":                          false,
	} {
		if Matches(host, d) != want {
			t.Errorf("Matches(%q) != %v", host, want)
		}
	}
}

func TestPACListsDomainsAndPort(t *testing.T) {
	text := BuildPAC([]string{"sogo.uni-heidelberg.de", "example.org"}, 1080)
	for _, part := range []string{"function FindProxyForURL(url, host)", `["sogo.uni-heidelberg.de", "example.org"]`,
		`"SOCKS5 127.0.0.1:1080; SOCKS 127.0.0.1:1080"`, `"DIRECT"`} {
		if !strings.Contains(text, part) {
			t.Errorf("missing %s", part)
		}
	}
	if !strings.HasSuffix(text, "}\n") {
		t.Error("no trailing newline")
	}
}

func TestJSONListLikePython(t *testing.T) {
	got := jsonList([]string{"a\"b\\c\x7f\u00e9\U0001F600\x01"})
	want := `["a\"b\\c\u007f\u00e9\ud83d\ude00\u0001"]`
	if got != want {
		t.Fatal(got)
	}
	if jsonList(nil) != "[]" {
		t.Fatal(jsonList(nil))
	}
}

func TestPACEvaluatesLikeTheMatcher(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node missing")
	}
	script := BuildPAC([]string{"sogo.uni-heidelberg.de", "example.org"}, 1080) + `
const cases = ["sogo.uni-heidelberg.de", "SOGO.uni-heidelberg.de.", "mail.example.org", "notsogo.uni-heidelberg.de", "uni-heidelberg.de", "ifconfig.me"];
console.log(JSON.stringify(cases.map(h => FindProxyForURL("https://" + h + "/", h))));
`
	out, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	via := "SOCKS5 127.0.0.1:1080; SOCKS 127.0.0.1:1080"
	want := []string{via, via, via, "DIRECT", "DIRECT", "DIRECT"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// A campus-only portal goes via Uni VPN or, when it refuses, directly; the listed websites only
// via Uni VPN.
func TestPACOrDirectEvaluates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node missing")
	}
	if BuildPACOrDirect([]string{"a.de"}, nil, 1080) != BuildPAC([]string{"a.de"}, 1080) {
		t.Fatal("not the same rule without hosts")
	}
	script := BuildPACOrDirect([]string{"sogo.uni-heidelberg.de"}, []string{"mfa.za.w-hs.de"}, 1080) + `
const cases = ["mfa.za.w-hs.de", "MFA.za.w-hs.de.", "za.w-hs.de", "sogo.uni-heidelberg.de", "ifconfig.me"];
console.log(JSON.stringify(cases.map(h => FindProxyForURL("https://" + h + "/", h))));
`
	out, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	via := "SOCKS5 127.0.0.1:1080; SOCKS 127.0.0.1:1080"
	want := []string{via + "; DIRECT", via + "; DIRECT", "DIRECT", via, "DIRECT"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// evalPAC runs the rule in node for each address and returns the answers.
func evalPAC(t *testing.T, script string, urls []string) []string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node missing")
	}
	list, _ := json.Marshal(urls)
	script += "\nconsole.log(JSON.stringify(" + string(list) + ".map(u => FindProxyForURL(u, new URL(u).hostname.replace(/^\\[|\\]$/g, \"\")))));\n"
	out, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Without a proxy of the user's the rule is the same as before, byte for byte.
func TestPACViaNothingIsTheSameRule(t *testing.T) {
	if BuildPACVia([]string{"a.de"}, []string{"b.de"}, 1080, nil) != BuildPACOrDirect([]string{"a.de"}, []string{"b.de"}, 1080) {
		t.Fatal("rule changed")
	}
	if strings.Contains(BuildPAC([]string{"a.de"}, 1080), "bypass") {
		t.Fatal("bypass without a proxy")
	}
}

// The user's own proxy carries everything not listed, except its bypass list and this computer;
// the listed websites still go through Uni VPN.
func TestPACViaUpstream(t *testing.T) {
	up := &Upstream{HTTP: "PROXY proxy.corp:8080", HTTPS: "PROXY proxy.corp:8443",
		Bypass: []string{"<local>", "*.Corp.example", ".intra.example", "10.*", "169.254/16", " ", "http://wiki.example"}}
	script := BuildPACVia([]string{"sogo.uni-heidelberg.de"}, []string{"mfa.uni-heidelberg.de"}, 1080, up)
	urls := []string{
		"https://sogo.uni-heidelberg.de/", "https://mfa.uni-heidelberg.de/", "http://ifconfig.me/",
		"https://ifconfig.me/", "wss://chat.example/", "http://intranet/", "https://a.corp.example/",
		"https://corp.example/", "https://x.intra.example/", "http://10.1.2.3/", "http://127.0.0.1:1081/",
		"http://localhost:1081/", "http://[::1]/", "http://wiki.example/", "http://169.254.1.1/",
	}
	via := "SOCKS5 127.0.0.1:1080; SOCKS 127.0.0.1:1080"
	httpUp, httpsUp := "PROXY proxy.corp:8080; DIRECT", "PROXY proxy.corp:8443; DIRECT"
	want := []string{
		via, via + "; DIRECT", httpUp,
		httpsUp, httpsUp, "DIRECT", "DIRECT",
		httpsUp, "DIRECT", "DIRECT", "DIRECT",
		"DIRECT", "DIRECT", "DIRECT", httpUp,
	}
	if got := evalPAC(t, script, urls); !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

// Only an http proxy set: https goes directly, as with the system's own setting; no "<local>":
// plain names go to the proxy too.
func TestPACViaUpstreamPerScheme(t *testing.T) {
	up := &Upstream{HTTP: `SOCKS5 h:1; SOCKS h:1`}
	got := evalPAC(t, BuildPACVia(nil, nil, 1080, up), []string{"http://a.de/", "https://a.de/", "http://intranet/"})
	want := []string{"SOCKS5 h:1; SOCKS h:1; DIRECT", "DIRECT", "SOCKS5 h:1; SOCKS h:1; DIRECT"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// Text from the system's settings stays a string in the rule.
func TestPACViaQuotesItsValues(t *testing.T) {
	up := &Upstream{HTTP: `PROXY a"); x(); ("`, Bypass: []string{`a"b`}}
	if got := evalPAC(t, BuildPACVia(nil, nil, 1080, up), []string{"http://a.de/"}); got[0] != `PROXY a"); x(); ("; DIRECT` {
		t.Fatal(got)
	}
}

func tempPath(t *testing.T) string {
	return filepath.Join(t.TempDir(), "domains.txt")
}

func read(t *testing.T, path string, defaults []string) []string {
	t.Helper()
	got, err := ReadDomains(path, defaults)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMissingFileGivesDefaults(t *testing.T) {
	if got := read(t, tempPath(t), DefaultDomains); !reflect.DeepEqual(got, DefaultDomains) {
		t.Fatal(got)
	}
}

func TestMissingFileGivesTheUniversityDefaults(t *testing.T) {
	path := tempPath(t)
	if got := read(t, path, []string{"intranet.example.edu"}); !reflect.DeepEqual(got, []string{"intranet.example.edu"}) {
		t.Fatal(got)
	}
	if got := read(t, path, []string{}); got == nil || len(got) != 0 {
		t.Fatal(got)
	}
}

func TestRoundtripKeepsOrderAndCommentHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "domains.txt")
	if err := WriteDomains(path, []string{"example.org", "sogo.uni-heidelberg.de"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "#") {
		t.Fatal(string(data))
	}
	if got := read(t, path, DefaultDomains); !reflect.DeepEqual(got, []string{"example.org", "sogo.uni-heidelberg.de"}) {
		t.Fatal(got)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || (os.PathSeparator == '/' && info.Mode().Perm()&0o077 != 0) {
		t.Fatal(info.Mode(), err)
	}
}

func TestInvalidLinesAreSkippedWhenReading(t *testing.T) {
	path := tempPath(t)
	os.WriteFile(path, []byte("sogo.uni-heidelberg.de\nbroken\n"), 0o600)
	if got := read(t, path, DefaultDomains); !reflect.DeepEqual(got, []string{"sogo.uni-heidelberg.de"}) {
		t.Fatal(got)
	}
}

func TestEmptyFileMeansNoDomainsNotDefaults(t *testing.T) {
	path := tempPath(t)
	os.WriteFile(path, []byte("# nothing\n"), 0o600)
	if got := read(t, path, DefaultDomains); got == nil || len(got) != 0 {
		t.Fatal(got)
	}
}

func TestInvalidUTF8IsAnError(t *testing.T) {
	path := tempPath(t)
	os.WriteFile(path, []byte("\xff\n"), 0o600)
	if _, err := ReadDomains(path, DefaultDomains); err == nil {
		t.Fatal("no error")
	}
}

// The status page and the browsers' PAC file read the list while the app or syncing saves it:
// they must never see it empty, and the file keeps its mode.
func TestReadersNeverSeeAHalfWrittenList(t *testing.T) {
	path := tempPath(t)
	list := []string{"example.org", "sogo.uni-heidelberg.de"}
	if err := WriteDomains(path, list); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 500 {
			WriteDomains(path, list)
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		if got := read(t, path, nil); !reflect.DeepEqual(got, list) {
			t.Fatal(got)
		}
	}
	if info, err := os.Stat(path); err != nil || (os.PathSeparator == '/' && info.Mode().Perm() != 0o640) {
		t.Fatal(info.Mode(), err)
	}
}

// SB-5: a manual proxy on Uni VPN's own ports would send everything in a loop.
func TestUpstreamWithoutLoops(t *testing.T) {
	var none *Upstream
	if none.WithoutLoops(1080, 1081) != nil {
		t.Fatal("nil")
	}
	for _, c := range []struct {
		up, want *Upstream
	}{
		{&Upstream{HTTP: "PROXY 127.0.0.1:1081", HTTPS: "PROXY 127.0.0.1:1081"}, nil},
		{&Upstream{HTTP: "SOCKS5 localhost:1080; SOCKS localhost:1080", HTTPS: "SOCKS5 localhost:1080; SOCKS localhost:1080"}, nil},
		{&Upstream{HTTP: "PROXY [::1]:1081", HTTPS: "PROXY proxy.corp:1081", Bypass: []string{"*.corp"}},
			&Upstream{HTTPS: "PROXY proxy.corp:1081", Bypass: []string{"*.corp"}}},
		{&Upstream{HTTP: "SOCKS 127.0.0.1"}, nil},
		// TA-L7: other names and addresses of this computer.
		{&Upstream{HTTP: "PROXY 0.0.0.0:1081", HTTPS: "PROXY [::]:1081"}, nil},
		{&Upstream{HTTP: "PROXY ip6-localhost:1081", HTTPS: "SOCKS5 ip6-loopback:1080"}, nil},
		{&Upstream{HTTP: "PROXY 127.0.0.1:7890", HTTPS: "PROXY 127.0.0.1:7890"},
			&Upstream{HTTP: "PROXY 127.0.0.1:7890", HTTPS: "PROXY 127.0.0.1:7890"}},
	} {
		if got := c.up.WithoutLoops(1080, 1081); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: %+v", c.up, got)
		}
	}
}
