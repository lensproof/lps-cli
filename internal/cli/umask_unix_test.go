//go:build !windows

package cli

import (
	"os"
	"sync"
	"syscall"
	"testing"
)

// The output copies the input's permission bits so a private input stays private, but never
// grants more than the umask allows: a 0666 input under umask 077 must give a 0600 output.
func TestOutputModeHonorsUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	umask = sync.OnceValue(readUmask)
	defer func() {
		syscall.Umask(old)
		umask = sync.OnceValue(readUmask)
	}()
	h := newHarness(t, newAPI(t, reply{body: signedJPEG}))
	in := h.file("a.jpg", jpeg)
	if err := os.Chmod(in, 0o666); err != nil {
		t.Fatal(err)
	}
	out := h.dir + "/signed.jpg"
	if code := h.run("sign", in, "-o", out); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("output mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
}

// A trace report names who the copy is for, so its mode does not follow the picture's.
func TestTraceReportCanOnlyBeReadByItsOwner(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", label)
	h.tr.shows, h.tr.matched = a.picture, name
	there := h.file("there.txt", []byte("old"))
	for _, path := range []string{h.suspect, there} {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{h.dir + "/new.txt", there} {
		if code := h.run("trace", h.suspect, "--report", path, "--force"); code != exitOK {
			t.Fatalf("exit %d: %s", code, h.stderr.String())
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("report mode = %v (%v), want 0600", fi.Mode().Perm(), err)
		}
	}
}
