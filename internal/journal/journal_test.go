package journal

// The journal decides, before any byte is sent, which Idempotency-Key a file gets, or that
// signing it again would be billed and needs --new-key. It mirrors the API's key rules
// (the API's published Idempotency-Key rules, https://sign.lensproof.app/docs/limits):
//   - a key binds at its first admitted request and lives 24 hours from then;
//   - a billed key has one free replay; after that the API answers idempotency_key_used;
//   - a refusal before admission (401, 403, 402, 429, a bad header) never touches the key;
//   - starter workspaces ignore the key, so every admitted request uses a starter signature.
//
// Ways the journal can cost a user money:
//   - It mints a new key for a file that already has one, so a lost download is billed twice.
//   - It reuses a key after the API's 24-hour window, so a "rerun" is silently billed again.
//   - It drops a key after a refusal that never reached admission, losing a paid replay.
//   - Two concurrent runs of one file mint two keys, and the API bills both.
//   - A delivered starter file is signed again without the caller asking.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func open(t *testing.T) (*Journal, *clock, string) {
	t.Helper()
	c := &clock{now: t0}
	dir := filepath.Join(t.TempDir(), "state")
	j, err := Open(dir, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	return j, c, dir
}

func TestTransitions(t *testing.T) {
	type step struct {
		after   time.Duration // clock advance before this step
		do      string        // acquire, acquireNew, delivered, deliveredStarter, deliveredCopy, refusedBeforeAdmission, ambiguous
		want    string        // for acquire: "mint", "reuse", "needsNewKey"
		sameKey bool          // for reuse: same key as the previous acquire
		old     bool          // the outcome is of the key that acquireNew replaced
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"first sign mints", []step{{do: "acquire", want: "mint"}}},
		{"lost answer, rerun reuses", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered, rerun within the window reuses for the free replay", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 2 * time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered, rerun past the window needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"delivered next day needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 30 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"ambiguous attempt past the window needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"the window counts from the first exposed send, not the latest", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: 12 * time.Hour, do: "acquire", want: "reuse", sameKey: true}, {do: "ambiguous"}, {after: 11 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a crash mid-send counts as exposed", []step{{do: "acquire", want: "mint"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"refused before admission keeps the key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquire", want: "reuse", sameKey: true}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"never admitted, past the window, still reuses", []step{{do: "acquire", want: "mint"}, {do: "refusedBeforeAdmission"}, {after: 48 * time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered starter file needs --new-key at once", []step{{do: "acquire", want: "mint"}, {do: "deliveredStarter"}, {after: time.Minute, do: "acquire", want: "needsNewKey"}}},
		{"--new-key replaces a delivered entry", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 30 * time.Hour, do: "acquireNew", want: "mint"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a delivered copy needs --new-copy at once", []step{{do: "acquire", want: "mint"}, {do: "deliveredCopy"}, {after: time.Minute, do: "acquire", want: "needsNewKey"}}},
		{"--new-copy replaces a delivered copy", []step{{do: "acquire", want: "mint"}, {do: "deliveredCopy"}, {do: "acquireNew", want: "mint"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a refusal of a replaced key keeps the new key's send", []step{{do: "acquire", want: "mint"}, {do: "acquireNew", want: "mint"}, {do: "refusedBeforeAdmission", old: true}, {do: "ambiguous"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a delivery of a replaced key does not deliver the new one", []step{{do: "acquire", want: "mint"}, {do: "acquireNew", want: "mint"}, {do: "deliveredCopy", old: true}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"a copy's lost answer reuses its key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"entries older than the prune age are gone", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: PruneAfter + time.Hour, do: "reopen"}, {do: "acquire", want: "mint"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, c, dir := open(t)
			last, replaced := "", ""
			for i, s := range tc.steps {
				c.now = c.now.Add(s.after)
				key := last
				if s.old {
					key = replaced
				}
				switch s.do {
				case "acquire", "acquireNew":
					lease, err := j.Acquire(context.Background(), "file1", s.do == "acquireNew")
					var nk *NeedsNewKeyError
					got := "mint"
					switch {
					case errors.As(err, &nk):
						got = "needsNewKey"
					case err != nil:
						t.Fatalf("step %d: %v", i, err)
					case lease.Reused:
						got = "reuse"
					}
					if got != s.want {
						t.Fatalf("step %d: got %s, want %s", i, got, s.want)
					}
					if got == "reuse" && s.sameKey && lease.Key != last {
						t.Fatalf("step %d: reused key %q, want %q", i, lease.Key, last)
					}
					if got == "mint" && lease.Key == last {
						t.Fatalf("step %d: minted the previous key again", i)
					}
					if got != "needsNewKey" {
						replaced, last = last, lease.Key
					}
				case "delivered", "deliveredStarter":
					if err := j.Delivered("file1", key, "/out.jpg", s.do == "deliveredStarter"); err != nil {
						t.Fatal(err)
					}
				case "deliveredCopy":
					if err := j.DeliveredCopy("file1", key, "c1", "/copy.jpg", false); err != nil {
						t.Fatal(err)
					}
				case "refusedBeforeAdmission", "ambiguous":
					if err := j.Outcome("file1", key, s.do == "ambiguous"); err != nil {
						t.Fatal(err)
					}
				case "reopen":
					var err error
					if j, err = Open(dir, c.Now); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestNeedsNewKeySaysWhatHappened(t *testing.T) {
	j, c, _ := open(t)
	lease, _ := j.Acquire(context.Background(), "f", false)
	j.Delivered("f", lease.Key, "/tmp/out.jpg", false)
	c.now = c.now.Add(25 * time.Hour)
	_, err := j.Acquire(context.Background(), "f", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/tmp/out.jpg" || !nk.FirstSentAt.Equal(t0) {
		t.Fatalf("err = %#v", err)
	}
}

func TestConcurrentAcquireSharesOneKey(t *testing.T) {
	for trial := 0; trial < 20; trial++ {
		dir := filepath.Join(t.TempDir(), "state")
		now := func() time.Time { return t0 }
		var wg sync.WaitGroup
		keys := make([]string, 8)
		for i := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				j, err := Open(dir, now)
				if err != nil {
					t.Error(err)
					return
				}
				lease, err := j.Acquire(context.Background(), "same", false)
				if err != nil {
					t.Error(err)
					return
				}
				keys[i] = lease.Key
			}()
		}
		wg.Wait()
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("trial %d: concurrent runs got different keys %v", trial, keys)
			}
		}
	}
}

func TestDoesNotLoosenAnExistingDirectory(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	if _, err := Open(dir, time.Now); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o755 {
		t.Fatalf("existing dir mode changed to %v", fi.Mode().Perm())
	}
}

func TestNewDirectoryAndEntriesArePrivate(t *testing.T) {
	j, _, dir := open(t)
	j.Acquire(context.Background(), "f", false)
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", di.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("want the entry and the lock, got %v", entries)
	}
	for _, e := range entries {
		if fi, _ := e.Info(); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
	}
}

func TestCorruptEntryIsTreatedAsMaybeBilled(t *testing.T) {
	// A corrupt entry may hide a key that was billed. Minting silently could bill twice, so
	// the caller must choose --new-key.
	j, _, dir := open(t)
	j.Acquire(context.Background(), "f", false)
	os.WriteFile(filepath.Join(dir, "f.json"), []byte("{not json"), 0o600)
	var nk *NeedsNewKeyError
	if _, err := j.Acquire(context.Background(), "f", false); !errors.As(err, &nk) {
		t.Fatalf("err = %v, want NeedsNewKeyError", err)
	}
	if _, err := j.Acquire(context.Background(), "f", true); err != nil {
		t.Fatalf("--new-key over a corrupt entry: %v", err)
	}
}

func TestRejectsIDThatEscapesDir(t *testing.T) {
	j, _, _ := open(t)
	if _, err := j.Acquire(context.Background(), "../x", false); err == nil {
		t.Fatal("id with a path separator accepted")
	}
}

func TestIDDependsOnOriginAndBytes(t *testing.T) {
	a := ID("https://a", []byte("x"))
	if a == ID("https://b", []byte("x")) || a == ID("https://a", []byte("y")) || a != ID("https://a", []byte("x")) {
		t.Fatal("ID must change with origin and bytes and nothing else")
	}
}

func TestSharedStateFolderIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows folders have no group or other write bits")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, time.Now); err == nil {
		t.Fatal("a world-writable state folder was accepted")
	}
}

func TestStateFolderOwnedByAnotherUserIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX owner uid")
	}
	if os.Geteuid() == 0 {
		t.Skip("root owns the system folders")
	}
	// /usr is root's and only root can write it, so its mode alone would pass.
	if _, err := Open("/usr", time.Now); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatalf("Open(/usr) = %v, want owner error", err)
	}
}

func TestSymlinkStateFolderIsRefused(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, time.Now); err == nil {
		t.Fatal("a symlink state folder was accepted")
	}
}

func TestApprovedMarkerNeverWritesThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep me"), 0o600)
	id := ID("https://example.test", []byte("workspace:k"))
	if err := os.Symlink(victim, filepath.Join(dir, id+".approved")); err != nil {
		t.Fatal(err)
	}
	if j.Approved(id) {
		t.Fatal("a symlink counted as an approved marker")
	}
	if err := j.MarkApproved(id); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep me" {
		t.Fatalf("victim changed: %q", b)
	}
	if !j.Approved(id) {
		t.Fatal("marker not readable after MarkApproved")
	}
}

func TestPruneRemovesOldMarkersAndCorruptEntries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	j, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	id := ID("https://example.test", []byte("workspace:k"))
	if err := j.MarkApproved(id); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(dir, ID("https://example.test", []byte("x"))+".json")
	os.WriteFile(corrupt, []byte("{not json"), 0o600)
	old := now.Add(-PruneAfter - time.Hour)
	os.Chtimes(corrupt, old, old)
	later := now.Add(PruneAfter + time.Hour)
	if _, err := Open(dir, func() time.Time { return later }); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{corrupt, filepath.Join(dir, id+".approved")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s survived the prune", filepath.Base(p))
		}
	}
}
