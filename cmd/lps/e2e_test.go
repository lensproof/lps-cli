package main

// End to end through the built binary. The failure this guards: an agent harness kills the
// CLI at its tool timeout while the API is still answering, then runs the same command
// again. If the rerun sends a new Idempotency-Key, a signature the API billed is billed again.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const keyVar = "LENS_PROOF_SIGN_API_KEY"

var (
	// testAuth has the shape of a real key, built at run time so no scanner mistakes it for one.
	testAuth   = "lps_live_" + strings.Repeat("1", 16) + "_" + strings.Repeat("e", 43)
	jpeg       = []byte{0xff, 0xd8, 0xff, 0xe0, 'J', 'P', 'E', 'G'}
	signedJPEG = []byte{0xff, 0xd8, 0xff, 0xe1, 'S', 'I', 'G', 'N', 'E', 'D'}
)

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "lps")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	return bin
}

func envFor(origin, state string) []string {
	return append(os.Environ(), keyVar+"="+testAuth, "LPS_API_ORIGIN="+origin, "LPS_STATE_DIR="+state)
}

type holdingAPI struct {
	mu      sync.Mutex
	keys    []string
	arrived chan struct{}
	release chan struct{}
	hold    bool
}

func (a *holdingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.ReadAll(r.Body)
	if r.URL.Path == "/v1/usage" {
		// A rerun of a maybe-billed key asks which workspace this is before it sends.
		w.Write([]byte(`{"status":"approved"}`))
		return
	}
	a.mu.Lock()
	a.keys = append(a.keys, r.Header.Get("Idempotency-Key"))
	hold := a.hold
	a.mu.Unlock()
	if hold {
		a.arrived <- struct{}{}
		<-a.release
		return
	}
	w.Write(signedJPEG)
}

func TestKilledRunThenRerunSendsSameKey(t *testing.T) {
	bin := build(t)
	api := &holdingAPI{arrived: make(chan struct{}, 1), release: make(chan struct{}), hold: true}
	srv := httptest.NewServer(api)
	defer srv.Close()
	defer close(api.release)

	dir := t.TempDir()
	in := filepath.Join(dir, "photo.jpg")
	os.WriteFile(in, jpeg, 0o644)
	out := filepath.Join(dir, "signed.jpg")
	env := envFor(srv.URL, filepath.Join(dir, "state"))

	first := exec.Command(bin, "sign", in, "-o", out, "--json")
	first.Env = env
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-api.arrived:
	case <-time.After(10 * time.Second):
		first.Process.Kill()
		t.Fatal("first request never arrived")
	}
	first.Process.Signal(syscall.SIGKILL)
	first.Wait()
	if _, err := os.Stat(out); err == nil {
		t.Fatal("killed run left an output file")
	}

	api.mu.Lock()
	api.hold = false
	api.mu.Unlock()

	var stdout bytes.Buffer
	rerun := exec.Command(bin, "sign", in, "-o", out, "--json")
	rerun.Env = env
	rerun.Stdout = &stdout
	if err := rerun.Run(); err != nil {
		t.Fatalf("rerun: %v\n%s", err, stdout.String())
	}
	var result map[string]any
	json.Unmarshal(stdout.Bytes(), &result)
	api.mu.Lock()
	keys := append([]string(nil), api.keys...)
	api.mu.Unlock()
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("keys = %v, want the same key twice", keys)
	}
	if result["idempotencyKeyReused"] != true {
		t.Fatalf("result = %v", result)
	}
	if data, _ := os.ReadFile(out); !bytes.Equal(data, signedJPEG) {
		t.Fatalf("output = %q", data)
	}
}

func TestInterruptKeepsKeyAndExitsTryLater(t *testing.T) {
	// Ctrl-C, Ctrl-\ and a closed terminal all end a run the same way. Go's default for
	// SIGQUIT is a stack dump that skips cleanup, which would leave the terminal's echo off
	// after the key prompt.
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) { interruptRun(t, sig) })
	}
}

func interruptRun(t *testing.T, sig os.Signal) {
	bin := build(t)
	api := &holdingAPI{arrived: make(chan struct{}, 1), release: make(chan struct{}), hold: true}
	srv := httptest.NewServer(api)
	defer srv.Close()
	defer close(api.release)

	dir := t.TempDir()
	in := filepath.Join(dir, "photo.jpg")
	os.WriteFile(in, jpeg, 0o644)
	state := filepath.Join(dir, "state")
	var stdout bytes.Buffer
	cmd := exec.Command(bin, "sign", in, "--json")
	cmd.Env = envFor(srv.URL, state)
	cmd.Stdout = &stdout
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Start()
	<-api.arrived
	cmd.Process.Signal(sig)
	err := cmd.Wait()
	if bytes.Contains(stderr.Bytes(), []byte("goroutine ")) {
		t.Fatalf("stack dump instead of a clean exit:\n%.300s", stderr.String())
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 6 {
		t.Fatalf("exit = %v, want 6\n%s", err, stdout.String())
	}
	var result map[string]any
	json.Unmarshal(stdout.Bytes(), &result)
	if e, _ := result["error"].(map[string]any); e["code"] != "interrupted" {
		t.Fatalf("result = %v", result)
	}
	if entries, _ := filepath.Glob(filepath.Join(state, "*.json")); len(entries) != 1 {
		t.Fatalf("journal entries = %d, want 1 kept for the rerun", len(entries))
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, ".lps-*"))
	if len(leftovers) != 0 {
		t.Fatalf("interrupted run left temp files: %v", leftovers)
	}
	if bytes.Contains(stdout.Bytes(), []byte(testAuth)) {
		t.Fatal("key printed")
	}
}

func TestTwoRunsAtOnceShareOneKey(t *testing.T) {
	// Two agents start the same sign together. Each must send the same key, or the API
	// bills both.
	bin := build(t)
	api := &holdingAPI{arrived: make(chan struct{}, 2), release: make(chan struct{}), hold: true}
	srv := httptest.NewServer(api)
	defer srv.Close()

	dir := t.TempDir()
	in := filepath.Join(dir, "photo.jpg")
	os.WriteFile(in, jpeg, 0o644)
	env := envFor(srv.URL, filepath.Join(dir, "state"))
	var runs []*exec.Cmd
	for _, name := range []string{"a.jpg", "b.jpg"} {
		cmd := exec.Command(bin, "sign", in, "-o", filepath.Join(dir, name), "--json")
		cmd.Env = env
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, cmd)
	}
	for range runs {
		select {
		case <-api.arrived:
		case <-time.After(10 * time.Second):
			for _, r := range runs {
				r.Process.Kill()
			}
			t.Fatal("both requests did not arrive")
		}
	}
	close(api.release)
	for _, r := range runs {
		r.Process.Kill()
		r.Wait()
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.keys) != 2 || api.keys[0] == "" || api.keys[0] != api.keys[1] {
		t.Fatalf("keys = %v, want one key sent twice", api.keys)
	}
}

func TestInterruptMidDownloadLeavesNoFile(t *testing.T) {
	// The answer is half received when the person presses Ctrl-C. No partial signed file
	// and no temporary file may stay behind, and the key is kept for the rerun.
	bin := build(t)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Length", "100000")
		w.Write(signedJPEG)
		w.(http.Flusher).Flush()
		arrived <- struct{}{}
		<-release
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	in := filepath.Join(dir, "photo.jpg")
	os.WriteFile(in, jpeg, 0o644)
	out := filepath.Join(dir, "signed.jpg")
	state := filepath.Join(dir, "state")
	cmd := exec.Command(bin, "sign", in, "-o", out, "--json")
	cmd.Env = envFor(srv.URL, state)
	cmd.Start()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("request never arrived")
	}
	time.Sleep(100 * time.Millisecond)
	cmd.Process.Signal(os.Interrupt)
	err := cmd.Wait()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 6 {
		t.Fatalf("exit = %v, want 6", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("interrupted download left a signed file")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".lps-*")); len(leftovers) != 0 {
		t.Fatalf("interrupted download left temp files: %v", leftovers)
	}
	if entries, _ := filepath.Glob(filepath.Join(state, "*.json")); len(entries) != 1 {
		t.Fatalf("journal entries = %d, want 1 kept for the rerun", len(entries))
	}
}
