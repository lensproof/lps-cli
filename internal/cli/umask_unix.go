//go:build !windows

package cli

import (
	"io/fs"
	"syscall"
)

// umask reads the process umask. syscall.Umask only sets and returns the old value, so it is
// put back at once; lps does no other file creation at that moment.
func umask() fs.FileMode {
	old := syscall.Umask(0)
	syscall.Umask(old)
	return fs.FileMode(old)
}
