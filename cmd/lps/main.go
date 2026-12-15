// Command lps drives the Lens Proof Sign API from a shell. See lps help.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/lensproof/lps-cli/internal/cli"
	"github.com/lensproof/lps-cli/internal/keyring"
)

func main() {
	// Every way a person or harness stops a run ends it through the same cleanup: the key
	// prompt turns echo back on and a sign keeps its key for the rerun. Go's default for
	// SIGQUIT (Ctrl-\) is a stack dump that skips both.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Getenv: os.Getenv, Stdout: os.Stdout, Stderr: os.Stderr,
		StdoutTTY: isTerminal(os.Stdout), StderrTTY: isTerminal(os.Stderr),
		Width: func() int { return termWidth(os.Stderr) },
		Stdin: os.Stdin, StdinTTY: isTerminal(os.Stdin),
		ReadSecret: readSecret,
		Keyring:    keyring.Default(),
	})
	stop()
	os.Exit(code)
}
