//go:build darwin || linux

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// readSecret prompts on stderr and reads one line from the terminal on stdin with echo off.
// Echo comes back on every path out, Ctrl-C included.
func readSecret(ctx context.Context, prompt string) (string, error) {
	fd := os.Stdin.Fd()
	var old syscall.Termios
	if err := termios(fd, getTermios, &old); err != nil {
		return "", errors.New("stdin is not a terminal")
	}
	quiet := old
	quiet.Lflag &^= syscall.ECHO
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if err := termios(fd, setTermios, &quiet); err != nil {
		return "", err
	}
	restore := func() { _ = termios(fd, setTermios, &old) }
	defer restore()
	fmt.Fprint(os.Stderr, prompt)
	type line struct {
		s   string
		err error
	}
	got := make(chan line, 1)
	go func() {
		s, err := bufio.NewReader(os.Stdin).ReadString('\n')
		got <- line{s, err}
	}()
	select {
	case l := <-got:
		fmt.Fprintln(os.Stderr)
		return l.s, l.err
	case <-ctx.Done():
		restore()
		fmt.Fprintln(os.Stderr)
		return "", ctx.Err()
	}
}

func termios(fd uintptr, req uint, t *syscall.Termios) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(unsafe.Pointer(t))); e != 0 {
		return e
	}
	return nil
}
