package guard

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/sysproxy"
)

type service struct {
	url     string
	enabled bool
}

// mac is a Mac as the guard sees it: who is at the screen, who listens where, and a
// networksetup that keeps each service's setting.
type mac struct {
	mu        sync.Mutex
	console   uint32 // 0: the login window
	listeners map[int]uint32
	listenErr error
	names     []string
	services  map[string]*service
	changes   [][]string
	now       time.Time
	saved     []byte
	failList  bool // -listallnetworkservices fails
	listed    int  // how many times the services were listed
}

func newMac(services ...string) *mac {
	m := &mac{listeners: map[int]uint32{}, services: map[string]*service{}, now: time.Unix(1_800_000_000, 0)}
	for i := 0; i+1 < len(services); i += 2 {
		m.names = append(m.names, services[i])
		s := &service{}
		if url := services[i+1]; url != "" {
			s.url, s.enabled = strings.TrimPrefix(url, "off:"), !strings.HasPrefix(url, "off:")
		}
		m.services[services[i]] = s
	}
	return m
}

func (m *mac) run(args []string, _ time.Duration) (sysproxy.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if args[0] != "networksetup" {
		return sysproxy.Result{Code: 1}, nil
	}
	switch args[1] {
	case "-listallnetworkservices":
		m.listed++
		if m.failList {
			return sysproxy.Result{Code: 1, Stdout: "busy"}, nil
		}
		return sysproxy.Result{Stdout: "An asterisk (*) denotes that a network service is disabled.\n" + strings.Join(m.names, "\n") + "\n"}, nil
	case "-getautoproxyurl":
		s := m.services[args[2]]
		url, on := "(null)", "No"
		if s.url != "" {
			url = s.url
		}
		if s.enabled {
			on = "Yes"
		}
		return sysproxy.Result{Stdout: "URL: " + url + "\nEnabled: " + on + "\n"}, nil
	case "-setautoproxyurl":
		m.changes = append(m.changes, args)
		*m.services[args[2]] = service{url: args[3], enabled: true}
	case "-setautoproxystate":
		m.changes = append(m.changes, args)
		m.services[args[2]].enabled = args[3] == "on"
	}
	return sysproxy.Result{}, nil
}

func (m *mac) world() World {
	return World{
		Console: func() (uint32, bool) { return m.console, true },
		Listener: func(port int) (uint32, bool, error) {
			uid, ok := m.listeners[port]
			return uid, ok, m.listenErr
		},
		Run:  m.run,
		Now:  func() time.Time { return m.now },
		Save: func(data []byte) error { m.saved = data; return nil },
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (m *mac) state(name string) string {
	s := m.services[name]
	if s.url == "" {
		return ""
	}
	if !s.enabled {
		return "off:" + s.url
	}
	return s.url
}

// reads is how many times the guard read the settings since the last call.
func (m *mac) reads() int {
	n := m.listed
	m.listed = 0
	return n
}

func (m *mac) took() int {
	n := len(m.changes)
	m.changes = nil
	return n
}

const (
	student = 501
	sibling = 502
	ours    = "http://127.0.0.1:1081/proxy.pac?v=1800000000"
)

// The rule is on for the account at the screen while its own program holds its port: a
// service with no rule and one with ours switched off get it, another setting stays.
func TestTheRuleIsOnForTheAccountAtTheScreenOnly(t *testing.T) {
	m := newMac("Wi-Fi", "", "USB LAN", "off:http://127.0.0.1:1081/proxy.pac?v=5", "Work", "http://proxy.example/pac")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	if got := g.Handle(student, "want 1081"); got != "on 1800000000" {
		t.Fatal(got)
	}
	if m.state("Wi-Fi") != ours || m.state("USB LAN") != ours || m.state("Work") != "http://proxy.example/pac" {
		t.Fatal(m.services["Wi-Fi"], m.services["USB LAN"], m.services["Work"])
	}
	// Nothing changed: nothing set.
	m.took()
	g.Look()
	if n := m.took(); n != 0 {
		t.Fatal("set again:", n)
	}
}

// UC-1: a tool that leaves its own address switched off (Clash Verge Rev, in its "system
// proxy" mode) gets ours back at the next look; an enabled one stays.
func TestAnAddressSwitchedOffIsNotKept(t *testing.T) {
	m := newMac("Wi-Fi", "", "Work", "http://proxy.example/pac")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	m.run([]string{"networksetup", "-setautoproxyurl", "Wi-Fi", "http://127.0.0.1:33331/commands/pac"}, 0)
	m.run([]string{"networksetup", "-setautoproxystate", "Wi-Fi", "off"}, 0)
	m.now = m.now.Add(Every)
	g.Look()
	if m.state("Wi-Fi") != ours || m.state("Work") != "http://proxy.example/pac" {
		t.Fatal(m.services["Wi-Fi"], m.services["Work"])
	}
	// Off for nobody: the switched-off address is not ours, it stays.
	m.run([]string{"networksetup", "-setautoproxyurl", "Wi-Fi", "http://127.0.0.1:33331/commands/pac"}, 0)
	m.run([]string{"networksetup", "-setautoproxystate", "Wi-Fi", "off"}, 0)
	g.Handle(student, "unwant")
	if m.state("Wi-Fi") != "off:http://127.0.0.1:33331/commands/pac" {
		t.Fatal(m.services["Wi-Fi"])
	}
}

// SV-1: another account's program takes the port (the student's core is not running): the
// rule goes off at the next look, whoever the student is, and the student hears "held".
func TestAnotherAccountsProgramOnThePortSwitchesTheRuleOff(t *testing.T) {
	m := newMac("Wi-Fi", "", "Work", "http://proxy.example/pac")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	m.listeners[1081] = sibling
	g.Look()
	if m.state("Wi-Fi") != "off:"+ours || m.state("Work") != "http://proxy.example/pac" {
		t.Fatal(m.services["Wi-Fi"], m.services["Work"])
	}
	if got := g.Handle(student, "state"); got != "held" {
		t.Fatal(got)
	}
	// The sibling asking changes nothing: it is not at the screen.
	if got := g.Handle(sibling, "want 1081"); got != "off" || m.state("Wi-Fi") != "off:"+ours {
		t.Fatal(got, m.services["Wi-Fi"])
	}
	// Its own program again: on.
	m.listeners[1081] = student
	g.Look()
	if m.state("Wi-Fi") != ours {
		t.Fatal(m.services["Wi-Fi"])
	}
}

// Nobody with Uni VPN at the screen: off. The login window, an account that never asked,
// nothing on the port, a table that cannot be read.
func TestTheRuleIsOffForEveryoneElse(t *testing.T) {
	for name, change := range map[string]func(m *mac){
		"login window":    func(m *mac) { m.console = 0 },
		"never asked":     func(m *mac) { m.console = sibling; m.listeners[1081] = sibling },
		"nothing listens": func(m *mac) { delete(m.listeners, 1081) },
		"table unknown":   func(m *mac) { m.listenErr = errors.New("sysctl") },
	} {
		m := newMac("Wi-Fi", "")
		m.console, m.listeners[1081] = student, student
		g := New(m.world(), nil)
		g.Handle(student, "want 1081")
		change(m)
		g.Look()
		if m.state("Wi-Fi") != "off:"+ours {
			t.Error(name, m.services["Wi-Fi"])
		}
	}
}

// Set up before the guard: our rule at 1081 is ours before anyone asks, and goes off.
func TestARuleFromBeforeTheGuardIsOurs(t *testing.T) {
	m := newMac("Wi-Fi", "http://127.0.0.1:1081/proxy.pac?v=5", "Lab", "http://127.0.0.1:2081/proxy.pac")
	m.console = student
	New(m.world(), nil).Look()
	if m.state("Wi-Fi") != "off:http://127.0.0.1:1081/proxy.pac?v=5" || m.state("Lab") != "http://127.0.0.1:2081/proxy.pac" {
		t.Fatal(m.services["Wi-Fi"], m.services["Lab"])
	}
}

// A port that changed, or an account that no longer wants the rule: the old address is still
// known as ours, also after a restart.
func TestOldPortsStayOurs(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[2081], m.listeners[3081] = student, student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 2081")
	g.Handle(student, "want 3081")
	if m.state("Wi-Fi") != "http://127.0.0.1:3081/proxy.pac?v=1800000001" {
		t.Fatal(m.services["Wi-Fi"])
	}
	g = New(m.world(), m.saved)
	if got := g.Handle(student, "unwant"); got != "off" || m.state("Wi-Fi") != "off:http://127.0.0.1:3081/proxy.pac?v=1800000001" {
		t.Fatal(got, m.services["Wi-Fi"])
	}
	*m.services["Wi-Fi"] = service{url: "http://127.0.0.1:2081/proxy.pac?v=9", enabled: true}
	New(m.world(), m.saved).Look()
	if m.state("Wi-Fi") != "off:http://127.0.0.1:2081/proxy.pac?v=9" {
		t.Fatal(m.services["Wi-Fi"])
	}
}

// refresh: a new address each time, also twice within one second; kept after a restart.
func TestRefreshGivesANewAddress(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	a, b := g.Handle(student, "refresh"), g.Handle(student, "refresh")
	if a != "on 1800000001" || b != "on 1800000002" || m.state("Wi-Fi") != "http://127.0.0.1:1081/proxy.pac?v=1800000002" {
		t.Fatal(a, b, m.services["Wi-Fi"])
	}
	if got := New(m.world(), m.saved).Handle(student, "state"); got != "on 1800000002" {
		t.Fatal(got)
	}
	if got := g.Handle(sibling, "refresh"); got != "off" {
		t.Fatal("an account that never asked:", got)
	}
}

func TestRequestsItDoesNotKnow(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	for _, request := range []string{"", "want", "want 80", "want 70000", "want x", "want 1081 1082", "set Wi-Fi http://evil/pac", "refresh now"} {
		if got := g.Handle(student, request); got != "error" {
			t.Errorf("%q: %s", request, got)
		}
	}
	if got := g.Handle(0, "want 1081"); got != "error" {
		t.Error("root:", got)
	}
	if m.state("Wi-Fi") != "" || m.saved != nil {
		t.Fatal(m.services["Wi-Fi"], string(m.saved))
	}
}

// It reads the settings again after a minute: a service added since gets the rule.
func TestAServiceAddedSinceGetsTheRuleWithinAMinute(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	m.names = append(m.names, "iPhone USB")
	m.services["iPhone USB"] = &service{}
	g.Look()
	if m.state("iPhone USB") != "" {
		t.Fatal("read again before a minute passed")
	}
	m.now = m.now.Add(Every)
	g.Look()
	if m.state("iPhone USB") != ours {
		t.Fatal(m.services["iPhone USB"])
	}
}

func TestBrokenStateFileStartsEmpty(t *testing.T) {
	m := newMac("Wi-Fi", "")
	for _, data := range []string{"", "{", `{"accounts": {"x": {"port": 1081}, "501": {"port": 80}}, "ports": [1, 99999]}`} {
		g := New(m.world(), []byte(data))
		if len(g.accounts) != 0 || len(g.ports) != 1 || g.ports[0] != DefaultPort {
			t.Errorf("%q: %v %v", data, g.accounts, g.ports)
		}
	}
}

// The socket: the peer's account, one line, answered; a long line or none gets no answer.
func TestServeAnswersOneLinePerConnection(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	path := filepath.Join(t.TempDir(), "guard.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("no Unix sockets here:", err)
	}
	defer l.Close()
	go func() { _ = g.Serve(l, func(net.Conn) (uint32, error) { return student, nil }) }()
	ask := func(send string) string {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Write([]byte(send))
		line, _ := bufio.NewReader(c).ReadString('\n')
		return line
	}
	if got := ask("want 1081\n"); got != "on 1800000000\n" {
		t.Fatalf("%q", got)
	}
	if got := ask(strings.Repeat("x", 200) + "\n"); got != "" {
		t.Fatalf("long line: %q", got)
	}
	start := time.Now()
	if got := ask("want 1081"); got != "" || time.Since(start) > 4*time.Second {
		t.Fatalf("no newline: %q after %s", got, time.Since(start))
	}
}

// A failed accept (too many open files) does not leave the guard running without answers;
// only a closed socket ends Serve.
func TestServeKeepsAnsweringAfterAFailedAccept(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	l := &flakyListener{conns: make(chan net.Conn), fails: 3}
	done := make(chan error, 1)
	go func() { done <- g.Serve(l, func(net.Conn) (uint32, error) { return student, nil }) }()
	mine, theirs := net.Pipe()
	defer mine.Close()
	l.conns <- theirs
	_ = mine.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = mine.Write([]byte("want 1081\n"))
	if line, _ := bufio.NewReader(mine).ReadString('\n'); line != "on 1800000000\n" {
		t.Fatalf("%q", line)
	}
	close(l.conns)
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not end with the socket")
	}
}

type flakyListener struct {
	conns chan net.Conn
	fails int
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if l.fails > 0 {
		l.fails--
		return nil, errors.New("accept: too many open files")
	}
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *flakyListener) Close() error   { return nil }
func (l *flakyListener) Addr() net.Addr { return &net.UnixAddr{Name: "fake", Net: "unix"} }

// Set up without the app (get.sh, a clone): nothing goes to the Trash, so the guard ends once
// the last account that wanted the rule no longer does.
func TestTheLastUnwantEndsAGuardWithoutTheApp(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	if g.Abandoned() {
		t.Fatal("abandoned before anyone asked")
	}
	g.Handle(student, "want 1081")
	g.Handle(sibling, "want 2081")
	g.Handle(student, "unwant")
	if g.Abandoned() {
		t.Fatal("abandoned while another account wants it")
	}
	g.Handle(sibling, "unwant")
	if !g.Abandoned() || m.state("Wi-Fi") == ours {
		t.Fatal(g.Abandoned(), m.services["Wi-Fi"])
	}
	// Wanted again before it went: not abandoned.
	g.Handle(student, "want 1081")
	if g.Abandoned() {
		t.Fatal("abandoned after a new want")
	}
}

func TestPlistRunsTheHelperAsTheGuard(t *testing.T) {
	for _, app := range []bool{false, true} {
		p := Plist(app)
		for _, want := range []string{"<string>" + Label + "</string>", "<string>" + Helper + "</string>", "<string>guard</string>", "<key>KeepAlive</key>"} {
			if !strings.Contains(p, want) {
				t.Error(app, want)
			}
		}
		// Only a guard set up from the app watches for it in the Trash.
		if strings.Contains(p, "<string>--app</string>") != app {
			t.Error(app, p)
		}
	}
}

// F1 of the eighth re-audit: an account set up before the guard runs a core that never asks
// for the rule (older than the guard, and with automatic updates off it stays so). guard
// install adopts it, so the rule is on for it while its own program holds its port.
func TestAnAccountSetUpBeforeTheGuardIsAdopted(t *testing.T) {
	m := newMac("Wi-Fi", "")
	g := New(m.world(), nil)
	g.Handle(sibling, "want 1081")
	if n := g.Adopt(map[uint32]int{student: 2081, sibling: 3081, 0: 1081}); n != 1 {
		t.Fatal("adopted", n)
	}
	// The sibling's own entry stays; root is never adopted.
	again := New(m.world(), m.saved)
	if again.accounts[sibling].Port != 1081 || again.accounts[student].Port != 2081 || len(again.accounts) != 2 {
		t.Fatal(again.accounts)
	}
	m.console, m.listeners[2081] = student, student
	if got := g.Handle(student, "state"); got != "on 1800000000" || m.state("Wi-Fi") != "http://127.0.0.1:2081/proxy.pac?v=1800000000" {
		t.Fatal(got, m.services["Wi-Fi"])
	}
	// Nothing new: nothing saved.
	m.saved = nil
	if n := g.Adopt(map[uint32]int{student: 1081}); n != 0 || m.saved != nil {
		t.Fatal("adopted again", n)
	}
}

func TestPortOfConfig(t *testing.T) {
	for text, want := range map[string]int{
		"user = \"ab123\"\nhttp_port = 2081\n":           2081,
		"user = \"ab123\"\n":                             DefaultPort,
		"http_port = 80\n":                               DefaultPort,
		"http_port = \"2081\"\n":                         DefaultPort,
		"not toml at all [":                              DefaultPort,
		"[timing]\nhttp_port = 2081\n":                   DefaultPort,
		"http_port = 2081\n[timing]\nhttp_port = 3081\n": 2081,
	} {
		if got := PortOf([]byte(text)); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}

// Audit 9 (core): another account's many ports never make a port an account wants foreign. The
// list of old ports may forget, the ports of the accounts' entries and 1081 never.
func TestOtherAccountsPortsNeverMakeAWantedPortForeign(t *testing.T) {
	m := newMac("Wi-Fi", "", "Dock", "")
	m.console, m.listeners[1081], m.listeners[2081] = student, student, sibling
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	g.Handle(sibling, "want 2081")
	for p := 20000; p < 20000+2*maxPorts; p++ {
		g.Handle(0xfffffffe, "want "+strconv.Itoa(p)) // nobody
	}
	g.Handle(sibling, "want 2081")
	// The sibling's program takes 1081: off, also after a restart from the saved file.
	m.listeners[1081] = sibling
	g.Look()
	if m.state("Wi-Fi") != "off:"+ours {
		t.Fatal(m.services["Wi-Fi"])
	}
	m.listeners[1081] = student
	g = New(m.world(), m.saved)
	g.Look()
	*m.services["Dock"] = service{url: "http://127.0.0.1:2081/proxy.pac?v=3", enabled: true}
	m.listeners[1081] = sibling
	g.Look()
	if m.state("Wi-Fi") != "off:"+ours {
		t.Fatal("after a restart:", m.services["Wi-Fi"])
	}
	// The sibling's own port too.
	if m.state("Dock") != "off:http://127.0.0.1:2081/proxy.pac?v=3" {
		t.Fatal(m.services["Dock"])
	}
}

// Setup replaced a setting that is not ours while the rule is off for this account (another
// account's program holds its port) and says want again: the guard reads the settings again at
// once, or at its next look when it read them less than a second ago.
func TestWantReadsTheSettingsAgain(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, sibling
	g := New(m.world(), nil)
	if got := g.Handle(student, "want 1081"); got != "held" {
		t.Fatal(got)
	}
	*m.services["Wi-Fi"] = service{url: ours, enabled: true}
	g.Handle(student, "want 1081")
	m.now = m.now.Add(Tick)
	g.Look()
	if m.state("Wi-Fi") != "off:"+ours {
		t.Fatal(m.services["Wi-Fi"])
	}
	*m.services["Wi-Fi"] = service{url: ours, enabled: true}
	m.now = m.now.Add(time.Second)
	g.Handle(student, "want 1081")
	if m.state("Wi-Fi") != "off:"+ours {
		t.Fatal("a second later:", m.services["Wi-Fi"])
	}
	// Nothing new: one read a second at most, the rest at the minute.
	m.reads()
	for range 10 {
		g.Handle(student, "want 1081")
		g.Look()
	}
	if n := m.reads(); n > 2 {
		t.Fatal("read", n, "times")
	}
}

// The settings could not be read: the next look tries again.
func TestUnreadableSettingsAreTriedAgain(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	m.failList = true
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	m.failList = false
	m.now = m.now.Add(Tick)
	g.Look()
	if m.state("Wi-Fi") != ours {
		t.Fatal(m.services["Wi-Fi"])
	}
}

// "version": the guard's version, so that setup and Repair replace an older one.
func TestVersionNamesTheGuardsVersion(t *testing.T) {
	m := newMac("Wi-Fi", "")
	g := New(m.world(), nil)
	if got := g.Handle(student, "version"); got != strconv.Itoa(sysproxy.GuardVersion) || m.reads() != 0 {
		t.Fatal(got)
	}
}

// One account's silent connections do not shut the others out.
func TestOneAccountCannotTakeEveryConnection(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	path := filepath.Join(t.TempDir(), "guard.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("no Unix sockets here:", err)
	}
	defer l.Close()
	var n atomic.Int32
	go func() {
		_ = g.Serve(l, func(net.Conn) (uint32, error) {
			if n.Add(1) <= maxConns {
				return sibling, nil
			}
			return student, nil
		})
	}()
	for range maxConns {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	for n.Load() < maxConns {
		time.Sleep(10 * time.Millisecond)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte("want 1081\n"))
	if line, _ := bufio.NewReader(c).ReadString('\n'); line != "on 1800000000\n" {
		t.Fatalf("%q", line)
	}
}

// While the guard runs networksetup for longer than readWithin (a slow look, many services,
// the settings' lock held by System Settings), a request sent at once still gets its answer.
func TestABusyGuardAnswersARequestSentInTime(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	w := m.world()
	slow := make(chan struct{})
	run := w.Run
	w.Run = func(args []string, d time.Duration) (sysproxy.Result, error) {
		if args[1] == "-listallnetworkservices" {
			select {
			case <-slow:
			default:
				time.Sleep(3 * time.Second) // one slow read
				close(slow)
			}
		}
		return run(args, d)
	}
	g := New(w, nil)
	path := filepath.Join(t.TempDir(), "guard.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	go func() { _ = g.Serve(l, func(net.Conn) (uint32, error) { return sibling, nil }) }()
	go g.Look() // the first look reads the settings: 3 s
	time.Sleep(100 * time.Millisecond)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	start := time.Now()
	_, _ = c.Write([]byte("version\n"))
	line, err := bufio.NewReader(c).ReadString('\n')
	t.Logf("answer %q err %v after %s", line, err, time.Since(start).Round(time.Millisecond))
	if line != strconv.Itoa(sysproxy.GuardVersion)+"\n" {
		t.Errorf("a request sent at once got no answer from a busy guard: %q %v", line, err)
	}
}

// While the guard is busy, one account's connections still cannot take every slot.
func TestABusyGuardKeepsEachAccountsLimit(t *testing.T) {
	m := newMac("Wi-Fi", "")
	m.console, m.listeners[1081] = student, student
	w := m.world()
	slow := make(chan struct{})
	run := w.Run
	w.Run = func(args []string, d time.Duration) (sysproxy.Result, error) {
		if args[1] == "-listallnetworkservices" {
			select {
			case <-slow:
			default:
				time.Sleep(1500 * time.Millisecond)
				close(slow)
			}
		}
		return run(args, d)
	}
	g := New(w, nil)
	path := filepath.Join(t.TempDir(), "guard.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	n := make(chan struct{}, 100)
	go func() {
		_ = g.Serve(l, func(net.Conn) (uint32, error) {
			n <- struct{}{}
			if len(n) <= maxConns {
				return sibling, nil
			}
			return student, nil
		})
	}()
	go g.Look()
	time.Sleep(100 * time.Millisecond)
	for range maxConns {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	for len(n) < maxConns {
		time.Sleep(5 * time.Millisecond)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte("state\n"))
	line, err := bufio.NewReader(c).ReadString('\n')
	t.Logf("student's answer %q err %v; connections seen %d", line, err, len(n))
	if line == "" {
		t.Errorf("one account's %d connections shut the other account out", maxConns)
	}
}

// WC-4: a company PAC the user switched off stays off: only another local tool's address
// switched off (at 127.0.0.1) gets ours.
func TestACompanyPACSwitchedOffStaysOff(t *testing.T) {
	m := newMac("Wi-Fi", "", "Work", "off:http://proxy.example/pac")
	m.console, m.listeners[1081] = student, student
	g := New(m.world(), nil)
	g.Handle(student, "want 1081")
	m.now = m.now.Add(Every)
	g.Look()
	if m.state("Wi-Fi") != ours || m.state("Work") != "off:http://proxy.example/pac" {
		t.Fatal(m.services["Wi-Fi"], m.services["Work"])
	}
}
