package journal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var entrySeeds = []string{
	"", "{}", "null", "[]", "0", `"x"`, "\xff\xfe{", "{",
	`{"idempotencyKey":""}`, `{"idempotencyKey":null}`, `{"idempotencyKey":1}`,
	`{"idempotencyKey":"k"}`, `{"idempotencyKey":"k","touchedAt":"bad"}`,
	`{"idempotencyKey":"k","touchedAt":"2026-12-15T10:00:00Z"}`,
	`{"idempotencyKey":"k","exposedAt":"2026-12-14T00:00:00Z","touchedAt":"2026-12-14T00:00:00Z"}`,
	`{"idempotencyKey":"k","pendingAt":"0001-01-01T00:00:00Z"}`,
	`{"idempotencyKey":"k","starter":true,"exposedAt":"2026-12-15T09:00:00Z"}`,
	`{"idempotencyKey":"k","deliveredAt":"2026-12-15T09:00:00Z","output":"a.pdf"}`,
	`{"idempotencyKey":"a","idempotencyKey":"b"}`, `{"idempotencyKey":"k","exposedAt":"9999-12-31T23:59:59Z"}`,
	`{"idempotencyKey":"` + strings.Repeat("k", 1<<20) + `"}`, strings.Repeat("[", 1<<16),
	"\x00\x00\x00", `{"idempotencyKey":"k"}{"idempotencyKey":"j"}`,
}

func FuzzJournalRead(f *testing.F) {
	for _, s := range entrySeeds {
		f.Add([]byte(s))
	}
	dir := f.TempDir()
	path := filepath.Join(dir, "e.json")
	f.Fuzz(func(t *testing.T, raw []byte) {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		e, err := read(path)
		switch {
		case err == nil:
			if e.Key == "" {
				t.Fatalf("read accepted %q with an empty key", raw)
			}
		case errors.Is(err, errCorrupt):
		default:
			t.Fatalf("read(%q) returned %v, want an entry or errCorrupt", raw, err)
		}
	})
}

// FuzzAcquireOverEntry: whatever is on disk, Acquire never mints a different key over it.
// An unreadable entry must come back as the needs-new-key error, and stay untouched.
func FuzzAcquireOverEntry(f *testing.F) {
	for _, s := range entrySeeds {
		f.Add([]byte(s))
	}
	dir := filepath.Join(f.TempDir(), "state")
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	j, err := Open(dir, func() time.Time { return now })
	if err != nil {
		f.Fatal(err)
	}
	const id = "abc123"
	path := filepath.Join(dir, id+".json")
	f.Fuzz(func(t *testing.T, raw []byte) {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		prior, readErr := read(path)
		lease, err := j.Acquire(context.Background(), id, false)
		var need *NeedsNewKeyError
		switch {
		case errors.Is(readErr, errCorrupt):
			if !errors.As(err, &need) || !need.Corrupt || lease.Key != "" {
				t.Fatalf("unreadable entry %q: got lease %+v, err %v, want the corrupt needs-new-key error", raw, lease, err)
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, raw) {
				t.Fatalf("Acquire rewrote an unreadable entry: %q became %q", raw, after)
			}
		case readErr != nil:
			t.Fatalf("read(%q) = %v", raw, readErr)
		case err == nil:
			if lease.Key != prior.Key || !lease.Reused {
				t.Fatalf("entry %q holds key %q but Acquire gave %+v", raw, prior.Key, lease)
			}
		default:
			if !errors.As(err, &need) || need.Corrupt || need.Key != prior.Key {
				t.Fatalf("entry %q: unexpected error %v", raw, err)
			}
		}
	})
}
