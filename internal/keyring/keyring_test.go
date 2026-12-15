package keyring

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeTool records every call and keeps a store, like the real tools.
type fakeTool struct {
	calls []string // name + args, joined
	items map[string]string
	drop  bool // Set reports success but keeps nothing, as security -i can
}

func (f *fakeTool) run(stdin, name string, args ...string) ([]byte, int, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.items == nil {
		f.items = map[string]string{}
	}
	arg := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	switch {
	case name == "security" && len(args) == 1 && args[0] == "-i":
		f2 := strings.Fields(stdin)
		get := func(flag string) string {
			for i, a := range f2 {
				if a == flag && i+1 < len(f2) {
					return f2[i+1]
				}
			}
			return ""
		}
		if !f.drop {
			f.items[get("-a")] = get("-w")
		}
		return nil, 0, nil
	case name == "security" && args[0] == "find-generic-password":
		if v, ok := f.items[arg("-a")]; ok {
			return []byte(v + "\n"), 0, nil
		}
		return nil, 44, nil
	case name == "security" && args[0] == "delete-generic-password":
		if _, ok := f.items[arg("-a")]; !ok {
			return nil, 44, nil
		}
		delete(f.items, arg("-a"))
		return nil, 0, nil
	case name == "secret-tool" && args[0] == "store":
		if !f.drop {
			f.items[args[len(args)-1]] = stdin
		}
		return nil, 0, nil
	case name == "secret-tool" && args[0] == "lookup":
		if v, ok := f.items[args[len(args)-1]]; ok {
			return []byte(v), 0, nil
		}
		return nil, 1, nil
	case name == "secret-tool" && args[0] == "clear":
		delete(f.items, args[len(args)-1])
		return nil, 0, nil
	}
	return nil, 2, nil
}

var testKey = "lps_live_" + strings.Repeat("0", 16) + "_" + strings.Repeat("k", 43)

const origin = "https://sign-api.lensproof.app"

func stores(f *fakeTool) []Store { return []Store{MacOS{run: f.run}, SecretTool{run: f.run}} }

func TestRoundTripKeepsTheKeyOutOfArguments(t *testing.T) {
	for i := range 2 {
		f := &fakeTool{}
		s := stores(f)[i]
		if _, err := s.Get(origin); err != ErrNotFound {
			t.Fatalf("%s: empty store: %v", s.Name(), err)
		}
		if err := s.Set(origin, testKey); err != nil {
			t.Fatalf("%s: set: %v", s.Name(), err)
		}
		if got, err := s.Get(origin); err != nil || got != testKey {
			t.Fatalf("%s: get after set: %q %v", s.Name(), got, err)
		}
		if err := s.Delete(origin); err != nil {
			t.Fatalf("%s: delete: %v", s.Name(), err)
		}
		if err := s.Delete(origin); err != ErrNotFound {
			t.Fatalf("%s: second delete: %v", s.Name(), err)
		}
		for _, c := range f.calls {
			if strings.Contains(c, testKey) || strings.Contains(c, testKey[20:]) {
				t.Fatalf("%s: key in a command line: %q", s.Name(), c)
			}
		}
	}
}

func TestSetFailsWhenTheStoreKeepsNothing(t *testing.T) {
	// security -i exits 0 even when its command fails, so success must be read back.
	for i := range 2 {
		f := &fakeTool{drop: true}
		s := stores(f)[i]
		if err := s.Set(origin, testKey); err == nil {
			t.Fatalf("%s: reported success with nothing stored", s.Name())
		}
	}
}

func TestKeysAreKeptPerOrigin(t *testing.T) {
	f := &fakeTool{}
	s := MacOS{run: f.run}
	if err := s.Set("http://localhost:4000", testKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(origin); err != ErrNotFound {
		t.Fatalf("a localhost key answered for production: %v", err)
	}
}

func TestMacOSRefusesTextItCannotQuote(t *testing.T) {
	f := &fakeTool{}
	if err := (MacOS{run: f.run}).Set(origin, "lps_live_x -w other"); err == nil {
		t.Fatal("accepted a key with spaces into a security -i command")
	}
	if len(f.calls) != 0 {
		t.Fatalf("ran security anyway: %v", f.calls)
	}
}

// Found by FuzzMacOSSetQuoting: an origin or key that starts with '-' went into the
// security -i line as a bare word, where it can be read as an option.
func TestMacOSSetRefusesValuesThatStartWithADash(t *testing.T) {
	for _, p := range [][2]string{{"-w", "key"}, {"https://x", "-U"}, {"-", "k"}} {
		f := &fakeTool{}
		if err := (MacOS{run: f.run}).Set(p[0], p[1]); err == nil {
			t.Fatalf("Set(%q, %q) was accepted", p[0], p[1])
		}
		if len(f.calls) != 0 {
			t.Fatalf("Set(%q, %q) still ran a tool: %v", p[0], p[1], f.calls)
		}
	}
}

// Without a session bus, secret-tool cannot reach a keyring, so Linux has no store: login says
// no_keychain up front instead of failing after the key was pasted.
func TestLinuxNeedsASessionBus(t *testing.T) {
	found := func(string) (string, error) { return "/usr/bin/secret-tool", nil }
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	never := func(string) bool { return false }
	if pick("linux", found, env(nil), never) != nil {
		t.Error("no bus address and no socket: want no store")
	}
	if _, ok := pick("linux", found, env(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/x"}), never).(SecretTool); !ok {
		t.Error("a bus address should give SecretTool")
	}
	sock := func(p string) bool { return p == "/run/user/1000/bus" }
	if _, ok := pick("linux", found, env(map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"}), sock).(SecretTool); !ok {
		t.Error("a user bus socket should give SecretTool")
	}
	missing := func(string) (string, error) { return "", errors.New("not found") }
	if pick("linux", missing, env(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "x"}), never) != nil {
		t.Error("no secret-tool: want no store")
	}
}

// A hung security or secret-tool call must give way to Ctrl-C or SIGTERM.
func TestBindStopsAHungToolWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := execRunCtx(ctx, "", "sleep", "30")
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tool kept running after the context ended")
	}
}

func TestBindGivesStoresTheContext(t *testing.T) {
	if m, ok := Bind(MacOS{}, context.Background()).(MacOS); !ok || m.run == nil {
		t.Fatal("Bind did not give MacOS a runner tied to the context")
	}
	if s, ok := Bind(SecretTool{}, context.Background()).(SecretTool); !ok || s.run == nil {
		t.Fatal("Bind did not give SecretTool a runner tied to the context")
	}
	type plainStore struct{ Store }
	p := plainStore{}
	if got := Bind(p, context.Background()); got != Store(p) {
		t.Fatal("a store without context support must pass through unchanged")
	}
}
