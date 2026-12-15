// Package keyring keeps one API key per API origin in the operating system's credential
// store: the macOS keychain through security(1), or the Secret Service through
// secret-tool(1) on Linux. The key goes to those tools on stdin, never in their arguments,
// where any local user could read it from the process list.
package keyring

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Store is a credential store with one key per API origin.
type Store interface {
	// Name says where keys go, for messages: "macOS keychain".
	Name() string
	Get(origin string) (string, error)
	Set(origin, key string) error
	Delete(origin string) error
}

// ErrNotFound means no key is stored for the origin.
var ErrNotFound = errors.New("no key is stored for this API origin")

const (
	service = "lens-proof-sign-cli"
	label   = "Lens Proof Sign API key"
)

// plain is what may go inside a security -i command line without quoting trouble.
var plain = regexp.MustCompile(`^[A-Za-z0-9_.:/\[\]-]+$`)

// run runs a tool with stdin and returns its stdout and exit code. err is set only when the
// tool could not run at all.
type run func(stdin, name string, args ...string) (stdout []byte, exit int, err error)

// Default is the store for this system, or nil when it has none lps can use.
func Default() Store {
	return pick(runtime.GOOS, exec.LookPath, os.Getenv, func(p string) bool { _, err := os.Stat(p); return err == nil })
}

func pick(goos string, lookPath func(string) (string, error), getenv func(string) string, exists func(string) bool) Store {
	switch goos {
	case "darwin":
		if _, err := lookPath("security"); err == nil {
			return MacOS{run: execRun}
		}
	case "linux":
		if _, err := lookPath("secret-tool"); err == nil && sessionBus(getenv, exists) {
			return SecretTool{run: execRun}
		}
	}
	return nil
}

// sessionBus says whether a D-Bus session bus is reachable. Without one, secret-tool cannot
// reach a keyring (it tries to autolaunch a bus through X11 and fails), so a store here would
// only fail after the person had pasted a key.
func sessionBus(getenv func(string) string, exists func(string) bool) bool {
	if getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		return true
	}
	dir := getenv("XDG_RUNTIME_DIR")
	return dir != "" && exists(dir+"/bus")
}

// Contextual is a store whose tool calls can be stopped. The Store methods take no context,
// so a caller binds one with Bind, once per command, instead of every method growing a
// parameter.
type Contextual interface {
	WithContext(ctx context.Context) Store
}

// Bind returns s with its tool calls tied to ctx, so a signal or a deadline ends a hung
// security or secret-tool. A store with no tools to stop is returned as it is.
func Bind(s Store, ctx context.Context) Store {
	if c, ok := s.(Contextual); ok {
		return c.WithContext(ctx)
	}
	return s
}

func execRun(stdin, name string, args ...string) ([]byte, int, error) {
	return execRunCtx(context.Background(), stdin, name, args...)
}

// execRunCtx kills the tool when ctx ends and then reports ctx's error. WaitDelay keeps a
// child that holds the pipes open from blocking the return.
func execRunCtx(ctx context.Context, stdin, name string, args ...string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, -1, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.Bytes(), exit.ExitCode(), nil
	}
	if err != nil {
		return nil, -1, err
	}
	return out.Bytes(), 0, nil
}

// MacOS stores keys in the login keychain.
type MacOS struct{ run run }

func (MacOS) Name() string { return "macOS keychain" }

func (m MacOS) WithContext(ctx context.Context) Store {
	return MacOS{run: func(stdin, name string, args ...string) ([]byte, int, error) {
		return execRunCtx(ctx, stdin, name, args...)
	}}
}

func (m MacOS) Get(origin string) (string, error) {
	out, exit, err := m.run("", "security", "find-generic-password", "-s", service, "-a", origin, "-w")
	switch {
	case err != nil:
		return "", err
	case exit == 44: // errSecItemNotFound
		return "", ErrNotFound
	case exit != 0:
		return "", fmt.Errorf("security find-generic-password exited %d", exit)
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

func (m MacOS) Set(origin, key string) error {
	// A leading '-' could be read as an option instead of a value.
	if !plain.MatchString(origin) || !plain.MatchString(key) || strings.HasPrefix(origin, "-") || strings.HasPrefix(key, "-") {
		return errors.New("the origin or key has characters the keychain command cannot carry")
	}
	// security -i reads commands from stdin, so the key stays out of the process list.
	line := fmt.Sprintf("add-generic-password -U -s %s -a %s -l %q -w %s\n", service, origin, label, key)
	if _, _, err := m.run(line, "security", "-i"); err != nil {
		return err
	}
	// security -i exits 0 even when the command inside fails, so read the key back.
	got, err := m.Get(origin)
	if err != nil || got != key {
		return errors.New("the keychain did not keep the key")
	}
	return nil
}

func (m MacOS) Delete(origin string) error {
	_, exit, err := m.run("", "security", "delete-generic-password", "-s", service, "-a", origin)
	switch {
	case err != nil:
		return err
	case exit == 44:
		return ErrNotFound
	case exit != 0:
		return fmt.Errorf("security delete-generic-password exited %d", exit)
	}
	return nil
}

// SecretTool stores keys through the freedesktop Secret Service (GNOME Keyring, KWallet).
type SecretTool struct{ run run }

func (SecretTool) Name() string { return "Secret Service keyring" }

func (s SecretTool) WithContext(ctx context.Context) Store {
	return SecretTool{run: func(stdin, name string, args ...string) ([]byte, int, error) {
		return execRunCtx(ctx, stdin, name, args...)
	}}
}

func (s SecretTool) Get(origin string) (string, error) {
	out, exit, err := s.run("", "secret-tool", "lookup", "service", service, "origin", origin)
	switch {
	case err != nil:
		return "", err
	case exit != 0 || len(out) == 0: // lookup exits 1 with no output when nothing matches
		return "", ErrNotFound
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

func (s SecretTool) Set(origin, key string) error {
	_, exit, err := s.run(key, "secret-tool", "store", "--label="+label, "service", service, "origin", origin)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("secret-tool store exited %d; is a keyring unlocked in this session?", exit)
	}
	if got, err := s.Get(origin); err != nil || got != key {
		return errors.New("the keyring did not keep the key")
	}
	return nil
}

func (s SecretTool) Delete(origin string) error {
	if _, err := s.Get(origin); err != nil {
		return err
	}
	_, exit, err := s.run("", "secret-tool", "clear", "service", service, "origin", origin)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("secret-tool clear exited %d", exit)
	}
	return nil
}
