package api

// Ways the client can cost a user money, leak a key, or hang an agent:
//   - It retries something a retry cannot fix (401, 402, 413, idempotency_key_used), or a
//     504 more than once.
//   - It sends a different Idempotency-Key on a retry, so a lost download is billed twice.
//   - It ignores Retry-After, or sleeps longer than the caller's budget allows.
//   - It treats a body cut off mid-download as a signed file.
//   - It follows a redirect and sends the key to another host.
//   - It sends a header the API refuses (400), such as Origin or Content-Disposition.
//   - It says that a request never left the computer when it may have, or that it may have
//     when there was never a connection, and the user is told the wrong thing about a bill.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const stubAuth = "lps_live_key1_secret"

type step struct {
	status     int
	code       string
	retryAfter string
	body       string
	hangUp     bool
	cut        bool
	location   string
	delay      time.Duration
}

type seen struct {
	method string
	path   string
	header http.Header
	body   string
}

type stub struct {
	mu    sync.Mutex
	steps []step
	seen  []seen
	srv   *httptest.Server
}

func newStub(t *testing.T, steps ...step) *stub {
	s := &stub{steps: steps}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(strings.Builder)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			body.Write(buf[:n])
			if err != nil {
				break
			}
		}
		s.mu.Lock()
		s.seen = append(s.seen, seen{r.Method, r.URL.Path, r.Header.Clone(), body.String()})
		st := step{status: 500, code: "stub_out_of_steps"}
		if len(s.steps) > 0 {
			st, s.steps = s.steps[0], s.steps[1:]
		}
		n := len(s.seen)
		s.mu.Unlock()
		time.Sleep(st.delay)
		w.Header().Set("X-Request-Id", fmt.Sprintf("req-%d", n))
		switch {
		case st.hangUp:
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		case st.cut:
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(200)
			w.Write([]byte("PARTIAL"))
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		case st.location != "":
			w.Header().Set("Location", st.location)
			w.WriteHeader(st.status)
			return
		}
		if st.retryAfter != "" {
			w.Header().Set("Retry-After", st.retryAfter)
		}
		if st.status == 200 {
			w.Write([]byte(st.body))
			return
		}
		if st.body != "" {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(st.status)
			w.Write([]byte(st.body))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st.status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":"Stub %s."}}`, st.code, st.code)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) requests() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

type sleeper struct{ waits []time.Duration }

func (sl *sleeper) sleep(ctx context.Context, d time.Duration) error {
	sl.waits = append(sl.waits, d)
	return ctx.Err()
}

func client(s *stub, sl *sleeper) *Client {
	return &Client{
		Origin:    s.srv.URL,
		Auth:      stubAuth,
		UserAgent: "lens-proof-sign-cli/test",
		Sleep:     sl.sleep,
	}
}

func signReq() Request {
	return Request{Method: "POST", Path: "/v1/sign", Body: []byte("JPEGBYTES"), Header: map[string]string{
		"Content-Type":    "image/jpeg",
		"Idempotency-Key": "key-1",
	}}
}

func TestSuccessSendsOnlyAllowedHeaders(t *testing.T) {
	s := newStub(t, step{status: 200, body: "SIGNED"})
	sl := &sleeper{}
	res, err := client(s, sl).Do(context.Background(), signReq())
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Body) != "SIGNED" || res.Attempts != 1 || res.RequestID() != "req-1" {
		t.Fatalf("res = %q attempts=%d id=%q", res.Body, res.Attempts, res.RequestID())
	}
	r := s.requests()[0]
	if r.method != "POST" || r.path != "/v1/sign" || r.body != "JPEGBYTES" {
		t.Fatalf("request = %+v", r)
	}
	if got := r.header.Get("Authorization"); got != "Bearer "+stubAuth {
		t.Fatalf("Authorization header is wrong")
	}
	allowed := map[string]bool{
		"Authorization": true, "Content-Type": true, "Content-Length": true, "Idempotency-Key": true,
		"User-Agent": true, "Accept-Encoding": true, "Accept": true,
	}
	for name := range r.header {
		if !allowed[name] {
			t.Errorf("sent header %q, which the API does not accept", name)
		}
	}
}

func TestRetriesFollowDocumentedPolicy(t *testing.T) {
	cases := []struct {
		name  string
		steps []step
		waits []time.Duration
	}{
		{"429 waits Retry-After", []step{{status: 429, code: "rate_limited", retryAfter: "3"}, {status: 200, body: "OK"}}, []time.Duration{3 * time.Second}},
		{"503 server_busy waits Retry-After", []step{{status: 503, code: "server_busy", retryAfter: "1"}, {status: 200, body: "OK"}}, []time.Duration{time.Second}},
		{"409 in_use waits Retry-After", []step{{status: 409, code: "idempotency_key_in_use", retryAfter: "5"}, {status: 200, body: "OK"}}, []time.Duration{5 * time.Second}},
		{"500 502 503 back off", []step{{status: 500, code: "internal_error"}, {status: 502, code: "signing_failed"}, {status: 503, code: "service_unavailable"}, {status: 200, body: "OK"}}, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}},
		{"429 without Retry-After backs off", []step{{status: 429, code: "rate_limited"}, {status: 200, body: "OK"}}, []time.Duration{2 * time.Second}},
		{"hang-up backs off", []step{{hangUp: true}, {status: 200, body: "OK"}}, []time.Duration{2 * time.Second}},
		{"cut body backs off", []step{{cut: true}, {status: 200, body: "OK"}}, []time.Duration{2 * time.Second}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStub(t, tc.steps...)
			sl := &sleeper{}
			res, err := client(s, sl).Do(context.Background(), signReq())
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if string(res.Body) != "OK" {
				t.Fatalf("body = %q", res.Body)
			}
			if !slices.Equal(sl.waits, tc.waits) {
				t.Fatalf("waits = %v, want %v", sl.waits, tc.waits)
			}
			keys := map[string]bool{}
			for _, r := range s.requests() {
				keys[r.header.Get("Idempotency-Key")] = true
			}
			if len(keys) != 1 || !keys["key-1"] {
				t.Fatalf("Idempotency-Key across attempts = %v, want only key-1", keys)
			}
		})
	}
}

func TestNoRetryForAnswersARetryCannotFix(t *testing.T) {
	for _, st := range []step{
		{status: 400, code: "unsupported_request"},
		{status: 401, code: "unauthorized"},
		{status: 402, code: "insufficient_credits"},
		{status: 402, code: "credit_limit_reached", retryAfter: "86400"},
		{status: 402, code: "billing_hold"},
		{status: 403, code: "customer_paused"},
		{status: 409, code: "idempotency_key_used"},
		{status: 409, code: "idempotency_replay_limit"},
		{status: 413, code: "file_too_large"},
		{status: 415, code: "type_mismatch"},
		{status: 422, code: "no_credentials"},
	} {
		t.Run(st.code, func(t *testing.T) {
			s := newStub(t, st, step{status: 200, body: "OK"})
			sl := &sleeper{}
			_, err := client(s, sl).Do(context.Background(), signReq())
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want *Error", err)
			}
			if apiErr.Status != st.status || apiErr.Code != st.code || apiErr.Attempts != 1 || apiErr.RequestID != "req-1" {
				t.Fatalf("err = %+v", apiErr)
			}
			if len(s.requests()) != 1 || len(sl.waits) != 0 {
				t.Fatalf("retried: %d requests, waits %v", len(s.requests()), sl.waits)
			}
			if st.retryAfter != "" && (!apiErr.HasRetryAfter || apiErr.RetryAfter != 86400*time.Second) {
				t.Fatalf("RetryAfter not reported: %+v", apiErr)
			}
		})
	}
}

func TestValidationTimeoutRetriedOnce(t *testing.T) {
	s := newStub(t, step{status: 504, code: "validation_timeout"}, step{status: 504, code: "validation_timeout"}, step{status: 200, body: "{}"})
	sl := &sleeper{}
	_, err := client(s, sl).Do(context.Background(), Request{Method: "POST", Path: "/v1/validate", Body: []byte("x"), Header: map[string]string{"Content-Type": "image/jpeg"}})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "validation_timeout" || apiErr.Attempts != 2 {
		t.Fatalf("err = %v", err)
	}
	if len(s.requests()) != 2 {
		t.Fatalf("requests = %d, want 2", len(s.requests()))
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	s := newStub(t, step{status: 500, code: "a"}, step{status: 500, code: "b"}, step{status: 500, code: "c"}, step{status: 200, body: "OK"})
	sl := &sleeper{}
	c := client(s, sl)
	c.MaxAttempts = 3
	_, err := c.Do(context.Background(), signReq())
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "c" || apiErr.Attempts != 3 {
		t.Fatalf("err = %v", err)
	}
	if len(sl.waits) != 2 {
		t.Fatalf("waits = %v", sl.waits)
	}
}

func TestDoesNotSleepPastMaxWaitOrDeadline(t *testing.T) {
	t.Run("max wait", func(t *testing.T) {
		s := newStub(t, step{status: 429, code: "trial_daily_cap", retryAfter: "3600"}, step{status: 200, body: "OK"})
		sl := &sleeper{}
		_, err := client(s, sl).Do(context.Background(), signReq())
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "trial_daily_cap" || apiErr.RetryAfter != time.Hour {
			t.Fatalf("err = %v", err)
		}
		if len(sl.waits) != 0 {
			t.Fatalf("slept %v", sl.waits)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		s := newStub(t, step{status: 429, code: "rate_limited", retryAfter: "30"}, step{status: 200, body: "OK"})
		sl := &sleeper{}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := client(s, sl).Do(ctx, signReq())
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" {
			t.Fatalf("err = %v", err)
		}
		if len(sl.waits) != 0 {
			t.Fatalf("slept %v past the deadline", sl.waits)
		}
	})
}

func TestRefusesRedirects(t *testing.T) {
	other := newStub(t, step{status: 200, body: "STOLEN"})
	s := newStub(t, step{status: 307, location: other.srv.URL + "/v1/sign"})
	sl := &sleeper{}
	_, err := client(s, sl).Do(context.Background(), signReq())
	if err == nil {
		t.Fatal("redirect followed")
	}
	if len(other.requests()) != 0 {
		t.Fatal("key sent to the redirect target")
	}
}

func TestNonJSONErrorBody(t *testing.T) {
	s := newStub(t, step{status: 401, body: "<html>nope</html>"})
	sl := &sleeper{}
	_, err := client(s, sl).Do(context.Background(), signReq())
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "no_error_body" || apiErr.Status != 401 {
		t.Fatalf("err = %v", err)
	}
}

func TestErrorStringNeverHoldsKey(t *testing.T) {
	s := newStub(t, step{hangUp: true}, step{hangUp: true})
	sl := &sleeper{}
	c := client(s, sl)
	c.MaxAttempts = 2
	_, err := c.Do(context.Background(), signReq())
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestEveryPOSTIsAnAttemptTheCallerSees(t *testing.T) {
	// net/http resends a request that carries Idempotency-Key when a reused connection closes
	// before any answer. Each resend can spend a starter signature, so none may be hidden.
	s := newStub(t, step{status: 502, code: "bad_gateway"}, step{hangUp: true}, step{status: 200, body: "SIGNED"})
	res, err := client(s, &sleeper{}).Do(context.Background(), signReq())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.requests()); n != res.Attempts {
		t.Fatalf("server saw %d POSTs, client reported %d attempts", n, res.Attempts)
	}
}

func TestHugeRetryAfterNeverWrapsToARetry(t *testing.T) {
	for _, ra := range []string{"9223372037", "99999999999"} {
		s := newStub(t, step{status: 429, code: "per_minute", retryAfter: ra}, step{status: 200, body: "SIGNED"})
		_, err := client(s, &sleeper{}).Do(context.Background(), signReq())
		var e *Error
		if !errors.As(err, &e) || len(s.requests()) != 1 {
			t.Fatalf("Retry-After %s: retried (%d requests), err %v", ra, len(s.requests()), err)
		}
		if e.RetryAfter <= 0 || e.RetryAfter > maxRetryAfter {
			t.Fatalf("Retry-After %s reported as %v", ra, e.RetryAfter)
		}
	}
}

func TestMayRetryCanStopRetries(t *testing.T) {
	s := newStub(t, step{hangUp: true}, step{status: 200, body: "SIGNED"})
	c := client(s, &sleeper{})
	asked := 0
	c.MayRetry = func(context.Context, *Error) bool { asked++; return false }
	if _, err := c.Do(context.Background(), signReq()); err == nil || len(s.requests()) != 1 || asked != 1 {
		t.Fatalf("err %v, %d requests, asked %d", err, len(s.requests()), asked)
	}
}

func TestAttemptIsBoundedByTheCallerDeadline(t *testing.T) {
	// A slow download must not be cut at a fixed per-attempt cap while the caller's
	// --timeout still has time: a cut after billing spends the key's only free replay.
	defer func(d time.Duration) { defaultAttemptTimeout = d }(defaultAttemptTimeout)
	defaultAttemptTimeout = 20 * time.Millisecond
	s := newStub(t, step{status: 200, body: "SIGNED", delay: 100 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client(s, &sleeper{}).Do(ctx, signReq()); err != nil {
		t.Fatalf("attempt cut before the caller's deadline: %v", err)
	}
}

func TestProgressReportsUploadThenWaitThenDownload(t *testing.T) {
	s := newStub(t, step{status: 200, body: "SIGNEDBYTES"})
	c := client(s, &sleeper{})
	var mu sync.Mutex
	var phases []string
	last := map[string][2]int64{}
	c.Progress = func(phase string, done, total int64) {
		mu.Lock()
		defer mu.Unlock()
		if len(phases) == 0 || phases[len(phases)-1] != phase {
			phases = append(phases, phase)
		}
		last[phase] = [2]int64{done, total}
	}
	if _, err := c.Do(context.Background(), signReq()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(phases, ",") != "upload,wait,download" {
		t.Fatalf("phases = %v", phases)
	}
	if up := last["upload"]; up != [2]int64{9, 9} {
		t.Fatalf("upload ended at %v, want 9 of 9", up)
	}
	if down := last["download"]; down[0] != 11 {
		t.Fatalf("download ended at %v, want 11 bytes", down)
	}
	if r := s.requests()[0]; r.body != "JPEGBYTES" || r.header.Get("Transfer-Encoding") != "" {
		t.Fatalf("body %q, chunked %q: the counted body must keep its length", r.body, r.header.Get("Transfer-Encoding"))
	}
}

// closedPort is an address that refuses connections.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	return l.Addr().String()
}

func TestNotSentIsOnlyForARequestThatNeverHadAConnection(t *testing.T) {
	untrusted := httptest.NewUnstartedServer(http.NotFoundHandler())
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	untrusted.StartTLS()
	defer untrusted.Close()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden) // to CONNECT
	}))
	defer refusing.Close()
	hanging := newStub(t, step{hangUp: true})
	var major atomic.Int32
	h2 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		major.Store(int32(r.ProtoMajor))
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // hang up after the request
	}))
	h2.EnableHTTP2 = true
	h2.StartTLS()
	defer h2.Close()

	closed := closedPort(t)
	through := func(proxy string) *http.Client {
		u, err := url.Parse(proxy)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
	}
	noDNS := &net.Dialer{Resolver: &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no network")
	}}}
	for name, tc := range map[string]struct {
		origin  string
		http    *http.Client
		notSent bool
	}{
		"the port is closed":                      {"http://" + closed, nil, true},
		"the name does not resolve":               {"http://lps.invalid", &http.Client{Transport: &http.Transport{DialContext: noDNS.DialContext}}, true},
		"the TLS handshake fails":                 {untrusted.URL, nil, true},
		"hung up after the request":               {hanging.srv.URL, nil, false},
		"hung up after the request, over HTTP/2":  {h2.URL, h2.Client(), false},
		"through a proxy that is not there":       {"https://lps.invalid", through("http://" + closed), false},
		"through a proxy that refuses the tunnel": {"https://lps.invalid", through(refusing.URL), false},
		"through a transport that reports no connection": {"http://lps.invalid", &http.Client{Transport: fakeTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("lost")
		})}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := &Client{Origin: tc.origin, Auth: stubAuth, HTTP: tc.http, MaxAttempts: 1}
			_, err := c.Do(context.Background(), signReq())
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != 0 {
				t.Fatalf("err = %v", err)
			}
			if apiErr.NotSent != tc.notSent {
				t.Fatalf("NotSent = %v for %v", apiErr.NotSent, err)
			}
		})
	}
	if major.Load() != 2 {
		t.Fatalf("the HTTP/2 case spoke HTTP/%d", major.Load())
	}
}

// net/http sends some requests again by itself when a kept connection breaks. When it then cannot
// dial, the error names the dial, and the request has left this computer all the same.
func TestARequestThatNetHTTPSentAgainIsNotCalledUnsent(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		if _, err := http.ReadRequest(r); err != nil {
			return
		}
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
		http.ReadRequest(r)
		l.Close() // before conn, so that the next dial is refused
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := &Client{Origin: "http://" + l.Addr().String(), HTTP: &http.Client{Transport: &http.Transport{}}, MaxAttempts: 1}
	// With no body and an Idempotency-Key, net/http may send the request again.
	req := Request{Method: "POST", Path: "/v1/sign", Header: map[string]string{"Idempotency-Key": "key-1"}}
	if _, err := c.Do(ctx, req); err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(ctx, req)
	var apiErr *Error
	var op *net.OpError
	if !errors.As(err, &apiErr) || !errors.As(err, &op) || op.Op != "dial" {
		t.Fatalf("net/http did not dial again: %v", err)
	}
	if apiErr.NotSent {
		t.Fatalf("NotSent for a request the server read: %v", err)
	}
}
