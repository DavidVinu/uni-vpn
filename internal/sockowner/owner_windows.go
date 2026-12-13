//go:build windows

package sockowner

import (
	"errors"
	"net"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procGetExtendedTcpTable   = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	procWTSEnumerateProcesses = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSEnumerateProcessesW")
)

const (
	tcpTableOwnerPIDListener    = 3 // TCP_TABLE_OWNER_PID_LISTENER
	tcpTableOwnerPIDConnections = 4 // TCP_TABLE_OWNER_PID_CONNECTIONS
)

// self is this process; the table names processes.
var self = uint32(os.Getpid())

// selfSID is this account, which a program in session 0 is compared with; "" when unknown.
var selfSID = sync.OnceValue(func() string {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	return u.User.Sid.String()
})

// OtherAccount reports whether the client's end of c, a connection accepted on 127.0.0.1,
// belongs to another account. An error means the system could not tell.
//
// uni-vpn runs as the user, who may not open another account's processes. Their sign-in
// session tells the account instead, and anyone may read it: each signed-in account has its
// own, and the scheduled task runs uni-vpn in the user's (InteractiveToken).
func OtherAccount(c net.Conn) (bool, error) {
	other, _, err := owner(c)
	return other, err
}

// owner: OtherAccount, and whether the system named the end's account (see OtherAccountListens).
func owner(c net.Conn) (other, known bool, err error) {
	r, err := clientEnd(c)
	if err != nil {
		if broken(c) {
			return true, false, nil
		}
		return false, false, err
	}
	if !r.known {
		return otherOwner(r, self), false, nil
	}
	sessions, err := sessions()
	if err != nil {
		return false, false, err
	}
	other, err = otherSession(sessions, self, r.owner, sidOf, selfSID())
	return other, true, err
}

// clientEnd finds the client's end of c in the TCP tables; a dual-stack client (an IPv6
// socket to ::ffff:127.0.0.1) may be in the IPv6 one.
func clientEnd(c net.Conn) (row, error) {
	client, server, err := ends(c)
	if err != nil {
		return row{}, err
	}
	rows, err := tables(tcpTableOwnerPIDConnections)
	if err != nil {
		return row{}, err
	}
	return find(rows, client, server, self)
}

// listenerOther: whether the program that takes connections to 127.0.0.1:port runs in
// another account's sign-in session, from the table of listeners; found is false when the
// table shows none.
func listenerOther(port int) (other, found bool, err error) {
	rows, err := tables(tcpTableOwnerPIDListener)
	if err != nil {
		return false, false, err
	}
	r, found := listenerOn(rows, port)
	if !found {
		return false, false, nil
	}
	sessions, err := sessions()
	if err != nil {
		return false, true, err
	}
	other, err = otherSession(sessions, self, r.owner, sidOf, selfSID())
	return other, true, err
}

// tables: the IPv4 table, and the IPv6 one where there is one.
func tables(class uintptr) ([]row, error) {
	rows, err := tcpTable(windows.AF_INET, class, parseTCPTable)
	if err != nil {
		return nil, err
	}
	if more, err := tcpTable(windows.AF_INET6, class, parseTCP6Table); err == nil {
		rows = append(rows, more...)
	}
	return rows, nil
}

func tcpTable(family uint32, class uintptr, parse func([]byte) ([]row, error)) ([]row, error) {
	if err := procGetExtendedTcpTable.Find(); err != nil {
		return nil, err
	}
	size := uint32(16 << 10)
	for range 5 {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0,
			uintptr(family), class, 0)
		if syscall.Errno(r) == windows.ERROR_INSUFFICIENT_BUFFER {
			size += 4 << 10 // connections may open meanwhile
			continue
		}
		if r != 0 {
			return nil, syscall.Errno(r)
		}
		return parse(buf)
	}
	return nil, errors.New("TCP table keeps growing")
}

// sessions maps process ids to their sign-in session.
func sessions() (map[uint32]uint32, error) {
	size := uint32(512 << 10)
	for range 5 {
		buf := make([]byte, size)
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), size, &size)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size += 64 << 10 // processes may start meanwhile
			continue
		}
		if err != nil {
			return nil, err
		}
		found := map[uint32]uint32{}
		for off := uintptr(0); off+unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{}) <= uintptr(len(buf)); {
			p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buf[off]))
			found[uint32(p.UniqueProcessID)] = p.SessionID
			if p.NextEntryOffset == 0 {
				break
			}
			off += uintptr(p.NextEntryOffset)
		}
		return found, nil
	}
	return nil, errors.New("process list keeps growing")
}

// sidOf names the account of process pid: from its token where this account may open it, else
// from the list of processes of Remote Desktop Services, which names other accounts' too.
func sidOf(pid uint32) (string, error) {
	if sid, err := tokenSID(pid); err == nil {
		return sid, nil
	}
	return wtsSID(pid)
}

func tokenSID(pid uint32) (string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer token.Close()
	u, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// wtsProcessInfo is WTS_PROCESS_INFOW.
type wtsProcessInfo struct {
	SessionID   uint32
	ProcessID   uint32
	ProcessName *uint16
	UserSid     *windows.SID
}

func wtsSID(pid uint32) (string, error) {
	if err := procWTSEnumerateProcesses.Find(); err != nil {
		return "", err
	}
	var list *wtsProcessInfo
	var count uint32
	r, _, err := procWTSEnumerateProcesses.Call(0, 0, 1, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	if r == 0 {
		return "", err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	for _, p := range unsafe.Slice(list, count) {
		if p.ProcessID != pid {
			continue
		}
		if p.UserSid == nil {
			return "", errors.New("the system does not name the program's account")
		}
		return p.UserSid.String(), nil
	}
	return "", errors.New("the client's program has ended")
}
