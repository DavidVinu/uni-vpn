// Package daemon is the state machine: demand, connecting, idle, error classes, resume. It
// mirrors uni_vpn/daemon.py.
//
// The Python core is single-threaded asyncio; here one mutex (mu) guards all state. Code
// that Python runs between two awaits runs with mu held, and mu is released around every
// call that Python awaits, so each interleaving the Go core allows is one asyncio allows too.
// The forwarder calls acquire and noteActivity from many goroutines at once.
package daemon

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/atomicfile"
	"github.com/DavidVinu/uni-vpn/internal/certs"
	"github.com/DavidVinu/uni-vpn/internal/config"
	"github.com/DavidVinu/uni-vpn/internal/credentials"
	"github.com/DavidVinu/uni-vpn/internal/devsync"
	"github.com/DavidVinu/uni-vpn/internal/forwarder"
	"github.com/DavidVinu/uni-vpn/internal/httpapi"
	"github.com/DavidVinu/uni-vpn/internal/i18n"
	"github.com/DavidVinu/uni-vpn/internal/messages"
	"github.com/DavidVinu/uni-vpn/internal/pac"
	"github.com/DavidVinu/uni-vpn/internal/platform"
	"github.com/DavidVinu/uni-vpn/internal/pyjson"
	"github.com/DavidVinu/uni-vpn/internal/sockowner"
	"github.com/DavidVinu/uni-vpn/internal/socks"
	"github.com/DavidVinu/uni-vpn/internal/sysproxy"
	"github.com/DavidVinu/uni-vpn/internal/totp"
	"github.com/DavidVinu/uni-vpn/internal/tunnel"
	unis "github.com/DavidVinu/uni-vpn/internal/universities"
	"github.com/DavidVinu/uni-vpn/internal/updater"
	"github.com/DavidVinu/uni-vpn/internal/winsys"
	"github.com/DavidVinu/uni-vpn/internal/wintunnel"
)

// Version and Protocol are __version__ and PROTOCOL of uni_vpn/__init__.py (a test compares).
// The release build sets Version to 0.1.<CI run> with
// -ldflags "-X github.com/DavidVinu/uni-vpn/internal/daemon.Version=<version>", the number the
// installers carry, so Settings shows which release is installed.
var Version = "0.1.0"

const Protocol = 1

// Commit is the commit the binary was built from, set by the release build with
// -ldflags "-X github.com/DavidVinu/uni-vpn/internal/daemon.Commit=<sha>". Empty for a
// developer build, which never updates itself.
var Commit string

// State is the daemon state; the names are the status.json values.
type State string

const (
	Idle          State = "idle"
	Offline       State = "offline"
	Blocked       State = "blocked"
	Connecting    State = "connecting"
	Connected     State = "connected"
	Disconnecting State = "disconnecting"
	AuthFailed    State = "auth_failed"
	Keyring       State = "keyring"
	Error         State = "error"
)

func (s State) final() bool { return s == AuthFailed || s == Keyring }
func (s State) retry() bool { return s == Offline || s == Blocked || s == Error }

// OTPStep is the seconds per one-time code (RFC 6238, same as openconnect).
const OTPStep = 30

// Tunnel is one openconnect run: *tunnel.Tunnel on POSIX, *wintunnel.Tunnel on Windows.
type Tunnel interface {
	Start(password []byte, totp string) error
	WaitReady(timeout time.Duration) bool
	Stop(grace time.Duration)
	Exited() <-chan struct{}
	HasExited() bool
	StoppedByUs() bool
	Classification() (tunnel.Verdict, bool)
	ReturnCode() (int, bool)
	OTPGeneratedAt() time.Time
	Port() int
	StartedAt() time.Time
	ReadyAt() time.Time
}

// Process is the installer the Repair button started.
type Process interface {
	// Poll returns the exit code once the process ended.
	Poll() (code int, done bool)
	// Wait blocks until the process ended and returns its exit code.
	Wait() int
}

// Options are the constructor arguments of the Python Daemon; nil or "" means the default.
type Options struct {
	PasswordGetter func(ctx context.Context) ([]byte, error)
	PasswordSetter func(password string) error
	TOTPGetter     func(ctx context.Context) ([]byte, error)
	TOTPSetter     func(token string) error
	// SecretsDeleter removes an account's password and TOTP secret: the old account's after
	// a switch.
	SecretsDeleter func(user string)
	Probe          func(ctx context.Context) bool
	CiscoCheck     func() bool
	TunnelFactory  func() (Tunnel, error)
	ConfigError    string
	ConfigPath     string
	// No config.toml yet: the status page shows the setup assistant instead of an error.
	NeedsSetup   bool
	LogTail      func() []string
	Wrapper      string
	TokenDir     string
	DomainsPath  string
	ProxyRefresh func(httpPort int)
	// ProxyUnversioned: the system has the rule's plain address (sysproxy.Unversioned).
	ProxyUnversioned func(httpPort int) bool
	// ProxyCover gives the rule to network services added since the install (sysproxy.Cover),
	// withdrawn when portHeld or setup switched it off.
	ProxyCover func(httpPort int)
	// ProxyWithdraw switches the rule off while another account holds the status port
	// (sysproxy.Withdraw); ProxyInstall puts it back (sysproxy.Install), withdrawn when
	// portHeld or setup switched it off (sysproxy.WithdrawnName).
	ProxyWithdraw func(httpPort int) bool
	ProxyInstall  func(httpPort int, withdrawn bool) (string, error)
	// ManualProxy is the proxy server the user set by hand, which the rule passes everything
	// else to (sysproxy.ManualProxy); nil for none.
	ManualProxy func() *pac.Upstream
	// OtherAccountListens: a program of another account of this computer accepts on
	// 127.0.0.1:port (sockowner.OtherAccountListens).
	OtherAccountListens func(port int) bool
	// Knock asks the status port for the PAC file: the uni-vpn of another account that holds
	// it then switches on again what Withdraw switched off on macOS (otherAccountSeen).
	Knock func(port int)
	// OtherAccount: a browser connection comes from another account (sockowner.OtherAccount).
	OtherAccount func(c net.Conn) (bool, error)
	RepairStart  func() (Process, error)
	// Elevated is is_admin() on Windows, nil elsewhere (status "elevated": null).
	Elevated func() *bool
	// Unguarded: a standard account of a Mac where the guard of the proxy rule does not run, or
	// is older than sysproxy.GuardSafeVersion (set up before it came, docs/mac-guard.md): this
	// account cannot switch the rule off while another account's program holds the status port,
	// so it connects only after Repair.
	Unguarded func() bool
	// Updater is the self-updater; nil means updater.New(Commit).
	Updater Updater
	// PackageWatch: uninstall once the installer's folder is gone (removal.go).
	PackageWatch PackageWatch
	// Syncing with the user's other devices (sync.go): relay "" means syncRelay(), the
	// store nil the keyring, the state path "" sync.json next to config.toml.
	SyncRelay     string
	SyncStore     devsync.Store
	SyncStatePath string
	// APIToken: every request but the PAC file's must carry it (httpapi.Server.Token).
	APIToken string
	// AppPolled: the native app asked for the status on httpPort (httpapi.Server.AppPolled).
	AppPolled func(httpPort int, restartsItself bool)
	// PortalClient opens the MFA portal for the automatic second factor (enroll.go); nil
	// means linotp.New.
	PortalClient PortalClient
	// ReadyFile, when set, is created once both ports are ours, and without either port the
	// daemon ends (PortsTaken) instead of running without it. On a phone any app can listen
	// on 127.0.0.1 first: the Android and iPhone apps talk to their core only while this file
	// exists.
	ReadyFile string
	// SetupCountURL: where the first connection is counted (setupcount.go); "" sends nothing.
	SetupCountURL string
}

type lastError struct {
	message string
	at      float64
}

// Daemon is the service: forwarder, status API, connect loop and ticker.
type Daemon struct {
	log  *slog.Logger
	opts Options

	// Test hooks: the wall clock, the monotonic one (monoClock), _otp_wait, and what happens
	// when a sync round starts to take settings over (after it read this device's).
	wall        func() float64
	mono        func() float64
	otpWait     func(now float64) float64
	beforeApply func()

	mu            sync.Mutex
	cfg           *config.Config
	configError   string
	configPath    string
	needsSetup    bool
	state         State
	message       messages.Message
	since         float64
	lastError     *lastError
	failures      int
	totpRetried   bool   // a rejected one-time code was tried again with the next one
	signedIn      [2]int // secretsGen+1 and accountGen+1 of the last sign-in that went through
	explicit      bool
	autoAgain     bool    // the explicit try is the setup screen's ask-again, not a click
	explicitWall  float64 // wall clock of the last Connect click
	lockedAgain   bool    // a page load read the keyring again after it was locked
	triesOver     bool    // a click had its tries: the setup screen does not click again
	demandUntil   float64
	lastActivity  float64
	activityWall  float64 // wall clock of the last use: before or after a sleep
	connectCount  int
	lastOTPStep   int64
	hasOTPStep    bool
	pausedByCisco bool
	tun           Tunnel
	secretsGen    int
	switching     bool // completeSetup: the new account's secrets go in before its gateway
	accountGen    int
	setupMu       sync.Mutex // one completeSetup at a time: switching and the user it puts back are its own
	disconnects   int
	changed       chan struct{}
	wake          chan struct{}
	wakeSet       bool
	loopRunning   bool
	loopCancel    context.CancelFunc
	loopDone      chan struct{}
	repairProc    Process
	reinstall     bool // Repair said reinstall_needed: it stays until the service restarts
	removing      bool // the app was removed and this program removes itself: no update now
	countingSetup bool // countSetupLocked's request is on its way
	http          *httpapi.Server
	httpWaiting   *httpapi.Server // its port was taken at the start; the ticker tries again
	heldByOther   bool            // portHeld found another account's program on that port
	ruleRefused   string          // installRule's last refusal, "" after it worked
	// resuming: the tunnel asked after a wake to reconnect with its session's cookie, until it
	// reports back.
	resuming  Tunnel
	resumeGen int // counts the wakes: each wake's reconnect has its own time limit
	// quickDrops: tunnels in a row that ended within stableAfter of getting ready. The back-off
	// after a drop starts there, not at the failures from before the tunnel was up (503s).
	quickDrops int
	// quietStop: the tunnel ends without the user's click (a wake): "Not connected", not
	// "Disconnected".
	quietStop bool
	// socksTaken: another program holds the SOCKS port, so the rule sends everything directly
	// (whatever listens there would get the browser's connections).
	socksTaken bool
	// instance: status.json says it, and the instance file holds it (writeInstance), so the
	// app windows tell this account's uni-vpn from what another account runs on the port.
	instance string
	// coverSoon: when the ticker gives the rule its next look (otherAccountSeen), 0 for none.
	coverSoon float64
	// The automatic second factor (enroll.go): its run, and the code from the user's app the
	// next connect signs in with instead of the stored secret.
	enrollJob    *enrollJob
	onceCode     string
	onceCodeWall float64 // when it was typed
	onceCodeAt   float64 // the same on the monotonic clock: a clock set back does not make it younger
	// offlineAt is when the last probe found no network. A page load probes again only
	// offlineRecheck seconds later, so a page with many requests does not probe for each one.
	offlineAt      float64
	offlineRecheck float64
	// offlineRun counts the looks in a row that found no gateway, since one that did, a
	// resume (a new place) or another account. From awayAfter on a page load does not wait.
	offlineRun int
	awayFor    float64 // seconds the last of them counts

	// RestartRequested is set when the program files were replaced and the caller should
	// start the new code. Read it after Run returned.
	RestartRequested bool
	// PortsTaken: another program held the status or SOCKS port and Options.ReadyFile asked
	// for both. Read it after Run returned.
	PortsTaken bool

	// Like Chrome: check a while after the start, then every few hours. Tests change these
	// and the clock (after) before Run.
	updateFirstCheck time.Duration
	updateInterval   time.Duration
	updateJitter     time.Duration
	after            func(time.Duration) <-chan time.Time
	updateNow        chan struct{}

	sync *devsync.Engine

	forwarder *forwarder.Forwarder
	closeAll  func() // forwarder.CloseAll; tests replace it before Run
	// closeDirect is forwarder.CloseDirect; tests replace it before Run.
	closeDirect func()
	// directOpen is forwarder.DirectOpen; tests replace it before Run.
	directOpen func() bool
	stop       chan struct{}
	stopOnce   sync.Once
	started    chan struct{}
	readyOnce  sync.Once
}

// New builds the daemon; Run starts it.
func New(cfg *config.Config, log *slog.Logger, opts Options) *Daemon {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	d := &Daemon{log: log, cfg: cfg, changed: make(chan struct{}), wake: make(chan struct{}),
		stop: make(chan struct{}), started: make(chan struct{}), offlineRecheck: 5, awayFor: 600,
		instance: randomID()}
	d.wall = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	d.mono = monoClock(platform.IsAndroid || platform.IsIOS)
	d.updateFirstCheck, d.updateInterval, d.updateJitter = 600*time.Second, 5*time.Hour, 30*time.Minute
	d.after, d.updateNow = time.After, make(chan struct{}, 1)
	if opts.PasswordGetter == nil {
		opts.PasswordGetter = func(ctx context.Context) ([]byte, error) {
			user, timeout := d.keyringArgs()
			return credentials.GetPassword(ctx, user, timeout)
		}
	}
	if opts.PasswordSetter == nil {
		opts.PasswordSetter = func(password string) error { return credentials.StorePassword(d.user(), password) }
	}
	if opts.TOTPGetter == nil {
		opts.TOTPGetter = func(ctx context.Context) ([]byte, error) {
			user, timeout := d.keyringArgs()
			return credentials.GetTotp(ctx, user, timeout)
		}
	}
	if opts.TOTPSetter == nil {
		opts.TOTPSetter = func(token string) error { return credentials.StoreTotp(d.user(), token) }
	}
	if opts.SecretsDeleter == nil {
		opts.SecretsDeleter = func(user string) {
			_, perr := credentials.DeletePassword(user)
			_, terr := credentials.DeleteTotp(user)
			if err := errors.Join(perr, terr); err != nil {
				d.logf(slog.LevelWarn, "The old account's secrets stay in the keyring: %s", err)
			}
		}
	}
	if opts.TokenDir == "" {
		opts.TokenDir = platform.StateDir()
	}
	// The window whose code the core before this one used (the iPhone's app and its tunnel
	// extension hand over; a restarted service): a code is taken only once.
	if b, err := os.ReadFile(filepath.Join(opts.TokenDir, otpStepName)); err == nil {
		if step, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			d.lastOTPStep, d.hasOTPStep = step, true
		}
	}
	// This account's password signed in with a core before this one (the iPhone's app and its
	// tunnel extension hand over; a restarted service), and nothing changed since.
	if b, err := os.ReadFile(filepath.Join(opts.TokenDir, signedInName)); err == nil && string(b) == cfg.User+"\n"+cfg.Host {
		d.signedIn = [2]int{1, 1}
	}
	if opts.DomainsPath == "" {
		opts.DomainsPath = pac.DomainsPath()
	}
	if opts.ProxyRefresh == nil {
		opts.ProxyRefresh = sysproxy.Refresh
		if platform.IsAndroid || platform.IsIOS {
			// The app's VPN carries the PAC address and notices a new rule in GET /proxy.pac.
			opts.ProxyRefresh = func(int) {}
		}
	}
	if opts.ProxyUnversioned == nil {
		opts.ProxyUnversioned = sysproxy.Unversioned
		if platform.IsAndroid || platform.IsIOS {
			opts.ProxyUnversioned = func(int) bool { return false }
		}
	}
	if opts.ProxyCover == nil {
		opts.ProxyCover = func(port int) {
			sys := sysproxy.Default()
			sys.Withdrawn = d.ruleWithdrawn()
			sys.Cover(port, "")
		}
		if platform.IsAndroid || platform.IsIOS {
			opts.ProxyCover = func(int) {}
		}
	}
	if opts.ProxyWithdraw == nil {
		opts.ProxyWithdraw = sysproxy.Withdraw
		if platform.IsAndroid || platform.IsIOS {
			opts.ProxyWithdraw = func(int) bool { return false }
		}
	}
	if opts.ProxyInstall == nil {
		opts.ProxyInstall = func(port int, withdrawn bool) (string, error) {
			sys := sysproxy.Default()
			sys.Withdrawn = withdrawn
			return sys.Install(port, "")
		}
		if platform.Packaged {
			opts.ProxyInstall = func(port int, withdrawn bool) (string, error) {
				return sysproxy.InstallOnce(port, "", withdrawn)
			}
			// Which way reached the browsers (packaging/windows/test-msix.ps1 checks it).
			winsys.ProxyWritten = func(how string) {
				d.logf(slog.LevelInfo, "The rule for the websites is written (%s)", how)
			}
		}
		if platform.IsAndroid || platform.IsIOS {
			opts.ProxyInstall = func(int, bool) (string, error) { return "ok", nil }
		}
	}
	if opts.ManualProxy == nil {
		opts.ManualProxy = sysproxy.ManualProxy
		if platform.IsAndroid || platform.IsIOS {
			opts.ManualProxy = func() *pac.Upstream { return nil }
		}
	}
	if opts.OtherAccountListens == nil {
		opts.OtherAccountListens = sockowner.OtherAccountListens
	}
	if opts.Knock == nil {
		opts.Knock = knock
	}
	if opts.OtherAccount == nil {
		opts.OtherAccount = sockowner.OtherAccount
	}
	if opts.Probe == nil {
		// The gateway of the current account: the assistant can set up another university
		// while the service runs (on the first run it starts with Heidelberg's defaults).
		opts.Probe = func(ctx context.Context) bool {
			d.mu.Lock()
			host, timeout := d.cfg.Host, seconds(d.cfg.ProbeTimeout)
			d.mu.Unlock()
			return probe(ctx, host, timeout)
		}
	}
	if opts.CiscoCheck == nil {
		opts.CiscoCheck = platform.CiscoConnected
	}
	if opts.TunnelFactory == nil {
		opts.TunnelFactory = d.makeTunnel
	}
	if opts.ConfigPath == "" {
		opts.ConfigPath = cfg.Path
	}
	if opts.LogTail == nil {
		opts.LogTail = func() []string { return nil }
	}
	if opts.Wrapper == "" {
		opts.Wrapper = filepath.Join(BinDir(), "uni-vpn-ocproxy")
	}
	if opts.RepairStart == nil {
		opts.RepairStart = StartRepairProcess
	}
	if opts.Updater == nil {
		opts.Updater = updater.New(Commit)
	}
	if opts.Elevated == nil {
		opts.Elevated = func() *bool {
			// The tunnel inside the core needs no Wintun, so no administrator either.
			if !platform.IsWindows || platform.InProcessOpenConnect {
				return nil
			}
			admin := winsys.IsAdmin()
			return &admin
		}
	}
	if opts.Unguarded == nil {
		opts.Unguarded = func() bool {
			if !platform.IsMacOS {
				return false
			}
			return !sysproxy.GuardSafe(sysproxy.AskGuard) && standardMacAccount()
		}
	}
	if opts.SyncRelay == "" {
		opts.SyncRelay = syncRelay()
	}
	d.opts = opts
	d.sync = d.newSync()
	d.configError, d.configPath, d.needsSetup = opts.ConfigError, opts.ConfigPath, opts.NeedsSetup
	d.state, d.message, d.since = Idle, messages.NotConnected, d.wall()
	d.lastActivity = d.mono()
	d.forwarder = forwarder.New("127.0.0.1", cfg.SocksPort, d.acquire, d.noteActivity, seconds(cfg.HalfcloseGrace), log)
	d.forwarder.Direct = d.directHosts
	d.forwarder.OtherAccount = opts.OtherAccount
	d.closeAll = d.forwarder.CloseAll
	d.closeDirect = d.forwarder.CloseDirect
	d.directOpen = d.forwarder.DirectOpen
	if opts.NeedsSetup {
		d.message = messages.SetupNeeded
	} else if opts.ConfigError != "" {
		// The setup assistant is the way out: it writes a new file and keeps the broken one.
		d.logf(slog.LevelError, "Configuration error: %s", opts.ConfigError)
		d.mu.Lock()
		d.set(Error, messages.SettingsBroken)
		d.mu.Unlock()
	} else if m, ok := d.refusedBefore(); ok {
		// Each new core (login, update, Repair) would send it again: one more failed sign-in.
		d.logf(slog.LevelInfo, "The password was refused before, waiting for a new one")
		d.mu.Lock()
		d.set(AuthFailed, m)
		d.mu.Unlock()
	}
	return d
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

func (d *Daemon) logf(level slog.Level, format string, args ...any) {
	d.log.Log(context.Background(), level, fmt.Sprintf(format, args...))
}

// monoClock is time.monotonic(): seconds on a clock that only moves forward. Go's stops while
// the computer sleeps (except on Windows), which is how the ticker tells a resume. A phone sleeps
// whenever its screen is off: there the clock counts the time asleep, so the screen going off is
// no resume (a tunnel that died meanwhile ends through openconnect's own dead-peer check), and
// the idle limit and the demand window are the user's minutes, as on Windows.
func monoClock(phone bool) func() float64 {
	if phone {
		// clock_gettime only fails for a clock the system lacks, so for all calls or none.
		if start, err := sleepClock(); err == nil {
			return func() float64 {
				now, _ := sleepClock()
				return now - start + 1e6
			}
		}
	}
	base := time.Now()
	return func() float64 { return time.Since(base).Seconds() + 1e6 }
}

func (d *Daemon) user() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg.User
}

func (d *Daemon) keyringArgs() (string, time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg.User, seconds(d.cfg.KeyringTimeout)
}

// DefaultProbe is a TLS handshake with host (port 443 unless it names one, like
// "vpn.uni-x.de:10443") using the system trust store and the certificates openconnect gets
// (internal/certs). False behind a captive portal (which
// often answers with its own certificate) or without network.
func DefaultProbe(ctx context.Context, host string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name, port := host, "443"
	if h, p, err := net.SplitHostPort(host); err == nil {
		name, port = h, p
	}
	roots := probeRoots
	if roots == nil {
		roots = certs.Pool()
	}
	dialer := &tls.Dialer{Config: &tls.Config{ServerName: name, RootCAs: roots}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(name, port))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// probeRoots is nil, certs.Pool(); tests trust their own gateway.
var probeRoots *x509.CertPool

// probe is DefaultProbe; tests replace it, there is no gateway in CI.
var probe = DefaultProbe

// BinDir holds the helper files of an installation (uni-vpn-ocproxy, uni-vpn-vpnc.js). The Go
// core keeps using bin/ of the installation: next to its own executable, else bin/ next to the
// directory it is in (repo/bin), else the installed program's bin/.
func BinDir() string {
	marker := "uni-vpn-ocproxy"
	if platform.IsWindows {
		marker = "uni-vpn-vpnc.js"
	}
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dirs = append(dirs, filepath.Dir(exe), filepath.Join(filepath.Dir(filepath.Dir(exe)), "bin"))
	}
	dirs = append(dirs, filepath.Join(platform.AppInstallDir(), "bin"))
	for _, dir := range dirs {
		if st, err := os.Stat(filepath.Join(dir, marker)); err == nil && st.Mode().IsRegular() {
			return dir
		}
	}
	return dirs[0]
}

// notFoundError is Python's FileNotFoundError with only a message.
type notFoundError struct{ msg string }

func (e *notFoundError) Error() string { return e.msg }
func (e *notFoundError) Is(target error) bool {
	return target == fs.ErrNotExist
}

// socksServer adapts socks.Server to what the Windows tunnel expects.
type socksServer struct{ *socks.Server }

func (s socksServer) Update(source string, dns []string) { s.SetRoute(source, dns) }

func (d *Daemon) makeTunnel() (Tunnel, error) {
	cfg := d.cfg // called with mu held
	tc := tunnel.Config{Host: cfg.Host, UserAgent: cfg.Useragent, LoginName: cfg.LoginName(), AuthGroup: cfg.Authgroup,
		UserGroup: cfg.Usergroup, OS: cfg.OS, NoExternalAuth: cfg.NoExternalAuth, MFA: cfg.MFA,
		TOTPSeparator: cfg.TOTPSeparator, StopGrace: seconds(cfg.StopGrace)}
	if platform.InProcessOpenConnect {
		return d.inProcessTunnel(tc) // inprocess.go: no programs to look for
	}
	openconnect := platform.FindBinary("openconnect", cfg.OpenConnect)
	if openconnect == "" {
		return nil, &notFoundError{"openconnect not found"}
	}
	if platform.IsWindows {
		w := wintunnel.New(tc, openconnect, filepath.Join(BinDir(), "uni-vpn-vpnc.js"), d.log, d.opts.TokenDir)
		w.TOTPCode = totp.CodeAt
		w.NewSocks = func(port int, source string, dns []string) (wintunnel.SocksServer, error) {
			server := socks.NewServer(port, source, dns, d.log)
			if err := server.Start(context.Background()); err != nil {
				return nil, err
			}
			return socksServer{server}, nil
		}
		return w, nil
	}
	ocproxy := platform.FindBinary("ocproxy", cfg.OCProxy)
	if ocproxy == "" {
		return nil, &notFoundError{"ocproxy not found"}
	}
	t := tunnel.New(tc, openconnect, d.opts.Wrapper, d.log, ocproxy, d.opts.TokenDir)
	t.TOTPCode = totp.CodeAt
	return t, nil
}

// set is _set; mu must be held.
func (d *Daemon) set(state State, message messages.Message) {
	if state != d.state || message != d.message {
		d.logf(slog.LevelInfo, "State %s -> %s: %s", d.state, state, message.Text)
	}
	d.state = state
	d.message = message
	d.since = d.wall()
	if state == Error || state == AuthFailed || state == Keyring {
		d.lastError = &lastError{message.Text, d.since}
	}
	close(d.changed)
	d.changed = make(chan struct{})
}

func (d *Daemon) final(state State, message messages.Message) {
	d.explicit = false
	d.set(state, message)
}

func (d *Daemon) noteActivity() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == Disconnecting {
		// The last bytes of the connections the stop closes: no new use, which would sign in
		// again right after a Disconnect.
		d.lastActivity = d.mono()
		return
	}
	d.noteActivityLocked()
}

func (d *Daemon) noteActivityLocked() {
	now := d.mono()
	d.lastActivity, d.activityWall = now, d.wall()
	d.demandUntil = math.Max(d.demandUntil, now+d.cfg.DemandWindow)
}

func (d *Daemon) hasDemand() bool {
	return d.explicit || d.forwarder.Active() > 0 || d.mono() < d.demandUntil
}

// StateName is the current state for API answers.
func (d *Daemon) StateName() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return string(d.state)
}

// --- Status ---------------------------------------------------------------

func platformName() string {
	switch {
	case platform.IsWindows:
		return "windows"
	case platform.IsMacOS:
		return "macos"
	case platform.IsAndroid:
		return "android"
	case platform.IsIOS:
		return "ios"
	}
	return "linux"
}

// idleMinutes is the value as Python has it: config.toml's 15 is an int, the default 15.0 a float.
func idleMinutes(cfg *config.Config) any {
	if cfg.IdleMinutesInt {
		return int64(cfg.IdleMinutes)
	}
	return cfg.IdleMinutes
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Status is the /status.json object, keys in Python's order.
func (d *Daemon) Status() (pyjson.Object, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.cfg
	domains, err := pac.ReadDomains(d.opts.DomainsPath, cfg.DefaultDomains)
	if err != nil {
		return nil, err
	}
	var lastErr any
	if d.lastError != nil {
		// Shown only once nothing tries again: the reason without "Uni VPN tries again.".
		text := d.lastError.message
		if m := messages.ByText(text); m.ID != "" {
			text = m.Reason().String()
		}
		lastErr = pyjson.O("message", text, "at", d.lastError.at)
	}
	tail := d.opts.LogTail()
	if len(tail) > 30 {
		tail = tail[len(tail)-30:]
	}
	var elevated any
	if e := d.opts.Elevated(); e != nil {
		elevated = *e
	}
	// Not listed: the gateway names the account in every language, "Other university" does not.
	name := cfg.UniversityName
	if cfg.University == unis.OtherID {
		name = cfg.Host
	}
	shown := d.shownLocked()
	return pyjson.O(
		"protocol", Protocol,
		"version", Version,
		"commit", nullable(d.opts.Updater.Installed()),
		"auto_update", autoUpdateShown(cfg.AutoUpdate),
		"count_setup", cfg.CountSetup,
		"language", cfg.Language,
		"update_pending", nullable(d.opts.Updater.Pending()),
		"state", string(d.state),
		"message", shown.Text,
		// For the app's fix button and tests, see messages. The text to show in the user's
		// language is message_t: catalog key (uni_vpn/locales/<lang>.json) and arguments.
		"message_id", nullable(shown.ID),
		"message_t", shown.JSON(),
		"action", nullable(d.actionLocked()),
		"since", d.since,
		"host", cfg.Host,
		"user", cfg.User,
		"university", cfg.University,
		"university_name", name,
		"mfa", cfg.MFA,
		"mfa_portal_url", cfg.MFAPortalURL,
		"mfa_steps", append([]string{}, cfg.MFASteps...),
		"socks_port", cfg.SocksPort,
		"http_port", cfg.HTTPPort,
		"idle_minutes", idleMinutes(cfg),
		"active_connections", d.forwarder.Active(),
		"bytes_in", d.forwarder.BytesIn(),
		"bytes_out", d.forwarder.BytesOut(),
		"connects", d.connectCount,
		"last_error", lastErr,
		"domains", domains,
		"pac_url", sysproxy.PacURL(cfg.HTTPPort),
		// "manual": the app says to restart the browser after a change of the websites, where
		// Chrome reads the rule only when it starts (Xfce). On macOS the rule gets a new address.
		"pac_refresh", d.pacRefresh(),
		"log_tail", append([]string{}, tail...),
		"setup_needed", d.needsSetup || d.configError != "",
		"repairing", d.repairingLocked(),
		// A connect loop is running (also while retrying in offline, blocked or error).
		"busy", d.loopRunning,
		"error_kind", nullable(d.errorKindLocked()),
		"platform", platformName(),
		"elevated", elevated,
		// Syncing with other devices, see sync.go.
		"sync", d.syncStatus(),
		// The automatic second factor, see enroll.go.
		"enroll", d.enrollStatus(),
		// Not listed: the assistant shows the gateway settings again when the account changes.
		"usergroup", cfg.Usergroup,
		"authgroup", cfg.Authgroup,
		// The app windows show the page only when this is the id in the instance file.
		"instance", d.instance,
		// A click's tries are over: the setup screens wait for the next click.
		"tries_over", d.triesOver && !d.loopRunning,
	), nil
}

// actionLocked is the fix the app offers for the current message, "" if there is none.
// The Windows package has no installer to run again: no Repair there.
func (d *Daemon) actionLocked() string {
	if d.repairingLocked() || (platform.Packaged && d.message.Action == "repair") {
		return ""
	}
	return d.message.Action
}

// shownLocked is the message for the app: while a Repair runs, the problem it fixes stays
// "Repairing" (an attempt meanwhile, Connect or a browser's demand, fails the same way).
func (d *Daemon) shownLocked() messages.Message {
	if d.message.Action == "repair" && d.repairingLocked() {
		return messages.Repairing
	}
	// No Repair in the Windows package, and there a start fails only for want of a free local
	// port (libtunnel).
	if platform.Packaged && (d.message == messages.StartFailed || d.message == messages.ProgramMissing) {
		return messages.PortInUse
	}
	return d.message
}

// errorKindLocked: which factor the current error is about, so the page can offer the right fix.
func (d *Daemon) errorKindLocked() string {
	if !d.state.final() {
		return ""
	}
	if a := d.actionLocked(); a == "password" || a == "totp" {
		return a
	}
	return ""
}

// --- Repair -----------------------------------------------------------------

func (d *Daemon) repairingLocked() bool {
	if d.repairProc == nil {
		return false
	}
	_, done := d.repairProc.Poll()
	return !done
}

// StartRepair runs the installer again (the Repair button). It reinstalls what is missing and
// restarts the service; the operating system asks for permission where it needs to.
func (d *Daemon) StartRepair() {
	d.mu.Lock()
	if d.repairingLocked() {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.logf(slog.LevelInfo, "Repair requested")
	process, err := d.opts.RepairStart()
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.logf(slog.LevelError, "Repair could not start: %s", pyErr(err))
		d.set(d.state, messages.RepairFailed)
		return
	}
	d.repairProc = process
	d.set(d.state, messages.Repairing)
	go d.watchRepair(process)
}

func (d *Daemon) watchRepair(process Process) {
	// A successful repair restarts the service, so normally this daemon ends before it.
	code := process.Wait()
	d.logf(slog.LevelInfo, "Repair finished with exit code %d", code)
	d.mu.Lock()
	defer d.mu.Unlock()
	if code == messages.ReinstallNeededExit {
		d.reinstall = true
	}
	// Still about what Repair fixes: an attempt meanwhile can have replaced "Repairing" with the
	// problem itself (shownLocked).
	fixing := d.message == messages.Repairing || d.message.Action == "repair"
	if code == messages.ReinstallNeededExit && (d.message == messages.Repairing || d.message == messages.ProgramMissing) {
		// A program the installer brought is gone: Repair again would fail the same way (a
		// page may have tried again meanwhile).
		d.set(d.state, messages.ReinstallNeeded)
	} else if code != 0 && fixing {
		d.set(d.state, messages.RepairFailed)
	} else if code == 0 && fixing {
		d.set(Idle, messages.NotConnected)
	}
}

// --- Setup and secrets -----------------------------------------------------

// CompleteSetup is the setup assistant, on first run or from Settings: config.toml, the
// secrets, then a test connection. token "" means none. The error is a *unis.FieldError
// naming the step to change, a *httpapi.ValueError, or any other failure.
func (d *Daemon) CompleteSetup(user, password, token, university string, overrides []config.Setting) error {
	return d.completeSetup(user, password, token, university, overrides, false)
}

// completeSetup: synced is an account from another device (syncLocal.Apply).
func (d *Daemon) completeSetup(user, password, token, university string, overrides []config.Setting, synced bool) error {
	d.setupMu.Lock()
	defer d.setupMu.Unlock()
	if synced && d.sync.ChangedSinceRead() {
		// Set up or changed here by hand while the round waited: the account typed here is the
		// newer one, the next round sends it.
		return devsync.ErrBusy
	}
	user = httpapi.PyStrip(user)
	if !config.ValidUser(user) {
		return unis.TextError("user", i18n.T("setup.invalid_user"))
	}
	checked, err := config.CheckOverrides(overrides)
	if err != nil {
		return err
	}
	profile, err := config.ProfileConfig(university, checked)
	if err != nil {
		return err
	}
	if profile.MFA == "saml" {
		return unis.TextError("university", i18n.T(messages.KeyPrefix+messages.SAMLRequired.ID))
	}
	if profile.NeedsTOTP() && token == "" {
		return unis.TextError("totp", i18n.T("totp.empty"))
	}
	// A code from the user's app instead of a secret: uni-vpn adds its own (enroll.go).
	code, once := tunnel.IsOnce(token)
	once = once && profile.NeedsTOTP()
	if listed, _ := unis.Get(university); once && (listed.MFAEnroll != "linotp" || profile.MFAPortalURL == "") {
		return unis.TextError("totp", i18n.T("enroll.not_here"))
	}
	if profile.NeedsTOTP() && !once && !totp.Fits(profile.MFA, token) {
		return unis.TextError("totp", i18n.T("totp.digits"))
	}
	d.mu.Lock()
	path := d.configPath
	if path == "" {
		path = config.DefaultPath()
	}
	// Secrets first: if the keyring refuses, no config.toml exists yet and the assistant
	// stays the way in after a restart.
	previousUser := d.cfg.User
	// Settings, Account runs the assistant again: the tunnel of the old account goes. An account
	// from another device leaves a set-up device as it is unless account or gateway changed.
	quiet := synced && !d.needsSetup && d.configError == ""
	teardown := !d.needsSetup && d.tun != nil &&
		(!quiet || user != d.cfg.User || university != d.cfg.University || profile.Host != d.cfg.Host)
	d.mu.Unlock()
	if teardown {
		d.RequestDisconnect()
	}
	d.mu.Lock()
	d.cfg.User = user
	d.switching = true
	configError := d.configError
	ports := []config.Setting{}
	defaults := config.Default()
	if d.cfg.SocksPort != defaults.SocksPort {
		ports = append(ports, config.Setting{Key: "socks_port", Value: d.cfg.SocksPort})
	}
	if d.cfg.HTTPPort != defaults.HTTPPort {
		ports = append(ports, config.Setting{Key: "http_port", Value: d.cfg.HTTPPort})
	}
	d.mu.Unlock()
	fresh := false
	err = func() error {
		if err := d.opts.PasswordSetter(password); err != nil {
			return d.keyringFailed(err)
		}
		if profile.NeedsTOTP() && !once {
			if err := d.opts.TOTPSetter(token); err != nil {
				return d.keyringFailed(err)
			}
		}
		broken := configError != "" && exists(path)
		if broken {
			// Unreadable: start over, but keep the old file for whoever wants to look at it.
			backup := path + ".broken"
			if err := os.Rename(path, backup); err != nil {
				return err
			}
			d.logf(slog.LevelWarn, "Unreadable %s moved to %s", path, backup)
		}
		if exists(path) {
			// The old account's profile fields go, also with the same university ("Not
			// listed" with another gateway): they would come back at the next start. An account
			// from another device rewrites all of them, so the file takes the group's order:
			// another order would go back to the group as a change of this device's own.
			var stale []string
			for _, key := range unis.ProfileFields {
				if synced || !slices.ContainsFunc(checked, func(s config.Setting) bool { return s.Key == key }) {
					stale = append(stale, key)
				}
			}
			if err := config.RemoveKeys(path, stale); err != nil {
				return err
			}
			values := append([]config.Setting{{Key: "user", Value: user}, {Key: "university", Value: university}}, checked...)
			return config.SetValues(path, values)
		}
		if err := config.WriteInitial(path, user, university, checked); err != nil {
			return err
		}
		fresh = true
		// Ports the old file set stay: the system's proxy rule and this daemon use them.
		if broken && len(ports) > 0 {
			return config.SetValues(path, ports)
		}
		return nil
	}()
	if err != nil {
		d.mu.Lock()
		d.cfg.User = previousUser
		d.switching = false
		d.accountGen++ // an attempt may have read the new user's secrets meanwhile
		d.forgetSignIn()
		d.wakeUp()
		d.mu.Unlock()
		var ce *config.ConfigError
		if errors.As(err, &ce) {
			return &httpapi.ValueError{Msg: ce.Error()}
		}
		var text i18n.Text
		if errors.As(err, &text) {
			return text
		}
		return errors.New(pyErr(err))
	}
	if previousUser != "" && previousUser != user {
		// Only this account's secrets are used, and an uninstall finds only those (also after
		// a mistyped ID). While switching: no attempt reads the secrets in between.
		d.opts.SecretsDeleter(previousUser)
		if strings.EqualFold(previousUser, user) {
			// Only case changed: a store that ignores it (Windows' Credential Manager) took the
			// new entries along.
			perr := d.opts.PasswordSetter(password)
			var terr error
			if profile.NeedsTOTP() && !once {
				terr = d.opts.TOTPSetter(token)
			}
			if err := errors.Join(perr, terr); err != nil {
				d.logf(slog.LevelWarn, "The secrets could not be saved again: %s", err)
			}
		}
	}
	d.mu.Lock()
	before, _ := d.ruleLocked(nil)
	config.CopyProfile(d.cfg, &profile)
	port := d.cfg.HTTPPort
	d.switching = false
	d.accountGen++
	d.offlineRun = 0 // maybe another gateway
	d.forgetSignIn()
	d.wakeUp()
	d.configPath = path
	d.logf(slog.LevelInfo, "Setup completed for %s (%s)", user, profile.UniversityName)
	d.needsSetup = false
	d.configError = ""
	// Another university's websites (no list of the user's own), or its portal: a new rule.
	after, _ := d.ruleLocked(nil)
	newRule := before != after
	if once {
		d.startEnrollLocked(code, profile.MFAPortalURL)
	}
	d.mu.Unlock()
	if newRule {
		d.refreshProxy(port)
	}
	if quiet {
		d.secretsSynced(teardown)
	} else {
		d.secretsChanged()
	}
	if !synced { // the group's values: nothing new to send it
		if fresh {
			// Its language and automatic updates are defaults, not chosen here (the app was
			// installed again): the group's stay.
			d.sync.Defaulted(devsync.KeyLanguage, devsync.KeyAutoUpdate)
		}
		d.syncChanged(devsync.KeyAccount, devsync.KeyPassword, devsync.KeyTOTP)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// NoteCodeShown: a check code was shown, the user may type it into the MFA portal, which
// uses it up.
func (d *Daemon) NoteCodeShown() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.markOTPStepLocked(int64(math.Floor(d.wall() / OTPStep)))
}

// signedInName: the account (user and gateway) whose password signed in last, for the next core.
const signedInName = "signed-in"

// forgetSignIn: the password or the account changed, the next core knows no sign-in with it,
// nor a refusal.
func (d *Daemon) forgetSignIn() {
	_ = os.Remove(filepath.Join(d.opts.TokenDir, signedInName))
	d.forgetRefusal()
}

// passwordRefused: the gateway's "Login failed." on the password, which the next core keeps.
// Not AuthRejected: openconnect's exit code 1 alone gives it, also after the password was accepted.
// Not TOTPRejected: a refused code can have a cause that passes (a clock not yet set, another
// device that took the window), so the next core tries again.
func passwordRefused(m messages.Message) bool {
	return m == messages.PasswordRejected || m == messages.AppendRejected
}

func (d *Daemon) forgetRefusal() {
	_ = os.Remove(filepath.Join(d.opts.TokenDir, credentials.RefusedName))
}

// refusedBefore: the verdict a core before this one had on this account's password.
func (d *Daemon) refusedBefore() (messages.Message, bool) {
	b, err := os.ReadFile(filepath.Join(d.opts.TokenDir, credentials.RefusedName))
	if err != nil {
		return messages.Message{}, false
	}
	user, rest, _ := strings.Cut(string(b), "\n")
	host, text, _ := strings.Cut(rest, "\n")
	m := messages.ByText(text)
	return m, user == d.cfg.User && host == d.cfg.Host && passwordRefused(m) && !d.signedInSince()
}

// signedInSince: a sign-in after the refusal, by a version that does not know the file (one
// a rollback went back to), means a new password signed in.
func (d *Daemon) signedInSince() bool {
	refused, err := os.Stat(filepath.Join(d.opts.TokenDir, credentials.RefusedName))
	if err != nil {
		return false
	}
	signedIn, err := os.Stat(filepath.Join(d.opts.TokenDir, signedInName))
	return err == nil && signedIn.ModTime().After(refused.ModTime())
}

// codeRefusedName notes that the gateway refused the code from the stored secret: "1" by a core
// that also tried the next code, "2" by the next core too, which is then refused for good.
// privacyIDEA counts each refused code against all of the user's tokens and locks them after
// about ten. It holds a hash of the account and the secret, never the secret: another secret
// makes it void.
const codeRefusedName = "code-refused"

func (d *Daemon) codeFingerprint(secret string) string {
	sum := sha256.Sum256([]byte("uni-vpn code-refused\n" + d.cfg.User + "\n" + d.cfg.Host + "\n" + secret))
	return hex.EncodeToString(sum[:16])
}

// codeRefusedBefore: how many cores in a row the gateway refused this secret's code (0 to 2).
func (d *Daemon) codeRefusedBefore(secret string) int {
	b, err := os.ReadFile(filepath.Join(d.opts.TokenDir, codeRefusedName))
	if err != nil {
		return 0
	}
	sum, times, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if n, err := strconv.Atoi(times); err == nil && sum == d.codeFingerprint(secret) {
		return min(max(n, 0), 2)
	}
	return 0
}

func (d *Daemon) noteCodeRefused(secret string, times int) {
	_ = os.WriteFile(filepath.Join(d.opts.TokenDir, codeRefusedName),
		[]byte(d.codeFingerprint(secret)+"\n"+strconv.Itoa(times)), 0o600)
}

// otpStepName keeps the last used code window for the next core in the state folder.
const otpStepName = "otp-step"

func (d *Daemon) markOTPStepLocked(step int64) {
	d.lastOTPStep, d.hasOTPStep = step, true
	_ = os.WriteFile(filepath.Join(d.opts.TokenDir, otpStepName), []byte(strconv.FormatInt(step, 10)), 0o600)
}

// secretsChanged: new password or TOTP secret, an attempt still running with the old ones
// starts over.
func (d *Daemon) secretsChanged() {
	d.mu.Lock()
	d.secretsGen++
	d.forgetSignIn()
	tun := d.tun
	if tun != nil && d.state == Connecting && !tun.HasExited() {
		d.logf(slog.LevelInfo, "Secrets changed while connecting, starting over")
		disconnects := d.disconnects
		grace := seconds(d.cfg.StopGrace)
		d.mu.Unlock()
		tun.Stop(grace)
		d.mu.Lock()
		if d.disconnects != disconnects {
			d.mu.Unlock()
			return // a Disconnect during the stop wins
		}
	}
	d.requestConnectLocked()
	d.mu.Unlock()
}

// PAC is the proxy rule for the browsers. It reads the user's own proxy server before taking
// the lock: that can run a program. One on our own ports is none.
func (d *Daemon) PAC() (string, error) {
	up := d.opts.ManualProxy()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ruleLocked(up.WithoutLoops(d.cfg.SocksPort, d.cfg.HTTPPort))
}

// vpnOnlyPortals: universities whose MFA portal opens only on the university network or over
// the VPN (Heidelberg's URZ, W-HS, Ulm's kiz since 2026-12-14). Once the device is set up, the
// rule sends it through Uni VPN, so a new phone's code generator can be added from home, and
// directly when Uni VPN refuses (a code no longer accepted, Cisco connected): the guide then
// sends the user to the portal, which opens on campus. Not before the setup: the listed websites wait for it.
var vpnOnlyPortals = map[string]bool{"heidelberg": true, "w-hs": true, "uni-ulm": true}

// ruleLocked is the proxy rule. The portal comes first, also when the list covers it
// (uni-heidelberg.de, the help's example): only it goes directly when Uni VPN refuses.
// Everything else goes via up, the user's own proxy server, when not nil.
func (d *Daemon) ruleLocked(up *pac.Upstream) (string, error) {
	domains, err := pac.ReadDomains(d.opts.DomainsPath, d.cfg.DefaultDomains)
	if err != nil {
		return "", err
	}
	var portal []string
	if host := d.portalHostLocked(); host != "" {
		portal = []string{host}
	}
	if d.socksTaken {
		if up != nil {
			return pac.BuildPACVia(nil, nil, d.cfg.SocksPort, up), nil
		}
		return pac.Direct, nil
	}
	return pac.BuildPACVia(domains, portal, d.cfg.SocksPort, up), nil
}

// directHosts: what a browser still reaches when Uni VPN refuses, as the rule's "; DIRECT"
// says. The core connects it itself, for browsers that ignore that. While the gateway cannot
// be reached (also while the loop rests after that, see away), the listed websites too: some
// universities' gateways cannot be reached from their own network (Halle, HS Flensburg), where
// the websites open directly. So too while Cisco Secure Client is connected (Blocked): it
// carries the university's network, and the rule still sends the websites here.
func (d *Daemon) directHosts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var hosts []string
	if host := d.portalHostLocked(); host != "" {
		hosts = append(hosts, host)
	}
	if (d.state == Offline || d.state == Blocked || d.state == Idle && d.away()) && !d.needsSetup && d.configError == "" {
		if domains, err := pac.ReadDomains(d.opts.DomainsPath, d.cfg.DefaultDomains); err == nil {
			hosts = append(hosts, domains...)
		}
	}
	return hosts
}

// portalHostLocked: the host of the vpnOnlyPortals portal the rule adds, "" for none.
func (d *Daemon) portalHostLocked() string {
	if d.needsSetup || d.configError != "" || !vpnOnlyPortals[d.cfg.University] {
		return ""
	}
	u, err := url.Parse(d.cfg.MFAPortalURL)
	if err != nil {
		return ""
	}
	return pac.NormalizeHost(u.Hostname())
}

// SetDomains saves the website list. Invalid lines are a *httpapi.ValueError.
func (d *Daemon) SetDomains(text string) ([]string, error) {
	domains, errs := pac.ParseDomainList(text)
	if len(errs) > 0 {
		lines := make([]any, len(errs))
		for i, e := range errs {
			lines[i] = e
		}
		return nil, httpapi.TextValueError(i18n.T("app.lines", "lines", lines))
	}
	if err := pac.WriteDomains(d.opts.DomainsPath, domains); err != nil {
		return nil, errors.New(pyErr(err))
	}
	list := strings.Join(domains, ", ")
	if list == "" {
		list = "(empty)"
	}
	d.logf(slog.LevelInfo, "Domain list saved: %s", list)
	d.mu.Lock()
	port := d.cfg.HTTPPort
	d.mu.Unlock()
	d.refreshProxy(port)
	d.syncChanged()
	return domains, nil
}

// addedDefaults: websites that became a university's defaults after lists of the user's own
// existed. A saved list (domains.txt) keeps the defaults of its day, so each is added to it
// once, by the first core that knows it.
var addedDefaults = map[string][]string{
	"heidelberg": {"moodle.uni-heidelberg.de", "yoki.urz.uni-heidelberg.de", "m365.urz.uni-heidelberg.de",
		"lsf.uni-heidelberg.de", "telefonbuch.uni-heidelberg.de", "heibot-it.urz.uni-heidelberg.de",
		"doktoranden.uni-heidelberg.de", "myprint.uni-heidelberg.de"},
}

// addedDefaultsName lists the websites of addedDefaults this device dealt with, in the state
// folder.
const addedDefaultsName = "defaults-added"

// addNewDefaults adds the websites of addedDefaults to a saved list once. Not one the user's
// devices already know (sync.json): another device added it, or the user removed it there.
// Without a saved list the defaults apply, these with them; it returns the sync keys of those
// the user's devices know, for Defaulted: no change made here, the group's value stays.
func (d *Daemon) addNewDefaults() (known []string) {
	marker := filepath.Join(d.opts.TokenDir, addedDefaultsName)
	data, _ := os.ReadFile(marker)
	done := strings.Fields(string(data))
	var all []string
	for _, hosts := range addedDefaults {
		all = append(all, hosts...)
	}
	if !slices.ContainsFunc(all, func(host string) bool { return !slices.Contains(done, host) }) {
		return nil
	}
	d.mu.Lock()
	setUp := !d.needsSetup && d.configError == ""
	university, defaults := d.cfg.University, slices.Clone(d.cfg.DefaultDomains)
	d.mu.Unlock()
	if !exists(d.opts.DomainsPath) && setUp {
		for _, host := range addedDefaults[university] {
			if key := devsync.DomainPrefix + host; !slices.Contains(done, host) && slices.Contains(defaults, host) && d.sync.Knows(key) {
				known = append(known, key)
			}
		}
	}
	// A list saved from now on has them (or the user removed them).
	if exists(d.opts.DomainsPath) {
		if !setUp {
			return nil // the university is not known yet
		}
		list, err := pac.ReadDomains(d.opts.DomainsPath, defaults)
		if err != nil {
			return
		}
		var add []string
		for _, host := range addedDefaults[university] {
			if !slices.Contains(done, host) && !pac.Matches(host, list) && !d.sync.Knows(devsync.DomainPrefix+host) {
				add = append(add, host)
			}
		}
		if len(add) > 0 {
			if _, err := d.SetDomains(strings.Join(append(list, add...), "\n")); err != nil {
				d.logf(slog.LevelWarn, "Could not add %s to the websites: %s", strings.Join(add, ", "), err)
				return nil
			}
		}
	}
	slices.Sort(all)
	_ = os.WriteFile(marker, []byte(strings.Join(slices.Compact(all), "\n")+"\n"), 0o600)
	return known
}

// pacSumName keeps the proxy rule the browsers were last told about, in the state folder.
const pacSumName = "pac-sum"

func (d *Daemon) pacSum() (string, error) {
	text, err := d.PAC()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text))), nil
}

// refreshProxy tells the browsers that the proxy rule changed: they keep the one they loaded
// until its address changes.
func (d *Daemon) refreshProxy(port int) {
	if sum, err := d.pacSum(); err == nil {
		_ = os.WriteFile(filepath.Join(d.opts.TokenDir, pacSumName), []byte(sum), 0o600)
	}
	d.opts.ProxyRefresh(port)
}

// refreshIfRuleChanged: an update can bring new default websites, so a rule other than the
// one the browsers were last told about is announced at start; so is the rule after an
// installer set the plain address again (the browsers then loaded the installed version's).
func (d *Daemon) refreshIfRuleChanged(port int) {
	sum, err := d.pacSum()
	if err != nil {
		return
	}
	if old, err := os.ReadFile(filepath.Join(d.opts.TokenDir, pacSumName)); err == nil && string(old) == sum && !d.opts.ProxyUnversioned(port) {
		return
	}
	d.refreshProxy(port)
}

// SetLanguage stores the app's language; "" follows the system.
func (d *Daemon) SetLanguage(code string) error {
	if !i18n.Valid(code) {
		return fmt.Errorf("unknown language %s", unis.Repr(code))
	}
	d.mu.Lock()
	path, needsSetup := d.configPath, d.needsSetup
	d.mu.Unlock()
	if needsSetup || path == "" || !exists(path) {
		return httpapi.TextValueError(i18n.T("setup.finish_first"))
	}
	if err := config.SetValues(path, []config.Setting{{Key: "language", Value: code}}); err != nil {
		var ce *config.ConfigError
		if errors.As(err, &ce) {
			return err
		}
		return errors.New(pyErr(err))
	}
	d.mu.Lock()
	d.cfg.Language = code
	d.mu.Unlock()
	d.syncChanged()
	if code == "" {
		code = "from the system"
	}
	d.logf(slog.LevelInfo, "Language %s", code)
	return nil
}

// SetAutoUpdate stores the setting. Switching it on checks right away, like Tailscale.
func (d *Daemon) SetAutoUpdate(enabled bool) error {
	d.mu.Lock()
	path, needsSetup := d.configPath, d.needsSetup
	d.mu.Unlock()
	if needsSetup || path == "" || !exists(path) {
		return httpapi.TextValueError(i18n.T("setup.finish_first"))
	}
	if err := config.SetValues(path, []config.Setting{{Key: "auto_update", Value: enabled}}); err != nil {
		var ce *config.ConfigError
		if errors.As(err, &ce) {
			return err
		}
		return errors.New(pyErr(err))
	}
	d.mu.Lock()
	d.cfg.AutoUpdate = enabled
	d.mu.Unlock()
	word := "off"
	if enabled {
		word = "on"
	}
	d.logf(slog.LevelInfo, "Automatic updates %s", word)
	d.syncChanged()
	if enabled {
		select {
		case d.updateNow <- struct{}{}:
		default:
		}
	}
	return nil
}

// --- Lifecycle ---------------------------------------------------------------

// Started is closed once Run has opened its ports.
func (d *Daemon) Started() <-chan struct{} { return d.started }

// HTTP is the status API, nil if its port was not available.
func (d *Daemon) HTTP() *httpapi.Server {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.http
}

// Run serves until Stop.
func (d *Daemon) Run() {
	if stale := tunnel.RemoveStaleTokenFiles(d.opts.TokenDir); stale > 0 {
		d.logf(slog.LevelWarn, "Removed %d stale secret file(s)", stale)
	}
	if platform.IsWindows {
		wintunnel.RemoveStaleStateFiles(d.opts.TokenDir)
	}
	d.mu.Lock()
	httpPort := d.cfg.HTTPPort
	d.mu.Unlock()
	d.writeInstance(d.instance, "")
	server := httpapi.New(d, "127.0.0.1", httpPort, d.log)
	server.Token = d.opts.APIToken
	server.OtherAccountSeen = d.otherAccountSeen
	server.AppDesktop = d.appDesktop
	if d.opts.AppPolled != nil {
		server.AppPolled = func(restartsItself bool) { d.opts.AppPolled(httpPort, restartsItself) }
	}
	if err := server.Start(); err != nil {
		d.logf(slog.LevelError, "Status port %d not available: %s", httpPort, bindErrorString(err, httpPort))
		d.mu.Lock()
		d.httpWaiting = server
		d.mu.Unlock()
		server = nil
		d.portHeld(httpPort)
	}
	d.mu.Lock()
	d.http = server
	d.mu.Unlock()
	d.bindForwarder()
	if platform.Packaged && server != nil && !d.ruleWithdrawn() {
		// No setup runs in the Windows package: the rule for the websites goes on here (after
		// a withdraw, reinstateRule puts it back).
		d.installRule(httpPort, false)
	}
	if ready := d.opts.ReadyFile; ready != "" {
		// Left by a core that was killed (the iPhone ends an extension over its memory limit):
		// the lock is ours, so it is no other core's file.
		os.Remove(ready)
		if server == nil || d.forwarder.Addr() == nil {
			d.PortsTaken = true
			d.forwarder.Stop()
			if server != nil {
				server.Stop()
			}
			return
		}
		if err := os.WriteFile(ready, nil, 0o600); err != nil {
			d.logf(slog.LevelError, "Could not write %s: %s", ready, err)
		}
		defer d.dropReady()
	}
	knownDefaults := d.addNewDefaults()
	refreshDone := make(chan struct{})
	go func() {
		if server != nil {
			d.reinstateRule(httpPort)
			d.refreshIfRuleChanged(httpPort)
			d.opts.ProxyCover(httpPort)
		}
		close(refreshDone)
	}()
	tickerDone := make(chan struct{})
	go func() { d.ticker(); close(tickerDone) }()
	updatesDone := make(chan struct{})
	go func() { d.autoUpdate(); close(updatesDone) }()
	go d.watchPackage(d.opts.PackageWatch)
	syncDone := make(chan struct{})
	go func() {
		d.sync.Load(context.Background())
		if len(knownDefaults) > 0 {
			d.sync.Defaulted(knownDefaults...) // reads the keyring: not before the core is up
		}
		d.sync.Run(d.stop)
		close(syncDone)
	}()
	close(d.started)
	<-d.stop
	<-tickerDone
	<-updatesDone
	<-syncDone
	<-refreshDone
	d.mu.Lock()
	if d.loopRunning {
		d.loopCancel()
	}
	loopDone, tun, grace := d.loopDone, d.tun, seconds(d.cfg.StopGrace)
	d.mu.Unlock()
	if tun != nil {
		tun.Stop(grace)
	}
	// Before the ports: another app may listen on them once they are free, and the phone app
	// sends its token wherever the ready file says.
	d.dropReady()
	d.forwarder.Stop()
	if server := d.HTTP(); server != nil {
		server.Stop()
		// Not before: the app windows would take this uni-vpn for another's until it ends.
		d.writeInstance(randomID(), "")
	}
	if loopDone != nil {
		select {
		case <-loopDone:
		case <-time.After(5 * time.Second):
		}
	}
}

// Stop ends Run.
func (d *Daemon) Stop() { d.stopOnce.Do(func() { close(d.stop) }) }

// Unbind frees the SOCKS and status ports and the ready file at once, for a caller that will
// not wait for Run to end (cmd/uni-vpn-ios). Call it after Stop, so the ticker no longer binds
// the SOCKS port again.
func (d *Daemon) Unbind() {
	d.dropReady() // first: the ports may be another app's once free
	d.forwarder.Unbind()
	if server := d.HTTP(); server != nil {
		server.Unbind()
	}
}

// dropReady removes the ready file once, before the ports go: in Unbind, while the lock is
// still ours, or when Run stops. A daemon still ending after Unbind must not remove the file of
// the core that has the ports by then (the iPhone's app and its tunnel hand them over).
func (d *Daemon) dropReady() {
	d.readyOnce.Do(func() {
		if d.opts.ReadyFile != "" {
			os.Remove(d.opts.ReadyFile)
		}
	})
}

// bindForwarder opens the browser's port. If another program holds it, the ticker tries again
// until it is free.
func (d *Daemon) bindForwarder() {
	d.mu.Lock()
	retry := d.message == messages.PortInUse
	port := d.cfg.SocksPort
	d.mu.Unlock()
	err := d.forwarder.Start(context.Background())
	d.mu.Lock()
	taken := d.socksTaken
	d.socksTaken = err != nil
	server := d.http
	d.mu.Unlock()
	if taken != (err != nil) && server != nil {
		// The browsers load the rule again: directly while the port is not ours, through it
		// once it is.
		d.refreshIfRuleChanged(server.Port)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		if !retry {
			d.logf(slog.LevelError, "SOCKS port %d not available: %s", port, bindErrorString(err, port))
			d.set(Error, messages.PortInUse)
		}
		return
	}
	if retry {
		d.logf(slog.LevelInfo, "SOCKS port %d is free again", port)
		if m, ok := d.refusedBefore(); ok {
			// A refusal kept from the last core stays: a page load would send it again.
			d.set(AuthFailed, m)
		} else {
			d.set(Idle, messages.NotConnected)
		}
		if d.onceCode != "" {
			// The one-code setup waited for the port (requestConnectLocked): it goes on now.
			d.requestConnectLocked()
		}
	}
}

// bindHTTP opens the status port once it is free. Another account's uni-vpn holds it while
// that account stays signed in (fast user switching).
func (d *Daemon) bindHTTP() {
	d.mu.Lock()
	server := d.httpWaiting
	d.mu.Unlock()
	if server == nil {
		return
	}
	if server.Start() != nil {
		// Another program may have taken the port over meanwhile.
		d.mu.Lock()
		held := d.heldByOther
		d.mu.Unlock()
		if !held {
			d.portHeld(server.Port)
		}
		return
	}
	d.logf(slog.LevelInfo, "Status port %d is free again", server.Port)
	// The page goes before HTTP says the port is ours.
	d.writeInstance(d.instance, "")
	d.mu.Lock()
	d.http, d.httpWaiting, d.heldByOther = server, nil, false
	d.mu.Unlock()
	if platform.Packaged && !d.ruleWithdrawn() {
		// Run left it off while the port was busy, and no setup put it on.
		d.installRule(server.Port, false)
		return
	}
	d.reinstateRule(server.Port)
}

// portHeld: another account of this computer holds the status port (its uni-vpn started
// first, or any program of it listens there). The app windows show the page that says so
// instead of whatever answers there. The browsers take their rule from that port, so the rule
// is off until this account's uni-vpn has the port. Asked at the start and at each try to
// take the port, until it says so.
func (d *Daemon) portHeld(port int) {
	if !d.opts.OtherAccountListens(port) {
		return
	}
	d.mu.Lock()
	language := d.cfg.Language
	d.heldByOther = true
	d.mu.Unlock()
	d.writeInstance(d.instance, httpapi.OtherAccountWindow(language))
	// The marker first: a core ended in between still finds it at its next start.
	marker := filepath.Join(d.opts.TokenDir, sysproxy.WithdrawnName)
	_, err := os.Stat(marker)
	had := err == nil
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		d.logf(slog.LevelError, "Could not write %s: %s", sysproxy.WithdrawnName, err)
	}
	if !d.opts.ProxyWithdraw(port) {
		if !had {
			os.Remove(marker)
		}
		return
	}
	d.logf(slog.LevelWarn, "Another account of this computer holds the status port %d: the rule for the websites is off until it is free", port)
	// On macOS the setting is the computer's: the uni-vpn that holds the port switches it on
	// again at once.
	d.opts.Knock(port)
}

// pacRefresh is status.json's pac_refresh: "manual" where setup recorded that Chrome takes the
// rule only when it starts (sysproxy.RuleAtStartName), else "auto".
func (d *Daemon) pacRefresh() string {
	if _, err := os.Stat(filepath.Join(d.opts.TokenDir, sysproxy.RuleAtStartName)); err == nil {
		return "manual"
	}
	return "auto"
}

// appDesktop: the Linux app runs in the desktop session, which the service may not know, and
// names it. Where Chrome there takes the rule only when it starts, pacRefresh then says so: for
// an install from before setup recorded it (sysproxy.RuleAtStartName), and after a change of
// desktop.
func (d *Daemon) appDesktop(getenv func(string) string) {
	if platform.IsMacOS || platform.IsWindows || platform.IsAndroid || !sysproxy.NamesDesktop(getenv) {
		return
	}
	path := filepath.Join(d.opts.TokenDir, sysproxy.RuleAtStartName)
	_, err := os.Stat(path)
	switch atStart := !sysproxy.ChromeReadsSettings(getenv); {
	case atStart == (err == nil):
	case atStart:
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			d.logf(slog.LevelError, "Could not write %s: %s", path, err)
		}
	default:
		os.Remove(path)
	}
}

// instanceName: the instance file, see writeInstance.
const instanceName = "instance"

// writeInstance replaces the instance file, which only this account can read. The app windows
// show the status port's page only when status.json has its id, and page (another account
// holds the port) in its place. An id no uni-vpn answers with marks one that ended.
func (d *Daemon) writeInstance(id, page string) {
	data, _ := json.Marshal(struct {
		ID   string `json:"id"`
		Page string `json:"page,omitempty"`
	}{id, page})
	path := filepath.Join(d.opts.TokenDir, instanceName)
	err := os.MkdirAll(d.opts.TokenDir, 0o700)
	if err == nil {
		err = atomicfile.Write(path, append(data, '\n'))
	}
	if err != nil {
		d.logf(slog.LevelError, "Could not write %s: %s", path, err)
	}
}

// randomID is 128 random bits in hex.
func randomID() string {
	b := make([]byte, 16)
	_, _ = cryptorand.Read(b)
	return hex.EncodeToString(b)
}

// otherAccountSeen: a program of another account reached the status port. Its uni-vpn may have
// switched the rule off (Knock): the ticker looks at it 2 s later, at most once per retry
// interval.
func (d *Daemon) otherAccountSeen() {
	d.mu.Lock()
	d.coverSoon = d.mono() + 2
	d.mu.Unlock()
}

// knock is Options.Knock.
func knock(port int) {
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	if r, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/proxy.pac"); err == nil {
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
}

// reinstateRule puts back the rule that portHeld switched off, or setup left off, once the
// status port is ours (sysproxy.WithdrawnName). A failed setting keeps the marker, so the next
// tick tries again (a session bus not ready yet at login). On macOS Cover puts the rule back,
// and a standard account's refusal would only repeat. No setting to write ("unavailable": no
// gsettings and no KDE) has nothing to put back.
func (d *Daemon) reinstateRule(port int) {
	if !d.ruleWithdrawn() {
		return
	}
	result, ok := d.installRule(port, true)
	if !ok && !platform.IsMacOS {
		return
	}
	os.Remove(filepath.Join(d.opts.TokenDir, sysproxy.WithdrawnName))
	switch {
	case !ok, result == "unavailable":
	case result == "kept":
		// The Store package keeps another rule the user chose since.
		d.logf(slog.LevelInfo, "The status port is this account's again: another rule for the websites stays")
	default:
		d.logf(slog.LevelInfo, "The status port is this account's again: the rule for the websites is on again")
	}
}

// installRule puts the rule for the websites on (opts.ProxyInstall) and logs when the system
// refused it, for example Windows in S mode refusing reg.exe to the Store package; the same
// refusal again is not logged again.
func (d *Daemon) installRule(port int, withdrawn bool) (string, bool) {
	result, err := d.opts.ProxyInstall(port, withdrawn)
	failed := err != nil || result == "failed"
	if failed && err == nil {
		err = errors.New(result)
	}
	why := ""
	if failed {
		why = err.Error()
	}
	d.mu.Lock()
	again := why == d.ruleRefused
	d.ruleRefused = why
	d.mu.Unlock()
	if failed && !again {
		d.logf(slog.LevelError, "Could not put the rule for the websites on: %s", err)
	}
	return result, !failed
}

// ruleWithdrawn: portHeld or setup switched the rule off (sysproxy.WithdrawnName).
func (d *Daemon) ruleWithdrawn() bool {
	_, err := os.Stat(filepath.Join(d.opts.TokenDir, sysproxy.WithdrawnName))
	return err == nil
}

// --- Demand ------------------------------------------------------------------

// acquire is called by the forwarder for each browser connection. Returns the ocproxy port.
func (d *Daemon) acquire(ctx context.Context) (int, bool) {
	d.mu.Lock()
	d.noteActivityLocked()
	if d.configError != "" {
		d.mu.Unlock()
		return 0, false
	}
	deadline, asked := d.mono()+d.cfg.ClientWait, d.wall()
	woke := false
	for {
		state := d.state
		if state == Connected && d.tun != nil {
			port := d.tun.Port()
			d.mu.Unlock()
			return port, true
		}
		if state == Keyring && d.message == messages.KeyringLocked && !d.lockedAgain && d.since < asked {
			// Unlocked after the wait ran out (a slow password at the prompt): the next page load
			// reads it once more. Locked again, it waits for Try again.
			d.lockedAgain = true
			d.set(Idle, messages.NotConnected)
			continue
		}
		if state.final() {
			d.mu.Unlock()
			return 0, false
		}
		if state == Offline && !woke && d.mono()-d.offlineAt >= d.offlineRecheck {
			// The network may be back (Wi-Fi a few seconds after waking the laptop): probe
			// now and wait for the answer, instead of failing every page until the next try.
			woke = true
			d.ensureLoop()
			d.wakeUp()
			if d.away() {
				d.mu.Unlock()
				return 0, false
			}
		} else if state.retry() {
			d.ensureLoop()
			d.mu.Unlock()
			return 0, false
		}
		if state == Idle {
			d.ensureLoop()
			if d.away() { // also after the loop rested for want of use
				d.mu.Unlock()
				return 0, false
			}
		}
		remaining := deadline - d.mono()
		if remaining <= 0 {
			d.mu.Unlock()
			return 0, false
		}
		changed := d.changed
		d.mu.Unlock()
		timer := time.NewTimer(seconds(remaining))
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
			return 0, false
		case <-ctx.Done():
			timer.Stop()
			return 0, false
		}
		d.mu.Lock()
		if ctx.Err() != nil { // dropped by CloseAll while waking up
			d.mu.Unlock()
			return 0, false
		}
	}
}

// awayAfter: looks in a row without the gateway, after which a page load no longer waits for
// the next one.
const awayAfter = 2

// away: the gateway did not answer the last looks here, lately, like on a campus that cannot
// reach its own (Halle). A page load starts the next look without waiting for it, and the listed
// websites go directly meanwhile (directHosts); mu must be held.
func (d *Daemon) away() bool {
	return d.offlineRun >= awayAfter && d.mono()-d.offlineAt < d.awayFor
}

// ensureLoop starts the connect loop unless it runs; mu must be held. The loop takes mu
// before its first step, like a task that starts once the caller yields.
func (d *Daemon) ensureLoop() {
	if d.loopRunning || d.stopping() {
		return // nothing connects once the service stops: Run stops the tunnel and is gone
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.loopRunning, d.loopCancel, d.loopDone = true, cancel, done
	go func() {
		d.mu.Lock()
		d.connectLoop(ctx)
		// Done in the same step as the last state change, like an asyncio task.
		d.loopRunning = false
		d.mu.Unlock()
		cancel()
		close(done)
	}()
}

// sleep is _sleep: wait until the time passed or wakeUp is called; mu is held on entry and exit.
func (d *Daemon) sleep(ctx context.Context, secs float64) {
	d.wake = make(chan struct{})
	d.wakeSet = false
	wake := d.wake
	d.mu.Unlock()
	timer := time.NewTimer(seconds(math.Max(secs, 0)))
	select {
	case <-wake:
	case <-timer.C:
	case <-ctx.Done():
	}
	timer.Stop()
	d.mu.Lock()
}

func (d *Daemon) wakeUp() {
	if !d.wakeSet {
		d.wakeSet = true
		close(d.wake)
	}
}

// RequestConnect is "connect now".
func (d *Daemon) RequestConnect() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requestConnectLocked()
}

// RequestConnectAgain is the setup screen asking again because nothing is trying (the core
// restarted, a sleep ended the try). Not once a click's tries are over: only a click then.
func (d *Daemon) RequestConnectAgain() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.triesOver {
		return
	}
	d.requestConnectLocked()
	d.autoAgain = true
}

func (d *Daemon) requestConnectLocked() {
	if d.configError != "" {
		return
	}
	if d.forwarder.Addr() == nil {
		// Another program holds the browsers' port: a tunnel would be of no use, and the
		// ticker's retry would report the port over its state. port_in_use stays.
		return
	}
	d.explicit, d.explicitWall, d.autoAgain = true, d.wall(), false
	d.lockedAgain, d.triesOver = false, false
	d.forgetRefusal() // tried again on purpose
	d.failures, d.totpRetried = 0, false
	if d.state.final() || d.state.retry() {
		d.set(Idle, messages.NotConnected)
	}
	d.noteActivityLocked()
	d.ensureLoop()
	d.wakeUp()
}

// RequestDisconnect tears the tunnel down, or ends the attempt in progress.
func (d *Daemon) RequestDisconnect() {
	d.mu.Lock()
	d.disconnects++
	d.explicit = false
	d.demandUntil = 0
	d.onceCode = "" // a typed code was a "connect now" too: a later sign-in would send it stale
	d.wakeUp()
	if tun := d.tun; tun != nil {
		d.set(Disconnecting, messages.Disconnecting)
		grace := seconds(d.cfg.StopGrace)
		d.mu.Unlock()
		d.closeAll()
		tun.Stop(grace) // the loop may have dropped d.tun meanwhile
		return
	}
	if d.loopRunning {
		d.loopCancel()
		done := d.loopDone
		d.mu.Unlock()
		<-done
		d.mu.Lock()
	}
	// No tunnel yet (probing, waiting for the next code): a page still waiting for one would
	// start the loop again at the state change below.
	d.unlocked(d.closeAll)
	if !d.state.final() {
		d.set(Idle, messages.NotConnected)
	}
	d.mu.Unlock()
}

// keyringFailed: a keyring that did not save shows the keyring message in the user's
// language; the keyring's own words go to the log.
func (d *Daemon) keyringFailed(err error) error {
	var none *credentials.NoStoreError
	if errors.As(err, &none) {
		d.logf(slog.LevelWarn, "%s", none.Msg)
		return i18n.T(messages.KeyPrefix + messages.KeyringMissing.ID)
	}
	var locked *credentials.LockedError
	if errors.As(err, &locked) {
		d.logf(slog.LevelWarn, "%s", locked.Msg)
		return i18n.T(messages.KeyPrefix + messages.KeyringLocked.ID)
	}
	var ke *credentials.KeyringError
	if !errors.As(err, &ke) {
		return err
	}
	d.logf(slog.LevelWarn, "%s", ke.Msg)
	return i18n.T(messages.KeyPrefix + messages.KeyringLocked.ID)
}

// SetPassword stores a new password and connects with it.
func (d *Daemon) SetPassword(password string) error {
	if err := d.opts.PasswordSetter(password); err != nil {
		return d.keyringFailed(err)
	}
	d.logf(slog.LevelInfo, "Password stored in the keyring")
	d.secretsChanged()
	d.syncChanged(devsync.KeyPassword)
	return nil
}

// SetTOTP stores a new TOTP secret and connects with it.
func (d *Daemon) SetTOTP(token string) error {
	d.mu.Lock()
	mfa := d.cfg.MFA
	d.mu.Unlock()
	if !totp.Fits(mfa, token) {
		return httpapi.TextValueError(i18n.T("totp.digits"))
	}
	if err := d.opts.TOTPSetter(token); err != nil {
		return d.keyringFailed(err)
	}
	d.logf(slog.LevelInfo, "TOTP secret stored in the keyring")
	d.NoteCodeShown() // the page shows the new check code
	d.secretsChanged()
	d.syncChanged(devsync.KeyTOTP)
	return nil
}

// --- Connecting ----------------------------------------------------------------

// unlocked runs f without mu, like an await.
func (d *Daemon) unlocked(f func()) {
	d.mu.Unlock()
	defer d.mu.Lock()
	f()
}

func (d *Daemon) ciscoCheck(ctx context.Context) bool {
	// In a goroutine: "vpn state" takes 2 s on macOS, and a cancel must not wait for it.
	result := make(chan bool, 1)
	go func() { result <- d.opts.CiscoCheck() }()
	select {
	case r := <-result:
		return r
	case <-ctx.Done():
		return false
	}
}

func isASCII(b []byte) (int, bool) {
	for i, c := range b {
		if c >= 0x80 {
			return i, false
		}
	}
	return 0, true
}

// onceCodeLife: seconds a typed code is sent for. Its window is 30 s, gateways take one more.
const onceCodeLife = 60

// connectLoop is _connect_loop; mu is held on entry and exit, and released around every
// blocking call. After each of them a cancelled ctx ends the loop at once, like a
// CancelledError raised at the await.
func (d *Daemon) connectLoop(ctx context.Context) {
	for d.hasDemand() {
		cfg := d.cfg
		if e := d.opts.Elevated(); e != nil && !*e {
			// A typed code cannot sign in either: the one-code setup ends now, with Repair.
			d.onceCode = ""
			d.final(Error, messages.NotElevated)
			return
		}
		var unguarded bool
		d.unlocked(func() { unguarded = d.opts.Unguarded() })
		if ctx.Err() != nil {
			return
		}
		if unguarded {
			d.onceCode = ""
			d.final(Error, messages.GuardMissing)
			return
		}
		if cfg.MFA == "saml" {
			d.final(AuthFailed, messages.SAMLRequired)
			return
		}
		var cisco bool
		d.unlocked(func() { cisco = d.ciscoCheck(ctx) })
		if ctx.Err() != nil {
			return
		}
		if cisco {
			d.set(Blocked, messages.Blocked)
			d.sleep(ctx, cfg.RetryInterval)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		var online bool
		d.unlocked(func() { online = d.opts.Probe(ctx) })
		if ctx.Err() != nil {
			return
		}
		if !online && unis.GatewayRetired(cfg.Host, time.Unix(int64(d.wall()), 0)) {
			// Its university switched it off: no network will bring it back.
			d.final(Error, messages.GatewayRetired)
			return
		}
		if !online {
			d.offlineAt = d.mono()
			d.offlineRun++
			d.set(Offline, messages.Offline)
			d.sleep(ctx, cfg.RetryInterval)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		d.offlineRun = 0
		if wait := d.otpWaitAt(d.wall()); wait > 0 && d.onceCode == "" {
			d.set(Connecting, messages.WaitingForCode)
			d.sleep(ctx, wait)
			if ctx.Err() != nil {
				return
			}
			continue // checks Cisco, network and demand again, then fetches the secrets
		}
		generation, account := d.secretsGen, d.accountGen
		// An account being set up or just put back (completeSetup): secrets read meanwhile may be
		// the other account's, no verdict on them and no sign-in. completeSetup wakes the loop.
		changing := func() bool {
			if !d.switching && account == d.accountGen {
				return false
			}
			if d.switching {
				d.sleep(ctx, cfg.RetryInterval)
			}
			return true
		}
		var password []byte
		var err error
		d.unlocked(func() { password, err = d.opts.PasswordGetter(ctx) })
		if ctx.Err() != nil {
			return
		}
		if changing() {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		if err != nil {
			var missing *credentials.MissingError
			var locked *credentials.LockedError
			var none *credentials.NoStoreError
			switch {
			case errors.As(err, &none):
				d.logf(slog.LevelWarn, "%s", none.Msg)
				d.final(Keyring, messages.KeyringMissing)
			case errors.As(err, &missing):
				d.final(Keyring, messages.PasswordMissing)
			case errors.As(err, &locked):
				d.final(Keyring, messages.KeyringLocked)
			default:
				d.logf(slog.LevelError, "Password not readable: %s", err)
				d.final(Keyring, messages.PasswordUnreadable)
			}
			return
		}
		if d.onceCode != "" && (d.wall()-d.onceCodeWall > onceCodeLife || d.mono()-d.onceCodeAt > onceCodeLife) {
			// Typed long ago (offline meanwhile, Cisco in the way): expired, and the gateway
			// would count one more failure. The setup asks for a new one. Old by either clock:
			// the monotonic one stops while the computer sleeps, the wall clock can be set back.
			d.logf(slog.LevelInfo, "The typed one-time code is too old, not sending it")
			d.onceCode = ""
			d.explicit = false
			break
		}
		secret := ""
		if cfg.NeedsTOTP() && d.onceCode != "" {
			// A code the user typed from their app (enroll.go): it signs in once.
			secret, d.onceCode = tunnel.OncePrefix+d.onceCode, ""
		} else if cfg.NeedsTOTP() {
			var raw []byte
			d.unlocked(func() { raw, err = d.opts.TOTPGetter(ctx) })
			if ctx.Err() != nil {
				return
			}
			if changing() {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			if err != nil {
				var missing *credentials.MissingError
				var locked *credentials.LockedError
				var none *credentials.NoStoreError
				switch {
				case errors.As(err, &none):
					d.logf(slog.LevelWarn, "%s", none.Msg)
					d.final(Keyring, messages.KeyringMissing)
				case errors.As(err, &missing):
					d.final(Keyring, messages.TOTPMissing)
				case errors.As(err, &locked):
					d.final(Keyring, messages.KeyringLocked)
				default:
					d.logf(slog.LevelError, "TOTP secret not readable: %s", err)
					d.final(Keyring, messages.TOTPUnreadable)
				}
				return
			}
			if pos, ok := isASCII(raw); !ok {
				d.logf(slog.LevelError, "TOTP secret not readable: 'ascii' codec can't decode byte 0x%02x in position %d: "+
					"ordinal not in range(128)", raw[pos], pos)
				d.final(Keyring, messages.TOTPUnreadable)
				return
			}
			secret = httpapi.PyStrip(string(raw))
			if secret == "" {
				d.final(Keyring, messages.TOTPMissing)
				return
			}
			if !totp.Fits(cfg.MFA, secret) {
				// An 8-digit token, for example after mfa changed in config.toml: openconnect would
				// take it for a raw key and send wrong codes.
				d.logf(slog.LevelError, "TOTP secret unusable: openconnect makes 6-digit codes only")
				d.final(AuthFailed, messages.TOTPUnusable)
				return
			}
		}

		if d.switching || account != d.accountGen {
			// The account is changing: its user and password never go to the old gateway.
			if code, once := tunnel.IsOnce(secret); once {
				d.onceCode = code // not used yet
			}
			if d.switching {
				d.sleep(ctx, cfg.RetryInterval) // completeSetup wakes the loop
				if ctx.Err() != nil {
					return
				}
			}
			continue
		}
		codeRefused := 0
		if _, once := tunnel.IsOnce(secret); secret != "" && !once {
			codeRefused = d.codeRefusedBefore(secret)
		}
		if codeRefused >= 2 && (!d.explicit || d.autoAgain) {
			// Refused by the last two cores: only a click or another secret tries it again.
			d.logf(slog.LevelInfo, "The one-time code was refused before, waiting for a new secret")
			d.final(AuthFailed, messages.TOTPRejected)
			return
		}
		d.set(Connecting, messages.Connecting)
		tun, err := d.opts.TunnelFactory()
		if err == nil {
			d.tun, d.quietStop = tun, false
			d.unlocked(func() { err = tun.Start(password, secret) })
		}
		if err != nil {
			d.tun = nil
			var pe *tunnel.PasswordEncodingError
			var te *tunnel.TOTPSecretError
			switch {
			case errors.As(err, &pe):
				d.logf(slog.LevelError, "%s", err)
				d.final(Keyring, messages.PasswordUnsupported)
			case errors.As(err, &te):
				// Like openconnect's "Soft token string is invalid" with totp_field.
				d.logf(slog.LevelError, "TOTP secret unusable: %s", err)
				d.final(AuthFailed, messages.TOTPUnusable)
			default:
				d.logf(slog.LevelError, "Could not start openconnect: %s", pyErr(err))
				if errors.Is(err, fs.ErrNotExist) && d.reinstall {
					d.final(Error, messages.ReinstallNeeded) // Repair already found that out
				} else if errors.Is(err, fs.ErrNotExist) {
					d.final(Error, messages.ProgramMissing)
				} else {
					d.final(Error, messages.StartFailed)
				}
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		d.connectCount++
		// openconnect generates the code right after starting; record the window now, because
		// the output reader can lag behind the port check (macOS CI).
		step := int64(math.Floor(d.wall() / OTPStep))
		freshCode := !d.hasOTPStep || step != d.lastOTPStep
		d.markOTPStepLocked(step)

		wait := seconds(cfg.ReadyTimeout)
		if cfg.MFA == "duo_push" {
			// A Duo push stays open for 60 s and the gateway waits for it; then it says whether
			// the push was confirmed (DuoRejected). Giving up sooner sends a new push each try.
			wait = max(wait, 75*time.Second)
		}
		var ready bool
		d.unlocked(func() { ready = tun.WaitReady(wait) })
		if ctx.Err() != nil {
			return
		}
		if at := tun.OTPGeneratedAt(); !at.IsZero() {
			d.markOTPStepLocked(int64(math.Floor(float64(at.UnixNano()) / 1e9 / OTPStep)))
		}
		if ready && (tun.StoppedByUs() || d.state == Disconnecting) {
			// Disconnect (or a resume) came while the port opened: the tunnel is going away, a
			// stop while connecting, not a connection (whose demand would connect again).
			d.unlocked(func() {
				select {
				case <-tun.Exited():
				case <-ctx.Done():
				}
			})
			if ctx.Err() != nil {
				return
			}
			ready = false
		}
		if !ready && generation != d.secretsGen {
			// The secrets changed while connecting: this result says nothing about the new ones.
			if !tun.HasExited() {
				d.unlocked(func() { tun.Stop(seconds(cfg.StopGrace)) })
				if ctx.Err() != nil {
					return
				}
			}
			d.tun = nil
			if tun.StoppedByUs() && d.state == Disconnecting {
				d.afterStop(false)
			}
			continue
		}
		if !ready {
			if tun.StoppedByUs() {
				d.tun = nil
				d.afterStop(false)
				continue // a RequestConnect in the meantime takes effect via hasDemand()
			}
			var state State
			var message messages.Message
			if !tun.HasExited() {
				d.unlocked(func() { tun.Stop(seconds(cfg.StopGrace)) })
				if ctx.Err() != nil {
					return
				}
				state, message = Error, messages.TooSlow
			} else if v, ok := tun.Classification(); ok {
				state, message = State(v.State), messages.ByText(v.Message)
			} else if code, _ := tun.ReturnCode(); code == 1 {
				d.logf(slog.LevelError, "Login failed (openconnect exit code 1)")
				state, message = AuthFailed, messages.AuthRejected
			} else {
				d.logf(slog.LevelError, "openconnect exited with code %s", returnCode(tun))
				state, message = Error, messages.ConnectFailed
			}
			d.tun = nil
			if unis.GatewayRetired(cfg.Host, time.Unix(int64(d.wall()), 0)) {
				// Its university switched it off: what still answers there (a web page) is no
				// password or network problem.
				d.logf(slog.LevelInfo, "Not connected (%s); the gateway is retired", message.Text)
				d.final(Error, messages.GatewayRetired)
				return
			}
			if state == AuthFailed {
				// Synced devices share the secret, and LinOTP takes each code only once: another
				// device may have signed in with this window's code. Once more with the next one.
				// A form with password and code together cannot say which one: the code, when this
				// password signed in before.
				codeOnly := message == messages.TOTPRejected ||
					message == messages.AppendRejected && d.signedIn == [2]int{generation + 1, account + 1}
				// Not when the last core was refused too: one code per core then.
				_, once := tunnel.IsOnce(secret)
				if codeOnly && freshCode && !once && !d.totpRetried && codeRefused == 0 {
					d.totpRetried = true
					d.logf(slog.LevelInfo, "One-time code rejected, trying once more with the next one")
					continue
				}
				if message == messages.AppendRejected {
					// Also refused with a new code: the password is what changed, no more retries.
					d.signedIn = [2]int{}
					d.forgetSignIn()
				}
				if passwordRefused(message) {
					_ = os.WriteFile(filepath.Join(d.opts.TokenDir, credentials.RefusedName),
						[]byte(d.cfg.User+"\n"+d.cfg.Host+"\n"+message.Text), 0o600)
				}
				if message == messages.TOTPRejected && !once {
					d.noteCodeRefused(secret, min(codeRefused+1, 2))
				}
				d.final(state, message)
				return
			}
			d.set(Error, message)
			if _, once := tunnel.IsOnce(secret); once {
				// The typed code is used up and a retry would take the keyring's secret (none on
				// a first setup): the setup ends with "try again with a new code" (enroll.go).
				d.explicit = false // its "connect now" is over too
				break
			}
			if !d.backoff(ctx) {
				if ctx.Err() != nil {
					return
				}
				break
			}
			continue
		}

		// At ready the back-off restarts from the quick drops before this tunnel, not from the
		// failures to connect: a tunnel that the gateway ends right away (another device's
		// sign-in) keeps the back-off growing, a 503 before it does not.
		d.failures, d.totpRetried, d.signedIn = d.quickDrops, false, [2]int{generation + 1, account + 1}
		readyAt := d.mono()
		d.lockedAgain, d.triesOver = false, false
		_ = os.WriteFile(filepath.Join(d.opts.TokenDir, signedInName), []byte(d.cfg.User+"\n"+d.cfg.Host), 0o600)
		d.forgetRefusal()
		if _, once := tunnel.IsOnce(secret); !once {
			_ = os.Remove(filepath.Join(d.opts.TokenDir, codeRefusedName))
		}
		d.logf(slog.LevelInfo, "Tunnel ready after %.1f s", elapsed(tun.StartedAt(), tun.ReadyAt()))
		d.set(Connected, messages.Connected)
		d.countSetupLocked()
		// What went directly while the VPN was away goes through it now.
		d.closeDirect()
		// The "connect now" request is fulfilled. From here on only real use counts, the idle
		// timer handles the rest.
		d.explicit = false
		d.noteActivityLocked()
		d.unlocked(func() {
			select {
			case <-tun.Exited():
			case <-ctx.Done():
			}
		})
		if ctx.Err() != nil {
			return
		}
		d.tun = nil
		resuming := d.resuming == tun
		d.resuming = nil
		if d.mono()-readyAt >= stableAfter {
			d.failures, d.quickDrops = 0, 0
		} else {
			d.quickDrops++
		}
		d.unlocked(d.closeAll)
		if ctx.Err() != nil {
			return
		}
		if tun.StoppedByUs() {
			d.failures, d.quickDrops = 0, 0
			d.afterStop(true)
			continue // a RequestConnect in the meantime takes effect via hasDemand()
		}
		if resuming {
			// Its session did not survive the sleep (the cookie expired): as the teardown at the
			// wake was before, a new sign-in only for use.
			d.logf(slog.LevelInfo, "Tunnel ended while reconnecting after the wake (exit code %s)", returnCode(tun))
			d.failures, d.quickDrops = 0, 0
			d.quietStop = true
			d.afterStop(true)
			continue
		}
		v, classified := tun.Classification()
		if !classified {
			d.logf(slog.LevelWarn, "Tunnel dropped (exit code %s)", returnCode(tun))
		}
		message := messages.ConnectionLost
		if classified && v.Message != messages.ConnectFailed.Text {
			// Not "could not connect" for a tunnel that was up (Session terminated by server).
			message = messages.ByText(v.Message)
		}
		d.lastError = &lastError{message.Text, d.wall()}
		if !d.hasDemand() {
			d.set(Idle, message)
			return
		}
		d.set(Error, message)
		if !d.backoff(ctx) {
			if ctx.Err() != nil {
				return
			}
			break
		}
	}
	// `blocked` stays until the ticker sees Cisco disconnected, so the popup keeps explaining
	// why nothing works.
	switch d.state {
	case Offline, Error, Connecting, Disconnecting:
		d.set(Idle, messages.NotConnected)
	}
}

// reconnecter is a tunnel that can reconnect with its session's cookie, without a new sign-in.
// Reconnect returns nil where it cannot (Windows has no SIGUSR2); the channel is closed once
// the tunnel is back.
type reconnecter interface {
	Reconnect() <-chan struct{}
}

// resumeWait: how long a tunnel asked to reconnect after a wake has to report back before it
// is torn down.
var resumeWait = 20 * time.Second

// resumeSession keeps a connected tunnel over a wake: openconnect reconnects with its session's
// cookie, as on the phones, so the next page needs no new sign-in (a Duo push). Not after a
// sleep longer than the idle limit without use (the phones count the sleep towards it too), and
// not for one still connecting (TD-1). It reports whether it did; the caller tears the tunnel
// down otherwise.
func (d *Daemon) resumeSession(tun Tunnel, wall float64, grace time.Duration) bool {
	r, ok := tun.(reconnecter)
	if !ok || d.state != Connected {
		return false
	}
	if d.forwarder.Active() == 0 && wall-d.activityWall > d.cfg.IdleMinutes*60 {
		return false
	}
	back := r.Reconnect()
	if back == nil {
		return false
	}
	d.logf(slog.LevelInfo, "Resume detected, reconnecting the tunnel with its session")
	d.resuming = tun
	d.resumeGen++
	go d.awaitResume(tun, r, back, d.resumeGen, grace)
	return true
}

// awaitResume tears the tunnel down when it is not back within resumeWait. While it waits it
// checks the gateway every second and asks the tunnel again once the network is back. One that
// exits is the connect loop's; a later wake (gen) takes over.
func (d *Daemon) awaitResume(tun Tunnel, r reconnecter, back <-chan struct{}, gen int, grace time.Duration) {
	deadline := time.NewTimer(resumeWait)
	defer deadline.Stop()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	current := func() bool { return d.resuming == tun && d.resumeGen == gen } // mu held
	// Not back at the first look: a network back before it still gets a second ask.
	online := false
wait:
	for {
		select {
		case <-back:
			d.mu.Lock()
			defer d.mu.Unlock()
			if current() {
				d.resuming = nil
				d.logf(slog.LevelInfo, "Tunnel back after the wake, without a new sign-in")
			}
			return
		case <-tun.Exited():
			return
		case <-d.stop:
			return
		case <-poll.C:
			// openconnect waits 10 s, then 20 s between tries: once the network is back
			// (Wi-Fi a few seconds after the wake) ask it again now.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			ok := d.opts.Probe(ctx)
			cancel()
			d.mu.Lock()
			still := current()
			d.mu.Unlock()
			if !still {
				return
			}
			if ok && !online {
				if again := r.Reconnect(); again != nil {
					d.logf(slog.LevelInfo, "Network back, asking the tunnel to reconnect now")
					back = again
				}
			}
			online = ok
		case <-deadline.C:
			break wait
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !current() || d.tun != tun || d.state != Connected {
		return
	}
	d.resuming = nil
	d.logf(slog.LevelWarn, "Tunnel not back %.0f s after the wake, tearing it down", resumeWait.Seconds())
	d.quietStop = true
	d.set(Disconnecting, messages.Disconnecting)
	d.unlocked(func() {
		d.closeAll()
		tun.Stop(grace)
	})
}

// stableAfter: seconds a tunnel has to stay up before its end counts as a fresh start for the
// back-off.
const stableAfter = 60

func elapsed(start, ready time.Time) float64 {
	if start.IsZero() || ready.IsZero() {
		return 0
	}
	return ready.Sub(start).Seconds()
}

func returnCode(tun Tunnel) string {
	if code, ok := tun.ReturnCode(); ok {
		return strconv.Itoa(code)
	}
	return "None"
}

// afterStop: connected says whether the tunnel got ready. One that never did was no connection.
func (d *Daemon) afterStop(connected bool) {
	quiet := d.quietStop
	d.quietStop = false
	if d.pausedByCisco {
		d.pausedByCisco = false
		d.set(Blocked, messages.Blocked)
	} else if connected && !quiet {
		d.set(Idle, messages.Disconnected)
	} else {
		d.set(Idle, messages.NotConnected)
	}
}

// otpWaitAt: seconds until the next one-time code window, 0 if the current code is still unused.
func (d *Daemon) otpWaitAt(now float64) float64 {
	if d.otpWait != nil {
		return d.otpWait(now)
	}
	return d.realOTPWait(now)
}

func (d *Daemon) realOTPWait(now float64) float64 {
	if !d.cfg.NeedsTOTP() {
		return 0
	}
	if !d.hasOTPStep || int64(math.Floor(now/OTPStep)) != d.lastOTPStep {
		return 0
	}
	return OTPStep - math.Mod(now, OTPStep) + 0.5
}

func (d *Daemon) backoff(ctx context.Context) bool {
	delays := d.cfg.Backoff
	delay := delays[min(d.failures, len(delays)-1)] * (0.8 + 0.4*rand.Float64())
	if d.failures >= len(delays) {
		// One click has had its tries: only use goes on signing in.
		if d.explicit {
			d.triesOver = true
		}
		d.explicit = false
		if !d.hasDemand() {
			// Nothing else wants it: no wait in "tries again" for a try that does not come.
			d.failures++
			return false
		}
	}
	d.failures++
	d.logf(slog.LevelInfo, "Retrying in %.1f s", delay)
	d.sleep(ctx, delay)
	return ctx.Err() == nil && d.hasDemand()
}

// --- Idle and resume -------------------------------------------------------------

// coverEvery: how many retry intervals (30 s) apart the ticker looks for new network services.
const coverEvery = 10

func (d *Daemon) ticker() {
	// A clock that stops during sleep: the difference to the wall clock reveals a resume. On a
	// phone none does (monoClock).
	awake := d.mono
	if platform.IsWindows {
		awake = winsys.AwakeSeconds
	}
	lastAwake, lastWall := awake(), d.wall()
	lastCisco := d.mono()
	lastBind, lastCover, lastMarker := lastCisco, lastCisco, lastCisco
	d.mu.Lock()
	tick := seconds(d.cfg.Tick)
	d.mu.Unlock()
	timer := time.NewTimer(tick)
	defer timer.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-timer.C:
		}
		timer.Reset(tick)
		mono, wall, nowAwake := d.mono(), d.wall(), awake()
		jump := (wall - lastWall) - (nowAwake - lastAwake)
		lastAwake, lastWall = nowAwake, wall
		d.mu.Lock()
		cfg := d.cfg
		if (d.forwarder.Addr() == nil || d.httpWaiting != nil) && mono-lastBind >= cfg.RetryInterval {
			lastBind = mono
			if d.forwarder.Addr() == nil {
				d.unlocked(d.bindForwarder)
			}
			if d.httpWaiting != nil {
				d.unlocked(d.bindHTTP)
			}
		}
		// While the status port is ours, no other account's program holds it: a rule setup left
		// off (it took this core, not yet taking connections, for one) goes back on.
		if d.http != nil && mono-lastMarker >= cfg.RetryInterval {
			lastMarker = mono
			port := d.http.Port
			d.unlocked(func() { d.reinstateRule(port) })
		}
		grace := seconds(cfg.StopGrace)
		if mono-lastCisco >= cfg.RetryInterval && (d.state == Connected || d.state == Blocked) {
			lastCisco = mono
			var cisco bool
			d.unlocked(func() { cisco = d.opts.CiscoCheck() })
			tun := d.tun
			if cisco && d.state == Connected && tun != nil {
				d.logf(slog.LevelInfo, "Cisco Secure Client connected, tearing down the tunnel")
				d.pausedByCisco = true
				d.set(Blocked, messages.Blocked)
				d.unlocked(func() {
					d.closeAll()
					tun.Stop(grace)
				})
			} else if !cisco && d.state == Blocked && !d.loopRunning {
				d.set(Idle, messages.NotConnected)
			}
		}
		// A dock or an iPhone plugged in brings a new network service on macOS, without our rule.
		hinted := d.coverSoon != 0 && mono >= d.coverSoon && mono-lastCover >= cfg.RetryInterval
		if (mono-lastCover >= coverEvery*cfg.RetryInterval || hinted) && d.httpWaiting == nil {
			lastCover, d.coverSoon = mono, 0
			d.unlocked(func() { d.opts.ProxyCover(cfg.HTTPPort) })
		}
		if jump > 30 {
			d.logf(slog.LevelInfo, "Resume detected (clock jumped by %.0f s)", jump)
			d.offlineRun = 0
			// On macOS and Linux the demand window does not count the sleep: use from before it
			// would sign in again with nobody asking. Use since the wake still counts.
			if d.activityWall <= wall-jump {
				d.demandUntil = 0
			}
			// A Connect from before the sleep that never got through (a Duo push not approved,
			// no network) is over too, and a code typed then is stale.
			if d.explicitWall <= wall-jump {
				d.explicit = false
				d.onceCode = ""
			}
			if tun := d.tun; tun != nil && !d.resumeSession(tun, wall, grace) {
				// Stop cleanly: the state machine then goes through disconnecting -> idle and
				// reconnects if there is demand.
				d.logf(slog.LevelInfo, "Resume detected, reconnecting the tunnel")
				d.quietStop = true
				d.set(Disconnecting, messages.Disconnecting)
				d.unlocked(func() {
					d.closeAll()
					tun.Stop(grace)
				})
			} else if tun == nil && (d.state == Offline || d.state == Error) {
				// Look for the network, or try again, now: not at the end of the loop's sleep or
				// back-off, which the sleep did not shorten (the failures were on the old network).
				d.failures = 0
				d.wakeUp()
			}
		}
		if d.state == Connected && d.tun != nil && mono-d.lastActivity > cfg.IdleMinutes*60 {
			d.logf(slog.LevelInfo, "Idle for %.0f s, tearing down the tunnel", mono-d.lastActivity)
			d.explicit = false
			d.demandUntil = 0
			tun := d.tun
			d.set(Disconnecting, messages.Disconnecting)
			d.unlocked(func() {
				d.closeAll()
				tun.Stop(grace)
			})
		}
		d.mu.Unlock()
	}
}
