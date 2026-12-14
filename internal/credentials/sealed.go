package credentials

import (
	"errors"
	"syscall"
)

// errEmpty: a sealed key file without content (a power cut before the write).
var errEmpty = errors.New("empty")

// unopenable tells DPAPI's answers for a sealed key that can never be opened (damaged, or this
// account can no longer unseal it after a password reset by an administrator) from those that
// may pass (no memory, the system's security service busy): only for the first is the key
// replaced and are the secrets dropped.
func unopenable(err error) bool {
	if errors.Is(err, errEmpty) {
		return true
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch uint32(errno) {
	case 13, // ERROR_INVALID_DATA
		87,         // ERROR_INVALID_PARAMETER
		0x80090005, // NTE_BAD_DATA
		0x8009000B: // NTE_BAD_KEY_STATE
		return true
	}
	return false
}
