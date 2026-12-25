package main

// lps copy through the built binary. The failures this guards: a run is killed while the API
// is answering and the rerun is billed again, or a run cannot write the copy and loses its
// record.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

type copiesAPI struct {
	mu      sync.Mutex
	keys    []string
	hold    bool
	arrived chan struct{}
	release chan struct{}
	before  func()
	delay   time.Duration
}

func (a *copiesAPI) set(change func(*copiesAPI)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

func (a *copiesAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.ReadAll(r.Body)
	photoKey := r.Header.Get("X-Lens-Photo-Key")
	if photoKey == "" {
		photoKey = base64.StdEncoding.EncodeToString(random(32))
	}
	if r.URL.Path == "/v1/usage" {
		w.Write([]byte(`{"status":"approved"}`))
		return
	}
	a.mu.Lock()
	a.keys = append(a.keys, r.Header.Get("Idempotency-Key"))
	hold, before, delay := a.hold, a.before, a.delay
	a.before = nil
	a.mu.Unlock()
	time.Sleep(delay)
	if before != nil {
		before()
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part := func(name string, data []byte) {
		p, _ := form.CreateFormFile(name, name)
		p.Write(data)
	}
	trace, _ := json.Marshal(map[string]any{"version": 1, "photoId": hex.EncodeToString(random(16)), "key": photoKey,
		"name": hex.EncodeToString(random(32)), "picture": base64.StdEncoding.EncodeToString(jpeg), "fingerprintModel": "sscd-1", "fingerprint": []float64{0.5}})
	part("trace", trace)
	part("copy", signedJPEG)
	form.Close()
	w.Header().Set("Content-Type", form.FormDataContentType())
	if hold {
		w.Write(body.Bytes()[:body.Len()/2])
		w.(http.Flusher).Flush()
		a.arrived <- struct{}{}
		<-a.release
		return
	}
	w.Write(body.Bytes())
}

type copyRun struct {
	t               *testing.T
	bin, dir, photo string
	env             []string
	api             *copiesAPI
}

func newCopyRun(t *testing.T) *copyRun {
	r := &copyRun{t: t, bin: build(t), dir: t.TempDir(), api: &copiesAPI{arrived: make(chan struct{}, 1), release: make(chan struct{})}}
	srv := httptest.NewServer(r.api)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(r.api.release) })
	r.photo = filepath.Join(r.dir, "photo.jpg")
	os.WriteFile(r.photo, jpeg, 0o644)
	r.env = append(envFor(srv.URL, filepath.Join(r.dir, "state")), "LPS_RECORDS_DIR="+filepath.Join(r.dir, "records"), "LPS_RECORDS_KEY="+filepath.Join(r.dir, "records-key.pem"))
	if out, err := r.command("records", "key", "new", filepath.Join(r.dir, "records-key.pem")).CombinedOutput(); err != nil {
		t.Fatalf("key new: %v\n%s", err, out)
	}
	return r
}

func (r *copyRun) command(args ...string) *exec.Cmd {
	cmd := exec.Command(r.bin, args...)
	cmd.Env = r.env
	return cmd
}

func (r *copyRun) copies() (copies, records int) {
	a, _ := filepath.Glob(filepath.Join(r.dir, "*.out.jpg"))
	b, _ := filepath.Glob(filepath.Join(r.dir, "records", "*", "????????????????????????????????.json"))
	return len(a), len(b)
}

func TestKilledCopyThenRerunSendsSameKey(t *testing.T) {
	r := newCopyRun(t)
	r.api.set(func(a *copiesAPI) { a.hold = true })
	out := filepath.Join(r.dir, "a.out.jpg")
	first := r.command("copy", r.photo, "--for", "Dana", "-o", out)
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.api.arrived:
	case <-time.After(10 * time.Second):
		first.Process.Kill()
		t.Fatal("the request never arrived")
	}
	first.Process.Signal(syscall.SIGKILL)
	first.Wait()
	if c, n := r.copies(); c != 0 || n != 0 {
		t.Fatalf("a killed run left %d copies and %d records", c, n)
	}
	r.api.set(func(a *copiesAPI) { a.hold = false })
	if output, err := r.command("copy", r.photo, "--for", "Dana", "-o", out).CombinedOutput(); err != nil {
		t.Fatalf("rerun: %v\n%s", err, output)
	}
	if c, n := r.copies(); c != 1 || n != 1 {
		t.Fatalf("%d copies and %d records, want one of each", c, n)
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.keys) != 2 || r.api.keys[0] == "" || r.api.keys[0] != r.api.keys[1] {
		t.Fatalf("keys = %v, want the same key twice", r.api.keys)
	}
}

func TestCopyThatCannotBeWrittenKeepsItsRecord(t *testing.T) {
	r := newCopyRun(t)
	taken := filepath.Join(r.dir, "a.out.jpg")
	r.api.set(func(a *copiesAPI) { a.before = func() { os.WriteFile(taken, []byte("mine"), 0o644) } })
	if output, err := r.command("copy", r.photo, "--for", "Dana", "-o", taken).CombinedOutput(); err == nil {
		t.Fatalf("it wrote over a file: %s", output)
	}
	if data, _ := os.ReadFile(taken); string(data) != "mine" {
		t.Fatal("the file was replaced")
	}
	if _, n := r.copies(); n != 1 {
		t.Fatalf("%d records, want the copy's", n)
	}
	if output, err := r.command("copy", r.photo, "--for", "Dana", "-o", filepath.Join(r.dir, "b.out.jpg")).CombinedOutput(); err != nil {
		t.Fatalf("rerun: %v\n%s", err, output)
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.keys) != 2 || r.api.keys[0] != r.api.keys[1] {
		t.Fatalf("keys = %v, want the same key twice", r.api.keys)
	}
}

// Two copies of one new photo at once: the second waits for the first's photo key.
func TestTwoCopiesAtOnceShareOnePhotoKey(t *testing.T) {
	r := newCopyRun(t)
	r.api.set(func(a *copiesAPI) { a.delay = 500 * time.Millisecond })
	var wg sync.WaitGroup
	for _, who := range []string{"Dana", "Sam"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := r.command("copy", r.photo, "--for", who, "-o", filepath.Join(r.dir, who+".out.jpg")).CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", who, err, out)
			}
		}()
	}
	wg.Wait()
	photos, _ := filepath.Glob(filepath.Join(r.dir, "records", "*", "photo.json"))
	if c, n := r.copies(); len(photos) != 1 || c != 2 || n != 2 {
		t.Fatalf("%d photos, %d copies, %d records, want 1, 2 and 2", len(photos), c, n)
	}
}
