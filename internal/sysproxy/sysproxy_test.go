package sysproxy

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type answer struct {
	prefix string
	code   int
	out    string
}

// runner captures commands and returns prepared answers (the first matching prefix wins).
type runner struct {
	calls   [][]string
	answers []answer
}

func (r *runner) run(args []string, timeout time.Duration) (Result, error) {
	r.calls = append(r.calls, args)
	joined := strings.Join(args, " ")
	for _, a := range r.answers {
		if strings.HasPrefix(joined, a.prefix) {
			return Result{Code: a.code, Stdout: a.out}, nil
		}
	}
	return Result{}, nil
}

func (r *runner) called(args ...string) bool {
	for _, c := range r.calls {
		if reflect.DeepEqual(c, args) {
			return true
		}
	}
	return false
}

func missing(args []string, timeout time.Duration) (Result, error) {
	return Result{}, &os.PathError{Op: "exec", Path: args[0], Err: os.ErrNotExist}
}

func system(goos string, run Runner, env map[string]string) *System {
	return &System{
		GOOS:       goos,
		Run:        run,
		Getenv:     func(k string) string { return env[k] },
		FindBinary: func(string) string { return "" },
		WinGet:     func() (string, error) { return "", errors.New("no registry") },
		WinSet:     func(string) error { return errors.New("no registry") },
		Now:        time.Now,
	}
}

func gnome(run Runner) *System {
	return system("linux", run, map[string]string{"XDG_CURRENT_DESKTOP": "ubuntu:GNOME"})
}

func tempBackup(t *testing.T, name string) string { return filepath.Join(t.TempDir(), name) }

func readBackup(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func gsettings(mode, url string) []answer {
	return []answer{
		{"gsettings get org.gnome.system.proxy mode", 0, "'" + mode + "'\n"},
		{"gsettings get org.gnome.system.proxy autoconfig-url", 0, "'" + url + "'\n"},
	}
}

func TestPacURLWithAndWithoutVersion(t *testing.T) {
	if got := PacURL(1081); got != "http://127.0.0.1:1081/proxy.pac" {
		t.Fatal(got)
	}
	if got := PacURLVersion(1081, 42); got != "http://127.0.0.1:1081/proxy.pac?v=42" {
		t.Fatal(got)
	}
	if !IsOurs("http://127.0.0.1:1081/proxy.pac?v=7", 1081) || IsOurs("http://127.0.0.1:1082/proxy.pac", 1081) ||
		IsOurs("", 1081) {
		t.Fatal("IsOurs")
	}
}

// --- Linux (GNOME) ---

func TestLinuxCurrentReadsGsettings(t *testing.T) {
	r := &runner{answers: gsettings("auto", "http://x/p.pac")}
	got := gnome(r.run).Current()
	want := &Snapshot{GNOME: &GNOME{Mode: "auto", URL: "http://x/p.pac"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestLinuxCurrentWithoutGsettingsIsNil(t *testing.T) {
	if got := gnome(missing).Current(); got != nil {
		t.Fatalf("%+v", got)
	}
}

func TestLinuxApplySetsAutoModeAndURL(t *testing.T) {
	r := &runner{}
	if err := gnome(r.run).Apply("http://127.0.0.1:1081/proxy.pac"); err != nil {
		t.Fatal(err)
	}
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "autoconfig-url", "http://127.0.0.1:1081/proxy.pac") ||
		!r.called("gsettings", "set", "org.gnome.system.proxy", "mode", "auto") {
		t.Fatal(r.calls)
	}
}

func TestLinuxRestorePutsPreviousValuesBack(t *testing.T) {
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	if err := gnome(r.run).Restore(&Snapshot{GNOME: &GNOME{Mode: "none"}}); err != nil {
		t.Fatal(err)
	}
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "mode", "none") ||
		!r.called("gsettings", "set", "org.gnome.system.proxy", "autoconfig-url", "") {
		t.Fatal(r.calls)
	}
}

func TestLinuxRefreshBumpsURLVersionSoBrowsersRefetch(t *testing.T) {
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	s := gnome(r.run)
	s.Now = func() time.Time { return time.Unix(1700000000, 900_000_000) }
	s.Refresh(1081)
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "autoconfig-url", "http://127.0.0.1:1081/proxy.pac?v=1700000000") {
		t.Fatal(r.calls)
	}
}

// Changes within a second (a sync join: the account, then the websites) each give a new
// address; the browsers read the rule again only when it changes.
func TestRefreshTwiceInASecondChangesTheAddressTwice(t *testing.T) {
	now := func() time.Time { return time.Unix(1700000000, 0) }
	reg := &registry{url: "http://127.0.0.1:1081/proxy.pac?v=1700000000"}
	s := windowsSystem(reg)
	s.Now = now
	s.Refresh(1081)
	if reg.url != "http://127.0.0.1:1081/proxy.pac?v=1700000001" {
		t.Fatal(reg.url)
	}
	s.Refresh(1081) // a third
	if reg.url != "http://127.0.0.1:1081/proxy.pac?v=1700000002" {
		t.Fatal(reg.url)
	}
	reg.url = "http://127.0.0.1:1081/proxy.pac"
	s.Refresh(1081)
	if reg.url != "http://127.0.0.1:1081/proxy.pac?v=1700000000" {
		t.Fatal(reg.url)
	}
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1700000000")}
	g := gnome(r.run)
	g.Now = now
	g.Refresh(1081)
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "autoconfig-url", "http://127.0.0.1:1081/proxy.pac?v=1700000001") {
		t.Fatal(r.calls)
	}
	r = &runner{answers: append([]answer{
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, "2\n"},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, "http://127.0.0.1:1081/proxy.pac?v=1700000000\n"},
	}, kdeAnswers()...)}
	k := kde(r)
	k.Now = now
	k.Refresh(1081)
	if !r.called("/usr/bin/kwriteconfig6", "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "Proxy Config Script", "http://127.0.0.1:1081/proxy.pac?v=1700000001") {
		t.Fatal(r.calls)
	}
}

func TestLinuxRefreshLeavesAForeignSettingAlone(t *testing.T) {
	for _, c := range [][2]string{{"auto", "http://corp/wpad.dat"}, {"manual", "http://127.0.0.1:1081/proxy.pac"}, {"none", ""}} {
		r := &runner{answers: gsettings(c[0], c[1])}
		gnome(r.run).Refresh(1081)
		for _, call := range r.calls {
			if len(call) > 1 && call[0] == "gsettings" && call[1] == "set" {
				t.Fatal(c[0], r.calls)
			}
		}
	}
}

func TestLinuxFailedGsettingsSetIsReported(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	r := &runner{answers: append(gsettings("none", ""), answer{"gsettings set", 1, ""})}
	s := gnome(r.run)
	if got, err := s.Install(1081, backup); got != "failed" || err != nil {
		t.Fatal(got, err)
	}
	r = &runner{answers: append(gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1"), answer{"gsettings set", 1, ""})}
	if got, err := gnome(r.run).Uninstall(backup); got != "failed" || err != nil {
		t.Fatal(got, err)
	}
	if !exists(backup) {
		t.Fatal("backup must stay for another try")
	}
}

func TestLinuxKDEBackupIsRestoredOutsideTheKDESession(t *testing.T) {
	// Uninstall over SSH: XDG_CURRENT_DESKTOP is not KDE, kwriteconfig must still run.
	backup := tempBackup(t, "proxy-backup.json")
	os.WriteFile(backup, []byte(`{"kde": {"type": "0", "url": ""}}`), 0o600)
	r := &runner{answers: kdeOurs()}
	s := system("linux", r.run, map[string]string{"XDG_CURRENT_DESKTOP": ""})
	s.FindBinary = func(name string) string { return "/usr/bin/" + name }
	if got, err := s.Uninstall(backup); got != "restored" || err != nil {
		t.Fatal(got, err)
	}
	if !r.called("/usr/bin/kwriteconfig6", "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "0") {
		t.Fatal(r.calls)
	}
	if exists(backup) {
		t.Fatal("backup left")
	}
}

func TestLinuxKDEBackupWithoutKwriteconfigIsKept(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	os.WriteFile(backup, []byte(`{"kde": {"type": "0", "url": ""}}`), 0o600)
	r := &runner{}
	if got, _ := gnome(r.run).Uninstall(backup); got != "failed" {
		t.Fatal(got)
	}
	if !exists(backup) {
		t.Fatal("backup removed")
	}
}

func TestLinuxInstallBacksUpThenAppliesAndUninstallRestores(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	r := &runner{answers: gsettings("none", "")}
	if got, err := gnome(r.run).Install(1081, backup); got != "ok" || err != nil {
		t.Fatal(got, err)
	}
	// Byte-identical to Python's json.dumps.
	if got := readBackup(t, backup); got != `{"mode": "none", "url": ""}` {
		t.Fatal(got)
	}
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "mode", "auto") {
		t.Fatal(r.calls)
	}
	r2 := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	if got, err := gnome(r2.run).Uninstall(backup); got != "restored" || err != nil {
		t.Fatal(got, err)
	}
	if !r2.called("gsettings", "set", "org.gnome.system.proxy", "mode", "none") {
		t.Fatal(r2.calls)
	}
	if exists(backup) {
		t.Fatal("backup left")
	}
}

func TestLinuxInstallKeepsExistingBackupWhenRerun(t *testing.T) {
	// On the second install.sh our own entry is active; the original state stays backed up.
	backup := tempBackup(t, "proxy-backup.json")
	os.WriteFile(backup, []byte(`{"mode": "none", "url": ""}`), 0o600)
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	gnome(r.run).Install(1081, backup)
	if got := readBackup(t, backup); got != `{"mode": "none", "url": ""}` {
		t.Fatal(got)
	}
}

func TestLinuxInstallReportsForeignProxy(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	r := &runner{answers: gsettings("auto", "http://corp/wpad.dat")}
	if got, _ := gnome(r.run).Install(1081, backup); got != "replaced" {
		t.Fatal(got)
	}
	if got := readBackup(t, backup); got != `{"mode": "auto", "url": "http://corp/wpad.dat"}` {
		t.Fatal(got)
	}
}

// A manual proxy is not replaced: our rule passes everything else to it, and the backup knows
// it was in use.
func TestLinuxInstallReportsManualProxy(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	r := &runner{answers: gsettings("manual", "")}
	if got, _ := gnome(r.run).Install(1081, backup); got != "manual" {
		t.Fatal(got)
	}
	if got := readBackup(t, backup); got != `{"mode": "manual", "url": ""}` {
		t.Fatal(got)
	}
}

func TestLinuxInstallWithoutGsettings(t *testing.T) {
	if got, _ := gnome(missing).Install(1081, tempBackup(t, "b.json")); got != "unavailable" {
		t.Fatal(got)
	}
}

func TestLinuxUninstallWithoutBackupIsNoop(t *testing.T) {
	r := &runner{}
	if got, _ := gnome(r.run).Uninstall(tempBackup(t, "missing.json")); got != "unset" {
		t.Fatal(got)
	}
	if len(r.calls) != 0 {
		t.Fatal(r.calls)
	}
}

func TestLinuxStateForDoctor(t *testing.T) {
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=3")}
	if got := gnome(r.run).State(1081); got != "ok" {
		t.Fatal(got)
	}
	r = &runner{answers: []answer{{"gsettings get org.gnome.system.proxy mode", 0, "'none'\n"}}}
	if got := gnome(r.run).State(1081); got != "unset" {
		t.Fatal(got)
	}
	r = &runner{answers: []answer{{"gsettings get org.gnome.system.proxy mode", 0, "'manual'\n"}}}
	if got := gnome(r.run).State(1081); got != "foreign" {
		t.Fatal(got)
	}
}

// --- macOS ---

func macAnswers() []answer {
	return []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n*Thunderbolt Bridge\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: (null)\nEnabled: No\n"},
	}
}

func mac(r *runner) *System { return system("darwin", r.run, nil) }

func TestMacCurrentListsEnabledServices(t *testing.T) {
	got := mac(&runner{answers: macAnswers()}).Current()
	want := &Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got.Mac)
	}
	data, _ := got.MarshalJSON()
	if string(data) != `{"services": {"Wi-Fi": {"url": "", "enabled": false}}}` {
		t.Fatal(string(data))
	}
}

func TestMacApplySetsURLOnEveryService(t *testing.T) {
	r := &runner{answers: macAnswers()}
	if err := mac(r).Apply("http://127.0.0.1:1081/proxy.pac"); err != nil {
		t.Fatal(err)
	}
	if !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", "http://127.0.0.1:1081/proxy.pac") ||
		r.called("networksetup", "-setautoproxyurl", "Thunderbolt Bridge", "http://127.0.0.1:1081/proxy.pac") {
		t.Fatal(r.calls)
	}
}

func TestMacFailedNetworksetupIsReported(t *testing.T) {
	r := &runner{answers: append(macAnswers(), answer{"networksetup -setautoproxyurl", 1, ""})}
	if got, _ := mac(r).Install(1081, tempBackup(t, "b.json")); got != "failed" {
		t.Fatal(got)
	}
}

// A standard account of a Mac may not change the network settings: networksetup refuses it
// at once (the macOS CI job's probe, macOS 15). Setup and uninstall, which the user started,
// then hand the rest to Elevate, where macOS asks for an administrator's name and password.
const adminRefusal = "** Error: Command requires admin privileges.\n"

type elevated struct {
	cmds [][]string
	err  error
}

func (e *elevated) run(cmds [][]string) error {
	e.cmds = append(e.cmds, cmds...)
	return e.err
}

func standardMac(r *runner, e *elevated) *System {
	s := mac(r)
	if e != nil {
		s.Elevate = e.run
	}
	return s
}

func standardAnswers(first ...answer) []answer {
	return append(first,
		answer{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nUSB LAN\n"},
		answer{"networksetup -getautoproxyurl", 0, "URL: (null)\nEnabled: No\n"},
		answer{"networksetup -setautoproxy", 14, adminRefusal})
}

func TestMacStandardAccountAsksForAnAdministratorsPassword(t *testing.T) {
	r := &runner{answers: standardAnswers()}
	if got, _ := standardMac(r, nil).Install(1081, tempBackup(t, "b.json")); got != "failed" {
		t.Fatal("without anyone to ask:", got)
	}
	e := &elevated{}
	r = &runner{answers: standardAnswers()}
	if got, _ := standardMac(r, e).Install(1081, tempBackup(t, "b.json")); got != "ok" {
		t.Fatal(got)
	}
	if len(e.cmds) != 2 || e.cmds[0][2] != "Wi-Fi" || e.cmds[1][2] != "USB LAN" || !IsOurs(e.cmds[1][3], 1081) {
		t.Fatal(e.cmds)
	}
	// Asked once: networksetup is not tried again for the second service.
	if r.called("networksetup", "-setautoproxyurl", "USB LAN", e.cmds[1][3]) {
		t.Fatal(r.calls)
	}
	// The user cancelled macOS's dialog.
	e = &elevated{err: errors.New("User canceled. (-128)")}
	r = &runner{answers: standardAnswers()}
	if got, _ := standardMac(r, e).Install(1081, tempBackup(t, "b.json")); got != "failed" {
		t.Fatal(got)
	}
}

// Where an administrator's account set the rule up (it is the computer's), a standard account's
// setup leaves it as it is instead of asking for a password for a new address.
func TestMacStandardAccountKeepsTheRuleThatIsOursAlready(t *testing.T) {
	e := &elevated{}
	ours := answer{"networksetup -getautoproxyurl", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=5\nEnabled: Yes\n"}
	r := &runner{answers: standardAnswers(ours)}
	if got, _ := standardMac(r, e).Install(1081, tempBackup(t, "b.json")); got != "ok" || len(e.cmds) != 0 {
		t.Fatal(got, e.cmds)
	}
}

// A service added since (a dock's Ethernet, an iPhone over USB) has no rule yet: setup and
// Repair ask for the password for it, and for a rule another account's uni-vpn switched off.
func TestMacStandardAccountAsksForAServiceAddedSince(t *testing.T) {
	for _, usb := range []string{"URL: (null)\nEnabled: No\n", "URL: http://127.0.0.1:1081/proxy.pac?v=5\nEnabled: No\n"} {
		e := &elevated{}
		r := &runner{answers: standardAnswers(
			answer{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=5\nEnabled: Yes\n"},
			answer{"networksetup -getautoproxyurl USB LAN", 0, usb})}
		if got, _ := standardMac(r, e).Install(1081, tempBackup(t, "b.json")); got != "ok" || len(e.cmds) != 2 {
			t.Fatal(usb, got, e.cmds)
		}
	}
}

func TestMacStandardAccountUninstallAsksForAnAdministratorsPassword(t *testing.T) {
	e := &elevated{}
	r := &runner{answers: standardAnswers(answer{"networksetup -getautoproxyurl", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"})}
	saved := &Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi", URL: "http://wpad.example/proxy.pac", Enabled: true}, {Name: "USB LAN"}}}}
	if err := standardMac(r, e).Restore(saved); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"networksetup", "-setautoproxyurl", "Wi-Fi", "http://wpad.example/proxy.pac"},
		{"networksetup", "-setautoproxystate", "USB LAN", "off"},
	}
	if !reflect.DeepEqual(e.cmds, want) {
		t.Fatal(e.cmds)
	}
}

func TestMacRestoreDisablesWhenPreviouslyOff(t *testing.T) {
	r := &runner{answers: append([]answer{{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"}}, macAnswers()...)}
	mac(r).Restore(&Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi"}}}})
	if !r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") {
		t.Fatal(r.calls)
	}
}

// A rule of the user's own that was switched off: Install wrote ours over its address, so
// uninstalling puts the address back and leaves it off.
func TestMacUninstallKeepsAnAddressThatWasOff(t *testing.T) {
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://wpad.example/proxy.pac\nEnabled: No\n"},
	}}
	backup := tempBackup(t, "b.json")
	if got, err := mac(r).Install(1081, backup); got != "ok" || err != nil {
		t.Fatal(got, err)
	}
	r.calls = nil
	r.answers[1].out = "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n" // ours now
	if got, err := mac(r).Uninstall(backup); got != "restored" || err != nil {
		t.Fatal(got, err)
	}
	want := [][]string{
		{"networksetup", "-listallnetworkservices"},
		{"networksetup", "-listallnetworkservices"},
		{"networksetup", "-getautoproxyurl", "Wi-Fi"},
		{"networksetup", "-setautoproxyurl", "Wi-Fi", "http://wpad.example/proxy.pac"},
		{"networksetup", "-setautoproxystate", "Wi-Fi", "off"},
	}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatal(r.calls)
	}
}

func TestMacRestorePutsOldURLBack(t *testing.T) {
	r := &runner{answers: []answer{macAnswers()[0],
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: No\n"}}}
	mac(r).Restore(&Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi", URL: "http://old/p.pac", Enabled: true}}}})
	if !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", "http://old/p.pac") {
		t.Fatal(r.calls)
	}
}

// VB-2: a PAC the user chose on a service after the install stays, also where the backup has
// another one, guarded and not. None chosen since stays too.
func TestMacUninstallKeepsALaterPAC(t *testing.T) {
	for _, now := range []string{"URL: http://wpad.corp/proxy.pac\nEnabled: Yes\n", "URL: (null)\nEnabled: No\n"} {
		for _, guarded := range []bool{false, true} {
			r := &runner{answers: []answer{
				{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"},
				{"networksetup -getautoproxyurl Wi-Fi", 0, now},
			}}
			backup := tempBackup(t, "b.json")
			os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "http://wpad.corp/proxy.pac", "enabled": false}}}`), 0o600)
			s := mac(r)
			if guarded {
				s.Guard = (&fakeGuard{answer: "off"}).ask
			}
			if got, _ := s.Uninstall(backup); got != "restored" || len(changes(r)) != 0 {
				t.Errorf("guarded=%v, %q: %s %v", guarded, now, got, changes(r))
			}
		}
	}
}

// A service that is gone since (a VPN app removed, a service renamed) has nothing to put back,
// and does not keep the rule on the others: uninstalling would fail at it every time.
func TestMacRestoreSkipsServicesThatAreGone(t *testing.T) {
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n*Ethernet\n"},
		{"networksetup -getautoproxyurl", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"},
		{"networksetup -setautoproxystate Old VPN", 4, "Old VPN is not a recognized network service.\n** Error: The parameters were not valid.\n"},
	}}
	err := mac(r).Restore(&Snapshot{Mac: &Mac{Services: []Service{{Name: "Old VPN"}, {Name: "Wi-Fi"}, {Name: "Ethernet"}}}})
	if err != nil || r.called("networksetup", "-setautoproxystate", "Old VPN", "off") ||
		!r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") ||
		!r.called("networksetup", "-setautoproxystate", "Ethernet", "off") {
		t.Fatal(err, r.calls)
	}
}

// A list that names nothing (networksetup not answering) is no reason to put nothing back.
func TestMacRestoreTriesEachWithoutAList(t *testing.T) {
	r := &runner{answers: []answer{{"networksetup -listallnetworkservices", 1, ""}}}
	err := mac(r).Restore(&Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi"}}}})
	if err != nil || !r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") {
		t.Fatal(err, r.calls)
	}
}

// One that fails for another reason does not keep the rule on the others either.
func TestMacRestoreGoesOnAfterAFailure(t *testing.T) {
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nUSB LAN\nWi-Fi\n"},
		{"networksetup -getautoproxyurl", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"},
		{"networksetup -setautoproxystate USB LAN", 1, ""},
	}}
	err := mac(r).Restore(&Snapshot{Mac: &Mac{Services: []Service{{Name: "USB LAN"}, {Name: "Wi-Fi"}}}})
	if err == nil || !r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") {
		t.Fatal(err, r.calls)
	}
}

func TestMacStateOKWhenOurURLIsEnabled(t *testing.T) {
	answers := append([]answer{{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac\nEnabled: Yes\n"}}, macAnswers()...)
	if got := mac(&runner{answers: answers}).State(1081); got != "ok" {
		t.Fatal(got)
	}
	if got := mac(&runner{answers: macAnswers()}).State(1081); got != "unset" {
		t.Fatal(got)
	}
}

func TestMacRefreshSetsANewAddressOnlyWhereOurs(t *testing.T) {
	r := &runner{answers: macAnswers()}
	mac(r).Refresh(1081)
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == "-setautoproxyurl" {
			t.Fatal(r.calls)
		}
	}
	r = &runner{answers: append([]answer{{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac\nEnabled: Yes\n"}}, macAnswers()...)}
	s := mac(r)
	s.Now = func() time.Time { return time.Unix(100, 0) }
	s.Refresh(1081)
	if !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", "http://127.0.0.1:1081/proxy.pac?v=100") {
		t.Fatal(r.calls)
	}
}

// --- KDE ---

func kdeAnswers() []answer {
	return []answer{
		{"gsettings get", 1, ""},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, "0\n"},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, "\n"},
	}
}

// kdeOurs: kioslaverc has our rule.
func kdeOurs() []answer {
	return []answer{
		{"gsettings get", 1, ""},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, "2\n"},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, "http://127.0.0.1:1081/proxy.pac?v=1\n"},
	}
}

func kde(r *runner) *System {
	s := system("linux", r.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	s.FindBinary = func(name string) string { return "/usr/bin/" + name }
	return s
}

func TestKDEInstallWritesKioslavercAndUninstallRestores(t *testing.T) {
	backup := tempBackup(t, "backup.json")
	r := &runner{answers: kdeAnswers()}
	k := kde(r)
	k.Now = func() time.Time { return time.Unix(100, 0) }
	if got, err := k.Install(1081, backup); got != "ok" || err != nil {
		t.Fatal(got, err)
	}
	if got := readBackup(t, backup); got != `{"kde": {"type": "0", "url": ""}}` {
		t.Fatal(got)
	}
	write := []string{"/usr/bin/kwriteconfig6", "--file", "kioslaverc", "--group", "Proxy Settings", "--key"}
	if !r.called(append(write, "ProxyType", "2")...) ||
		!r.called(append(write[:len(write):len(write)], "Proxy Config Script", "http://127.0.0.1:1081/proxy.pac?v=100")...) {
		t.Fatal(r.calls)
	}
	r2 := &runner{answers: kdeOurs()}
	if got, _ := kde(r2).Uninstall(backup); got != "restored" {
		t.Fatal(got)
	}
	if !r2.called(append(write, "ProxyType", "0")...) {
		t.Fatal(r2.calls)
	}
}

func TestKDEStateFollowsKDE(t *testing.T) {
	answers := append([]answer{
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, "2\n"},
		{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, "http://127.0.0.1:1081/proxy.pac?v=3\n"},
	}, kdeAnswers()...)
	if got := kde(&runner{answers: answers}).State(1081); got != "ok" {
		t.Fatal(got)
	}
	if got := kde(&runner{answers: kdeAnswers()}).State(1081); got != "unset" {
		t.Fatal(got)
	}
}

// KDE's settings page keeps "Proxy Config Script" when the user picks no proxy, the system's
// or their own: like GNOME's, only a setting that still uses our rule is refreshed.
func TestKDERefreshOnlyWhileOurRuleIsOn(t *testing.T) {
	for _, typ := range []string{"2", "0", "1", "4"} {
		r := &runner{answers: append([]answer{
			{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, typ + "\n"},
			{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, "http://127.0.0.1:1081/proxy.pac?v=3\n"},
		}, kdeAnswers()...)}
		kde(r).Refresh(1081)
		wrote := r.called("/usr/bin/kwriteconfig6", "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "2")
		if wrote != (typ == KDEPAC) {
			t.Errorf("ProxyType %s: %v", typ, r.calls)
		}
	}
}

func TestKDEWithoutToolsAndGsettingsIsUnavailable(t *testing.T) {
	s := kde(&runner{answers: []answer{{"gsettings get", 1, ""}}})
	s.FindBinary = func(string) string { return "" }
	if got := s.Current(); got != nil {
		t.Fatalf("%+v", got)
	}
}

// --- Windows ---

type registry struct {
	url      string
	notified []string
}

func windowsSystem(reg *registry) *System {
	s := system("windows", (&runner{}).run, nil)
	s.WinGet = func() (string, error) { return reg.url, nil }
	s.WinSet = func(url string) error {
		reg.url = url
		reg.notified = append(reg.notified, url)
		return nil
	}
	return s
}

func TestWindowsInstallSetsAutoconfigURLAndUninstallRemovesIt(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	s.Now = func() time.Time { return time.Unix(100, 0) }
	backup := tempBackup(t, "backup.json")
	if got, _ := s.Install(1081, backup); got != "ok" {
		t.Fatal(got)
	}
	if reg.url != "http://127.0.0.1:1081/proxy.pac?v=100" || s.State(1081) != "ok" {
		t.Fatal(reg.url)
	}
	if got := readBackup(t, backup); got != `{"windows": {"url": ""}}` {
		t.Fatal(got)
	}
	if got, _ := s.Uninstall(backup); got != "restored" {
		t.Fatal(got)
	}
	if reg.url != "" || s.State(1081) != "unset" {
		t.Fatal(reg.url)
	}
}

func TestWindowsForeignPACIsReplacedAndRestored(t *testing.T) {
	reg := &registry{url: "http://corp/wpad.dat"}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	if got := s.State(1081); got != "foreign" {
		t.Fatal(got)
	}
	if got, _ := s.Install(1081, backup); got != "replaced" {
		t.Fatal(got)
	}
	if got, _ := s.Uninstall(backup); got != "restored" {
		t.Fatal(got)
	}
	if reg.url != "http://corp/wpad.dat" {
		t.Fatal(reg.url)
	}
}

// Older installers wrote the plain address; Install and Refresh always add a version.
func TestUnversionedIsThePlainAddressInUse(t *testing.T) {
	plain, versioned := "http://127.0.0.1:1081/proxy.pac", "http://127.0.0.1:1081/proxy.pac?v=3"
	for url, want := range map[string]bool{plain: true, versioned: false, "http://corp/wpad.dat": false, "": false} {
		if got := windowsSystem(&registry{url: url}).Unversioned(1081); got != want {
			t.Errorf("Windows %q: %v", url, got)
		}
	}
	for _, c := range []struct {
		mode, url string
		want      bool
	}{{"auto", plain, true}, {"auto", versioned, false}, {"manual", plain, false}, {"none", "", false}} {
		if got := gnome((&runner{answers: gsettings(c.mode, c.url)}).run).Unversioned(1081); got != c.want {
			t.Errorf("GNOME %s %q: %v", c.mode, c.url, got)
		}
	}
	for _, c := range []struct {
		typ, url string
		want     bool
	}{{"2", plain, true}, {"2", versioned, false}, {"0", plain, false}} {
		r := &runner{answers: append([]answer{
			{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key ProxyType", 0, c.typ + "\n"},
			{"/usr/bin/kreadconfig6 --file kioslaverc --group Proxy Settings --key Proxy Config Script", 0, c.url + "\n"},
		}, kdeAnswers()...)}
		if got := kde(r).Unversioned(1081); got != c.want {
			t.Errorf("KDE %s %q: %v", c.typ, c.url, got)
		}
	}
	for url, want := range map[string]bool{plain: true, versioned: false} {
		r := &runner{answers: append([]answer{{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: " + url + "\nEnabled: Yes\n"}}, macAnswers()...)}
		if got := mac(r).Unversioned(1081); got != want {
			t.Errorf("macOS %q: %v", url, got)
		}
	}
	if mac(&runner{answers: macAnswers()}).Unversioned(1081) {
		t.Error("macOS without our rule")
	}
}

func TestWindowsRefreshBumpsVersionOnlyWhenOurs(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	s.Refresh(1081)
	if len(reg.notified) != 0 {
		t.Fatal(reg.notified)
	}
	reg.url = "http://127.0.0.1:1081/proxy.pac"
	s.Refresh(1081)
	if !strings.HasPrefix(reg.url, "http://127.0.0.1:1081/proxy.pac?v=") {
		t.Fatal(reg.url)
	}
}

// --- backup format shared with Python ---

func TestBackupJSONMatchesPython(t *testing.T) {
	for _, c := range []struct {
		snap Snapshot
		want string
	}{
		{Snapshot{GNOME: &GNOME{Mode: "auto", URL: "http://x/p.pac"}, KDE: &KDE{Type: "2", URL: "http://y/ü.pac"}},
			`{"mode": "auto", "url": "http://x/p.pac", "kde": {"type": "2", "url": "http://y/\u00fc.pac"}}`},
		{Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi", URL: "http://a<b>&\"c\"", Enabled: true}, {Name: "USB 10/100 LAN"}}}},
			`{"services": {"Wi-Fi": {"url": "http://a<b>&\"c\"", "enabled": true}, "USB 10/100 LAN": {"url": "", "enabled": false}}}`},
		{Snapshot{Mac: &Mac{Services: []Service{}}}, `{"services": {}}`},
		{Snapshot{Windows: &Windows{URL: "\t\x7f😀"}}, `{"windows": {"url": "\t\u007f\ud83d\ude00"}}`},
	} {
		data, err := c.snap.MarshalJSON()
		if err != nil || string(data) != c.want {
			t.Fatalf("%s\n%s", data, c.want)
		}
		var back Snapshot
		if err := back.UnmarshalJSON(data); err != nil || !reflect.DeepEqual(back, c.snap) {
			t.Fatalf("roundtrip %s: %+v", data, back)
		}
	}
}

func TestBackupReadsPythonLeniency(t *testing.T) {
	var s Snapshot
	// Service order is kept; null and odd values fall back like Python's `or`.
	if err := s.UnmarshalJSON([]byte(`{"services":{"B":{"url":"u","enabled":1},"A":{}},"mode":null,"kde":{"type":2}}`)); err != nil {
		t.Fatal(err)
	}
	want := Snapshot{GNOME: &GNOME{}, KDE: &KDE{Type: "2"},
		Mac: &Mac{Services: []Service{{Name: "B", URL: "u", Enabled: true}, {Name: "A"}}}}
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("%+v", s)
	}
	for _, bad := range []string{"", "[1]", "null", "{"} {
		if err := s.UnmarshalJSON([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestUninstallOfUnreadableBackupIsUnset(t *testing.T) {
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte("not json"), 0o600)
	r := &runner{}
	if got, _ := gnome(r.run).Uninstall(backup); got != "unset" || len(r.calls) != 0 {
		t.Fatal(got, r.calls)
	}
}

func TestInstallCreatesPrivateBackupDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	backup := filepath.Join(t.TempDir(), "a", "uni-vpn", "proxy-backup.json")
	r := &runner{answers: gsettings("none", "")}
	if got, err := gnome(r.run).Install(1081, backup); got != "ok" || err != nil {
		t.Fatal(got, err)
	}
	st, err := os.Stat(filepath.Dir(backup))
	if err != nil || st.Mode().Perm()&0o077 != 0 {
		t.Fatal(st.Mode(), err)
	}
}

func TestBackupThatIsNotAnObjectCountsAsUnset(t *testing.T) {
	for _, text := range []string{"[1]", "null", `"x"`, "3"} {
		backup := tempBackup(t, "proxy-backup.json")
		os.WriteFile(backup, []byte(text), 0o600)
		r := &runner{}
		if got, err := gnome(r.run).Uninstall(backup); got != "unset" || err != nil || len(r.calls) != 0 {
			t.Fatal(text, got, err, r.calls)
		}
	}
}

func TestBackupWithKDENullRestoresTheRest(t *testing.T) {
	backup := tempBackup(t, "proxy-backup.json")
	os.WriteFile(backup, []byte(`{"mode": "none", "url": "", "kde": null}`), 0o600)
	r := &runner{answers: gsettings("auto", "http://127.0.0.1:1081/proxy.pac?v=1")}
	s := gnome(r.run)
	s.FindBinary = func(name string) string { return "/usr/bin/" + name }
	if got, err := s.Uninstall(backup); got != "restored" || err != nil {
		t.Fatal(got, err)
	}
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "mode", "none") {
		t.Fatal(r.calls)
	}
	for _, c := range r.calls {
		if strings.Contains(c[0], "kwriteconfig") {
			t.Fatal(r.calls)
		}
	}
}

// Install gives the rule a new address: macOS keeps the rule it loaded per address until the
// user signs out, and the core that answers now (restarted by Repair or the installer) is
// asked again. Past the address set now, also within the same second.
func TestInstallGivesTheRuleANewAddress(t *testing.T) {
	now := func() time.Time { return time.Unix(100, 0) }
	r := &runner{answers: append([]answer{{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=200\nEnabled: Yes\n"}}, macAnswers()...)}
	s := mac(r)
	s.Now = now
	if got, _ := s.Install(1081, tempBackup(t, "b.json")); got != "ok" {
		t.Fatal(got)
	}
	if !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", "http://127.0.0.1:1081/proxy.pac?v=201") {
		t.Fatal(r.calls)
	}
	reg := &registry{}
	w := windowsSystem(reg)
	w.Now = now
	w.Install(1081, tempBackup(t, "b.json"))
	if reg.url != "http://127.0.0.1:1081/proxy.pac?v=100" {
		t.Fatal(reg.url)
	}
	r = &runner{answers: gsettings("none", "")}
	g := gnome(r.run)
	g.Now = now
	g.Install(1081, tempBackup(t, "b.json"))
	if !r.called("gsettings", "set", "org.gnome.system.proxy", "autoconfig-url", "http://127.0.0.1:1081/proxy.pac?v=100") {
		t.Fatal(r.calls)
	}
}

// A network service added after the install (a dock's Ethernet, an iPhone over USB) gets our
// rule too, backed up first so that uninstalling turns it off again. A service the backup knows
// that lost its setting (emptied by a network profile) gets our rule again; one switched off
// with its address kept stays off, and services with a setting of their own keep it.
func TestMacCoverGivesNewServicesTheRule(t *testing.T) {
	backup := tempBackup(t, "b.json")
	before := `{"services": {"Wi-Fi": {"url": "", "enabled": false}, "Ethernet": {"url": "", "enabled": false}}}`
	os.WriteFile(backup, []byte(before), 0o600)
	ours := "http://127.0.0.1:1081/proxy.pac?v=7"
	answers := func(wifi string) []answer {
		return []answer{
			{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\nUSB 10/100/1000 LAN\niPhone USB\n*Thunderbolt Bridge\n"},
			{"networksetup -getautoproxyurl Wi-Fi", 0, wifi},
			{"networksetup -getautoproxyurl Ethernet", 0, "URL: (null)\nEnabled: No\n"},
			{"networksetup -getautoproxyurl USB 10/100/1000 LAN", 0, "URL: (null)\nEnabled: No\n"},
			{"networksetup -getautoproxyurl iPhone USB", 0, "URL: http://corp/wpad.dat\nEnabled: Yes\n"},
		}
	}
	setOn := func(r *runner) []string {
		var names []string
		for _, c := range r.calls {
			if len(c) > 1 && c[1] == "-setautoproxyurl" {
				names = append(names, c[2])
				if c[3] != ours {
					t.Fatal(c)
				}
			}
		}
		return names
	}
	r := &runner{answers: answers("URL: " + ours + "\nEnabled: Yes\n")}
	mac(r).Cover(1081, backup)
	if got := setOn(r); !reflect.DeepEqual(got, []string{"Ethernet", "USB 10/100/1000 LAN"}) {
		t.Fatal(r.calls)
	}
	after := `{"services": {"Wi-Fi": {"url": "", "enabled": false}, "Ethernet": {"url": "", "enabled": false}, "USB 10/100/1000 LAN": {"url": "", "enabled": false}}}`
	if got := readBackup(t, backup); got != after {
		t.Fatal(got)
	}
	// Wi-Fi emptied since the install (a profile such as eduroam's replaced its proxy
	// settings): it gets our rule again; a service off with a URL and a foreign URL stay.
	os.WriteFile(backup, []byte(before), 0o600)
	r = &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\nThunderbolt Bridge\niPhone USB\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: (null)\nEnabled: No\n"},
		{"networksetup -getautoproxyurl Ethernet", 0, "URL: " + ours + "\nEnabled: No\n"},
		{"networksetup -getautoproxyurl Thunderbolt Bridge", 0, "URL: " + ours + "\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl iPhone USB", 0, "URL: http://corp/wpad.dat\nEnabled: Yes\n"},
	}}
	mac(r).Cover(1081, backup)
	if got := setOn(r); !reflect.DeepEqual(got, []string{"Wi-Fi"}) {
		t.Fatal(r.calls)
	}
	if got := readBackup(t, backup); !strings.Contains(got, `"Wi-Fi": {"url": "", "enabled": false}`) {
		t.Fatal(got)
	}
	// Our rule on no service (turned off, or not installed): nothing changes.
	os.WriteFile(backup, []byte(before), 0o600)
	r = &runner{answers: answers("URL: (null)\nEnabled: No\n")}
	mac(r).Cover(1081, backup)
	if got := setOn(r); len(got) != 0 || readBackup(t, backup) != before {
		t.Fatal(r.calls)
	}
	// No backup: uninstalling could not turn it off again.
	r = &runner{answers: answers("URL: " + ours + "\nEnabled: Yes\n")}
	mac(r).Cover(1081, tempBackup(t, "none.json"))
	if got := setOn(r); len(got) != 0 {
		t.Fatal(r.calls)
	}
}

// UC-1: another tool's address switched off (Clash Verge Rev leaves its own so) is not in use:
// the service gets our rule, a new one backed up with that address first. An enabled one stays.
func TestMacCoverReplacesAnAddressSwitchedOff(t *testing.T) {
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "", "enabled": false}, "Ethernet": {"url": "", "enabled": false}}}`), 0o600)
	ours := "http://127.0.0.1:1081/proxy.pac?v=7"
	clash := "http://127.0.0.1:33331/commands/pac"
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\niPhone USB\nWork\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: " + clash + "\nEnabled: No\n"},
		{"networksetup -getautoproxyurl Ethernet", 0, "URL: " + ours + "\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl iPhone USB", 0, "URL: " + clash + "\nEnabled: No\n"},
		{"networksetup -getautoproxyurl Work", 0, "URL: http://corp/wpad.dat\nEnabled: Yes\n"},
	}}
	mac(r).Cover(1081, backup)
	if !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", ours) || !r.called("networksetup", "-setautoproxyurl", "iPhone USB", ours) ||
		r.called("networksetup", "-setautoproxyurl", "Work", ours) {
		t.Fatal(r.calls)
	}
	if got := readBackup(t, backup); !strings.Contains(got, `"iPhone USB": {"url": "`+clash+`", "enabled": false}`) ||
		!strings.Contains(got, `"Wi-Fi": {"url": "", "enabled": false}`) || strings.Contains(got, "Work") {
		t.Fatal(got)
	}
}

// Repair or the installer again sets our rule on every service: services added since the
// first install are backed up too (off where they already had our rule), so uninstalling
// restores them as well.
func TestMacInstallAgainBacksUpServicesAddedSince(t *testing.T) {
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "", "enabled": false}}}`), 0o600)
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nUSB LAN\niPhone USB\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl USB LAN", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl iPhone USB", 0, "URL: http://corp/wpad.dat\nEnabled: Yes\n"},
	}}
	if got, _ := mac(r).Install(1081, backup); got != "replaced" {
		t.Fatal(got)
	}
	want := `{"services": {"Wi-Fi": {"url": "", "enabled": false}, "USB LAN": {"url": "", "enabled": false}, "iPhone USB": {"url": "http://corp/wpad.dat", "enabled": true}}}`
	if got := readBackup(t, backup); got != want {
		t.Fatal(got)
	}
}

// Another account holds the status port: the browsers must not take their rule from it. Only
// our rule is switched off; another proxy setting stays as it is.
func TestWithdrawSwitchesOffOnlyOurRule(t *testing.T) {
	ours := "http://127.0.0.1:1081/proxy.pac?v=7"
	r := &runner{answers: gsettings("auto", ours)}
	if !gnome(r.run).Withdraw(1081) || !r.called("gsettings", "set", Schema, "mode", "none") {
		t.Fatal(r.calls)
	}
	r = &runner{answers: gsettings("auto", "http://corp/wpad.dat")}
	if gnome(r.run).Withdraw(1081) || r.called("gsettings", "set", Schema, "mode", "none") {
		t.Fatal(r.calls)
	}
	reg := &registry{url: ours}
	if !windowsSystem(reg).Withdraw(1081) || reg.url != "" {
		t.Fatal(reg)
	}
	reg = &registry{url: "http://corp/wpad.dat"}
	if windowsSystem(reg).Withdraw(1081) || reg.url != "http://corp/wpad.dat" {
		t.Fatal(reg)
	}
	r = &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\niPhone USB\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: " + ours + "\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl iPhone USB", 0, "URL: http://corp/wpad.dat\nEnabled: Yes\n"},
	}}
	if !mac(r).Withdraw(1081) || !r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") ||
		r.called("networksetup", "-setautoproxystate", "iPhone USB", "off") {
		t.Fatal(r.calls)
	}
	for _, s := range []*System{mac(&runner{}), gnome((&runner{}).run)} {
		if s.Withdraw(1081) {
			t.Fatal(s.GOOS, "withdrew without our rule")
		}
	}
}

// On a Mac the setting is the computer's: what the uni-vpn of another account switched off
// while it waited for the port, the one that holds the port switches on again, while this
// account's install has its backup.
func TestMacCoverSwitchesOnWhatAnotherAccountSwitchedOff(t *testing.T) {
	ours := "http://127.0.0.1:1081/proxy.pac?v=7"
	answers := []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: " + ours + "\nEnabled: No\n"},
	}
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "", "enabled": false}}}`), 0o600)
	r := &runner{answers: answers}
	mac(r).Cover(1081, backup)
	on := false
	for _, c := range r.calls {
		if len(c) == 4 && c[1] == "-setautoproxyurl" && c[2] == "Wi-Fi" && IsOurs(c[3], 1081) && c[3] != ours {
			on = true
		}
	}
	if !on {
		t.Fatal(r.calls)
	}
	r = &runner{answers: answers}
	mac(r).Cover(1081, tempBackup(t, "none.json"))
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == "-setautoproxyurl" {
			t.Fatal("switched on without this account's install:", r.calls)
		}
	}
}

// After the app went to the Trash the guard switched ours off before this account's core
// removes itself: nothing is set again, so a standard account is asked for no password.
func TestMacRestoreLeavesWhatIsAsTheBackupHasIt(t *testing.T) {
	e := &elevated{}
	r := &runner{answers: standardAnswers(
		answer{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: No\n"},
		answer{"networksetup -getautoproxyurl USB LAN", 0, "URL: http://wpad.example/proxy.pac\nEnabled: No\n"})}
	saved := &Snapshot{Mac: &Mac{Services: []Service{{Name: "Wi-Fi"}, {Name: "USB LAN", URL: "http://wpad.example/proxy.pac"}}}}
	if err := standardMac(r, e).Restore(saved); err != nil || len(e.cmds) != 0 || len(changes(r)) != 0 {
		t.Fatal(err, e.cmds, changes(r))
	}
}

// The Windows package puts the rule on at every start: a setting the user chose after the
// first time stays, an empty one (withdrawn while another account held the port) does not.
func TestWindowsInstallOnceKeepsALaterSetting(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	if got, _ := s.InstallOnce(1081, backup, false); got != "ok" {
		t.Fatal(got)
	}
	reg.url = "http://corp/wpad.dat"
	if got, _ := s.InstallOnce(1081, backup, false); got != "kept" || reg.url != "http://corp/wpad.dat" {
		t.Fatal(got, reg.url)
	}
	reg.url = ""
	if got, _ := s.InstallOnce(1081, backup, false); got != "ok" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
}

func TestWindowsInstallOnceReplacesAForeignSettingTheFirstTime(t *testing.T) {
	reg := &registry{url: "http://corp/wpad.dat"}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	if got, _ := s.InstallOnce(1081, backup, false); got != "replaced" || !IsOurs(reg.url, 1081) {
		t.Fatal(got, reg.url)
	}
}

// settings keeps gsettings' keys and kioslaverc's as the tools would.
type settings struct{ keys map[string]string }

func (g *settings) run(args []string, _ time.Duration) (Result, error) {
	switch {
	case len(args) >= 4 && args[0] == "gsettings":
		key := args[2] + " " + args[3]
		if args[1] == "set" {
			g.keys[key] = "'" + args[4] + "'"
			return Result{}, nil
		}
		if v, ok := g.keys[key]; ok {
			return Result{Stdout: v + "\n"}, nil
		}
		return Result{Stdout: "''\n"}, nil
	case len(args) >= 7 && strings.Contains(args[0], "kreadconfig"):
		return Result{Stdout: g.keys["kde "+args[6]] + "\n"}, nil
	case len(args) >= 8 && strings.Contains(args[0], "kwriteconfig"):
		g.keys["kde "+args[6]] = args[7]
	}
	return Result{}, nil
}

func (g *settings) gnome() string {
	return g.keys["org.gnome.system.proxy mode"] + " " + g.keys["org.gnome.system.proxy autoconfig-url"]
}

func (g *settings) kde() string {
	return g.keys["kde ProxyType"] + " " + g.keys["kde Proxy Config Script"]
}

// UD-1: installed while there was no proxy; later the user chose one of their own (a manual
// server, the company's PAC, none at all), which replaced our rule. Uninstalling keeps it.
func TestLinuxUninstallKeepsALaterChoice(t *testing.T) {
	for _, later := range []map[string]string{
		{"org.gnome.system.proxy mode": "'manual'"},
		{"org.gnome.system.proxy mode": "'auto'", "org.gnome.system.proxy autoconfig-url": "'http://wpad.corp/proxy.pac'"},
	} {
		g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'none'"}}
		backup := tempBackup(t, "b.json")
		if r, _ := gnome(g.run).Install(1081, backup); r != "ok" {
			t.Fatal(r)
		}
		for k, v := range later {
			g.keys[k] = v
		}
		mode, url := g.keys["org.gnome.system.proxy mode"], later["org.gnome.system.proxy autoconfig-url"]
		if url == "" {
			url = "''" // our address switched off is not kept
		}
		if r, _ := gnome(g.run).Uninstall(backup); r != "restored" || g.gnome() != mode+" "+url || exists(backup) {
			t.Fatal(r, g.gnome(), exists(backup))
		}
	}
	// KDE: another PAC chosen since stays.
	g := &settings{keys: map[string]string{"kde ProxyType": "0", "org.gnome.system.proxy mode": "'none'"}}
	s := system("linux", g.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	s.FindBinary = func(name string) string { return "/usr/bin/" + name }
	backup := tempBackup(t, "b.json")
	if r, _ := s.Install(1081, backup); r != "ok" || !strings.HasPrefix(g.kde(), "2 http://127.0.0.1:1081/") {
		t.Fatal(r, g.kde())
	}
	g.keys["kde ProxyType"], g.keys["kde Proxy Config Script"] = "2", "http://wpad.corp/proxy.pac"
	if r, _ := s.Uninstall(backup); r != "restored" || g.kde() != "2 http://wpad.corp/proxy.pac" {
		t.Fatal(r, g.kde())
	}
}

// Still our rule at the uninstall: the backup comes back. Our address left in the setting
// switched off (a withdraw by an older version) is replaced by the backup's.
func TestLinuxUninstallPutsBackWhileTheRuleIsOurs(t *testing.T) {
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'", "org.gnome.system.proxy autoconfig-url": "'http://wpad.corp/proxy.pac'"}}
	backup := tempBackup(t, "b.json")
	gnome(g.run).Install(1081, backup)
	if r, _ := gnome(g.run).Uninstall(backup); r != "restored" || g.gnome() != "'auto' 'http://wpad.corp/proxy.pac'" {
		t.Fatal(r, g.gnome())
	}
	gnome(g.run).Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	if r, _ := gnome(g.run).Uninstall(backup); r != "restored" || g.gnome() != "'none' 'http://wpad.corp/proxy.pac'" {
		t.Fatal(r, g.gnome())
	}
}

// UD-2: a manual proxy set after the install, then the rule installed again (Repair, setup
// again): the backup is the user's latest choice, so the rule passes everything else to it,
// and uninstalling keeps it.
func TestLinuxInstallAgainBacksUpALaterChoice(t *testing.T) {
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'none'"}}
	backup := tempBackup(t, "b.json")
	gnome(g.run).Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'manual'"
	g.keys["org.gnome.system.proxy.http host"] = "'127.0.0.1'"
	g.keys["org.gnome.system.proxy.http port"] = "7890"
	if r, _ := gnome(g.run).Install(1081, backup); r != "manual" || gnome(g.run).Manual(backup) == nil {
		t.Fatal(r, readBackup(t, backup))
	}
	// Our address stays out of the backup; our rule again changes nothing.
	if got := readBackup(t, backup); got != `{"mode": "manual", "url": ""}` {
		t.Fatal(got)
	}
	gnome(g.run).Install(1081, backup)
	if got := readBackup(t, backup); got != `{"mode": "manual", "url": ""}` {
		t.Fatal(got)
	}
	s := gnome(g.run)
	s.Listening = func(string) bool { return true } // the proxy app runs
	if r, _ := s.Uninstall(backup); r != "restored" || g.keys["org.gnome.system.proxy mode"] != "'manual'" {
		t.Fatal(r, g.gnome())
	}
}

// UD-L2: while another account holds the port, the setting our rule replaced comes back as it
// was: another PAC, KDE's automatic detection. Installing again puts ours on, and the
// backup still has it.
func TestLinuxWithdrawPutsBackWhatTheRuleReplaced(t *testing.T) {
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'", "org.gnome.system.proxy autoconfig-url": "'http://wpad.corp/proxy.pac'"}}
	backup := tempBackup(t, "b.json")
	gnome(g.run).Install(1081, backup)
	if !gnome(g.run).withdraw(1081, backup) || g.gnome() != "'auto' 'http://wpad.corp/proxy.pac'" {
		t.Fatal(g.gnome())
	}
	gnome(g.run).Install(1081, backup)
	if gnome(g.run).State(1081) != "ok" || readBackup(t, backup) != `{"mode": "auto", "url": "http://wpad.corp/proxy.pac"}` {
		t.Fatal(g.gnome(), readBackup(t, backup))
	}
	k := &settings{keys: map[string]string{"kde ProxyType": "3", "org.gnome.system.proxy mode": "'none'"}}
	s := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	s.FindBinary = func(name string) string { return "/usr/bin/" + name }
	backup = tempBackup(t, "k.json")
	s.Install(1081, backup)
	if !s.withdraw(1081, backup) || k.keys["kde ProxyType"] != "3" {
		t.Fatal(k.kde())
	}
}

// UB-3 and UD-1 on Windows: a rule of ours already on at the first install is not backed up
// as the user's, and another rule the user chose since stays at the uninstall.
func TestWindowsBackupAndUninstallLeaveOurRuleOutAndALaterOneIn(t *testing.T) {
	reg := &registry{url: PacURLVersion(1081, 1765000000)}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	s.Install(1081, backup)
	if got := readBackup(t, backup); got != `{"windows": {"url": ""}}` {
		t.Fatal(got)
	}
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "" {
		t.Fatal(r, reg.url)
	}
	os.WriteFile(backup, []byte(`{"windows": {"url": "http://old/wpad.dat"}}`), 0o600)
	reg.url = "http://wpad.corp/proxy.pac"
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "http://wpad.corp/proxy.pac" || exists(backup) {
		t.Fatal(r, reg.url)
	}
	// VB-3: none chosen since (the company's PAC was on before the install) stays.
	os.WriteFile(backup, []byte(`{"windows": {"url": "http://old/wpad.dat"}}`), 0o600)
	reg.url = ""
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "" {
		t.Fatal(r, reg.url)
	}
	// Withdrawn (another account held the port): the backup comes back.
	os.WriteFile(backup, []byte(`{"windows": {"url": "http://old/wpad.dat"}}`), 0o600)
	s.Withdrawn = true
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "http://old/wpad.dat" {
		t.Fatal(r, reg.url)
	}
}

// VB-1: Clash Verge Rev on Linux, at each of its starts with its own switch off, sets GNOME's
// mode 'none' with its own address (KDE: ProxyType 0). Cover puts our rule back. The user's own
// "Disabled" leaves our address in the setting and stays.
func TestLinuxCoverPutsTheRuleBackAfterAnotherToolSwitchedItOff(t *testing.T) {
	clash := "http://127.0.0.1:33331/commands/pac"
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'none'"}}
	backup := tempBackup(t, "b.json")
	s := gnome(g.run)
	if r, _ := s.Install(1081, backup); r != "ok" {
		t.Fatal(r, g.gnome())
	}
	ours := g.keys["org.gnome.system.proxy autoconfig-url"]
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	s.Cover(1081, backup)
	if g.gnome() != "'none' "+ours {
		t.Fatal("the user's Disabled was not kept:", g.gnome())
	}
	g.keys["org.gnome.system.proxy autoconfig-url"] = "'" + clash + "'"
	s.Cover(1081, backup)
	if st := s.State(1081); st != "ok" {
		t.Errorf("GNOME: State %q, %s", st, g.gnome())
	}
	// Not installed: nothing is set.
	g.keys["org.gnome.system.proxy mode"], g.keys["org.gnome.system.proxy autoconfig-url"] = "'none'", "'"+clash+"'"
	gnome(g.run).Cover(1081, tempBackup(t, "none.json"))
	if g.gnome() != "'none' '"+clash+"'" {
		t.Fatal("set without an install:", g.gnome())
	}

	k := &settings{keys: map[string]string{"kde ProxyType": "0", "org.gnome.system.proxy mode": "'none'"}}
	ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
	backup = tempBackup(t, "k.json")
	if r, _ := ks.Install(1081, backup); r != "ok" {
		t.Fatal(r, k.kde())
	}
	k.keys["kde ProxyType"] = "0"
	ks.Cover(1081, backup)
	if k.keys["kde ProxyType"] != "0" {
		t.Fatal("the user's Disabled was not kept:", k.kde())
	}
	k.keys["kde Proxy Config Script"] = clash
	k.keys["org.gnome.system.proxy mode"] = "'none'"
	ks.Cover(1081, backup)
	if st := ks.State(1081); st != "ok" {
		t.Errorf("KDE: State %q, %s", st, k.kde())
	}
}

// VB-5: the user switched the rule off long before another account held the port. Taking our
// lines out of the session files (on KDE: GNOME's copy of the rule) does not count as switching
// the rule off, so portHeld drops the marker and reinstating keeps the user's choice.
func TestLinuxWithdrawDoesNotCountTheSessionLines(t *testing.T) {
	home := t.TempDir()
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'none'"}}
	s := system("linux", g.run, map[string]string{"XDG_CURRENT_DESKTOP": "ubuntu:GNOME", "HOME": home})
	backup := tempBackup(t, "b.json")
	s.Install(1081, backup)
	// GNOME Settings > Network > Proxy: "Disabled" (or a manual server, or the company's PAC).
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	// Weeks later: another account's uni-vpn holds 1081 at this account's login.
	if s.withdraw(1081, backup) {
		// portHeld keeps the marker; once the port is free reinstateRule runs Install.
		s.Install(1081, backup)
	}
	if mode := g.keys["org.gnome.system.proxy mode"]; mode != "'none'" {
		t.Errorf("the user's 'Disabled' became %s %s", mode, g.keys["org.gnome.system.proxy autoconfig-url"])
	}
	k := &settings{keys: map[string]string{"kde ProxyType": "0", "org.gnome.system.proxy mode": "'none'"}}
	ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE", "HOME": home})
	ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
	ks.Install(1081, backup)
	k.keys["kde ProxyType"] = "0"
	if ks.withdraw(1081, backup) {
		t.Errorf("KDE: GNOME's copy counted, %s", k.gnome())
	}
}

// VB-4: a core from before round 5 withdrew the rule with mode 'none' over the company's PAC.
// After the update the core reinstates it (withdrawn): that 'none' is not the user's choice, so
// the backup keeps the company's PAC for the next withdraw and the uninstall.
func TestLinuxReinstateKeepsTheBackup(t *testing.T) {
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'",
		"org.gnome.system.proxy autoconfig-url": "'http://wpad.corp/proxy.pac'"}}
	backup := tempBackup(t, "b.json")
	gnome(g.run).Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	s := gnome(g.run)
	s.Withdrawn = true
	if r, _ := s.Install(1081, backup); r != "ok" || s.State(1081) != "ok" {
		t.Fatal(r, g.gnome())
	}
	if got := readBackup(t, backup); !strings.Contains(got, "wpad.corp") {
		t.Errorf("backup lost the company PAC: %s", got)
	}
	gnome(g.run).Uninstall(backup)
	if g.gnome() != "'auto' 'http://wpad.corp/proxy.pac'" {
		t.Errorf("after uninstall: %s", g.gnome())
	}
	// A manual proxy the user set meanwhile is their latest choice still.
	gnome(g.run).Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'manual'"
	s.Install(1081, backup)
	if got := readBackup(t, backup); !strings.Contains(got, `"manual"`) {
		t.Errorf("the manual proxy is not backed up: %s", got)
	}
}

// Cover's reinstall after another tool's "off" keeps the user's own setting in the backup.
func TestLinuxCoverKeepsTheBackup(t *testing.T) {
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'",
		"org.gnome.system.proxy autoconfig-url": "'http://wpad.corp/proxy.pac'"}}
	backup := tempBackup(t, "b.json")
	s := gnome(g.run)
	s.Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	g.keys["org.gnome.system.proxy autoconfig-url"] = "'http://127.0.0.1:33331/commands/pac'"
	s.Cover(1081, backup)
	if got := readBackup(t, backup); !strings.Contains(got, "wpad.corp") || s.State(1081) != "ok" {
		t.Errorf("backup %s, %s", got, g.gnome())
	}
}

// WC-3: Clash Verge Rev deletes AutoConfigURL at each of its starts. Cover puts our rule back
// while installed, not while withdrawn (another account holds the port), and leaves another
// rule alone.
func TestWindowsCoverPutsTheRuleBackAfterAnotherToolDeletedIt(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	s.Install(1081, backup)
	reg.url = ""
	s.Withdrawn = true
	s.Cover(1081, backup)
	if reg.url != "" {
		t.Fatal("withdrawn:", reg.url)
	}
	s.Withdrawn = false
	reg.notified = nil
	s.Cover(1081, backup)
	if !IsOurs(reg.url, 1081) || len(reg.notified) != 1 {
		t.Fatal(reg.url, reg.notified)
	}
	reg.url = "http://wpad.corp/proxy.pac"
	s.Cover(1081, backup)
	if reg.url != "http://wpad.corp/proxy.pac" {
		t.Fatal("another rule:", reg.url)
	}
	// Not installed: nothing.
	reg.url = ""
	s.Cover(1081, tempBackup(t, "none.json"))
	if reg.url != "" {
		t.Fatal("not installed:", reg.url)
	}
}

// WC-1: Clash Verge Rev's system proxy was on at the install (manual, 127.0.0.1:7897); Clash
// is gone at the uninstall. A manual proxy at this computer that nothing serves is not put
// back: the browsers would have no internet. One that answers is.
func TestLinuxUninstallDoesNotPutBackADeadLocalProxy(t *testing.T) {
	for _, alive := range []bool{false, true} {
		g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'manual'",
			"org.gnome.system.proxy.http host": "'127.0.0.1'", "org.gnome.system.proxy.http port": "7897"}}
		backup := tempBackup(t, "b.json")
		s := gnome(g.run)
		var asked []string
		s.Listening = func(addr string) bool { asked = append(asked, addr); return alive }
		s.Install(1081, backup)
		s.Uninstall(backup)
		want := "'none'"
		if alive {
			want = "'manual'"
		}
		if mode := g.keys["org.gnome.system.proxy mode"]; mode != want || !slices.Contains(asked, "127.0.0.1:7897") {
			t.Errorf("GNOME alive=%v: %s, asked %v", alive, mode, asked)
		}

		k := &settings{keys: map[string]string{"kde ProxyType": "1", "kde httpProxy": "http://127.0.0.1 7897", "org.gnome.system.proxy mode": "'none'"}}
		ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
		ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
		ks.Listening = func(string) bool { return alive }
		backup = tempBackup(t, "k.json")
		ks.Install(1081, backup)
		ks.Uninstall(backup)
		want = "0"
		if alive {
			want = "1"
		}
		if typ := k.keys["kde ProxyType"]; typ != want {
			t.Errorf("KDE alive=%v: %s", alive, typ)
		}
		// Withdraw does not put it back either.
		k.keys["kde ProxyType"] = "1"
		ks.Install(1081, backup)
		ks.withdraw(1081, backup)
		if typ := k.keys["kde ProxyType"]; typ != want {
			t.Errorf("KDE withdraw alive=%v: %s", alive, typ)
		}
	}
	// A company proxy is not asked about: it is put back as it was.
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'manual'",
		"org.gnome.system.proxy.http host": "'proxy.corp'", "org.gnome.system.proxy.http port": "3128"}}
	backup := tempBackup(t, "c.json")
	s := gnome(g.run)
	s.Listening = func(addr string) bool { t.Error("asked about", addr); return false }
	s.Install(1081, backup)
	s.withdraw(1081, backup)
	s.Install(1081, backup)
	s.Uninstall(backup)
	if mode := g.keys["org.gnome.system.proxy mode"]; mode != "'manual'" {
		t.Error("company proxy:", mode)
	}
}

// WC-2: uninstalled while a withdraw from before round 5 is in place (mode 'none' with our
// address): that 'none' is the withdraw's, so the backup comes back.
func TestLinuxUninstallWhileWithdrawnPutsTheBackupBack(t *testing.T) {
	corp := "http://wpad.corp/proxy.pac"
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'", "org.gnome.system.proxy autoconfig-url": "'" + corp + "'"}}
	backup := tempBackup(t, "b.json")
	s := gnome(g.run)
	s.Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	s.Withdrawn = true
	if r, _ := s.Uninstall(backup); r != "restored" || g.gnome() != "'auto' '"+corp+"'" {
		t.Error("GNOME:", r, g.gnome())
	}

	k := &settings{keys: map[string]string{"kde ProxyType": "3", "org.gnome.system.proxy mode": "'none'"}}
	ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
	backup = tempBackup(t, "k.json")
	ks.Install(1081, backup)
	k.keys["kde ProxyType"] = "0"
	ks.Withdrawn = true
	if r, _ := ks.Uninstall(backup); r != "restored" || k.keys["kde ProxyType"] != "3" {
		t.Error("KDE:", r, k.kde())
	}
}

// WC-4, WA-L1: the user's own company PAC switched to Disabled (GNOME and KDE keep its address)
// is the user's choice: Cover leaves it, and uninstalling does not switch it on again. Only
// another local tool's address switched off (Clash Verge Rev's at 127.0.0.1) gets ours.
func TestLinuxCoverLeavesTheUsersDisabledCompanyPAC(t *testing.T) {
	corp := "http://wpad.corp.example/proxy.pac"
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'auto'", "org.gnome.system.proxy autoconfig-url": "'" + corp + "'"}}
	backup := tempBackup(t, "b.json")
	s := gnome(g.run)
	s.Install(1081, backup)
	g.keys["org.gnome.system.proxy mode"], g.keys["org.gnome.system.proxy autoconfig-url"] = "'none'", "'"+corp+"'"
	s.Cover(1081, backup)
	if g.gnome() != "'none' '"+corp+"'" {
		t.Fatal("GNOME: the user's Disabled became", g.gnome())
	}
	// Repair records it as the user's latest choice.
	s.Install(1081, backup)
	s.Uninstall(backup)
	if g.gnome() != "'none' '"+corp+"'" {
		t.Error("GNOME: after Repair and uninstall", g.gnome())
	}

	k := &settings{keys: map[string]string{"kde ProxyType": "0", "org.gnome.system.proxy mode": "'none'"}}
	ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
	backup = tempBackup(t, "k.json")
	ks.Install(1081, backup)
	k.keys["kde ProxyType"], k.keys["kde Proxy Config Script"] = "0", corp
	ks.Cover(1081, backup)
	if k.kde() != "0 "+corp {
		t.Fatal("KDE: the user's Disabled became", k.kde())
	}
}

// WC-4 on macOS: a company PAC switched off on a known service stays off; Clash Verge Rev's
// address switched off gets ours.
func TestMacCoverLeavesACompanyPACSwitchedOff(t *testing.T) {
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "", "enabled": false}, "Ethernet": {"url": "", "enabled": false}, "Work": {"url": "", "enabled": false}}}`), 0o600)
	ours := "http://127.0.0.1:1081/proxy.pac?v=7"
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\nWork\nNew\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://wpad.corp/proxy.pac\nEnabled: No\n"},
		{"networksetup -getautoproxyurl Ethernet", 0, "URL: " + ours + "\nEnabled: Yes\n"},
		{"networksetup -getautoproxyurl Work", 0, "URL: http://localhost:33331/commands/pac\nEnabled: No\n"},
		{"networksetup -getautoproxyurl New", 0, "URL: http://wpad.corp/proxy.pac\nEnabled: No\n"},
	}}
	mac(r).Cover(1081, backup)
	if r.called("networksetup", "-setautoproxyurl", "Wi-Fi", ours) || r.called("networksetup", "-setautoproxyurl", "New", ours) ||
		!r.called("networksetup", "-setautoproxyurl", "Work", ours) {
		t.Fatal(r.calls)
	}
}

// WC-5: on a Mac without the guard, the user switched the proxy configuration off after the
// install (our address stays, off): uninstalling puts the backup's PAC back switched off.
func TestMacUninstallKeepsTheUsersOff(t *testing.T) {
	r := &runner{answers: []answer{
		{"networksetup -listallnetworkservices", 0, "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"},
		{"networksetup -getautoproxyurl Wi-Fi", 0, "URL: http://127.0.0.1:1081/proxy.pac?v=7\nEnabled: No\n"},
	}}
	backup := tempBackup(t, "b.json")
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "http://wpad.corp/proxy.pac", "enabled": true}}}`), 0o600)
	if got, _ := mac(r).Uninstall(backup); got != "restored" || !r.called("networksetup", "-setautoproxyurl", "Wi-Fi", "http://wpad.corp/proxy.pac") ||
		!r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") {
		t.Fatal(got, r.calls)
	}
	// Withdrawn: the off is the withdraw's, the PAC comes back on.
	r.calls = nil
	os.WriteFile(backup, []byte(`{"services": {"Wi-Fi": {"url": "http://wpad.corp/proxy.pac", "enabled": true}}}`), 0o600)
	s := mac(r)
	s.Withdrawn = true
	if got, _ := s.Uninstall(backup); got != "restored" || r.called("networksetup", "-setautoproxystate", "Wi-Fi", "off") {
		t.Fatal(got, r.calls)
	}
}

// XA-3: 0.0.0.0, [::] and 127.1 are this computer too.
func TestOtherLocalCountsEveryFormOfThisComputer(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:33331/commands/pac": true, "http://localhost:33331/commands/pac": true,
		"http://[::1]:33331/pac": true, "http://0.0.0.0:33331/commands/pac": true, "http://[::]:33331/pac": true,
		"http://127.1:33331/pac": true, "http://127.0.1:33331/pac": true, "http://127.5.0.9:1/x": true,
		"http://192.168.1.5:33331/commands/pac": false, "http://wpad.corp/proxy.pac": false, "http://128.1:1/x": false,
		"http://127.1.example.com/x": false, "file:///home/u/proxy.pac": false, "http://127.0.0.1:1081/proxy.pac?v=5": false,
	} {
		if OtherLocal(u) != want {
			t.Errorf("%s: OtherLocal %v", u, !want)
		}
	}
	// A dead manual proxy at 0.0.0.0 is not put back; it is asked at the address dialled.
	for host, dial := range map[string]string{"0.0.0.0": "0.0.0.0:7897", "127.1": "127.0.0.1:7897"} {
		g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'manual'",
			"org.gnome.system.proxy.http host": "'" + host + "'", "org.gnome.system.proxy.http port": "7897"}}
		backup := tempBackup(t, "b.json")
		s := gnome(g.run)
		var asked []string
		s.Listening = func(addr string) bool { asked = append(asked, addr); return false }
		s.Install(1081, backup)
		s.Uninstall(backup)
		if g.keys["org.gnome.system.proxy mode"] != "'none'" || !slices.Contains(asked, dial) {
			t.Errorf("%s: mode %s, asked %v", host, g.keys["org.gnome.system.proxy mode"], asked)
		}
	}
}

// XC-3: Clash Verge Rev's system proxy was on at the install (manual), then switched off in
// Clash, which keeps running and leaves its address off. Cover puts ours back; uninstalling
// leaves Clash's off, as it would be without Uni VPN.
func TestLinuxUninstallKeepsAnotherToolsOffThatCoverReplaced(t *testing.T) {
	clash := "http://127.0.0.1:33331/commands/pac"
	g := &settings{keys: map[string]string{"org.gnome.system.proxy mode": "'manual'",
		"org.gnome.system.proxy.http host": "'127.0.0.1'", "org.gnome.system.proxy.http port": "7897"}}
	backup := tempBackup(t, "b.json")
	s := gnome(g.run)
	s.Listening = func(string) bool { return true }
	if r, _ := s.Install(1081, backup); r != "manual" {
		t.Fatal(r, g.gnome())
	}
	g.keys["org.gnome.system.proxy mode"] = "'none'"
	g.keys["org.gnome.system.proxy autoconfig-url"] = "'" + clash + "'"
	s.Cover(1081, backup)
	if s.State(1081) != "ok" {
		t.Fatal("not covered:", g.gnome())
	}
	if r, _ := s.Uninstall(backup); r != "restored" || g.keys["org.gnome.system.proxy mode"] != "'none'" {
		t.Fatal("GNOME:", r, g.gnome())
	}

	k := &settings{keys: map[string]string{"kde ProxyType": "1", "kde httpProxy": "http://127.0.0.1 7897",
		"org.gnome.system.proxy mode": "'none'"}}
	ks := system("linux", k.run, map[string]string{"XDG_CURRENT_DESKTOP": "KDE"})
	ks.FindBinary = func(name string) string { return "/usr/bin/" + name }
	ks.Listening = func(string) bool { return true }
	backup = tempBackup(t, "k.json")
	if r, _ := ks.Install(1081, backup); r != "manual" {
		t.Fatal(r, k.kde())
	}
	k.keys["kde ProxyType"] = "0"
	k.keys["kde Proxy Config Script"] = clash
	ks.Cover(1081, backup)
	if ks.State(1081) != "ok" {
		t.Fatal("not covered:", k.kde())
	}
	if r, _ := ks.Uninstall(backup); r != "restored" || k.keys["kde ProxyType"] != "0" {
		t.Fatal("KDE:", r, k.kde())
	}
}

// XA-2: the Store package keeps a proxy server set by hand without our rule (InstallOnce), so
// its Cover does too. The installed core's Cover puts the rule back. A proxy on this computer
// (Clash Verge Rev's manual mode) gets the rule back in both (R9P-1).
func TestWindowsPackageCoverKeepsAManualProxy(t *testing.T) {
	for _, packaged := range []bool{true, false} {
		reg := &registry{}
		s := windowsSystem(reg)
		s.Packaged = packaged
		manual := ""
		s.WinManual = func() (string, string, error) { return manual, "", nil }
		backup := tempBackup(t, "backup.json")
		s.Install(1081, backup)
		manual, reg.url = "proxy.corp:3128", ""
		if r, _ := s.InstallOnce(1081, backup, false); r != "kept" {
			t.Fatal(r)
		}
		s.Cover(1081, backup)
		if IsOurs(reg.url, 1081) == packaged {
			t.Errorf("packaged %v: after Cover %q", packaged, reg.url)
		}
		// Without the manual proxy the package's Cover puts the rule back too.
		manual = ""
		s.Cover(1081, backup)
		if !IsOurs(reg.url, 1081) {
			t.Errorf("packaged %v, no manual proxy: after Cover %q", packaged, reg.url)
		}
	}
}

// XC-1: a PAC before the install; the user switched "Use setup script" off and Cover put our
// rule back. Uninstalling keeps the setting empty, as it would be without Uni VPN.
func TestWindowsUninstallKeepsTheEmptySettingCoverReplaced(t *testing.T) {
	reg := &registry{url: "http://wpad.corp/proxy.pac"}
	s := windowsSystem(reg)
	backup := tempBackup(t, "backup.json")
	if r, _ := s.Install(1081, backup); r != "replaced" {
		t.Fatal(r)
	}
	reg.url = ""
	s.Cover(1081, backup)
	if !IsOurs(reg.url, 1081) {
		t.Fatal("not covered:", reg.url)
	}
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "" {
		t.Fatal(r, reg.url)
	}
	// Without Cover the PAC comes back.
	reg.url = "http://wpad.corp/proxy.pac"
	backup = tempBackup(t, "b2.json")
	s.Install(1081, backup)
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "http://wpad.corp/proxy.pac" {
		t.Fatal(r, reg.url)
	}
}

// R9P-1: Windows Store package with Clash Verge Rev's system proxy on. Clash's
// set_system_proxy writes PROXY_TYPE_DIRECT|PROXY_TYPE_PROXY, which deletes AutoConfigURL and
// sets ProxyServer 127.0.0.1:7897 (at each Clash start, at login too). Since bb4cc8b the
// package's Cover keeps that ("foreign"), and the package's next start (InstallOnce) says
// "kept": the rule never comes back, university websites go through Clash instead of the VPN.
// At 8a65053 the package's Cover put the rule back within one Cover period (WC-3's fix).
func TestR9PackageClashSystemProxyRemovesTheRuleForGood(t *testing.T) {
	reg := &registry{}
	s := windowsSystem(reg)
	s.Packaged = true
	manual := ""
	s.WinManual = func() (string, string, error) { return manual, "<local>", nil }
	backup := tempBackup(t, "backup.json")
	if r, _ := s.InstallOnce(1081, backup, false); r != "ok" || !IsOurs(reg.url, 1081) {
		t.Fatal(r, reg.url)
	}
	// Clash Verge Rev starts (login autostart) with its system proxy on.
	reg.url, manual = "", "127.0.0.1:7897"
	for i := 0; i < 3; i++ {
		s.Cover(1081, backup)
	}
	after := reg.url
	r, _ := s.InstallOnce(1081, backup, false) // the package's core starts again (next login)
	s.Cover(1081, backup)
	if !IsOurs(reg.url, 1081) {
		t.Errorf("package + Clash system proxy: after 3 Covers %q, after a core restart (%s) and Cover %q: the rule never comes back",
			after, r, reg.url)
	}
	// The setup version (not packaged) does put it back (our PAC passes the rest to Clash).
	reg2 := &registry{}
	s2 := windowsSystem(reg2)
	s2.WinManual = s.WinManual
	b2 := tempBackup(t, "b2.json")
	manual = ""
	s2.Install(1081, b2)
	reg2.url, manual = "", "127.0.0.1:7897"
	s2.Cover(1081, b2)
	t.Logf("setup version, same events: %q", reg2.url)
}

// R9P-2: a company PAC set before the install; a tool that saves the proxy settings, switches
// them to its own manual proxy (deleting AutoConfigURL) and restores the saved ones when it
// ends (Fiddler, Charles, a Cisco client's msie-proxy policy during a connection). Cover runs
// while the tool is attached and records "" in the backup; the tool then restores our rule
// (what it saved); uninstall leaves no PAC. Without Uni VPN the tool would have restored the
// company PAC.
func TestR9SaveAndRestoreToolLosesTheCompanyPAC(t *testing.T) {
	reg := &registry{url: "http://wpad.corp/proxy.pac"}
	s := windowsSystem(reg)
	manual := ""
	s.WinManual = func() (string, string, error) { return manual, "<local>", nil }
	backup := tempBackup(t, "backup.json")
	if r, _ := s.Install(1081, backup); r != "replaced" {
		t.Fatal(r)
	}
	saved := reg.url // the tool attaches: saves, then manual only
	reg.url, manual = "", "127.0.0.1:8888"
	s.Cover(1081, backup)
	reg.url, manual = saved, "" // the tool detaches: restores what it saved (ours)
	if r, _ := s.Uninstall(backup); r != "restored" || reg.url != "http://wpad.corp/proxy.pac" {
		t.Errorf("after uninstall %s %q, before the install %q", r, reg.url, "http://wpad.corp/proxy.pac")
	}
}
