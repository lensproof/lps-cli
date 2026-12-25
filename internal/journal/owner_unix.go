//go:build unix

package journal

import (
	"io/fs"
	"os"
	"syscall"
)

func ownedByMe(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	euid := os.Geteuid()
	return !ok || (euid >= 0 && stat.Uid == uint32(euid))
}
