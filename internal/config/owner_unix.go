//go:build !windows

package config

import (
	"os"
	"syscall"
)

// ownFile reports whether this process owns path, so replacing the file keeps its owner.
func ownFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid()
}
