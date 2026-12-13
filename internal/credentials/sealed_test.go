package credentials

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

// SC-6: only a key that can never be opened drops the secrets; a passing error keeps them.
func TestUnopenable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{errEmpty, true},
		{syscall.Errno(13), true},
		{syscall.Errno(87), true},
		{syscall.Errno(0x80090005), true},
		{syscall.Errno(0x8009000B), true},
		{fmt.Errorf("unseal: %w", syscall.Errno(0x8009000B)), true},
		{syscall.Errno(8), false},    // ERROR_NOT_ENOUGH_MEMORY
		{syscall.Errno(1722), false}, // RPC_S_SERVER_UNAVAILABLE
		{syscall.Errno(5), false},    // ERROR_ACCESS_DENIED
		{errors.New("other"), false},
	} {
		if got := unopenable(c.err); got != c.want {
			t.Error(c.err, got)
		}
	}
}
