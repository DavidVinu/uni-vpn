package sysproxy

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/pac"
)

// --- Windows ---

func TestWinUpstream(t *testing.T) {
	for _, c := range []struct {
		server, override string
		want             *pac.Upstream
	}{
		{"", "", nil},
		{"proxy.corp:8080", "<local>;*.corp", &pac.Upstream{HTTP: "PROXY proxy.corp:8080", HTTPS: "PROXY proxy.corp:8080",
			Bypass: []string{"<local>", "*.corp"}}},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892", "", &pac.Upstream{
			HTTP: "PROXY 127.0.0.1:7890", HTTPS: "PROXY 127.0.0.1:7891", Bypass: []string{""}}},
		// Only http set: https goes directly, as in Windows' own setting.
		{"http=h:1", "", &pac.Upstream{HTTP: "PROXY h:1", Bypass: []string{""}}},
		// Only SOCKS: for every scheme.
		{"socks=h:1080", "", &pac.Upstream{HTTP: "SOCKS h:1080", HTTPS: "SOCKS h:1080", Bypass: []string{""}}},
		{"http://h:3128/", "", &pac.Upstream{HTTP: "PROXY h:3128", HTTPS: "PROXY h:3128", Bypass: []string{""}}},
		// Nothing that is a server.
		{`a"b:1`, "", nil},
		{"ftp=h:21", "", nil},
	} {
		if got := winUpstream(c.server, c.override); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %+v", c.server, got)
		}
	}
}

func manualWindows(reg *registry, server string) *System {
	s := windowsSystem(reg)
	s.WinManual = func() (string, string, error) { return server, "<local>", nil }
	return s
}

func TestWindowsManual(t *testing.T) {
	if got := manualWindows(&registry{}, "h:1").Manual(""); got == nil || got.HTTP != "PROXY h:1" {
		t.Fatal(got)
	}
	if got := manualWindows(&registry{}, "").Manual(""); got != nil {
		t.Fatal(got)
	}
	s := windowsSystem(&registry{})
	if s.Manual("") != nil {
		t.Fatal("no reader")
	}
	s.WinManual = func() (string, string, error) { return "", "", errors.New("no registry") }
	if s.Manual("") != nil {
		t.Fatal("error")
	}
}

// A manual proxy is kept: our rule goes on beside it and passes everything else to it.
func TestWindowsInstallBesideAManualProxy(t *testing.T) {
	reg := &registry{}
	s := manualWindows(reg, "127.0.0.1:7890")
	backup := tempBackup(t, "backup.json")
	if got, _ := s.Install(1081, backup); got != "manual" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
	if got := s.State(1081); got != "ok" {
		t.Fatal(got)
	}
	// The backup keeps only what we set.
	if got := readBackup(t, backup); got != `{"windows": {"url": ""}}` {
		t.Fatal(got)
	}
	if got, _ := s.Uninstall(backup); got != "restored" || reg.url != "" {
		t.Fatal(got, reg.url)
	}
}

// RE-3: the setup script switched off and a proxy server entered later stays in the package.
func TestWindowsInstallOnceKeepsALaterManualProxy(t *testing.T) {
	reg := &registry{}
	server := ""
	s := windowsSystem(reg)
	s.WinManual = func() (string, string, error) { return server, "", nil }
	backup := tempBackup(t, "backup.json")
	if got, _ := s.InstallOnce(1081, backup, false); got != "ok" {
		t.Fatal(got)
	}
	// Our rule still on: the manual proxy carries everything else, the rule is renewed.
	server = "proxy.corp:8080"
	if got, _ := s.InstallOnce(1081, backup, false); got != "manual" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
	reg.url = ""
	if got := s.State(1081); got != "foreign" {
		t.Fatal(got)
	}
	if got, _ := s.InstallOnce(1081, backup, false); got != "kept" || reg.url != "" {
		t.Fatal(got, reg.url)
	}
	// Switched off again: the rule comes back.
	server = ""
	if got, _ := s.InstallOnce(1081, backup, false); got != "ok" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
}

// SB-1: our own Withdraw (another account held the status port) is not the user's choice: once
// the port is ours again, the rule comes back beside the manual proxy. A rule of another
// program set meanwhile stays.
func TestSBWithdrawnRuleComesBackBesideAManualProxy(t *testing.T) {
	reg := &registry{}
	s := manualWindows(reg, "127.0.0.1:7890")
	backup := tempBackup(t, "backup.json")
	if got, _ := s.InstallOnce(1081, backup, false); got != "manual" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
	if !s.withdraw(1081, backup) || reg.url != "" {
		t.Fatal("not withdrawn", reg.url)
	}
	if got, _ := s.InstallOnce(1081, backup, true); got != "manual" || !IsOurs(reg.url, 1081) {
		t.Fatalf("rule not back: result %q url %q", got, reg.url)
	}
	s.withdraw(1081, backup)
	reg.url = "http://corp/wpad.dat"
	if got, _ := s.InstallOnce(1081, backup, true); got != "kept" || reg.url != "http://corp/wpad.dat" {
		t.Fatal(got, reg.url)
	}
}

func TestSCWithdrawThenInstallOnceWithManualProxy(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	s.WinManual = func() (string, string, error) { return "127.0.0.1:7890", "<local>", nil }
	backup := tempBackup(t, "backup.json")
	if got, _ := s.InstallOnce(1081, backup, false); got != "manual" || !IsOurs(reg.url, 1081) {
		t.Fatal("first", got, reg.url)
	}
	if !s.Withdraw(1081) || reg.url != "" {
		t.Fatal("withdraw", reg.url)
	}
	if got, _ := s.InstallOnce(1081, backup, true); !IsOurs(reg.url, 1081) {
		t.Fatal("rule never comes back", got, reg.url)
	}
}

// --- macOS ---

func macManualAnswers(web string) []answer {
	return append([]answer{
		{"networksetup -getwebproxy Wi-Fi", 0, web},
		{"networksetup -getsecurewebproxy Wi-Fi", 0, "Enabled: Yes\nServer: 127.0.0.1\nPort: 7890\nAuthenticated Proxy Enabled: 0\n"},
		{"networksetup -getsocksfirewallproxy Wi-Fi", 0, "Enabled: No\nServer: \nPort: 0\nAuthenticated Proxy Enabled: 0\n"},
		{"networksetup -getproxybypassdomains Wi-Fi", 0, "*.local\n169.254/16\n"},
	}, macAnswers()...)
}

func TestMacManual(t *testing.T) {
	r := &runner{answers: macManualAnswers("Enabled: No\nServer: \nPort: 0\nAuthenticated Proxy Enabled: 0\n")}
	got := mac(r).Manual("")
	want := &pac.Upstream{HTTPS: "PROXY 127.0.0.1:7890", Bypass: []string{"*.local", "169.254/16"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	// A disabled service is not asked.
	if r.called("networksetup", "-getwebproxy", "Thunderbolt Bridge") {
		t.Fatal(r.calls)
	}
	r = &runner{answers: macManualAnswers("Enabled: Yes\nServer: proxy.corp\nPort: 3128\nAuthenticated Proxy Enabled: 0\n")}
	if got := mac(r).Manual(""); got.HTTP != "PROXY proxy.corp:3128" || got.HTTPS != "PROXY 127.0.0.1:7890" {
		t.Fatalf("%+v", got)
	}
	r = &runner{answers: append([]answer{{"networksetup -getproxybypassdomains", 0, "There aren't any bypass domains set on Wi-Fi.\n"},
		{"networksetup -getsocksfirewallproxy Wi-Fi", 0, "Enabled: Yes\nServer: 127.0.0.1\nPort: 7891\n"},
		{"networksetup -get", 0, "Enabled: No\nServer: \nPort: 0\n"}}, macAnswers()...)}
	want = &pac.Upstream{HTTP: "SOCKS5 127.0.0.1:7891; SOCKS 127.0.0.1:7891", HTTPS: "SOCKS5 127.0.0.1:7891; SOCKS 127.0.0.1:7891"}
	if got := mac(r).Manual(""); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	r = &runner{answers: append([]answer{{"networksetup -get", 0, "Enabled: No\nServer: \nPort: 0\n"}}, macAnswers()...)}
	if got := mac(r).Manual(""); got != nil {
		t.Fatalf("%+v", got)
	}
}

// --- GNOME ---

func gnomeManualAnswers(mode, url string) []answer {
	return append([]answer{
		{"gsettings get org.gnome.system.proxy.http host", 0, "'proxy.corp'\n"},
		{"gsettings get org.gnome.system.proxy.http port", 0, "8080\n"},
		{"gsettings get org.gnome.system.proxy.https host", 0, "''\n"},
		{"gsettings get org.gnome.system.proxy.https port", 0, "0\n"},
		{"gsettings get org.gnome.system.proxy.socks host", 0, "'127.0.0.1'\n"},
		{"gsettings get org.gnome.system.proxy.socks port", 0, "uint32 1080\n"},
		{"gsettings get org.gnome.system.proxy ignore-hosts", 0, "['localhost', '127.0.0.0/8', '*.corp']\n"},
	}, gsettings(mode, url)...)
}

func TestGNOMEManual(t *testing.T) {
	ours := "http://127.0.0.1:1081/proxy.pac?v=1"
	want := &pac.Upstream{HTTP: "PROXY proxy.corp:8080", HTTPS: "SOCKS5 127.0.0.1:1080; SOCKS 127.0.0.1:1080",
		Bypass: []string{"localhost", "127.0.0.0/8", "*.corp"}}
	backup := tempBackup(t, "backup.json")
	// Still manual (our rule not on): its servers.
	if got := gnome((&runner{answers: gnomeManualAnswers("manual", "")}).run).Manual(backup); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	// Our rule replaced it: the backup says it was in use.
	auto := gnome((&runner{answers: gnomeManualAnswers("auto", ours)}).run)
	if got := auto.Manual(backup); got != nil {
		t.Fatalf("no backup: %+v", got)
	}
	os.WriteFile(backup, []byte(`{"mode": "manual", "url": ""}`), 0o600)
	if got := auto.Manual(backup); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	// Servers left from long ago, not in use when we set ours.
	os.WriteFile(backup, []byte(`{"mode": "none", "url": ""}`), 0o600)
	if got := auto.Manual(backup); got != nil {
		t.Fatalf("%+v", got)
	}
	os.WriteFile(backup, []byte(`{"mode": "manual", "url": ""}`), 0o600)
	if got := gnome((&runner{answers: gnomeManualAnswers("none", "")}).run).Manual(backup); got != nil {
		t.Fatalf("switched off since: %+v", got)
	}
	if got := gnome(missing).Manual(backup); got != nil {
		t.Fatal(got)
	}
}

// Withdrawn while another account holds the port, and uninstalled: the manual mode comes back.
func TestGNOMEManualModeComesBack(t *testing.T) {
	backup := tempBackup(t, "backup.json")
	os.WriteFile(backup, []byte(`{"mode": "manual", "url": ""}`), 0o600)
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	if !gnome(r.run).withdraw(1081, backup) || !r.called("gsettings", "set", Schema, "mode", "manual") {
		t.Fatal(r.calls)
	}
	r = &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	if got, _ := gnome(r.run).Uninstall(backup); got != "restored" || !r.called("gsettings", "set", Schema, "mode", "manual") {
		t.Fatal(got, r.calls)
	}
	for _, c := range r.calls {
		if len(c) > 3 && c[1] == "set" && c[2] != Schema {
			t.Fatal("touched the servers:", c)
		}
	}
}

// --- KDE ---

func kdeManualAnswers(typ string) []answer {
	read := "/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key "
	return []answer{
		{"gsettings get", 1, ""},
		{read + "ProxyType", 0, typ + "\n"},
		{read + "Proxy Config Script", 0, "http://127.0.0.1:1081/proxy.pac?v=1\n"},
		{read + "httpProxy", 0, "http://proxy.corp 8080\n"},
		{read + "httpsProxy", 0, "http://proxy.corp:8443\n"},
		{read + "socksProxy", 0, "\n"},
		{read + "NoProxyFor", 0, "localhost,.corp\n"},
		{read + "ReversedException", 0, "false\n"},
	}
}

func TestKDEManual(t *testing.T) {
	want := &pac.Upstream{HTTP: "PROXY proxy.corp:8080", HTTPS: "PROXY proxy.corp:8443", Bypass: []string{"localhost", ".corp"}}
	backup := tempBackup(t, "backup.json")
	if got := kde(&runner{answers: kdeManualAnswers("1")}).Manual(backup); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if got := kde(&runner{answers: kdeManualAnswers("2")}).Manual(backup); got != nil {
		t.Fatalf("no backup: %+v", got)
	}
	os.WriteFile(backup, []byte(`{"kde": {"type": "1", "url": ""}}`), 0o600)
	if got := kde(&runner{answers: kdeManualAnswers("2")}).Manual(backup); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	r := &runner{answers: append([]answer{{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ReversedException", 0, "true\n"}},
		kdeManualAnswers("1")...)}
	if got := kde(r).Manual(backup); got != nil {
		t.Fatalf("reversed: %+v", got)
	}
	// Withdrawn: manual again.
	r = &runner{answers: kdeManualAnswers("2")}
	if !kde(r).withdraw(1081, backup) || !r.called("/usr/bin/kwriteconfig6", "--file", "kioslaverc", "--group", KDEGroup, "--key", "ProxyType", "1") {
		t.Fatal(r.calls)
	}
}

func TestKDEInstallReportsManualProxy(t *testing.T) {
	if got, _ := kde(&runner{answers: kdeManualAnswers("1")}).Install(1081, tempBackup(t, "b.json")); got != "manual" {
		t.Fatal(got)
	}
}
