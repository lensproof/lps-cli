//go:build !windows

package cli

import (
	"os"
	"syscall"
	"testing"
)

// The output copies the input's permission bits so a private input stays private, but never
// grants more than the umask allows: a 0666 input under umask 077 must give a 0600 output.
func TestOutputModeHonorsUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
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
