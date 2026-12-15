//go:build linux && realkeyring

// Run by scripts/linux-check.sh inside a container with a D-Bus session and an unlocked
// gnome-keyring. It sits behind a build tag, not a skip, so the normal gate neither runs it nor
// counts a SKIP for it: go test -tags realkeyring ./internal/keyring
package keyring

import (
	"errors"
	"testing"
)

func TestRealSecretToolRoundTrip(t *testing.T) {
	store := Default()
	if store == nil {
		t.Fatal("Default() found no store; is secret-tool installed?")
	}
	if _, ok := store.(SecretTool); !ok {
		t.Fatalf("Default() = %T, want SecretTool", store)
	}
	const origin = "http://127.0.0.1:59999"
	const first = "lps_live_0123456789abcdef_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const second = "lps_live_fedcba9876543210_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	_ = store.Delete(origin)

	if _, err := store.Get(origin); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get with nothing stored = %v, want ErrNotFound", err)
	}
	if err := store.Set(origin, first); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, err := store.Get(origin); err != nil || got != first {
		t.Fatalf("Get after Set = %q, %v", got, err)
	}
	if err := store.Set(origin, second); err != nil {
		t.Fatalf("Set overwrite: %v", err)
	}
	if got, err := store.Get(origin); err != nil || got != second {
		t.Fatalf("Get after overwrite = %q, %v (want the second key)", got, err)
	}
	if err := store.Delete(origin); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(origin); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
	for i := 1; i <= 2; i++ {
		if err := store.Delete(origin); err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatalf("repeat Delete #%d = %v, want nil or ErrNotFound", i, err)
		}
	}
}
