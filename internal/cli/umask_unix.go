//go:build !windows

package cli

import (
	"io/fs"
	"sync"
	"syscall"
)

// umask reads the process umask, once, because syscall.Umask can only read it by setting it. Two reads at the same
// time could leave it at 0.
var umask = sync.OnceValue(readUmask)

func readUmask() fs.FileMode {
	old := syscall.Umask(0)
	syscall.Umask(old)
	return fs.FileMode(old)
}
