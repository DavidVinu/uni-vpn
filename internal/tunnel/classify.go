package tunnel

import (
	"strings"

	"github.com/DavidVinu/uni-vpn/internal/messages"
)

// Measured on 2026-09-08 against Heidelberg's ASA: it rejects a wrong password with "Login failed."
// before it asks for the OTP. With a wrong one-time code the OTP prompt comes first
// ("Generating OATH TOTP token code"), then "Login failed.". In both cases it shows the form
// again, stdin is closed, "User input required", then "Failed to complete authentication".
// So the order decides which factor was wrong; without a separate OTP step the profile's
// second factor decides how to word it. A code generated before the login form was sent
// (ugr, ethz: the code field is in the password's form) can be either.
// The texts come from package messages, like uni_vpn/tunnel.py takes them from messages.py.
var (
	PasswordRejected = messages.PasswordRejected.Text
	TOTPRejected     = messages.TOTPRejected.Text
	AppendRejected   = messages.AppendRejected.Text
	DuoRejected      = messages.DuoRejected.Text
	// Without a preceding "Login failed." the server asked for something uni-vpn cannot fill in.
	AuthRejected     = messages.AuthRejected.Text
	SAMLRequired     = messages.SAMLRequired.Text
	HostScanRequired = messages.HostScanRequired.Text
	TOTPUnusable     = messages.TOTPUnusable.Text
)

const (
	OTPGenerated = "Generating OATH TOTP token code"
	OTPForm      = "second factor (otp)" // Heidelberg's OTP form, lower case
	LoginFailed  = "Login failed"
	TokenPrefix  = "totp-"
	// MaxLine cuts longer output lines (the Python core's asyncio readline limit).
	MaxLine = 64 * 1024
)

// States a verdict can carry; the daemon uses them as its state names.
const (
	StateAuthFailed = "auth_failed"
	StateError      = "error"
)

// LoginRejected words "Login failed." by the profile's second factor.
var LoginRejected = map[string]string{"totp_append": AppendRejected, "duo_push": DuoRejected}

// Verdict is a classification of the openconnect output.
type Verdict struct {
	State   string
	Message string
}

// Marker maps a substring of the openconnect output to a verdict.
type Marker struct {
	Needle  string
	State   string
	Message string
}

// Markers are checked in order; the first match wins.
var Markers = []Marker{
	{"Server is rejecting the soft token", StateAuthFailed, TOTPRejected},
	{"Soft token string is invalid", StateAuthFailed, TOTPUnusable},
	{"User input required in non-interactive mode", StateAuthFailed, AuthRejected},
	{"Server asked us to run CSD", StateAuthFailed, HostScanRequired},
	{"Cisco Secure Desktop", StateAuthFailed, HostScanRequired},
	{"SAML", StateAuthFailed, SAMLRequired},
	{"external browser", StateAuthFailed, SAMLRequired},
	// Cisco's web sign-in form (both browser modes) and openconnect without a browser for it;
	// "Failed to complete authentication" follows.
	{"Please complete the authentication process", StateAuthFailed, SAMLRequired},
	{"No SSO handler", StateAuthFailed, SAMLRequired},
	// ASA's legacy page for a client that did not offer the web sign-in its group needs (error
	// 108 before it; univpn.uni-kassel.de, 2026-12-14). The password was never asked for.
	{"Please upgrade your AnyConnect Client", StateAuthFailed, SAMLRequired},
	// Gateway or network trouble: openconnect prints these before its closing
	// "Failed to complete authentication"; the password was never checked.
	{"result from server", StateError, messages.ConnectFailed.Text}, // "Unexpected 503 result from server"
	{"Failed to open HTTPS connection", StateError, messages.ConnectFailed.Text},
	{"Failed to connect to host", StateError, messages.ConnectFailed.Text},
	{"Got inappropriate HTTP CONNECT response", StateError, messages.ConnectFailed.Text},
	// The tunnel refused after a good sign-in (a session limit; ocserv max-same-clients), or a
	// session's cookie that expired: no password problem.
	{"Cookie was rejected by server", StateError, messages.ConnectFailed.Text},
	{"Creating SSL connection failed", StateError, messages.ConnectFailed.Text},
	{"Failed to complete authentication", StateAuthFailed, AuthRejected},
	// After the login (openconnect exits 1): the gateway ended the session (main.c), the
	// adapter or ocproxy could not be set up (mainloop.c), ocproxy ended (tun.c).
	{"Session terminated by server", StateError, messages.ConnectFailed.Text},
	{"Set up tun device failed", StateError, messages.ConnectFailed.Text},
	{"Set up tun script failed", StateError, messages.ConnectFailed.Text},
	{"Client connection terminated", StateError, messages.ConnectFailed.Text},
	// Only the server's own certificate: "Server requested SSL client certificate; none was
	// configured" is a normal step on gateways that also accept device certificates.
	{"Server certificate verify failed", StateError, messages.ServerUntrusted.Text},
	{"failed verification", StateError, messages.ServerUntrusted.Text},
}

// ClassifyLine returns the verdict of the first marker found in line.
func ClassifyLine(line string) (Verdict, bool) {
	lowered := strings.ToLower(line)
	for _, m := range Markers {
		if strings.Contains(lowered, strings.ToLower(m.Needle)) {
			return Verdict{m.State, m.Message}, true
		}
	}
	return Verdict{}, false
}

// Classifier classifies the openconnect output line by line; the first verdict sticks.
type Classifier struct {
	MFA          string
	OTPGenerated bool
	verdict      Verdict
	has          bool
	// The login form came ("XML POST enabled" follows each init request) and how many forms
	// were sent since: a code generated before any was sent is in the password's form.
	formShown  bool
	formsSent  int
	codeInForm bool
	// The connection broke while openconnect waited for the answer to its last request (http.c
	// "Error reading HTTP response"). A request line after it means openconnect retried.
	requestFailed bool
}

func NewClassifier(mfa string) *Classifier {
	if mfa == "" {
		mfa = "totp_field"
	}
	return &Classifier{MFA: mfa}
}

// Verdict returns the sticky verdict, if any.
func (c *Classifier) Verdict() (Verdict, bool) { return c.verdict, c.has }

func (c *Classifier) Feed(line string) (Verdict, bool) {
	if c.has {
		return c.verdict, true
	}
	lowered := strings.ToLower(line)
	if strings.Contains(lowered, "xml post enabled") {
		c.formShown, c.formsSent = true, 0
	} else if strings.HasPrefix(line, "POST ") && c.formShown {
		c.formsSent++
	}
	if strings.HasPrefix(line, "POST ") || strings.HasPrefix(line, "GET ") {
		c.requestFailed = false
	} else if strings.Contains(lowered, "error reading http response") {
		c.requestFailed = true
	}
	// The OTP form: the password was accepted. With a typed code (OncePrefix) openconnect
	// generates nothing, so the form's own text counts too.
	if strings.Contains(lowered, strings.ToLower(OTPGenerated)) || strings.Contains(lowered, OTPForm) {
		if !c.OTPGenerated {
			c.codeInForm = c.formShown && c.formsSent == 0
		}
		c.OTPGenerated = true
		return Verdict{}, false
	}
	if strings.Contains(lowered, strings.ToLower(LoginFailed)) {
		message := PasswordRejected
		if c.OTPGenerated && c.codeInForm {
			message = AppendRejected // one form with both: either can be wrong
		} else if c.OTPGenerated {
			message = TOTPRejected
		} else if m, ok := LoginRejected[c.MFA]; ok {
			message = m
		}
		c.verdict, c.has = Verdict{StateAuthFailed, message}, true
	} else if c.requestFailed && strings.Contains(lowered, "failed to complete authentication") {
		// The gateway never answered: network trouble, the password was never checked.
		c.verdict, c.has = Verdict{StateError, messages.ConnectFailed.Text}, true
	} else {
		c.verdict, c.has = ClassifyLine(line)
	}
	return c.verdict, c.has
}
