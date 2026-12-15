//go:build !unix

package main

import "os"

func termWidth(*os.File) int { return 0 }

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
