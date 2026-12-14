//go:build !windows

package tunnel

import (
	"bufio"
	"cmp"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/platform"
	"github.com/DavidVinu/uni-vpn/internal/tunnel/fakeoc"
)

// flow is the fixture of the Python TunnelTests: the test binary acts as openconnect.
type flow struct {
	t                         *testing.T
	cfg                       Config
	pwfile, tokenfile, tokdir string
	fake                      string
}

func newFlow(t *testing.T) *flow {
	tmp := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &flow{t: t, cfg: Config{Host: "vpn.example", LoginName: "u", UserAgent: "AnyConnect Linux_64 5.1.18.314", MFA: "totp_field"},
		pwfile: filepath.Join(tmp, "pw"), tokenfile: filepath.Join(tmp, "token"), tokdir: filepath.Join(tmp, "state"), fake: exe}
	if err := os.Mkdir(f.tokdir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeoc.EnvVar, "openconnect")
	fakeUsage(t, nil) // the fake's own usage, for this test's FAKE_VERSION
	// A race-enabled fake would sleep a second before every exit.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("FAKE_PASSWORD_FILE", f.pwfile)
	t.Setenv("FAKE_TOKEN_FILE", f.tokenfile)
	t.Setenv("FAKE_MODE", "ok")
	t.Setenv("FAKE_DELAY", "0.2")
	return f
}

func (f *flow) make() *Tunnel {
	tn := New(f.cfg, f.fake, wrapper, nil, "", f.tokdir)
	tn.TOTPCode = fixedCode
	f.t.Cleanup(func() { tn.Kill() })
	return tn
}

// tokenFiles: the token folder's files but the certificates file (CAFileName), which stays.
func (f *flow) tokenFiles() []string {
	return slices.DeleteFunc(names(f.t, f.tokdir), func(n string) bool { return n == CAFileName })
}

func (f *flow) start(tn *Tunnel, password, totp string) {
	f.t.Helper()
	if err := tn.Start([]byte(password), totp); err != nil {
		f.t.Fatal(err)
	}
}

func TestCommand(t *testing.T) {
	f := newFlow(t)
	cmd := f.make().Command(4321)
	if cmd[0] != f.fake {
		t.Fatal(cmd)
	}
	for _, a := range []string{"--protocol=anyconnect", "--user=u", "--passwd-on-stdin", "--non-inter", "--no-dtls",
		// "exec" in front: openconnect runs the value via /bin/sh -c, and dash would otherwise
		// leave an sh running next to ocproxy (seen in the process list on 2026-09-08).
		"--script=exec " + wrapper + " 4321"} {
		if !slices.Contains(cmd, a) {
			t.Fatal(a)
		}
	}
	if cmd[len(cmd)-1] != "vpn.example" || slices.Contains(cmd, "--dump-http-traffic") {
		t.Fatal(cmd)
	}
	for _, a := range cmd {
		if strings.HasPrefix(a, "--token") {
			t.Fatal(a)
		}
	}
}

func TestTOTPSecretReachesOpenconnectByFileAndIsRemovedWhenReady(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "secret", token)
	files := f.tokenFiles()
	if len(files) != 1 || !strings.HasPrefix(files[0], "totp-") {
		t.Fatal(files)
	}
	st, err := os.Stat(filepath.Join(f.tokdir, files[0]))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	if data, _ := os.ReadFile(f.tokenfile); string(data) != token+"\n" {
		t.Fatalf("%q", data)
	}
	if got := f.tokenFiles(); len(got) != 0 {
		t.Fatal("secret file must be gone once connected", got)
	}
	tn.Stop(2 * time.Second)
}

// openconnect before 9.21 (the Linux distributions' packages) refuses a base32 secret that is
// not padded to whole groups of eight ("Invalid base32 token string"): a 128-bit secret is 26
// characters, a 256-bit SHA256 one 52. Tokens stored by every version so far have no padding.
func TestTokenFileIsPaddedForOlderOpenconnect(t *testing.T) {
	for stored, want := range map[string]string{
		"base32:GAYTEMZUGU3DOOBZMFRGGZDFMY":        "base32:GAYTEMZUGU3DOOBZMFRGGZDFMY======",
		"sha256:base32:" + strings.Repeat("A", 52): "sha256:base32:" + strings.Repeat("A", 52) + "====",
		token: token, // 16 characters: already whole groups
	} {
		f := newFlow(t)
		tn := f.make()
		f.start(tn, "secret", stored)
		if !tn.WaitReady(15 * time.Second) {
			t.Fatal("not ready")
		}
		if data, _ := os.ReadFile(f.tokenfile); string(data) != want+"\n" {
			t.Fatalf("%s: %q", stored, data)
		}
		tn.Stop(2 * time.Second)
	}
}

func TestTokenFileRemovedWhenOpenconnectExitsEarly(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "auth_fail")
	tn := f.make()
	f.start(tn, "x", token)
	if tn.WaitReady(3 * time.Second) {
		t.Fatal("ready")
	}
	time.Sleep(100 * time.Millisecond)
	if got := f.tokenFiles(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestTokenFileRemovedOnStopBeforeReady(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "never_ready")
	tn := f.make()
	f.start(tn, "x", token)
	if got := f.tokenFiles(); len(got) != 1 {
		t.Fatal(got)
	}
	tn.Stop(time.Second)
	if got := f.tokenFiles(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestWithoutTOTPNoTokenFile(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "secret", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	if got := f.tokenFiles(); len(got) != 0 {
		t.Fatal(got)
	}
	if _, err := os.Stat(f.tokenfile); err == nil {
		t.Fatal("token file was read")
	}
	tn.Stop(2 * time.Second)
}

func TestRejectedSoftTokenIsClassified(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "totp_rejected")
	tn := f.make()
	f.start(tn, "x", token)
	if tn.WaitReady(3 * time.Second) {
		t.Fatal("ready")
	}
	if code, ok := tn.ReturnCode(); !ok || code != 1 {
		t.Fatal(code, ok)
	}
	v, ok := tn.Classification()
	if !ok || v != (Verdict{"auth_failed", TOTPRejected}) {
		t.Fatal(v)
	}
	at := tn.OTPGeneratedAt()
	if at.IsZero() || time.Since(at) > 10*time.Second {
		t.Fatal(at)
	}
}

func TestOnlyTOTPFieldWritesATokenFile(t *testing.T) {
	f := newFlow(t)
	for _, mfa := range []string{"none", "duo_push", "totp_append"} {
		f.cfg.MFA = mfa
		tn := f.make()
		f.start(tn, "secret", token)
		if got := f.tokenFiles(); len(got) != 0 {
			t.Fatal(mfa, got)
		}
		for _, a := range tn.Command(1) {
			if strings.HasPrefix(a, "--token") {
				t.Fatal(mfa, a)
			}
		}
		if !tn.WaitReady(15 * time.Second) {
			// Seen once on macos-latest with -race (2026-11-15), not reproduced: how it ended.
			code, exited := tn.ReturnCode()
			t.Fatal(mfa, "not ready; exited:", exited, code, tn.StderrTail())
		}
		tn.Stop(2 * time.Second)
	}
}

func TestDuoPushSendsPushAsTheSecondLine(t *testing.T) {
	f := newFlow(t)
	f.cfg.MFA = "duo_push"
	tn := f.make()
	f.start(tn, "secret", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.Stop(2 * time.Second)
	if data, _ := os.ReadFile(f.pwfile); string(data) != "secret\npush\n" {
		t.Fatalf("%q", data)
	}
}

func TestDuoPushWaitsForAPrompt(t *testing.T) {
	// "push" answers Duo's field in the password's form; after a refused password openconnect
	// asks for the password again, and "push" must not go in as one (a second failed sign-in).
	for _, c := range []struct {
		mode, lines string
		ready       bool
	}{
		{"second_password", "secret\npush\n", true},
		{"auth_fail", "secret\n", false},
	} {
		f := newFlow(t)
		f.cfg.MFA = "duo_push"
		t.Setenv("FAKE_MODE", c.mode)
		tn := f.make()
		f.start(tn, "secret", "")
		if tn.WaitReady(3*time.Second) != c.ready {
			t.Fatal(c.mode, tn.StderrTail())
		}
		tn.Stop(2 * time.Second)
		if data, _ := os.ReadFile(f.pwfile); string(data) != c.lines {
			t.Fatalf("%s: %q", c.mode, data)
		}
		if v, _ := tn.Classification(); !c.ready && v != (Verdict{"auth_failed", DuoRejected}) {
			t.Fatal(c.mode, v)
		}
	}
}

func TestOTPGeneratedAtIsZeroWithoutToken(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "secret", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.Stop(2 * time.Second)
	if !tn.OTPGeneratedAt().IsZero() {
		t.Fatal(tn.OTPGeneratedAt())
	}
}

func TestStartReadyStop(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "secret", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	if !PortOpen(tn.Port()) {
		t.Fatal("port closed")
	}
	if data, _ := os.ReadFile(f.pwfile); string(data) != "secret\n" {
		t.Fatalf("%q", data)
	}
	tn.Stop(2 * time.Second)
	if !tn.HasExited() || !tn.StoppedByUs() {
		t.Fatal("not stopped")
	}
	if code, ok := tn.ReturnCode(); !ok || code != 0 {
		t.Fatal(code, ok)
	}
	if PortOpen(tn.Port()) {
		t.Fatal("port still open")
	}
	if tn.ReadyAt().Before(tn.StartedAt()) {
		t.Fatal("ready before start")
	}
}

func TestAuthFail(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "auth_fail")
	tn := f.make()
	f.start(tn, "x", "")
	if tn.WaitReady(3 * time.Second) {
		t.Fatal("ready")
	}
	if !tn.HasExited() {
		t.Fatal("running")
	}
	if code, _ := tn.ReturnCode(); code != 1 {
		t.Fatal(code)
	}
	v, _ := tn.Classification()
	if v != (Verdict{"auth_failed", PasswordRejected}) {
		t.Fatal(v)
	}
	if !slices.ContainsFunc(tn.StderrTail(), func(l string) bool { return strings.Contains(l, "Failed to complete") }) {
		t.Fatal(tn.StderrTail())
	}
}

func TestTypedCodeWaitsForTheOTPForm(t *testing.T) {
	// Without --non-inter openconnect asks again after a refused password; the typed code must
	// not go in as a second password, and a wrong code still counts as a wrong code.
	for _, c := range []struct {
		mode, lines string
		verdict     Verdict
	}{
		{"auth_fail", "x\n", Verdict{"auth_failed", PasswordRejected}},
		{"totp_rejected", "x\n123456\n", Verdict{"auth_failed", TOTPRejected}},
	} {
		f := newFlow(t)
		t.Setenv("FAKE_MODE", c.mode)
		tn := f.make()
		f.start(tn, "x", OncePrefix+"123456")
		if tn.WaitReady(3 * time.Second) {
			t.Fatal(c.mode, "ready")
		}
		if v, _ := tn.Classification(); v != c.verdict {
			t.Fatal(c.mode, v)
		}
		if data, _ := os.ReadFile(f.pwfile); string(data) != c.lines {
			t.Fatalf("%s: %q", c.mode, data)
		}
	}
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "x", OncePrefix+"123456")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.Stop(2 * time.Second)
	if data, _ := os.ReadFile(f.pwfile); string(data) != "x\n123456\n" {
		t.Fatalf("%q", data)
	}
}

func TestInputRequiredMessage(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "input_required")
	tn := f.make()
	f.start(tn, "x", "")
	if tn.WaitReady(3 * time.Second) {
		t.Fatal("ready")
	}
	v, _ := tn.Classification()
	// Finding 6: a wrong password produces the same sequence of lines.
	if v != (Verdict{"auth_failed", AuthRejected}) || !strings.Contains(v.Message, "password") {
		t.Fatal(v)
	}
}

func TestScriptValueSurvivesShWithSpacesAndQuote(t *testing.T) {
	// Finding 5: openconnect runs --script via /bin/sh -c.
	base := filepath.Join(t.TempDir(), "with spaces")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatal(err)
	}
	wrap := filepath.Join(base, "o'proxy wrapper")
	argfile := filepath.Join(base, "args")
	if err := os.WriteFile(wrap, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+argfile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tn := New(Config{Host: "vpn.example", LoginName: "u"}, "openconnect", wrap, nil, "", t.TempDir())
	var script string
	for _, a := range tn.Command(4321) {
		if s, ok := strings.CutPrefix(a, "--script="); ok {
			script = s
		}
	}
	if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if data, _ := os.ReadFile(argfile); string(data) != "4321\n" {
		t.Fatalf("%q", data)
	}
}

func TestKillWrapperKillsPortHolder(t *testing.T) {
	// Finding 4: a process whose command line looks like the wrapper exec and that
	// holds the port must be gone after killWrapper().
	if _, err := exec.LookPath("pkill"); err != nil {
		t.Skip("pkill not installed")
	}
	// Another package's test may take the free port before the dummy does: then the dummy
	// exits with 3 and the test tries another port.
	exe, _ := os.Executable()
	var port int
	var dummy *exec.Cmd
	var exited chan error
	for attempt := 0; attempt < 5 && exited == nil; attempt++ {
		p, err := FreePort()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "ocproxy", "-D", "127.0.0.1:"+itoa(p), "-k", "30")
		cmd.Env = append(os.Environ(), fakeoc.EnvVar+"=portholder")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		waitFor(3*time.Second, func() bool { return PortOpen(p) || len(done) > 0 })
		time.Sleep(200 * time.Millisecond) // a failed Listen exits at once
		if len(done) > 0 {
			<-done
			continue
		}
		port, dummy, exited = p, cmd, done
	}
	if dummy == nil {
		t.Fatal("dummy does not hold the port")
	}
	defer dummy.Process.Kill()
	tn := New(heidelberg(), "openconnect", wrapper, nil, "", t.TempDir())
	tn.port = port
	tn.killWrapper()
	waitFor(2*time.Second, func() bool { return !PortOpen(port) })
	if PortOpen(port) {
		t.Fatal("port still open after killWrapper()")
	}
	<-exited
	if code := exitCode(dummy.ProcessState); code != -9 {
		t.Fatal(code)
	}
}

func waitFor(d time.Duration, cond func() bool) {
	deadline := time.Now().Add(d)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
}

// The service dies by SIGKILL while connected. launchd then ends what is left of it by its
// process group (launchd.plist, AbandonProcessGroup), so openconnect must be in that group.
// Before, it kept running with its own session: ocproxy's port stayed open.
func TestOpenconnectEndsWithAKilledService(t *testing.T) {
	if os.Getenv("UNI_VPN_TEST_SERVICE") == "1" {
		// The service: connect, say where, then wait for the SIGKILL.
		f := newFlow(t)
		tn := f.make()
		f.start(tn, "x", "")
		if !tn.WaitReady(10 * time.Second) {
			t.Fatal("not ready")
		}
		fmt.Printf("pid=%d port=%d\n", tn.Pid(), tn.Port())
		select {}
	}
	if !platform.IsMacOS {
		t.Skip("launchd's clean-up; systemd ends the unit's whole cgroup")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestOpenconnectEndsWithAKilledService$")
	cmd.Env = append(os.Environ(), "UNI_VPN_TEST_SERVICE=1", "TMPDIR="+t.TempDir())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // like a launchd job: a group of its own
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "pid=") {
				lines <- sc.Text()
			}
		}
	}()
	var pid, port int
	select {
	case line := <-lines:
		if _, err := fmt.Sscanf(line, "pid=%d port=%d", &pid, &port); err != nil {
			t.Fatal(line, err)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the service did not connect")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) // what launchd does with the rest of the job
	waitFor(5*time.Second, func() bool { return !PortOpen(port) })
	if PortOpen(port) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("openconnect outlived the service")
	}
}

func TestIgnoreSigtermGetsKilled(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "ignore_sigterm")
	tn := f.make()
	f.start(tn, "x", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.Stop(500 * time.Millisecond)
	if !tn.HasExited() {
		t.Fatal("running")
	}
	if code, _ := tn.ReturnCode(); code != -9 {
		t.Fatal(code)
	}
}

func TestNeverReadyTimeout(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_MODE", "never_ready")
	tn := f.make()
	f.start(tn, "x", "")
	if tn.WaitReady(600 * time.Millisecond) {
		t.Fatal("ready")
	}
	if tn.HasExited() {
		t.Fatal("exited")
	}
	tn.Stop(time.Second)
	if !tn.HasExited() {
		t.Fatal("running")
	}
}

// Another account reads the port in openconnect's command line and listens on it while the
// sign-in runs (the fake listens only after 3 s). That is not the tunnel: before, WaitReady
// counted it at once and removed the token file openconnect had yet to read.
func TestWaitReadyIgnoresAnotherAccountsListener(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_DELAY", "3")
	tn := f.make()
	f.start(tn, "secret", "base32:JBSWY3DP")
	foreign, err := net.Listen("tcp4", "127.0.0.1:"+itoa(tn.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	go func() {
		for {
			c, err := foreign.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	saved := otherAccount
	otherAccount = func(net.Conn) (bool, error) { return true, nil } // this listener is another account's
	defer func() { otherAccount = saved }()
	if tn.WaitReady(time.Second) {
		t.Fatal("counted another account's listener as the tunnel")
	}
	if tn.TokenFile() == "" {
		t.Fatal("token file removed before the sign-in ended")
	}
}

// The same with a real other account (nobody): only root can start a program as another account.
func TestWaitReadyIgnoresARealOtherAccountsListener(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("starting a program as another account needs root")
	}
	f := newFlow(t)
	t.Setenv("FAKE_DELAY", "3")
	tn := f.make()
	f.start(tn, "secret", "base32:JBSWY3DP")
	// The test binary, where nobody may run it, as a program that listens on the port.
	dir, err := os.MkdirTemp("", "uni-vpn-other")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	data, err := os.ReadFile(f.fake)
	if err != nil {
		t.Fatal(err)
	}
	holder := filepath.Join(dir, "holder")
	if err := os.WriteFile(holder, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(holder, "ocproxy", "-D", "127.0.0.1:"+itoa(tn.Port()), "-k", "30")
	cmd.Env = append(os.Environ(), fakeoc.EnvVar+"=portholder")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	if err := cmd.Start(); err != nil {
		t.Skip("cannot start a program as nobody:", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	waitFor(3*time.Second, func() bool { return PortOpen(tn.Port()) })
	if !PortOpen(tn.Port()) {
		t.Skip("nobody cannot run the test binary here")
	}
	if tn.WaitReady(time.Second) {
		t.Fatal("counted another account's listener as the tunnel")
	}
}

func TestReconnectSendsSIGUSR2(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "x", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.Reconnect()
	time.Sleep(300 * time.Millisecond)
	if !slices.ContainsFunc(tn.StderrTail(), func(l string) bool { return strings.Contains(l, "SIGUSR2") }) {
		t.Fatal(tn.StderrTail())
	}
	tn.Stop(2 * time.Second)
}

// openconnect 9.12 after SIGUSR2: "Caller paused the connection", "User requested reconnect",
// then the CSTP connection again with the session's cookie, no new sign-in.
func TestReconnectReportsTheSessionBack(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "x", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	back := tn.Reconnect()
	if back == nil {
		t.Fatal("no reconnect on a POSIX system")
	}
	select {
	case <-back:
	case <-time.After(5 * time.Second):
		t.Fatal("not back:", tn.StderrTail())
	}
	tn.Stop(2 * time.Second)
}

// A connection that does not come back (no network after the wake) never reports back: the
// daemon's time limit ends it.
func TestReconnectThatHangsDoesNotReportBack(t *testing.T) {
	f := newFlow(t)
	t.Setenv("FAKE_RECONNECT", "hang")
	tn := f.make()
	f.start(tn, "x", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	back := tn.Reconnect()
	select {
	case <-back:
		t.Fatal("reported back:", tn.StderrTail())
	case <-time.After(time.Second):
	}
	tn.Stop(2 * time.Second)
}

func TestStopBeforeStartKillsTheProcess(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	tn.Stop(2 * time.Second)
	if !tn.StoppedByUs() {
		t.Fatal("not marked")
	}
	f.start(tn, "x", token)
	if tn.WaitReady(3 * time.Second) {
		t.Fatal("ready")
	}
	if code, _ := tn.ReturnCode(); code != -9 {
		t.Fatal(code)
	}
	if got := f.tokenFiles(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestOCProxyIsPassedInTheEnvironment(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	tn.OCProxy = "/usr/bin/ocproxy"
	env := tn.env(1)
	if !slices.Contains(env, "OCPROXY=/usr/bin/ocproxy") {
		t.Fatal(env)
	}
}

func TestOpenconnectSpeaksEnglish(t *testing.T) {
	t.Setenv("LANG", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de:en")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LC_MESSAGES", "de_DE.UTF-8")
	env := newFlow(t).make().env(1)
	for _, want := range []string{"LANG=de_DE.UTF-8", "LC_CTYPE=de_DE.UTF-8", "LC_ALL=", "LANGUAGE=", "LC_MESSAGES=C"} {
		if !slices.Contains(env, want) {
			t.Fatal(want, env)
		}
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "LC_ALL=de") || strings.HasPrefix(kv, "LANGUAGE=de") || strings.HasPrefix(kv, "LC_MESSAGES=de") {
			t.Fatal(kv)
		}
	}
}

func TestOpenconnectKeepsTheCharacterSet(t *testing.T) {
	t.Setenv("LANG", "de_DE.UTF-8")
	t.Setenv("LC_CTYPE", "de_DE.ISO-8859-1")
	t.Setenv("LC_ALL", "") // restored after the test
	os.Unsetenv("LC_ALL")
	env := newFlow(t).make().env(1)
	var ctype []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "LC_CTYPE=") {
			ctype = append(ctype, kv)
		}
	}
	if len(ctype) != 1 || ctype[0] != "LC_CTYPE=de_DE.ISO-8859-1" {
		t.Fatal(ctype)
	}
}

// The Linux packages use the distribution's openconnect: Ubuntu 22.04 and Mint 21 have 8.20,
// Debian 12 has 9.01, both without --no-external-auth (9.10). Every profile but Heidelberg's
// sets no_external_auth, so the sign-in must not depend on it there. 9.01 opens the desktop's
// browser by itself for a web sign-in unless --external-browser names another program.
// The Mac ships its own, which knows the option: there it is always passed.
func TestOpenconnectWithoutNoExternalAuth(t *testing.T) {
	for _, c := range []struct {
		version string
		want    []string
	}{
		{"9.01", []string{"--external-browser=/bin/false"}},
		{"8.20", nil},
		{"", []string{"--no-external-auth"}},
	} {
		t.Run(cmp.Or(c.version, "current"), func(t *testing.T) {
			f := newFlow(t)
			f.cfg.NoExternalAuth = true
			t.Setenv("FAKE_VERSION", c.version)
			tn := f.make()
			want := c.want
			if runtime.GOOS != "linux" {
				want = []string{"--no-external-auth"}
			}
			if got := externalArgs(tn.AuthArgs()); !slices.Equal(got, want) {
				t.Fatal(got)
			}
			if runtime.GOOS != "linux" {
				return
			}
			f.start(tn, "secret", token)
			if !tn.WaitReady(15 * time.Second) {
				v, _ := tn.Classification()
				t.Fatal("not ready:", v, tn.StderrTail())
			}
			tn.Stop(2 * time.Second)
		})
	}
}

// openconnect 9.00 to 9.09 built with GnuTLS sign in over TLS 1.2 (strapArgs), with or without
// no_external_auth; its warning about the option is no verdict.
func TestTLS12ForOpenconnect90x(t *testing.T) {
	priority := "--gnutls-priority=" + strapPriority
	for _, c := range []struct {
		version, tls string
		noExternal   bool
		want         bool
	}{
		{"9.01", "", true, true},
		{"9.01", "", false, true},
		{"9.01", "OpenSSL", true, false},
		{"8.20", "", true, false},
		{"", "", true, false},
	} {
		t.Run(cmp.Or(c.version, "current")+c.tls+strconv.FormatBool(c.noExternal), func(t *testing.T) {
			f := newFlow(t)
			f.cfg.NoExternalAuth = c.noExternal
			t.Setenv("FAKE_VERSION", c.version)
			t.Setenv("FAKE_TLS", c.tls)
			tn := f.make()
			cmd := tn.Command(1)
			if got := slices.Contains(cmd, priority); got != (c.want && runtime.GOOS == "linux") {
				t.Fatalf("%q", cmd)
			}
			if runtime.GOOS != "linux" {
				return
			}
			f.start(tn, "secret", token)
			if !tn.WaitReady(15 * time.Second) {
				v, _ := tn.Classification()
				t.Fatal("not ready:", v, tn.StderrTail())
			}
			tn.Stop(2 * time.Second)
		})
	}
}

// Stanford and UIUC answer openconnect 9.01 with the web sign-in of their default group
// (pass 24). UIUC's then waits for the browser for ever: the verdict ends the run, so neither
// the timeout (75 s with Duo) nor the daemon's next try (another browser tab) comes.
func TestWebSignInEndsTheRun(t *testing.T) {
	for _, mode := range []string{"sso_browser", "sso_embedded"} {
		t.Run(mode, func(t *testing.T) {
			f := newFlow(t)
			f.cfg.MFA, f.cfg.NoExternalAuth = "duo_push", true
			if runtime.GOOS == "linux" { // elsewhere openconnect is current
				t.Setenv("FAKE_VERSION", "9.01")
			}
			t.Setenv("FAKE_MODE", mode)
			tn := f.make()
			start := time.Now()
			f.start(tn, "secret", "")
			if tn.WaitReady(6 * time.Second) {
				t.Fatal("ready")
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Error("took", d)
			}
			if !tn.HasExited() || tn.StoppedByUs() {
				t.Fatal("exited", tn.HasExited(), "stopped by us", tn.StoppedByUs())
			}
			if v, _ := tn.Classification(); v != (Verdict{StateAuthFailed, SAMLRequired}) {
				t.Fatal(v, tn.StderrTail())
			}
		})
	}
}

// Once the tunnel is up, a line that reads like a web sign-in does not end it.
func TestWebSignInLineAfterReadyKeepsTheTunnel(t *testing.T) {
	f := newFlow(t)
	tn := f.make()
	f.start(tn, "secret", "")
	if !tn.WaitReady(15 * time.Second) {
		t.Fatal("not ready")
	}
	tn.handleLine("SAML sign-in is available at https://vpn.example/")
	time.Sleep(500 * time.Millisecond)
	if tn.HasExited() {
		t.Fatal("ended", tn.StderrTail())
	}
	tn.Stop(2 * time.Second)
}
