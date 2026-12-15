package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/keyring"
)

// --json promises nothing on stderr. net/http logs through package log (for example
// "Unsolicited response received on idle HTTP channel"), so under --json the log goes nowhere.
func TestJSONRunKeepsStderrEmptyEvenWhenTheLogSpeaks(t *testing.T) {
	logOnWait := func(h *harness) {
		h.sleep = func(ctx context.Context, d time.Duration) error {
			log.Printf("http: Unsolicited response received on idle HTTP channel starting with %q", "HTTP/1.1 200 OK")
			return ctx.Err()
		}
	}
	h := newHarness(t, newAPI(t, reply{status: 503, code: "server_busy"}, reply{body: signedJPEG}))
	logOnWait(h)
	h.run("sign", h.file("a.jpg", jpeg), "--json")
	if h.stderr.Len() != 0 {
		t.Fatalf("--json wrote to stderr: %q", h.stderr.String())
	}
	// Without --json the log still reaches stderr, through the redactor.
	h = newHarness(t, newAPI(t, reply{status: 503, code: "server_busy"}, reply{body: signedJPEG}))
	logOnWait(h)
	h.run("sign", h.file("a.jpg", jpeg))
	if !strings.Contains(h.stderr.String(), "Unsolicited response") {
		t.Fatalf("human run lost the log line: %q", h.stderr.String())
	}
}

// ctxKeyring blocks in Get until the context it was bound to ends.
type ctxKeyring struct {
	memKeyring
	ctx context.Context
}

func (k *ctxKeyring) WithContext(ctx context.Context) keyring.Store {
	c := *k
	c.ctx = ctx
	return &c
}

func (k *ctxKeyring) Get(string) (string, error) {
	if k.ctx == nil {
		return "", errors.New("not bound to a context")
	}
	<-k.ctx.Done()
	return "", k.ctx.Err()
}

func TestSignalsInterruptAHungKeyringAndABlockedStdin(t *testing.T) {
	envOf := func(h *harness, in io.Reader, kr Keyring) Env {
		return Env{Getenv: func(k string) string { return h.vars[k] }, Now: func() time.Time { return h.now },
			Stdout: &h.stdout, Stderr: &h.stderr, Stdin: in, Keyring: kr}
	}
	finishes := func(t *testing.T, run func(ctx context.Context) int) int {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() { done <- run(ctx) }()
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case code := <-done:
			return code
		case <-time.After(5 * time.Second):
			t.Fatal("still blocked 5s after the signal")
			return 0
		}
	}
	t.Run("login --with-key on a stdin that never ends", func(t *testing.T) {
		h := newHarness(t, nil)
		delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
		pr, pw := io.Pipe()
		defer pw.Close()
		code := finishes(t, func(ctx context.Context) int {
			return Run(ctx, []string{"login", "--with-key", "--json"}, envOf(h, pr, &memKeyring{}))
		})
		if code == exitOK || errCode(h.json()) != "no_key_entered" {
			t.Fatalf("exit %d, %s", code, h.stdout.String())
		}
	})
	t.Run("a keyring call that hangs", func(t *testing.T) {
		h := newHarness(t, nil)
		delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
		code := finishes(t, func(ctx context.Context) int {
			return Run(ctx, []string{"status", "--json"}, envOf(h, strings.NewReader(""), &ctxKeyring{}))
		})
		if code == exitOK || errCode(h.json()) != "keychain_unavailable" || strings.Contains(h.stdout.String(), "not bound") {
			t.Fatalf("exit %d, %s", code, h.stdout.String())
		}
	})
}

// A report file is written to disk, where the stdout redactor cannot reach it.
func TestValidateReportFileNeverHoldsAKey(t *testing.T) {
	other := "lps_live_" + strings.Repeat("e", 16) + "_" + strings.Repeat("R", 43)
	body := `{"manifests":[{"label":"m","note":"` + stubAuth + `","also":"` + other + `","validationResults":{}}]}`
	h := newHarness(t, newAPI(t, reply{body: []byte(body)}))
	report := h.dir + "/report.json"
	if code := h.run("validate", h.file("a.jpg", jpeg), "--report", report); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), stubAuth) || strings.Contains(string(data), other) || !strings.Contains(string(data), "[redacted]") {
		t.Fatalf("report file = %s", data)
	}
	var v any
	if json.Unmarshal(data, &v) != nil {
		t.Fatalf("redacted report is not JSON: %s", data)
	}
}
