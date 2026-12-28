package cli

// Ways the CLI can hurt a user or an agent driving it:
//   - It spends a signature on a request the API will refuse: wrong type, too large, or an
//     output it cannot write.
//   - A rerun after a lost answer is billed again, or a "sign again" happens without the
//     caller asking for a new billed signature.
//   - The API key reaches stdout, stderr, argv, or a file.
//   - It overwrites the input, or overwrites an output without --force, or leaves a partial
//     file where the signed file should be.
//   - An agent cannot tell outcomes apart: exit codes or JSON fields drift from the table.
//   - It sends the key to a host that is not HTTPS.
//   - It refuses an output and names a flag the command does not take, so the caller cannot
//     fix the command.
//   - A request that never left the computer, or that the API refused before admission, counts
//     as a send, and the user is told that it may have been billed.
//   - A later message names the signed file by a path that means nothing from another folder.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubAuth has the shape of a real key, built at run time so no scanner mistakes it for one.
var stubAuth = "lps_live_" + strings.Repeat("0", 16) + "_" + strings.Repeat("s", 43)

var jpeg = []byte{0xff, 0xd8, 0xff, 0xe0, 'J', 'P', 'E', 'G'}
var signedJPEG = []byte{0xff, 0xd8, 0xff, 0xe1, 'S', 'I', 'G', 'N', 'E', 'D'}

type reply struct {
	status  int
	code    string
	body    []byte
	headers map[string]string
	hangUp  bool
	delay   time.Duration
}

type got struct {
	path   string
	header http.Header
	body   []byte
}

type fakeAPI struct {
	mu      sync.Mutex
	replies []reply
	got     []got
	srv     *httptest.Server
	before  func()
	// answer, when set, replies from what was asked, in place of replies.
	answer func(got) reply
}

func newAPI(t *testing.T, replies ...reply) *fakeAPI {
	f := &fakeAPI{replies: replies}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.got = append(f.got, got{r.URL.Path, r.Header.Clone(), body})
		rp := reply{status: 500, code: "out_of_replies"}
		if len(f.replies) > 0 {
			rp, f.replies = f.replies[0], f.replies[1:]
		}
		n := len(f.got)
		if f.answer != nil {
			rp = f.answer(f.got[n-1])
		}
		before := f.before
		f.before = nil
		f.mu.Unlock()
		if before != nil {
			before()
		}
		time.Sleep(rp.delay)
		if rp.hangUp {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		w.Header().Set("X-Request-Id", fmt.Sprintf("req-%d", n))
		for k, v := range rp.headers {
			w.Header().Set(k, v)
		}
		if rp.status == 0 {
			rp.status = 200
		}
		if rp.code != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rp.status)
			fmt.Fprintf(w, `{"error":{"code":%q,"message":"Stub %s."}}`, rp.code, rp.code)
			return
		}
		w.WriteHeader(rp.status)
		w.Write(rp.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) requests() []got {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]got(nil), f.got...)
}

type harness struct {
	t     *testing.T
	dir   string
	state string
	vars  map[string]string
	now   time.Time
	sleep func(ctx context.Context, d time.Duration) error
	tty   bool // stdout and stderr are a terminal
	// stdoutTTY and stderrTTY set each stream alone; tty sets both.
	stdoutTTY, stderrTTY bool
	stdout               bytes.Buffer
	stderr               bytes.Buffer
	// keyring, stdin, stdinTTY, and secret drive lps login; nil keyring means none.
	keyring  Keyring
	stdin    string
	stdinTTY bool
	secret   func(ctx context.Context, prompt string) (string, error)
	// ctx is what a signal ends; Background when nil.
	ctx context.Context
	// clockMu guards now while the fake API moves it, with a request in flight.
	clockMu sync.Mutex
}

func (h *harness) clock() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.now
}

func (h *harness) pass(d time.Duration) {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	h.now = h.now.Add(d)
}

func newHarness(t *testing.T, api *fakeAPI) *harness {
	h := &harness{t: t, dir: t.TempDir(), state: filepath.Join(t.TempDir(), "state"), now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.Local)}
	h.vars = map[string]string{
		"LENS_PROOF_SIGN_API_KEY": stubAuth,
		"LPS_STATE_DIR":           h.state,
	}
	// Without a fake API, point at a closed local port: a test must never reach production.
	h.vars["LPS_API_ORIGIN"] = "http://localhost:1"
	if api != nil {
		h.vars["LPS_API_ORIGIN"] = api.srv.URL
	}
	return h
}

func (h *harness) file(name string, data []byte) string {
	p := filepath.Join(h.dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) run(args ...string) int {
	h.stdout.Reset()
	h.stderr.Reset()
	sleep := h.sleep
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return Run(ctx, args, Env{
		Getenv:     func(k string) string { return h.vars[k] },
		Now:        h.clock,
		Sleep:      sleep,
		StdoutTTY:  h.tty || h.stdoutTTY,
		StderrTTY:  h.tty || h.stderrTTY,
		Stdout:     &h.stdout,
		Stderr:     &h.stderr,
		Stdin:      strings.NewReader(h.stdin),
		StdinTTY:   h.stdinTTY,
		ReadSecret: h.secret,
		Keyring:    h.keyring,
	})
}

func (h *harness) json() map[string]any {
	h.t.Helper()
	var m map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &m); err != nil {
		h.t.Fatalf("stdout is not one JSON object: %v\n%s", err, h.stdout.String())
	}
	return m
}

func (h *harness) noKeyLeak() {
	h.t.Helper()
	for name, out := range map[string]string{"stdout": h.stdout.String(), "stderr": h.stderr.String()} {
		if strings.Contains(out, "supersecretvalue") {
			h.t.Fatalf("API key printed to %s", name)
		}
	}
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestSignWritesOutputAndReportsJSON(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG, headers: map[string]string{
		"X-Lens-Starter-Remaining": "9",
	}})
	h := newHarness(t, api)
	in := h.file("photo.png", jpeg) // the name says PNG, the bytes are JPEG
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, h.stdout.String(), h.stderr.String())
	}
	h.noKeyLeak()
	m := h.json()
	wantOut := filepath.Join(h.dir, "2026-12-15_photo-signed.jpg")
	if m["ok"] != true || m["output"] != wantOut || m["contentType"] != "image/jpeg" || m["requestId"] != "req-1" {
		t.Fatalf("json = %v", m)
	}
	if m["starterRemaining"] != float64(9) {
		t.Fatalf("starterRemaining = %v", m["starterRemaining"])
	}
	data, _ := os.ReadFile(wantOut)
	if !bytes.Equal(data, signedJPEG) {
		t.Fatalf("output = %q", data)
	}
	r := api.requests()[0]
	if r.path != "/v1/sign" || r.header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(r.body, jpeg) {
		t.Fatalf("request = %s %s %q", r.path, r.header.Get("Content-Type"), r.body)
	}
	if r.header.Get("Idempotency-Key") == "" || r.header.Get("Idempotency-Key") != m["idempotencyKey"] {
		t.Fatalf("Idempotency-Key %q vs reported %v", r.header.Get("Idempotency-Key"), m["idempotencyKey"])
	}
	if entries, _ := filepath.Glob(filepath.Join(h.state, "*.json")); len(entries) != 1 {
		t.Fatalf("journal has %d entries after a written output, want 1 kept for reruns", len(entries))
	}
	leftovers, _ := filepath.Glob(filepath.Join(h.dir, ".lps-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}

func TestSignHumanModePrintsOnlyPathOnStdout(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	out := filepath.Join(h.dir, "out.jpg")
	if code := h.run("sign", in, "-o", out); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if strings.TrimSpace(h.stdout.String()) != out {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
}

func TestPreflightRefusalsSendNothing(t *testing.T) {
	api := newAPI(t)
	h := newHarness(t, api)
	big := make([]byte, 10_000_001)
	copy(big, jpeg)
	ftypM4A := binary.BigEndian.AppendUint32(nil, 20)
	ftypM4A = append(ftypM4A, "ftypM4A \x00\x00\x00\x00isom"...)
	cases := []struct {
		name string
		args func() []string
		exit int
		code string
	}{
		{"unrecognized bytes", func() []string { return []string{"sign", h.file("x.jpg", []byte("hello")), "--json"} }, 5, "unrecognized_file"},
		{"audio in an mp4 box", func() []string { return []string{"sign", h.file("x.mp4", ftypM4A), "--json"} }, 5, "unrecognized_file"},
		{"too large", func() []string { return []string{"sign", h.file("big.jpg", big), "--json"} }, 5, "file_too_large"},
		{"missing input", func() []string { return []string{"sign", filepath.Join(h.dir, "nope.jpg"), "--json"} }, 5, "input_unreadable"},
		{"output exists", func() []string {
			return []string{"sign", h.file("a.jpg", jpeg), "-o", h.file("exists.jpg", []byte("keep")), "--json"}
		}, 5, "output_exists"},
		{"output is input even with force", func() []string {
			in := h.file("same.jpg", jpeg)
			return []string{"sign", in, "-o", in, "--force", "--json"}
		}, 5, "output_is_input"},
		{"output dir missing", func() []string {
			return []string{"sign", h.file("a.jpg", jpeg), "-o", filepath.Join(h.dir, "no", "such", "out.jpg"), "--json"}
		}, 5, "output_unwritable"},
		{"bad ai source", func() []string { return []string{"sign", h.file("a.jpg", jpeg), "--ai-source", "made_up", "--json"} }, 2, "usage"},
		{"oversight without source", func() []string {
			return []string{"sign", h.file("a.jpg", jpeg), "--ai-oversight", "prompt_guided", "--json"}
		}, 2, "usage"},
		{"bad idempotency key", func() []string {
			return []string{"sign", h.file("a.jpg", jpeg), "--idempotency-key", "has space", "--json"}
		}, 2, "usage"},
		{"two inputs", func() []string { return []string{"sign", h.file("a.jpg", jpeg), h.file("b.jpg", jpeg), "--json"} }, 2, "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := h.run(tc.args()...)
			if code != tc.exit {
				t.Fatalf("exit %d, want %d\n%s\n%s", code, tc.exit, h.stdout.String(), h.stderr.String())
			}
			if m := h.json(); errCode(m) != tc.code || m["ok"] != false || m["exitCode"] != float64(tc.exit) {
				t.Fatalf("json = %v", m)
			}
			if data, err := os.ReadFile(filepath.Join(h.dir, "exists.jpg")); err == nil && string(data) != "keep" {
				t.Fatal("existing output overwritten")
			}
		})
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("preflight refusals sent %d requests", n)
	}
}

func TestKeyAndOriginChecks(t *testing.T) {
	api := newAPI(t)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)

	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	if code := h.run("sign", in, "--json"); code != 3 || errCode(h.json()) != "missing_api_key" {
		t.Fatalf("missing key: exit %d %s", code, h.stdout.String())
	}

	for _, bad := range []string{"not a key supersecretvalue", "lps_", "lps_live_k1_supersecretvalue", stubAuth + "x"} {
		h.vars["LENS_PROOF_SIGN_API_KEY"] = bad
		if code := h.run("usage", "--json"); code != 3 || errCode(h.json()) != "malformed_api_key" {
			t.Fatalf("malformed key %q: exit %d %s", bad, code, h.stdout.String())
		}
		if strings.Contains(h.stdout.String()+h.stderr.String(), bad) {
			t.Fatalf("malformed key echoed: %s", h.stdout.String())
		}
	}

	h.vars["LENS_PROOF_SIGN_API_KEY"] = stubAuth
	for _, origin := range []string{"http://sign-api.example.com", "https://user:pw@sign-api.example.com", "https://sign-api.example.com/v1", "ftp://x",
		"http://localhost.example.com", "http://127.0.0.1.nip.io", "http://[::ffff:8.8.8.8]", "http://0x7f000001"} {
		h.vars["LPS_API_ORIGIN"] = origin
		if code := h.run("usage", "--json"); code != 2 || errCode(h.json()) != "invalid_origin" {
			t.Fatalf("origin %q: exit %d %s", origin, code, h.stdout.String())
		}
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}
}

func TestDryRunNeedsNoKeyAndSendsNothing(t *testing.T) {
	api := newAPI(t)
	h := newHarness(t, api)
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	in := h.file("clip.jpg", jpeg)
	if code := h.run("sign", in, "--dry-run", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	m := h.json()
	if m["ok"] != true || m["dryRun"] != true || m["contentType"] != "image/jpeg" {
		t.Fatalf("json = %v", m)
	}
	if len(api.requests()) != 0 {
		t.Fatal("dry run sent a request")
	}
	leftovers, _ := filepath.Glob(filepath.Join(h.dir, ".lps-*"))
	if len(leftovers) != 0 {
		t.Fatalf("dry run left %v", leftovers)
	}
}

func TestAIDisclosureHeaders(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--ai-source", "trained_algorithmic_media", "--ai-oversight", "human_validated", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	r := api.requests()[0]
	if r.header.Get("X-Lens-AI-Source") != "trained_algorithmic_media" || r.header.Get("X-Lens-AI-Oversight") != "human_validated" {
		t.Fatalf("headers = %v", r.header)
	}
}

func TestRerunAfterLostAnswerReusesKey(t *testing.T) {
	// Five hang-ups exhaust the retries, so the first run ends with no answer. The rerun of
	// the same file must send the same key, so a signature the API billed is replayed free.
	api := newAPI(t,
		append(lostAnswer(), reply{body: signedJPEG})...,
	)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 6 || errCode(h.json()) != "network_error" {
		t.Fatalf("first run: exit %d %s", code, h.stdout.String())
	}
	first := h.json()["idempotencyKey"]
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("rerun: exit %d %s", code, h.stdout.String())
	}
	m := h.json()
	if m["idempotencyKey"] != first || m["idempotencyKeyReused"] != true {
		t.Fatalf("rerun key %v (reused %v), first %v", m["idempotencyKey"], m["idempotencyKeyReused"], first)
	}
	keys := map[string]bool{}
	for _, r := range api.requests() {
		if r.path == "/v1/sign" {
			keys[r.header.Get("Idempotency-Key")] = true
		}
	}
	if len(keys) != 1 {
		t.Fatalf("keys across runs = %v", keys)
	}
	// A rerun the same day still sends the same key: the API replays it free or refuses it.
	api.replies = []reply{{body: signedJPEG}} // the first run learned "approved", so no usage call
	if code := h.run("sign", in, "--json", "--force"); code != 0 || h.json()["idempotencyKey"] != first {
		t.Fatalf("same-day rerun: exit %d %v", code, h.json())
	}
	// The next day the API would treat the key as new and bill it, so the CLI sends nothing.
	sent := len(api.requests())
	h.now = h.now.Add(30 * time.Hour)
	if code := h.run("sign", in, "--json", "--force"); code != 7 || errCode(h.json()) != "needs_new_key" || len(api.requests()) != sent {
		t.Fatalf("next-day rerun: exit %d %v, %d requests", code, h.json(), len(api.requests())-sent)
	}
	api.replies = []reply{{body: signedJPEG}}
	if code := h.run("sign", in, "--json", "--force", "--new-key"); code != 0 || h.json()["idempotencyKey"] == first {
		t.Fatalf("--new-key: exit %d %v", code, h.json())
	}
}

func TestRefusalBeforeAdmissionKeepsKey(t *testing.T) {
	// The first run may have been billed. A 403 on the rerun comes before the API reads the
	// key, so the third run must still send the first key and get the free replay.
	lost := lostAnswer()
	for _, refusal := range []reply{{status: 403, code: "key_expired"}, {status: 401, code: "unauthorized"}, {status: 403, code: "customer_paused"}} {
		api := newAPI(t, append(append(lost, refusal), reply{body: signedJPEG})...)
		h := newHarness(t, api)
		in := h.file("a.jpg", jpeg)
		h.run("sign", in, "--json")
		h.run("sign", in, "--json")
		if code := h.run("sign", in, "--json"); code != 0 {
			t.Fatalf("%s: third run exit %d %s", refusal.code, code, h.stdout.String())
		}
		keys := map[string]bool{}
		for _, r := range api.requests() {
			if r.path == "/v1/sign" {
				keys[r.header.Get("Idempotency-Key")] = true
			}
		}
		if len(keys) != 1 {
			t.Fatalf("%s: keys across runs = %v", refusal.code, keys)
		}
	}
}

func TestStarterFileIsNotSignedAgainSilently(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG, headers: map[string]string{"X-Lens-Starter-Remaining": "9"}})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if code := h.run("sign", in, "--json", "--force"); code != 7 || errCode(h.json()) != "needs_new_key" || len(api.requests()) != 1 {
		t.Fatalf("starter rerun: exit %d %v, %d requests", code, h.json(), len(api.requests()))
	}
}

func TestUnwritableJournalSendsNothing(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	h.vars["LPS_STATE_DIR"] = h.file("not-a-dir", []byte("x"))
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 2 || errCode(h.json()) != "journal_unavailable" || len(api.requests()) != 0 {
		t.Fatalf("exit %d %v, %d requests", code, h.json(), len(api.requests()))
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		// /usr is owned by root with mode 0755: not writable by others, but another user owns it.
		h.vars["LPS_STATE_DIR"] = "/usr"
		if code := h.run("sign", in, "--json"); code != 2 || errCode(h.json()) != "journal_unavailable" || len(api.requests()) != 0 {
			t.Fatalf("sign with /usr state dir: exit %d %v, %d requests", code, h.json(), len(api.requests()))
		}
	}
}

func TestUsedKeyNeedsExplicitNewKey(t *testing.T) {
	api := newAPI(t, append(lostAnswer(),
		reply{status: 409, code: "idempotency_key_used"},
		reply{status: 409, code: "idempotency_key_used"},
		reply{body: signedJPEG})...)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	h.run("sign", in, "--json")
	key := h.json()["idempotencyKey"]
	if code := h.run("sign", in, "--json"); code != 7 || errCode(h.json()) != "idempotency_key_used" {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if !strings.Contains(h.json()["error"].(map[string]any)["hint"].(string), "--new-key") {
		t.Fatalf("hint does not name --new-key: %v", h.json())
	}
	// Without --new-key the CLI keeps the spent key and never mints one on its own.
	if code := h.run("sign", in, "--json"); code != 7 || h.json()["idempotencyKey"] != key {
		t.Fatalf("second refusal: exit %d %v", code, h.json())
	}
	if code := h.run("sign", in, "--json", "--new-key"); code != 0 || h.json()["idempotencyKey"] == key {
		t.Fatalf("--new-key: exit %d %v", code, h.json())
	}
}

func TestCallerSuppliedKeyIsSentAsIs(t *testing.T) {
	api := newAPI(t, approvedUsage, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--idempotency-key", "job-42", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if api.requests()[1].header.Get("Idempotency-Key") != "job-42" {
		t.Fatal("caller key not sent")
	}
}

func TestAPIErrorsMapToExitCodes(t *testing.T) {
	cases := []struct {
		r    reply
		exit int
	}{
		{reply{status: 401, code: "unauthorized"}, 3},
		{reply{status: 401, code: "key_revoked"}, 3},
		{reply{status: 402, code: "insufficient_credits"}, 4},
		{reply{status: 402, code: "billing_hold"}, 4},
		{reply{status: 402, code: "credit_limit_reached", headers: map[string]string{"Retry-After": "86400"}}, 4},
		{reply{status: 403, code: "customer_paused"}, 4},
		{reply{status: 409, code: "idempotency_replay_limit"}, 7},
		{reply{status: 415, code: "type_mismatch"}, 5},
		{reply{status: 400, code: "ai_disclosure_required"}, 5},
		{reply{status: 429, code: "trial_daily_cap", headers: map[string]string{"Retry-After": "7200"}}, 6},
	}
	for _, tc := range cases {
		t.Run(tc.r.code, func(t *testing.T) {
			api := newAPI(t, tc.r)
			h := newHarness(t, api)
			in := h.file("a.jpg", jpeg)
			if code := h.run("sign", in, "--json"); code != tc.exit {
				t.Fatalf("exit %d, want %d: %s", code, tc.exit, h.stdout.String())
			}
			m := h.json()
			e := m["error"].(map[string]any)
			if e["code"] != tc.r.code || e["status"] != float64(tc.r.status) || e["requestId"] != "req-1" {
				t.Fatalf("error = %v", e)
			}
			if ra := tc.r.headers["Retry-After"]; ra != "" && fmt.Sprint(e["retryAfterSeconds"]) != ra {
				t.Fatalf("retryAfterSeconds = %v, want %s", e["retryAfterSeconds"], ra)
			}
			h.noKeyLeak()
		})
	}
}

func TestOutputMustBeTheSignedType(t *testing.T) {
	api := newAPI(t, reply{body: []byte("<html>proxy page</html>")})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	out := filepath.Join(h.dir, "out.jpg")
	if code := h.run("sign", in, "-o", out, "--json"); code != 6 || errCode(h.json()) != "unexpected_response" {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("wrote a file that is not the signed type")
	}
	if entries, _ := filepath.Glob(filepath.Join(h.state, "*.json")); len(entries) != 1 {
		t.Fatal("journal entry dropped after an unusable answer, so a rerun would bill again")
	}
}

func TestValidate(t *testing.T) {
	report := `{"manifests":[{"label":"urn:c2pa:1","validationResults":{"success":[{"code":"claimSignature.validated"}],"informational":[],"failure":[{"code":"signingCredential.untrusted"}]}}]}`
	t.Run("report", func(t *testing.T) {
		api := newAPI(t, reply{body: []byte(report)})
		h := newHarness(t, api)
		in := h.file("a.jpg", signedJPEG)
		if code := h.run("validate", in, "--json"); code != 0 {
			t.Fatalf("exit %d %s", code, h.stdout.String())
		}
		m := h.json()
		mf := m["manifests"].([]any)[0].(map[string]any)
		if mf["label"] != "urn:c2pa:1" || fmt.Sprint(mf["failure"]) != "[signingCredential.untrusted]" {
			t.Fatalf("manifests = %v", m["manifests"])
		}
		if _, ok := m["report"]; ok {
			t.Fatal("the full report is in the default JSON; it belongs behind --full")
		}
		if r := api.requests()[0]; r.path != "/v1/validate" || r.header.Get("Idempotency-Key") != "" {
			t.Fatalf("validate request = %s key=%q", r.path, r.header.Get("Idempotency-Key"))
		}
	})
	t.Run("fail on failure codes", func(t *testing.T) {
		api := newAPI(t, reply{body: []byte(report)})
		h := newHarness(t, api)
		if code := h.run("validate", h.file("a.jpg", signedJPEG), "--fail-on-failure"); code != 10 {
			t.Fatalf("exit %d", code)
		}
		s := h.stdout.String()
		if strings.Contains(strings.ToLower(s), "verified") || strings.Contains(strings.ToLower(s), "authentic") {
			t.Fatalf("validate text makes a claim: %s", s)
		}
		for _, want := range []string{"claimSignature.validated", "signingCredential.untrusted"} {
			if !strings.Contains(s, want) {
				t.Fatalf("human validate output on stdout does not list %s:\n%s", want, s)
			}
		}
	})
	t.Run("full", func(t *testing.T) {
		api := newAPI(t, reply{body: []byte(report)})
		h := newHarness(t, api)
		if code := h.run("validate", h.file("a.jpg", signedJPEG), "--full", "--json"); code != 0 {
			t.Fatalf("exit %d %s", code, h.stdout.String())
		}
		if _, ok := h.json()["report"].(map[string]any); !ok {
			t.Fatal("--full did not include the report")
		}
	})
	t.Run("no credentials", func(t *testing.T) {
		api := newAPI(t, reply{status: 422, code: "no_credentials"})
		h := newHarness(t, api)
		if code := h.run("validate", h.file("a.jpg", jpeg), "--json"); code != 9 || errCode(h.json()) != "no_credentials" {
			t.Fatalf("exit %d %s", code, h.stdout.String())
		}
	})
	t.Run("save report", func(t *testing.T) {
		api := newAPI(t, reply{body: []byte(report)})
		h := newHarness(t, api)
		path := filepath.Join(h.dir, "report.json")
		if code := h.run("validate", h.file("a.jpg", signedJPEG), "--report", path); code != 0 {
			t.Fatalf("exit %d %s", code, h.stderr.String())
		}
		if data, _ := os.ReadFile(path); string(data) != report {
			t.Fatalf("report file = %q", data)
		}
	})
	t.Run("a refused output is answered with the flag that set its path", func(t *testing.T) {
		h := newHarness(t, nil)
		in := h.file("a.jpg", signedJPEG)
		old := h.file("old.json", []byte("keep"))
		for _, set := range []struct{ command, flag string }{{"validate", "--report"}, {"sign", "-o"}} {
			for code, path := range map[string]string{"output_exists": old, "output_is_input": in, "output_unwritable": filepath.Join(h.dir, "no", "out.json")} {
				h.run(set.command, in, "--json", set.flag, path)
				m := h.json()
				if e, _ := m["error"].(map[string]any); errCode(m) != code || !strings.Contains(fmt.Sprint(e["hint"]), set.flag) {
					t.Errorf("%s %s: %v", set.command, code, e)
				}
			}
		}
	})
}

func TestUsage(t *testing.T) {
	body := `{"orgId":"org_01TRIAL","status":"trial","limits":null,"usedThisMinute":0,"usedToday":1,"admittedThisMonth":1,"signedThisMonth":1,"includedMonthly":null,"warnings":[],"hold":null,"days":[],"starterRemaining":9}`
	api := newAPI(t, reply{body: []byte(body)})
	h := newHarness(t, api)
	if code := h.run("usage", "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	m := h.json()
	usageMap := m["usage"].(map[string]any)
	if usageMap["status"] != "trial" || usageMap["orgId"] != "org_01TRIAL" {
		t.Fatalf("json = %v", m)
	}
	if r := api.requests()[0]; r.path != "/v1/usage" || len(r.body) != 0 {
		t.Fatalf("usage request = %s body %q", r.path, r.body)
	}
	api.replies = []reply{{body: []byte(body)}}
	if code := h.run("usage"); code != 0 || !strings.Contains(h.stdout.String(), "Organization: org_01TRIAL") || !strings.Contains(h.stdout.String(), "Starter signatures left: 9") {
		t.Fatalf("human usage: exit %d, stdout %q", code, h.stdout.String())
	}
	// An older server that omits orgId still works and prints no empty Organization line.
	older := `{"status":"approved","limits":{"perMinute":30,"perDay":1500,"monthlyCreditLimit":null},"usedThisMinute":0,"usedToday":0,"admittedThisMonth":0,"signedThisMonth":0,"includedMonthly":0,"warnings":[],"hold":null,"days":[]}`
	api.replies = []reply{{body: []byte(older)}}
	if code := h.run("usage"); code != 0 || strings.Contains(h.stdout.String(), "Organization:") {
		t.Fatalf("older usage: exit %d, stdout %q", code, h.stdout.String())
	}
}

func TestFormatsAndHelpWorkOffline(t *testing.T) {
	h := newHarness(t, nil)
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	if code := h.run("formats", "--json"); code != 0 {
		t.Fatalf("formats exit %d", code)
	}
	if n := len(h.json()["formats"].([]any)); n != 10 {
		t.Fatalf("formats = %d", n)
	}
	for _, args := range [][]string{{"--help"}, {"help"}, {"sign", "--help"}, {"--version"}} {
		if code := h.run(args...); code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, h.stderr.String())
		}
	}
	if code := h.run("frobnicate"); code != 2 {
		t.Fatalf("unknown command exit %d", code)
	}
}

func TestHelpWithJSONPrintsOnlyTheHelp(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("sign", "--json", "--help"); code != 0 || h.stdout.String() != signHelp {
		t.Fatalf("exit %d, stdout %q", code, h.stdout.String())
	}
}

func TestNonPositiveTimeoutSendsNothing(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	for _, d := range []string{"0", "-1s"} {
		if code := h.run("sign", in, "--timeout", d, "--json"); code != 2 || errCode(h.json()) != "usage" {
			t.Fatalf("--timeout %s: exit %d %s", d, code, h.stdout.String())
		}
	}
	if len(api.requests()) != 0 {
		t.Fatalf("sent %d requests", len(api.requests()))
	}
	if entries, _ := os.ReadDir(h.state); len(entries) != 0 {
		t.Fatalf("journal has %d entries though nothing was sent", len(entries))
	}
}

func TestRedirectIsRefusedNotRetriedLater(t *testing.T) {
	api := newAPI(t, reply{status: 302, headers: map[string]string{"Location": "https://elsewhere.example/v1/sign"}})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 5 || errCode(h.json()) != "redirect_refused" {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
}

func TestStarterStopsRetryingAfterALostAnswer(t *testing.T) {
	// A starter workspace bills every admitted request, so a retry after a lost answer
	// could spend a second starter signature. The CLI asks the free usage endpoint first.
	api := newAPI(t, reply{hangUp: true}, reply{body: []byte(`{"status":"trial","starterRemaining":8}`)}, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 7 || errCode(h.json()) != "network_error" {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	var paths []string
	for _, r := range api.requests() {
		paths = append(paths, r.path)
	}
	if strings.Join(paths, " ") != "/v1/sign /v1/usage" {
		t.Fatalf("requests = %v", paths)
	}
	if hint := h.json()["error"].(map[string]any)["hint"].(string); !strings.Contains(hint, "starter") {
		t.Fatalf("hint does not mention the starter workspace: %q", hint)
	}
	// Rerunning the same command must not spend another starter signature.
	if code := h.run("sign", in, "--json"); code != 7 || errCode(h.json()) != "needs_new_key" || len(api.requests()) != 2 {
		t.Fatalf("starter rerun: exit %d %v, %d requests", code, h.json(), len(api.requests()))
	}
}

func TestUsageFailingTooStopsAndTheRerunReplays(t *testing.T) {
	// During an outage the usage check fails as well, so the CLI cannot tell a starter
	// workspace (bills every request) from an approved organization. It stops rather than
	// spend, the hint makes no starter claim, and the rerun sends the same key, which an
	// approved organization gets as a free replay. (Decided 2026-12-15: fail closed.)
	api := newAPI(t, reply{hangUp: true}, reply{hangUp: true}, approvedUsage, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 6 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	first := h.json()["idempotencyKey"]
	if hint, _ := h.json()["error"].(map[string]any)["hint"].(string); strings.Contains(hint, "This is a starter workspace") {
		t.Fatalf("hint claims a starter workspace: %q", hint)
	}
	if code := h.run("sign", in, "--json"); code != 0 || h.json()["idempotencyKey"] != first {
		t.Fatalf("rerun: exit %d %v", code, h.json())
	}
}

func TestApprovedOrgStillRetriesAfterALostAnswer(t *testing.T) {
	api := newAPI(t, reply{hangUp: true}, reply{body: []byte(`{"status":"approved"}`)}, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if n := len(api.requests()); n != 3 {
		t.Fatalf("%d requests, want sign, usage, sign", n)
	}
}

func TestGoLogOutputIsRedacted(t *testing.T) {
	// GODEBUG=http2debug=2 makes net/http log the Authorization header through package log.
	api := newAPI(t, reply{status: 503, code: "server_busy"}, reply{body: signedJPEG})
	h := newHarness(t, api)
	h.sleep = func(ctx context.Context, d time.Duration) error {
		log.Printf("http2: encoding header authorization = Bearer %s", stubAuth)
		return ctx.Err()
	}
	in := h.file("a.jpg", jpeg)
	h.run("sign", in) // not --json: under --json the log is dropped (TestJSONRunKeepsStderrEmpty...)
	if strings.Contains(h.stderr.String(), stubAuth) || !strings.Contains(h.stderr.String(), "http2: encoding header") {
		t.Fatalf("log output not routed through the redactor: %q", h.stderr.String())
	}
}

// lostAnswer is one run of an approved organization whose answer never arrives: five hang-ups,
// with the usage check the first one triggers.
var approvedUsage = reply{body: []byte(`{"status":"approved"}`)}

func lostAnswer() []reply {
	return []reply{{hangUp: true}, {body: []byte(`{"status":"approved"}`)}, {hangUp: true}, {hangUp: true}, {hangUp: true}, {hangUp: true}}
}

func TestJSONModeWritesNothingToStderr(t *testing.T) {
	// The harness sets LPS_API_ORIGIN, which prints a notice, and the 503 makes a retry notice.
	api := newAPI(t, reply{status: 503, code: "server_busy"}, reply{body: signedJPEG, headers: map[string]string{"X-Lens-Warnings": "invoice_due_soon"}})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		t.Fatalf("stderr in --json mode: %q", h.stderr.String())
	}
	notices := fmt.Sprint(h.json()["notices"])
	if !strings.Contains(notices, "retrying") || !strings.Contains(notices, "LPS_API_ORIGIN") {
		t.Fatalf("notices = %s", notices)
	}
}

func TestWarningsReadAsSentences(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG, headers: map[string]string{"X-Lens-Warnings": "limit_near,invoice_due_soon"}})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in); code != 0 {
		t.Fatalf("exit %d %s", code, h.stderr.String())
	}
	s := h.stderr.String()
	if strings.Contains(s, "invoice_due_soon") || !strings.Contains(s, "invoice") || !strings.Contains(s, "80%") {
		t.Fatalf("warnings not in words: %q", s)
	}
}

func TestSignedCopyKeepsTheInputPermissions(t *testing.T) {
	// A private input must not come back as a world-readable signed copy.
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	os.Chmod(in, 0o600)
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	fi, err := os.Stat(h.json()["output"].(string))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("output mode %v, err %v; want 0600 like the input", fi.Mode().Perm(), err)
	}
}

func TestBytesAlwaysMeansTheOutputSize(t *testing.T) {
	h := newHarness(t, nil)
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--dry-run", "--json"); code != 0 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	m := h.json()
	if _, ok := m["bytes"]; ok || m["inputBytes"] != float64(len(jpeg)) {
		t.Fatalf("dry run = %v; want inputBytes and no bytes", m)
	}
}

func TestUnknownCommandAnswersInJSON(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("frobnicate", "--json"); code != 2 || errCode(h.json()) != "unknown_command" || h.stderr.Len() != 0 {
		t.Fatalf("exit %d stdout %q stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestNeedsNewKeyNamesThePreviousKey(t *testing.T) {
	api := newAPI(t, lostAnswer()...)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	h.run("sign", in, "--json")
	first := h.json()["idempotencyKey"].(string)
	h.now = h.now.Add(30 * time.Hour)
	if code := h.run("sign", in, "--json"); code != 7 {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	e := h.json()["error"].(map[string]any)
	if e["previousIdempotencyKey"] != first {
		t.Fatalf("error = %v", e)
	}
	if exit := h.run("sign", in, "--idempotency-key", first, "--json"); exit != exitNeedsNewKey || strings.Contains(e["hint"].(string), "--idempotency-key") {
		t.Fatalf("lps does not send so old a key (exit %d), so the hint does not offer it: %v", exit, e["hint"])
	}
}

func TestTryLaterHintNamesTheKeyForStatelessReruns(t *testing.T) {
	api := newAPI(t, lostAnswer()...)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	h.run("sign", in, "--json")
	m := h.json()
	if hint := m["error"].(map[string]any)["hint"].(string); !strings.Contains(hint, "--idempotency-key "+m["idempotencyKey"].(string)) {
		t.Fatalf("hint = %q", hint)
	}
}

func TestOutputDirFromTheEnvironment(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	dir := t.TempDir()
	h.vars["LPS_OUTPUT_DIR"] = dir
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	want := filepath.Join(dir, "2026-12-15_a-signed.jpg")
	if out := h.json()["output"]; out != want {
		t.Fatalf("output %v, want %s", out, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatal(err)
	}
}

func TestOutputFlagWinsOverOutputDir(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG})
	h := newHarness(t, api)
	h.vars["LPS_OUTPUT_DIR"] = t.TempDir()
	want := filepath.Join(h.dir, "mine.jpg")
	if code := h.run("sign", h.file("a.jpg", jpeg), "-o", want, "--json"); code != 0 || h.json()["output"] != want {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestMissingOutputDirRefusesBeforeSending(t *testing.T) {
	// A typo must not send a billed request and then fail to write the result.
	api := newAPI(t)
	h := newHarness(t, api)
	h.vars["LPS_OUTPUT_DIR"] = filepath.Join(h.dir, "no-such-folder")
	if code := h.run("sign", h.file("a.jpg", jpeg), "--json"); code != 2 || errCode(h.json()) != "output_dir_missing" || len(api.requests()) != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestAFinalRefusalDoesNotEraseAnEarlierMaybeBilledAttempt(t *testing.T) {
	// Found by review: the first attempt may have been admitted (a 500, or a dropped
	// connection after the upload), then the last attempt is refused before admission and
	// cannot be retried in time. Recording only the last attempt cleared the exposure, so a
	// rerun the next day reused the key after the API had expired it, and was billed again.
	// The stub serves /v1/usage and /v1/sign from one queue: after a maybe-billed attempt the
	// CLI asks usage which workspace this is before it retries.
	ra := map[string]string{"Retry-After": "3600"}
	approved := reply{body: []byte(`{"status":"approved"}`)}
	for name, replies := range map[string][]reply{
		"500 then 503":     {{status: 500, code: "internal_error"}, approved, {status: 503, code: "server_busy", headers: map[string]string{"Retry-After": "120"}}},
		"drop then 429":    {{hangUp: true}, approved, {status: 429, code: "rate_limited_per_minute", headers: ra}},
		"drop then 409":    {{hangUp: true}, approved, {status: 409, code: "idempotency_key_in_use", headers: ra}},
		"409 in use alone": {{status: 409, code: "idempotency_key_in_use", headers: ra}},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, replies...)
			h := newHarness(t, api)
			in := h.file("photo.jpg", jpeg)
			if code := h.run("sign", in, "--json"); code != 6 {
				t.Fatalf("first run: exit %d %s", code, h.stdout.String())
			}
			sent := len(api.requests())
			if got := errCode(h.json()); got != replies[len(replies)-1].code {
				t.Fatalf("first run ended on %q, want the scripted %q (the stub ran out)", got, replies[len(replies)-1].code)
			}
			h.now = h.now.Add(30 * time.Hour)
			if code := h.run("sign", in, "--json"); code != 7 || errCode(h.json()) != "needs_new_key" || len(api.requests()) != sent {
				t.Fatalf("next-day rerun: exit %d %v, %d new requests", code, h.json(), len(api.requests())-sent)
			}
		})
	}
}

func TestOneOriginHasOneSpelling(t *testing.T) {
	// Found by review: the journal and the keychain are keyed by origin, so a rerun under
	// another spelling of the same origin minted a new key and was billed again.
	for _, tc := range []struct{ raw, want string }{
		{"https://Sign-API.LensProof.app", "https://sign-api.lensproof.app"},
		{"https://sign-api.lensproof.app:443", "https://sign-api.lensproof.app"},
		{"https://sign-api.lensproof.app:443/", "https://sign-api.lensproof.app"},
		{"HTTPS://sign-api.lensproof.app", "https://sign-api.lensproof.app"},
		{"http://LOCALHOST:80", "http://localhost"},
		{"http://localhost:8080", "http://localhost:8080"},
		{"https://example.com:8443", "https://example.com:8443"},
		{"http://[::1]:80", "http://[::1]"},
		{"http://[0:0:0:0:0:0:0:1]:8080", "http://[::1]:8080"},
		{"http://[0::1]", "http://[::1]"},
		{"https://sign-api.lensproof.app.", "https://sign-api.lensproof.app"},
	} {
		c := &cmd{asJSON: true, env: Env{Getenv: func(k string) string {
			if k == originEnv {
				return tc.raw
			}
			return ""
		}}}
		got, f := c.origin()
		if f != nil || got != tc.want {
			t.Errorf("%s: origin %q (failure %v), want %q", tc.raw, got, f, tc.want)
		}
	}
}

func TestUnknownWorkspaceDoesNotRetryAMaybeBilledSend(t *testing.T) {
	// Found by review: a starter workspace bills every request. When the usage check fails
	// too, the CLI cannot tell, so it must not retry a send that may have been billed.
	api := newAPI(t, reply{hangUp: true}, reply{status: 503, code: "unavailable"}, reply{body: signedJPEG, headers: map[string]string{"X-Lens-Starter-Remaining": "3"}})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	code := h.run("sign", in, "--json")
	signs := 0
	for _, r := range api.requests() {
		if r.path == "/v1/sign" {
			signs++
		}
	}
	if code != 6 || signs != 1 {
		t.Fatalf("exit %d, %d sign requests, want exit 6 and 1: %s", code, signs, h.stdout.String())
	}
}

func TestOversizedSuccessIsNotChangeTheRequest(t *testing.T) {
	// Found by review: a 200 over the size cap may be a billed signature, so "change the
	// request before trying again" is wrong advice, and the key must be kept as maybe billed.
	api := newAPI(t, reply{body: bytes.Repeat([]byte{0xff}, 64<<20+1)})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 1 || errCode(h.json()) != "response_too_large" {
		t.Fatalf("exit %d %v", code, h.json())
	}
	if hint, _ := h.json()["error"].(map[string]any)["hint"].(string); strings.Contains(hint, "Change the request") || !strings.Contains(hint, originEnv) {
		t.Fatalf("hint = %q", hint)
	}
	h.now = h.now.Add(30 * time.Hour)
	sent := len(api.requests())
	if code := h.run("sign", in, "--json"); code != 7 || len(api.requests()) != sent {
		t.Fatalf("next-day rerun: exit %d, %d new requests", code, len(api.requests())-sent)
	}
}

func TestRelativeStateDirIsRefused(t *testing.T) {
	// Found by review: a relative state folder is a different journal from each working
	// directory, so a rerun from another folder minted a new key.
	api := newAPI(t)
	h := newHarness(t, api)
	h.vars["LPS_STATE_DIR"] = ".lps-state"
	in := h.file("photo.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 2 || errCode(h.json()) != "journal_unavailable" || len(api.requests()) != 0 {
		t.Fatalf("exit %d %v, %d requests", code, h.json(), len(api.requests()))
	}
	if msg, _ := h.json()["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "absolute") {
		t.Fatalf("message = %q", msg)
	}
}

func TestRerunAfterAnUnknownWorkspaceAsksBeforeSending(t *testing.T) {
	// A run stopped because usage failed too: the send may have been billed and the CLI never
	// learned the workspace. The skill tells agents to rerun on exit 6. That rerun must learn
	// the workspace before it sends, because a starter workspace bills the same key again.
	starterUsage := reply{body: []byte(`{"status":"trial"}`)}
	api := newAPI(t, reply{hangUp: true}, reply{status: 503, code: "unavailable"}, starterUsage, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 6 {
		t.Fatalf("first run: exit %d %s", code, h.stdout.String())
	}
	code := h.run("sign", in, "--json")
	signs := 0
	for _, r := range api.requests() {
		if r.path == "/v1/sign" {
			signs++
		}
	}
	if code != 7 || signs != 1 {
		t.Fatalf("starter rerun: exit %d, %d sign requests, want exit 7 and 1: %s", code, signs, h.stdout.String())
	}
}

func TestRerunWithARevokedKeySaysSoAndSendsNothing(t *testing.T) {
	// The pre-send usage check of a maybe-billed key is refused: that refusal is the answer
	// (exit 3), not "try later".
	api := newAPI(t, append(lostAnswer(), reply{status: 401, code: "key_revoked"})...)
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	h.run("sign", in, "--json")
	sent := len(api.requests())
	if code := h.run("sign", in, "--json"); code != 3 || errCode(h.json()) != "key_revoked" || len(api.requests()) != sent+1 {
		t.Fatalf("exit %d %v, %d new requests (want only the usage check)", code, h.json(), len(api.requests())-sent)
	}
}

func TestCallerKeyIsCheckedBeforeSendingToo(t *testing.T) {
	// Found by re-review: the pre-send usage check covered journal keys only, so a starter's
	// rerun with --idempotency-key (which the exit-6 hint suggests) was billed again.
	// A caller key now asks usage before every send: no answer sends nothing, and a starter
	// workspace is refused, because it ignores the key and bills every request.
	api := newAPI(t, reply{status: 503, code: "unavailable"}, reply{body: []byte(`{"status":"trial"}`)})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	if code := h.run("sign", in, "--idempotency-key", "job-42", "--json"); code != 6 || errCode(h.json()) != "workspace_unknown" {
		t.Fatalf("usage down: exit %d %v", code, h.json())
	}
	code := h.run("sign", in, "--idempotency-key", "job-42", "--json")
	for _, r := range api.requests() {
		if r.path == "/v1/sign" {
			t.Fatalf("a sign request was sent: %v", api.requests())
		}
	}
	if code != 7 || errCode(h.json()) != "idempotency_key_not_honored" {
		t.Fatalf("starter: exit %d %v", code, h.json())
	}
}

func TestWorkspaceUnknownKeepsUsageRetryAfter(t *testing.T) {
	// The first run never learns the workspace: the send drops and usage is down.
	api := newAPI(t, reply{hangUp: true}, reply{status: 503, code: "unavailable"}, reply{status: 429, code: "rate_limited_per_minute", headers: map[string]string{"Retry-After": "45"}})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	h.run("sign", in, "--json")
	if code := h.run("sign", in, "--json"); code != 6 || errCode(h.json()) != "workspace_unknown" {
		t.Fatalf("exit %d %v", code, h.json())
	}
	if ra, _ := h.json()["error"].(map[string]any)["retryAfterSeconds"].(float64); ra != 45 {
		t.Fatalf("retryAfterSeconds = %v, want 45: %v", ra, h.json())
	}
}

func TestJSONEqualsTrueIsJSONMode(t *testing.T) {
	for _, args := range [][]string{{"--json=true"}, {"-json=1"}, {"--json=t"}} {
		if !wantsJSON(args) {
			t.Errorf("%v: not JSON mode", args)
		}
	}
	for _, args := range [][]string{{"--json=false"}, {"--jsonx"}, {"--", "--json"}, {"x"}, {"---json"}} {
		if wantsJSON(args) {
			t.Errorf("%v: JSON mode", args)
		}
	}
	h := newHarness(t, newAPI(t))
	if code := h.run("sign", "--bogus", "--json=true"); code != 2 || errCode(h.json()) == "" || h.stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestApprovedAnswerIsRememberedButTrialIsNot(t *testing.T) {
	// A batch of caller-key sends makes one usage call for an approved organization (usage
	// allows 30 reads a minute). A trial answer is asked again, so an upgrade works at once.
	approved := newAPI(t, approvedUsage, reply{body: signedJPEG}, reply{body: signedJPEG}, reply{body: signedJPEG})
	h := newHarness(t, approved)
	for i, name := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		if code := h.run("sign", h.file(name, jpeg), "--idempotency-key", fmt.Sprintf("job-%d", i), "--json"); code != 0 {
			t.Fatalf("%s: exit %d %s", name, code, h.stdout.String())
		}
	}
	if n := countPath(approved.requests(), "/v1/usage"); n != 1 {
		t.Fatalf("approved: %d usage calls for 3 files, want 1", n)
	}
	trial := newAPI(t, reply{body: []byte(`{"status":"trial"}`)}, reply{body: []byte(`{"status":"trial"}`)})
	h = newHarness(t, trial)
	h.run("sign", h.file("a.jpg", jpeg), "--idempotency-key", "job-1", "--json")
	h.run("sign", h.file("b.jpg", jpeg), "--idempotency-key", "job-2", "--json")
	if n := countPath(trial.requests(), "/v1/usage"); n != 2 {
		t.Fatalf("trial: %d usage calls for 2 files, want 2", n)
	}
	// The remembered answer expires.
	approved2 := newAPI(t, approvedUsage, reply{body: signedJPEG}, approvedUsage, reply{body: signedJPEG})
	h = newHarness(t, approved2)
	h.run("sign", h.file("a.jpg", jpeg), "--idempotency-key", "job-1", "--json")
	h.now = h.now.Add(25 * time.Hour)
	h.run("sign", h.file("b.jpg", jpeg), "--idempotency-key", "job-2", "--json")
	if n := countPath(approved2.requests(), "/v1/usage"); n != 2 {
		t.Fatalf("after 25h: %d usage calls, want 2", n)
	}
}

func countPath(rs []got, path string) int {
	n := 0
	for _, r := range rs {
		if r.path == path {
			n++
		}
	}
	return n
}

func TestUnusableIdentityKeyStopsWithoutRetry(t *testing.T) {
	// A 409 by code, not status: idempotency_key_in_use is also a 409 and does retry.
	api := newAPI(t, reply{status: 409, code: "identity_key_unusable"}, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("photo.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != 4 || errCode(h.json()) != "identity_key_unusable" {
		t.Fatalf("exit %d %v", code, h.json())
	}
	if n := countPath(api.requests(), "/v1/sign"); n != 1 {
		t.Fatalf("%d sign requests, want 1 (no retry)", n)
	}
	// The refusal was released, so a rerun after the admin fixes the key sends the same key.
	if code := h.run("sign", in, "--json"); code != 0 || h.json()["idempotencyKeyReused"] != true {
		t.Fatalf("rerun: exit %d %v", code, h.json())
	}
}

func TestIdentitySignerOutageRetries(t *testing.T) {
	api := newAPI(t, reply{status: 502, code: "identity_signer_unreachable"}, approvedUsage, reply{body: signedJPEG})
	h := newHarness(t, api)
	if code := h.run("sign", h.file("photo.jpg", jpeg), "--json"); code != 0 || countPath(api.requests(), "/v1/sign") != 2 {
		t.Fatalf("exit %d, %d sign requests: %v", code, countPath(api.requests(), "/v1/sign"), h.json())
	}
}

// goOffline makes api refuse every connection until online is called, at the same address, since
// the journal keeps its keys by origin.
func goOffline(t *testing.T, api *fakeAPI) (online func()) {
	addr := api.srv.Listener.Addr().String()
	api.srv.Close()
	return func() {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(api.srv.Config.Handler)
		srv.Listener.Close()
		srv.Listener = l
		srv.Start()
		t.Cleanup(srv.Close)
	}
}

func TestAnOfflineRunIsNotASend(t *testing.T) {
	for workspace, later := range map[string]time.Duration{"trial": time.Minute, "approved": 25 * time.Hour} {
		t.Run(workspace, func(t *testing.T) {
			api := newAPI(t)
			api.answer = func(r got) reply {
				if r.path == "/v1/usage" {
					return reply{body: []byte(`{"status":"` + workspace + `"}`)}
				}
				return reply{body: signedJPEG}
			}
			h := newHarness(t, api)
			in := h.file("a.jpg", jpeg)
			online := goOffline(t, api)
			if exit := h.run("sign", in, "--json"); exit != exitTryLater || errCode(h.json()) != "network_error" {
				t.Fatalf("offline: exit %d %s", exit, h.stdout.String())
			}
			if _, hint := failureOf(h.json()); !strings.Contains(hint, "nothing was sent") || strings.Contains(hint, "billed") {
				t.Errorf("offline hint = %q", hint)
			}
			online()
			h.pass(later)
			if exit := h.run("sign", in, "--json"); exit != exitOK {
				t.Fatalf("online: exit %d %s", exit, h.stdout.String())
			}
		})
	}
}

func TestASendThatWasLostStaysASendWhenTheNetworkGoes(t *testing.T) {
	api := newAPI(t, reply{status: 500, code: "internal_error"}, approvedUsage)
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	h.sleep = func(context.Context, time.Duration) error {
		api.srv.Close()
		return nil
	}
	if exit := h.run("sign", in, "--json"); exit != exitTryLater || errCode(h.json()) != "network_error" {
		t.Fatalf("first run: exit %d %s", exit, h.stdout.String())
	}
	if _, hint := failureOf(h.json()); strings.Contains(hint, "nothing was sent") {
		t.Errorf("hint = %q", hint)
	}
	h.pass(25 * time.Hour)
	if exit := h.run("sign", in, "--json"); exit != exitNeedsNewKey {
		t.Fatalf("next day: exit %d %s", exit, h.stdout.String())
	}
}

// https://sign.lensproof.app/docs/limits, "Which requests count".
func TestARefusalBeforeAdmissionIsNotASend(t *testing.T) {
	for _, refusal := range []reply{
		{status: 400, code: "ai_disclosure_required"},
		{status: 400, code: "ai_disclosure_locked"},
		{status: 400, code: "invalid_ai_disclosure"},
		{status: 400, code: "unsupported_request"},
		{status: 401, code: "unauthorized"},
		{status: 402, code: "billing_hold"},
		{status: 403, code: "customer_paused"},
		{status: 429, code: "rate_limited_per_day"},
		{status: 404, code: "not_found"},
		{status: 405, code: "method_not_allowed"},
		{status: 415, code: "unsupported_media_type"},
		{status: 503, code: "service_unavailable"},
	} {
		t.Run(refusal.code, func(t *testing.T) {
			api := newAPI(t)
			refusing := true
			api.answer = func(got) reply {
				if refusing {
					return refusal
				}
				return reply{body: signedJPEG}
			}
			h := newHarness(t, api)
			in := h.file("a.jpg", jpeg)
			h.run("sign", in, "--json")
			refusing = false
			h.pass(25 * time.Hour)
			if exit := h.run("sign", in, "--json"); exit != exitOK {
				t.Fatalf("the next day: exit %d %s", exit, h.stdout.String())
			}
		})
	}
}

func TestAStarterWorkspaceRetriesAnUnavailableService(t *testing.T) {
	api := newAPI(t)
	unavailable := true
	api.answer = func(r got) reply {
		switch {
		case r.path == "/v1/usage":
			return reply{body: []byte(`{"status":"trial"}`)}
		case unavailable:
			unavailable = false
			return reply{status: 503, code: "service_unavailable"}
		}
		return reply{body: signedJPEG}
	}
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	if exit := h.run("sign", in, "--json"); exit != exitOK {
		t.Fatalf("exit %d %s", exit, h.stdout.String())
	}
}

// With these the API holds the key as billed, also when lps saw no send of it admitted. It reads the file before
// it says type_mismatch, and that counts.
func TestAKeyTheAPIHoldsAsBilledIsRecordedAsSent(t *testing.T) {
	for code, status := range map[string]int{"idempotency_key_used": 409, "idempotency_replay_limit": 409, "type_mismatch": 415} {
		t.Run(code, func(t *testing.T) {
			api := newAPI(t,
				reply{status: 429, code: "rate_limited_per_day", headers: map[string]string{"Retry-After": "600"}},
				reply{status: status, code: code},
				reply{body: signedJPEG})
			h := newHarness(t, api)
			in := h.file("a.jpg", jpeg)
			h.run("sign", in, "--json")
			h.run("sign", in, "--json")
			h.pass(25 * time.Hour)
			if exit := h.run("sign", in, "--json"); exit != exitNeedsNewKey || len(api.requests()) != 2 {
				t.Fatalf("the next day, when the API may bill this key as new: exit %d, %d requests: %s", exit, len(api.requests()), h.stdout.String())
			}
		})
	}
}

func TestTheSignedFileIsNamedFromAnyFolder(t *testing.T) {
	h := newHarness(t, newAPI(t, reply{body: signedJPEG}))
	in := h.file("a.jpg", jpeg)
	t.Chdir(h.dir)
	if exit := h.run("sign", "a.jpg", "--json"); exit != exitOK {
		t.Fatal(exit, h.stdout.String())
	}
	h.pass(48 * time.Hour)
	t.Chdir(t.TempDir())
	h.run("sign", in, "--json")
	if message, _ := failureOf(h.json()); !strings.Contains(message, filepath.Join(h.dir, "2026-12-15_a-signed.jpg")) {
		t.Fatalf("message = %q", message)
	}
}
