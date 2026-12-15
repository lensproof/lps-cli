//go:build unix

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// isTerminal says f is a terminal. /dev/null is a character device but has no window size,
// so 2>/dev/null does not count as one.
func isTerminal(f *os.File) bool { return winsize(f) != nil }

// termWidth is the number of columns of the terminal on f, or 0 when unknown.
func termWidth(f *os.File) int {
	if ws := winsize(f); ws != nil {
		return int(ws.cols)
	}
	return 0
}

type windowSize struct{ rows, cols, x, y uint16 }

func winsize(f *os.File) *windowSize {
	var ws windowSize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return nil
	}
	return &ws
}
