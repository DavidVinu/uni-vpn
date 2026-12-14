package tunnel

import (
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/messages"
)

// Recorded 2026-12-14 from univpn.uni-kassel.de with the core's own flags (--no-external-auth,
// --non-inter, openconnect 9.12): a gateway that signs in only through a web page answers the
// init request with error 108 and its legacy page with "Please upgrade your AnyConnect Client".
// The password was never asked for, so "Check the password" is wrong.
func TestUpgradeYourClientIsNotAPasswordProblem(t *testing.T) {
	c := NewClassifier("none")
	var v Verdict
	for _, l := range []string{
		"POST https://univpn.uni-kassel.de/",
		`XML response has no "auth" node`,
		"GET https://univpn.uni-kassel.de/",
		"GET https://univpn.uni-kassel.de/+CSCOU+/anyconnect_unsupported_version.html",
		"Please upgrade your AnyConnect Client",
		"Failed to complete authentication",
	} {
		if got, ok := c.Feed(l); ok {
			v = got
		}
	}
	if v.Message != SAMLRequired {
		t.Fatalf("verdict %s %q, want SAMLRequired", v.State, v.Message)
	}
}

// SW-3: a gateway that refuses a second session (ocserv max-same-clients, a session limit) lets
// the password through and then refuses the tunnel. Not a password problem: an error that is
// tried again, also when "Cookie was rejected" comes without the CONNECT line before it.
func TestCookieRejectedIsNotAPasswordProblem(t *testing.T) {
	for _, lines := range [][]string{
		{"Got inappropriate HTTP CONNECT response: HTTP/1.1 401 Cookie is not acceptable", "Cookie was rejected by server; exiting."},
		{"Cookie was rejected by server; exiting."},
	} {
		c := NewClassifier("duo_push")
		var v Verdict
		var ok bool
		for _, l := range lines {
			v, ok = c.Feed(l)
		}
		if !ok || v.State != StateError || v.Message != messages.ConnectFailed.Text {
			t.Fatalf("%q: verdict %v %s %q", lines, ok, v.State, v.Message)
		}
	}
}
