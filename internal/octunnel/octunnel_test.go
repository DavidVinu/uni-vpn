//go:build libopenconnect

package octunnel

import (
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/messages"
	"github.com/DavidVinu/uni-vpn/internal/tunnel"
	"github.com/DavidVinu/uni-vpn/internal/universities"
)

// A made-up account at Heidelberg's real gateway: the login fails with the program's lines.
func TestHeidelbergRejectsMadeUpAccount(t *testing.T) {
	if os.Getenv("UNI_VPN_NET_TESTS") != "1" {
		t.Skip("set UNI_VPN_NET_TESTS=1 to reach Heidelberg's gateway")
	}
	p, ok := universities.Get("heidelberg")
	if !ok {
		t.Fatal("no heidelberg profile")
	}
	var mu sync.Mutex
	var lines []string
	s, err := Connect(Options{
		Host: p.Host, UserAgent: p.Useragent, User: "ab123" + p.UsernameSuffix, AuthGroup: p.Authgroup,
		UserGroup: p.Usergroup, OS: "linux-64", Password: []byte("wrong-password"),
		TOTPSecret: "base32:JBSWY3DPEHPK3PXP", ReconnectTimeout: 60,
		Line: func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() },
	})
	if err == nil {
		s.Free()
		t.Fatal("logged in with a made-up account")
	}
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(lines, "\n")
	t.Log(all)
	if !strings.Contains(all, "Login failed") || !strings.Contains(all, "Failed to complete authentication") {
		t.Fatal("missing the program's lines")
	}
}

// Without a server the lines and the code are the program's too.
func TestUnreachableServer(t *testing.T) {
	var lines []string
	_, err := Connect(Options{Host: "127.0.0.1:1", UserAgent: "AnyConnect Linux_64 5.1.18.314", User: "x",
		Password: []byte("y"), Line: func(l string) { lines = append(lines, l) }})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatal(err)
	}
	if last := lines[len(lines)-1]; last != "Failed to complete authentication" {
		t.Fatalf("%q", lines)
	}
}

func TestInvalidSoftToken(t *testing.T) {
	var lines []string
	_, err := Connect(Options{Host: "127.0.0.1:1", User: "x", Password: []byte("y"), TOTPSecret: "base32:!!",
		Line: func(l string) { lines = append(lines, l) }})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 || lines[len(lines)-1] != "Soft token string is invalid" {
		t.Fatal(err, lines)
	}
}

// gateway is a TLS server with a certificate nobody trusts; it records the User-Agent.
func gateway(t *testing.T) (host string, agents func() []string) {
	var mu sync.Mutex
	seen := []string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.UserAgent())
		mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func connectWithTrust(t *testing.T, trust int, host string) ([]string, tunnel.Verdict, bool) {
	old := testTrust
	testTrust = trust
	t.Cleanup(func() { testTrust = old })
	var lines []string
	_, err := Connect(Options{Host: host, UserAgent: "AnyConnect Linux_64 5.1.18.314", User: "x",
		Password: []byte("y"), Line: func(l string) { lines = append(lines, l) }})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatal(err)
	}
	c := tunnel.NewClassifier("none")
	for _, l := range lines {
		if v, ok := c.Feed(l); ok {
			return lines, v, true
		}
	}
	return lines, tunnel.Verdict{}, false
}

// On iOS the library's "Server certificate verify failed" comes before the phone's trust
// store has had its say; once that accepts, nothing may read as an untrusted server.
func TestTrustedByThePhoneIsNotUntrusted(t *testing.T) {
	host, agents := gateway(t)
	lines, v, _ := connectWithTrust(t, trustAccept, host)
	if v.Message == messages.ServerUntrusted.Text {
		t.Fatalf("untrusted: %q", lines)
	}
	for _, l := range lines {
		if strings.Contains(strings.ToLower(l), "certificate") {
			t.Fatalf("%q", lines)
		}
	}
	// The name the gateway answers under, which a redirect may change.
	if got := lastTrustHost(); got != "127.0.0.1" {
		t.Fatal(got)
	}
	// Exactly the profile's user agent, like --useragent.
	if got := agents(); len(got) == 0 || got[0] != "AnyConnect Linux_64 5.1.18.314" {
		t.Fatalf("%q", got)
	}
}

func TestRejectedByThePhoneIsUntrusted(t *testing.T) {
	host, _ := gateway(t)
	for _, trust := range []int{trustReject, 0} {
		lines, v, ok := connectWithTrust(t, trust, host)
		if !ok || v.Message != messages.ServerUntrusted.Text ||
			!strings.HasPrefix(strings.Join(lines, "\n"), "POST") ||
			!strings.Contains(strings.Join(lines, "\n"), "Server certificate verify failed") {
			t.Fatalf("%d: %q", trust, lines)
		}
	}
}

func TestQuitReasonOnExit(t *testing.T) {
	var got []string
	o := Options{Line: func(l string) { got = append(got, l) }}
	s := newSession(o)
	s.lines.write("Send BYE packet: Server request\n")
	if code := s.exitCode(-5000); code != 1 || got[len(got)-1] != "Server request; exiting" {
		t.Fatal(code, got)
	}
	s = newSession(o)
	if s.exitCode(-5000); got[len(got)-1] != "Unknown error; exiting." {
		t.Fatal(got)
	}
}

// asa answers every login with a password form (with secondary_password when second is set),
// and every answer with "Login failed."; it records the request bodies.
func asa(t *testing.T, second bool) (host string, bodies func() []string) {
	field := ""
	if second {
		field = `<input type="password" name="secondary_password" label="Second Password:"></input>`
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, string(data))
		mu.Unlock()
		failed := ""
		if !strings.Contains(string(data), `type="init"`) {
			failed = `<error id="88" param1="" param2="">Login failed.</error>`
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<config-auth client="vpn" type="auth-request" aggregate-auth-version="2">
<opaque is-for="sg"><tunnel-group>G</tunnel-group><config-hash>1</config-hash></opaque>
<auth id="main"><message>Please enter your username and password.</message>`+failed+`
<form><input type="text" name="username" label="Username:"></input>
<input type="password" name="password" label="Password:"></input>`+field+`</form></auth></config-auth>`)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// Duo's "push" answers its field in the password's form, but never the form shown again after
// "Login failed.", where it would go in as the password (a second failed sign-in).
func TestPushIsNeverSentAsThePassword(t *testing.T) {
	old := testTrust
	testTrust = trustAccept
	t.Cleanup(func() { testTrust = old })
	for _, second := range []bool{false, true} {
		host, bodies := asa(t, second)
		var lines []string
		_, err := Connect(Options{Host: host, UserAgent: "AnyConnect Linux_64 5.1.18.314", User: "u",
			Password: []byte("wrongpw"), SecondPassword: "push", NoExternalAuth: true,
			Line: func(l string) { lines = append(lines, l) }})
		var exit *ExitError
		if !errors.As(err, &exit) || exit.Code != 1 {
			t.Fatal(second, err)
		}
		all := strings.Join(bodies(), "\n")
		if strings.Contains(all, "<password>push</password>") || strings.Count(all, "<password>wrongpw</password>") != 1 {
			t.Fatalf("%v: %s\n%q", second, all, lines)
		}
		if second != strings.Contains(all, "<secondary_password>push</secondary_password>") {
			t.Fatalf("%v: %s", second, all)
		}
	}
}

// The library trusts the certificates of Options.CAFile besides the system's, like the
// program's --cafile.
func TestCAFileIsTrusted(t *testing.T) {
	var mu sync.Mutex
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	var lines []string
	_, err := Connect(Options{Host: strings.TrimPrefix(srv.URL, "https://"), User: "x", Password: []byte("y"),
		CAFile: ca, Line: func(l string) { lines = append(lines, l) }})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked == 0 || strings.Contains(strings.ToLower(strings.Join(lines, "\n")), "certificate") {
		t.Fatalf("%d %q", asked, lines)
	}
}

// Stanford's default group signs in on a web page; the profile's group has a password form.
// Like the program's --authgroup and --no-external-auth, the first request names the group and
// offers no web sign-in, so the gateway answers with the group's form. Only a library with
// uni_vpn_set_login (Windows, iOS) can do that.
func TestAuthGroupInTheFirstRequest(t *testing.T) {
	if !setsLogin() {
		t.Skip("libopenconnect without uni_vpn_set_login")
	}
	sso, err := os.ReadFile("testdata/stanford-sso.xml")
	if err != nil {
		t.Fatal(err)
	}
	full, err := os.ReadFile("testdata/stanford-full.xml")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		// The real gateway's answers: the default group's web sign-in unless the request
		// names Stanford-Full, which also ends every password with "Login failed.".
		switch {
		case !strings.Contains(string(data), "Stanford-Full"):
			_, _ = w.Write(sso)
		case strings.Contains(string(data), `type="init"`):
			_, _ = w.Write(full)
		default:
			_, _ = w.Write([]byte(strings.Replace(string(full), "</message>",
				`</message><error id="88" param1="" param2="">Login failed.</error>`, 1)))
		}
	}))
	t.Cleanup(srv.Close)
	old := testTrust
	testTrust = trustAccept
	t.Cleanup(func() { testTrust = old })
	var lines []string
	_, err = Connect(Options{Host: strings.TrimPrefix(srv.URL, "https://"), UserAgent: "AnyConnect Windows 5.1.2.42",
		User: "u", Password: []byte("pw"), AuthGroup: "Stanford-Full", NoExternalAuth: true, OS: "win",
		Line: func(l string) { lines = append(lines, l) }})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 || !strings.Contains(bodies[0], "<group-select>Stanford-Full</group-select>") ||
		strings.Contains(bodies[0], "single-sign-on") {
		t.Fatalf("%q", bodies)
	}
	all := strings.Join(lines, "\n")
	if strings.Contains(all, "SSO") || !strings.Contains(all, "Please enter your username and password.") ||
		!strings.Contains(strings.Join(bodies, "\n"), "<password>pw</password>") {
		t.Fatalf("%q\n%q", lines, bodies)
	}
}
