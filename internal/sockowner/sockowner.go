// Package sockowner tells whether a connection to the local API comes from another account
// of this computer. With fast user switching both accounts' apps and browsers reach the
// same port, held by whichever uni-vpn started first. Like Tailscale's local API on Windows,
// the system's table of TCP connections names the owner of the client's end.
//
// Every lookup fails open: when the system cannot tell, the request goes through. A Windows
// program in session 0 whose account is not named or is a service is the exception
// (ErrServiceClient): only the SOCKS port lets it through.
package sockowner

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// errNoSession: on Windows, uni-vpn itself runs outside a sign-in session (session 0, like a
// service), so there is no session to compare with.
var errNoSession = errors.New("no sign-in session to compare")

// ErrServiceClient: on Windows, the client is a service outside any sign-in session (session 0),
// say an antivirus that passes web traffic through itself, or one whose account the system does
// not name. The SOCKS port lets it through; the API serves it only the PAC file, and a listener
// there is not this account's.
var ErrServiceClient = errors.New("the client is a service, outside any sign-in session")

// personSID: an account of a person, local or domain (S-1-5-21-) or Entra ID (S-1-12-1-). Others
// in session 0 are services: LocalSystem, NT SERVICE\x (S-1-5-80-), IIS app pools (S-1-5-82-).
func personSID(sid string) bool {
	return strings.HasPrefix(sid, "S-1-5-21-") || strings.HasPrefix(sid, "S-1-12-1-")
}

// row is one end of a TCP connection in the system's table.
type row struct {
	local, remote netip.AddrPort
	owner         uint32 // the account (uid); the process id on Windows
	known         bool   // false: no owner any more, its program closed this end
}

// ends are the client's and the server's address of c.
func ends(c net.Conn) (client, server netip.AddrPort, err error) {
	remote, ok := c.RemoteAddr().(*net.TCPAddr)
	local, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok || !ok2 {
		return client, server, errors.New("not a TCP connection")
	}
	return unmap(remote.AddrPort()), unmap(local.AddrPort()), nil
}

// unmap turns ::ffff:127.0.0.1 (a dual-stack socket) into 127.0.0.1.
func unmap(a netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) }

// find returns the client's end of the connection between client and server. Our own end
// must be in rows too, owned by self: otherwise the table is not what this code expects.
func find(rows []row, client, server netip.AddrPort, self uint32) (row, error) {
	var ours, theirs *row
	for i := range rows {
		r := &rows[i]
		switch {
		case r.local == server && r.remote == client && r.known:
			ours = r
		case r.local == client && r.remote == server && (theirs == nil || !theirs.known):
			theirs = r
		}
	}
	if ours == nil || ours.owner != self {
		return row{}, errors.New("this connection is not ours in the system's table")
	}
	if theirs == nil {
		return row{}, errors.New("the client's end is not in the system's table")
	}
	return *theirs, nil
}

// otherOwner: an end without owner counts as another account's. Nobody can read the answer,
// and another account must not get a request through by closing before the lookup.
func otherOwner(r row, self uint32) bool { return !r.known || r.owner != self }

// otherSession compares the sign-in sessions (by process id) of the client, owner, and of
// uni-vpn, self: Windows names processes in its table, not accounts. In session 0 the
// account decides (sessionZero): sidOf names a process's account, selfSID is this one.
func otherSession(sessions map[uint32]uint32, self, owner uint32, sidOf func(pid uint32) (string, error), selfSID string) (bool, error) {
	ours, ok := sessions[self]
	if !ok || ours == 0 {
		return false, errNoSession
	}
	theirs, ok := sessions[owner]
	if !ok {
		return false, errors.New("the client's program has ended")
	}
	if theirs == 0 {
		return sessionZero(sidOf, owner, selfSID)
	}
	return theirs != ours, nil
}

// sessionZero: a program outside any sign-in session. Another account can run one there too (a
// scheduled task that runs whether its user is signed in or not, an OpenSSH session), so its
// account decides: this account's counts as ours, a person's as another account's. A service,
// or a program whose account the system does not name, gives ErrServiceClient.
func sessionZero(sidOf func(pid uint32) (string, error), pid uint32, selfSID string) (bool, error) {
	sid, err := sidOf(pid)
	switch {
	case err != nil || sid == "":
		return false, ErrServiceClient
	case sid == selfSID:
		return false, nil
	case !personSID(sid):
		return false, ErrServiceClient
	}
	return true, nil
}

// listenerOn picks the program that takes connections to 127.0.0.1:port from rows: one that
// listens on that address, else on every address (an IPv6 socket on :: takes IPv4 ones too).
// A listener has no remote end.
func listenerOn(rows []row, port int) (row, bool) {
	var any *row
	for i := range rows {
		r := &rows[i]
		if !r.known || int(r.local.Port()) != port || r.remote.Port() != 0 || !r.remote.Addr().IsUnspecified() {
			continue
		}
		switch a := r.local.Addr(); {
		case a == netip.AddrFrom4([4]byte{127, 0, 0, 1}):
			return *r, true
		case a.IsUnspecified() && any == nil:
			any = r
		}
	}
	if any == nil {
		return row{}, false
	}
	return *any, true
}

// OtherAccountListens reports whether a program of another account of this computer takes
// connections on 127.0.0.1:port: then the port is not this account's uni-vpn, and what
// answers there is not to be trusted. The system's table names the listener's account, also
// while its queue is full and nothing can connect. Where the table does not show it, a
// connection asks who took it (accepting).
func OtherAccountListens(port int) bool {
	other, found, err := listenerOther(port)
	switch {
	case errors.Is(err, ErrServiceClient):
		return true
	case err == nil && found:
		return other
	}
	return accepting(port, owner)
}

// accepting connects to 127.0.0.1:port and asks who owns the other end. False when nothing
// accepts or the system cannot tell. The accepting end names its account once its program
// has taken the connection; until then Linux names no owner. A core setup has just started
// takes it within milliseconds, so it is asked for up to 2 s; an end that stays without owner
// counts as another account's, as in OtherAccount (a program that does not take connections
// cannot be told from one). A service (ErrServiceClient) is not this account's uni-vpn either.
func accepting(port int, owner func(net.Conn) (other, known bool, err error)) bool {
	c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 250*time.Millisecond)
	if err != nil {
		return false
	}
	defer c.Close()
	unnamed := false
	for range 200 {
		other, known, err := owner(c)
		if errors.Is(err, ErrServiceClient) {
			return true
		}
		if err == nil && known {
			return other
		}
		unnamed = unnamed || err == nil && other
		time.Sleep(10 * time.Millisecond)
	}
	return unnamed
}
