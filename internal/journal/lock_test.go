package journal

// Two lps runs can use one journal at the same time. The failures this guards, each of which can
// bill a file a second time without asking:
//   - A run writes back an entry it read before another run changed it, so a send in flight is
//     forgotten.
//   - A run sends although it could not lock the journal.
//   - A refusal that is recorded without the lock forgets another run's send.
//   - A send that may be billed is not recorded because the lock is not free.
//   - Open removes an entry as old just after another run has written it.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// hold takes the journal's lock as another lps does, by the file's name, which older ones use too.
func hold(t *testing.T, dir string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "copies.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// blocked starts run and fails the test if it ends while the caller holds the lock.
func blocked(t *testing.T, run func() error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		t.Fatalf("did not wait for the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	return done
}

func TestEveryWriteOfASignedFileWaitsForTheLock(t *testing.T) {
	for name, change := range map[string]func(j *Journal, key string) error{
		"Acquire":           func(j *Journal, key string) error { _, err := j.Acquire(context.Background(), "f", false); return err },
		"Acquire new key":   func(j *Journal, key string) error { _, err := j.Acquire(context.Background(), "f", true); return err },
		"Outcome refused":   func(j *Journal, key string) error { return j.Outcome("f", key, false) },
		"Outcome ambiguous": func(j *Journal, key string) error { return j.Outcome("f", key, true) },
		"Delivered":         func(j *Journal, key string) error { return j.Delivered("f", key, "/out.jpg", false) },
		"DeliveredCopy":     func(j *Journal, key string) error { return j.DeliveredCopy("f", key, "c1", "/copy.jpg", false) },
		"MarkStarter":       func(j *Journal, key string) error { return j.MarkStarter("f", key) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j, _, dir := open(t)
			first, err := j.Acquire(context.Background(), "f", false)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(dir, "f.json"))
			if err != nil {
				t.Fatal(err)
			}
			release := hold(t, dir)
			defer release()
			done := blocked(t, func() error { return change(j, first.Key) })
			if now, err := os.ReadFile(filepath.Join(dir, "f.json")); err != nil || !bytes.Equal(before, now) {
				t.Fatalf("the entry changed while another run held the lock: %s %v", now, err)
			}
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// What a run reads before it has the lock is not what it may write back.
func TestAWriteBuildsOnWhatWasWrittenWhileItWaited(t *testing.T) {
	t.Run("a refusal keeps the send that started", func(t *testing.T) {
		j, _, dir := open(t)
		first, err := j.Acquire(context.Background(), "f", false)
		if err != nil { // run A
			t.Fatal(err)
		}
		release := hold(t, dir)
		defer release()
		done := blocked(t, func() error { return j.Outcome("f", first.Key, false) }) // A was refused
		if _, err := j.acquire("f", false, func(*entry) {}); err != nil {            // run B, which has the lock
			t.Fatal(err)
		}
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if next, err := j.Acquire(context.Background(), "f", false); err != nil || !next.Exposed {
			t.Fatalf("run B's send was forgotten: %+v %v", next, err)
		}
	})
	t.Run("a new run sees that the file was billed", func(t *testing.T) {
		j, _, dir := open(t)
		release := hold(t, dir)
		defer release()
		done := blocked(t, func() error { _, err := j.Acquire(context.Background(), "f", false); return err })
		billed := entry{Key: NewKey(), ExposedAt: t0, DeliveredAt: t0, Starter: true, TouchedAt: t0}
		if err := write(filepath.Join(dir, "f.json"), billed, false); err != nil {
			t.Fatal(err)
		}
		release()
		var nk *NeedsNewKeyError
		if err := <-done; !errors.As(err, &nk) || !nk.Starter {
			t.Fatalf("err = %v, want that a starter workspace billed this file", err)
		}
	})
}

// The same two runs as they happen, with no help from the test.
func TestARefusalBesideANewSendKeepsTheSend(t *testing.T) {
	j, _, _ := open(t)
	for i := range 15 {
		id := fmt.Sprint("f", i)
		first, err := j.Acquire(context.Background(), id, false) // run A
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() { // A was refused
			if err := j.Outcome(id, first.Key, false); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { // run B starts
			if _, err := j.Acquire(context.Background(), id, false); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if next, err := j.Acquire(context.Background(), id, false); err != nil || !next.Exposed {
			t.Fatalf("round %d: run B's send was forgotten: %+v %v", i, next, err)
		}
	}
}

func TestNothingIsSentWhileTheLockIsNotFree(t *testing.T) {
	j, _, dir := open(t)
	j.wait = 50 * time.Millisecond
	if _, err := j.Acquire(context.Background(), "f", false); err != nil {
		t.Fatal(err)
	}
	defer hold(t, dir)()
	for _, id := range []string{"f", "new-file"} {
		if lease, err := j.Acquire(context.Background(), id, false); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %+v %v, want no key", id, lease, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "new-file.json")); err == nil {
		t.Error("an entry was made without the lock")
	}
}

// The end of a send is recorded without the lock when it says that the key may have been billed.
// A refusal is not: the entry then stays "maybe sent", which costs nothing.
func TestAnEndOfASendWhileTheLockIsNotFree(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(j *Journal, key string) error
		next func(lease Lease, err error) bool // of a run 23 hours later
	}{
		"ambiguous": {
			func(j *Journal, key string) error { return j.Outcome("f", key, true) },
			func(_ Lease, err error) bool { var nk *NeedsNewKeyError; return errors.As(err, &nk) },
		},
		"delivered": {
			func(j *Journal, key string) error { return j.Delivered("f", key, "/out.jpg", false) },
			func(_ Lease, err error) bool { var nk *NeedsNewKeyError; return errors.As(err, &nk) && nk.Delivered },
		},
		"delivered copy": {
			func(j *Journal, key string) error { return j.DeliveredCopy("f", key, "c1", "/copy.jpg", false) },
			func(_ Lease, err error) bool { var nk *NeedsNewKeyError; return errors.As(err, &nk) && nk.Delivered },
		},
		"starter": {
			func(j *Journal, key string) error { return j.MarkStarter("f", key) },
			func(_ Lease, err error) bool { var nk *NeedsNewKeyError; return errors.As(err, &nk) && nk.Starter },
		},
	} {
		t.Run(name, func(t *testing.T) {
			j, c, dir := open(t)
			j.wait = 50 * time.Millisecond
			first, err := j.Acquire(context.Background(), "f", false)
			if err != nil {
				t.Fatal(err)
			}
			release := hold(t, dir)
			defer release()
			if err := tc.end(j, first.Key); err != nil {
				t.Fatal(err)
			}
			release()
			c.now = c.now.Add(23 * time.Hour)
			if lease, err := j.Acquire(context.Background(), "f", false); !tc.next(lease, err) {
				t.Fatalf("not recorded: %+v %v", lease, err)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		j, _, dir := open(t)
		j.wait = 50 * time.Millisecond
		first, err := j.Acquire(context.Background(), "f", false)
		if err != nil {
			t.Fatal(err)
		}
		release := hold(t, dir)
		defer release()
		if err := j.Outcome("f", first.Key, false); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Outcome = %v, want that it gave up", err)
		}
		release()
		if !j.MaybeSent("f") {
			t.Error("a send was forgotten without the lock")
		}
	})
}

// refusedLongAgo leaves an entry that is old enough to prune and was never billed.
func refusedLongAgo(t *testing.T) (*Journal, *clock, string) {
	t.Helper()
	j, c, dir := open(t)
	first, err := j.Acquire(context.Background(), "f", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Outcome("f", first.Key, false); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(PruneAfter + time.Hour)
	return j, c, dir
}

func TestOpenKeepsAnEntryThatAnotherRunHasJustWritten(t *testing.T) {
	j, c, dir := refusedLongAgo(t)
	var once sync.Once
	var lease Lease
	var leaseErr error
	ran := make(chan struct{})
	// Open asks the time after it has read an entry and before it removes it. The other run starts
	// there, and Open goes on when that run has ended or is waiting.
	if _, err := Open(dir, func() time.Time {
		once.Do(func() {
			go func() {
				defer close(ran)
				lease, leaseErr = j.Acquire(context.Background(), "f", false)
			}()
			select {
			case <-ran:
			case <-time.After(200 * time.Millisecond):
			}
		})
		return c.now
	}); err != nil {
		t.Fatal(err)
	}
	<-ran
	if leaseErr != nil {
		t.Fatal(leaseErr)
	}
	if next, err := j.Acquire(context.Background(), "f", false); err != nil || next.Key != lease.Key || !next.Exposed {
		t.Fatalf("the send in flight was forgotten: it has key %s, the next run got %+v %v", lease.Key, next, err)
	}
}

func TestOpenPrunesLaterWhenTheLockIsNotFree(t *testing.T) {
	_, c, dir := refusedLongAgo(t)
	release := hold(t, dir)
	defer release()
	start := time.Now()
	if _, err := Open(dir, c.Now); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("Open waited %v for the lock", waited)
	}
	path := filepath.Join(dir, "f.json")
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("an entry was removed while another run held the lock: %v", err)
	}
	release()
	if _, err := Open(dir, c.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Error("the entry survived the prune of a free journal")
	}
}
