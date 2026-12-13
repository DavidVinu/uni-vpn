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

// scutil --proxy on a Mac on Wi-Fi (en0) with our rule and the given top-level lines; the copy
// for the interface (__SCOPED__) has a web proxy of its own, which must not count.
func scutilAnswer(lines string) []answer {
	return []answer{{"scutil --proxy", 0, `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  FTPPassive : 1
` + lines + `  ProxyAutoConfigEnable : 1
  ProxyAutoConfigURLString : http://127.0.0.1:1081/proxy.pac?v=1733000000
  __SCOPED__ : <dictionary> {
    en0 : <dictionary> {
      ExceptionsList : <array> {
        0 : *.scoped
      }
      HTTPEnable : 1
      HTTPPort : 9999
      HTTPProxy : scoped.example
      ProxyAutoConfigEnable : 1
      ProxyAutoConfigURLString : http://127.0.0.1:1081/proxy.pac?v=1733000000
    }
  }
}
`}}
}

func TestMacManual(t *testing.T) {
	for _, c := range []struct {
		lines string
		want  *pac.Upstream
	}{
		// SD-1, SB-2: the service in use has no proxy (another service's is not in scutil's view).
		{"", nil},
		{"  HTTPEnable : 0\n  HTTPPort : 3128\n  HTTPProxy : 10.20.0.5\n", nil},
		{"  HTTPSEnable : 1\n  HTTPSPort : 7890\n  HTTPSProxy : 127.0.0.1\n",
			&pac.Upstream{HTTPS: "PROXY 127.0.0.1:7890", Bypass: []string{"*.local", "169.254/16"}}},
		{"  ExcludeSimpleHostnames : 1\n  HTTPEnable : 1\n  HTTPPort : 3128\n  HTTPProxy : proxy.corp\n" +
			"  HTTPSEnable : 1\n  HTTPSPort : 3128\n  HTTPSProxy : proxy.corp\n",
			&pac.Upstream{HTTP: "PROXY proxy.corp:3128", HTTPS: "PROXY proxy.corp:3128",
				Bypass: []string{"*.local", "169.254/16", "<local>"}}},
		{"  SOCKSEnable : 1\n  SOCKSPort : 7891\n  SOCKSProxy : 127.0.0.1\n",
			&pac.Upstream{HTTP: "SOCKS5 127.0.0.1:7891; SOCKS 127.0.0.1:7891", HTTPS: "SOCKS5 127.0.0.1:7891; SOCKS 127.0.0.1:7891",
				Bypass: []string{"*.local", "169.254/16"}}},
		// SD-L3: an IPv6 server.
		{"  HTTPEnable : 1\n  HTTPPort : 3128\n  HTTPProxy : fd00::5\n",
			&pac.Upstream{HTTP: "PROXY [fd00::5]:3128", Bypass: []string{"*.local", "169.254/16"}}},
	} {
		r := &runner{answers: scutilAnswer(c.lines)}
		if got := mac(r).Manual(""); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %+v", c.lines, got)
		}
		// SB-3, SD-L1: one command.
		if len(r.calls) != 1 {
			t.Errorf("%d commands: %v", len(r.calls), r.calls)
		}
	}
	if got := mac(&runner{answers: []answer{{"scutil", 1, ""}}}).Manual(""); got != nil {
		t.Fatal(got)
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

// SD-L3: IPv6 servers get brackets, as a rule's answer needs them.
func TestIPv6Address(t *testing.T) {
	for _, c := range [][3]string{
		{"::1", "3128", "[::1]:3128"},
		{"fd00::5", "uint32 8080", "[fd00::5]:8080"},
		{"[::1]", "3128", "[::1]:3128"},
		{"::1", "0", "[::1]"},
		{"proxy.corp", "8080", "proxy.corp:8080"},
		{"fe80::1%en0", "3128", ""},
	} {
		if got := hostPort(c[0], c[1]); got != c[2] {
			t.Errorf("%q %q: %q", c[0], c[1], got)
		}
	}
	if got := address("http://[::1]:3128/"); got != "[::1]:3128" {
		t.Error(got)
	}
	if got := address("::1"); got != "[::1]" {
		t.Error(got)
	}
}
