// Package api sends one request to the Lens Proof Sign API and retries it exactly as the
// published retry rules say (docs/agents rule 9 and the retry-safe samples):
//
//   - 429, 503 server_busy, and 409 idempotency_key_in_use wait the seconds in Retry-After.
//   - 500, 502, other 503s, and a lost or cut-off answer back off 2, 4, 8, then 16 seconds (five attempts).
//   - 504 validation_timeout is retried once.
//   - Every other answer is final.
//
// The caller owns the Idempotency-Key and the client sends it unchanged on every attempt.
// The client never sleeps past MaxWait or the context deadline. It reports the wait instead.
package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Client struct {
	Origin    string
	Auth      string
	UserAgent string
	// HTTP defaults to a client that follows no redirects.
	HTTP *http.Client
	// Sleep defaults to a context-aware timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Notify, when set, gets one line before each wait.
	Notify func(msg string)
	// MaxAttempts defaults to 5.
	MaxAttempts int
	// MaxWait is the longest single wait the client will sleep. Defaults to 60s.
	MaxWait time.Duration
	// AttemptTimeout bounds one request and its answer. Zero leaves it to the context's
	// deadline, or 120s when the context has none.
	AttemptTimeout time.Duration
	// MayRetry, when set, is asked before each wait and again after it, and either answer can
	// stop the retry. The computer may sleep through the wait.
	MayRetry func(ctx context.Context, e *Error) bool
	// Progress, when set, hears each attempt's phases: "upload" with bytes sent, "wait"
	// once the request is sent, and "download" with bytes received of a successful answer.
	// total is -1 when unknown.
	Progress func(phase string, done, total int64)
}

type Request struct {
	Method string
	Path   string
	Body   []byte
	Header map[string]string
}

type Response struct {
	Status   int
	Header   http.Header
	Body     []byte
	Attempts int
}

func (r *Response) RequestID() string { return r.Header.Get("X-Request-Id") }

// Error is any request that ended without a 2xx. Status is 0 when no answer arrived.
type Error struct {
	Status        int
	Code          string
	Message       string
	RequestID     string
	RetryAfter    time.Duration
	HasRetryAfter bool
	Attempts      int
	Header        http.Header
	Cause         error
	// NotSent says that no byte of the request left this computer: it was to go direct, and no
	// connection was ever handed to it.
	NotSent bool
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("no answer from the API after %d attempt(s): %s", e.Attempts, e.Message)
	}
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

const (
	maxSuccessBody = 64 << 20
	maxErrorBody   = 1 << 20
	// maxRetryAfter caps a Retry-After so a huge value cannot overflow into a negative wait.
	maxRetryAfter = 24 * time.Hour
)

// defaultAttemptTimeout bounds an attempt when neither AttemptTimeout nor the caller's
// context sets a limit.
var defaultAttemptTimeout = 120 * time.Second

var errRedirect = errors.New("the API answered with a redirect, which the CLI never follows")

func (c *Client) Do(ctx context.Context, req Request) (*Response, error) {
	maxAttempts := c.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	timeouts := 0
	for attempt := 1; ; attempt++ {
		res, apiErr := c.once(ctx, req)
		if apiErr == nil {
			res.Attempts = attempt
			return res, nil
		}
		apiErr.Attempts = attempt
		if ctx.Err() != nil || errors.Is(apiErr.Cause, errRedirect) {
			return nil, apiErr
		}
		wait, retry := retryWait(apiErr, attempt, &timeouts)
		if !retry || attempt >= maxAttempts || wait > c.maxWait() || pastDeadline(ctx, wait) {
			return nil, apiErr
		}
		if c.MayRetry != nil && !c.MayRetry(ctx, apiErr) {
			return nil, apiErr
		}
		if c.Notify != nil {
			c.Notify(fmt.Sprintf("%s; retrying in %s (attempt %d of %d)", describe(apiErr), wait, attempt+1, maxAttempts))
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, apiErr
		}
		if c.MayRetry != nil && !c.MayRetry(ctx, apiErr) {
			return nil, apiErr
		}
	}
}

// retryWait is the published retry table. It returns how long to wait and whether a retry
// can help.
func retryWait(e *Error, attempt int, timeouts *int) (time.Duration, bool) {
	backoff := time.Duration(1<<attempt) * time.Second
	switch {
	case e.Status == 0:
		return backoff, true
	case e.Status == 429, e.Status == 503 && e.Code == "server_busy", e.Status == 409 && e.Code == "idempotency_key_in_use":
		if e.HasRetryAfter {
			return e.RetryAfter, true
		}
		return backoff, true
	case e.Status == 500, e.Status == 502, e.Status == 503:
		return backoff, true
	case e.Status == 504 && e.Code == "validation_timeout":
		*timeouts++
		return backoff, *timeouts == 1
	}
	return 0, false
}

func describe(e *Error) string {
	if e.Status == 0 {
		return "no answer from the API"
	}
	return fmt.Sprintf("%d %s", e.Status, e.Code)
}

func pastDeadline(ctx context.Context, wait time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < wait
}

func (c *Client) maxWait() time.Duration {
	if c.MaxWait > 0 {
		return c.MaxWait
	}
	return 60 * time.Second
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }}
}

func (c *Client) once(ctx context.Context, req Request) (*Response, *Error) {
	timeout := c.AttemptTimeout
	if _, bounded := ctx.Deadline(); timeout <= 0 && !bounded {
		timeout = defaultAttemptTimeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
		if c.Progress != nil {
			body = &counter{r: body, total: int64(len(req.Body)), report: func(n, total int64) {
				c.Progress("upload", n, total)
				if n == total {
					c.Progress("wait", 0, -1)
				}
			}}
		}
	} else if c.Progress != nil {
		c.Progress("wait", 0, -1)
	}
	// net/http writes a request only on a connection that it has reported here first.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	hr, err := http.NewRequestWithContext(ctx, req.Method, c.Origin+req.Path, body)
	if err != nil {
		return nil, &Error{Message: err.Error(), Cause: err}
	}
	// Without GetBody, net/http cannot resend the request on its own, so every request the
	// server sees is an attempt this loop counted and the caller can see.
	hr.GetBody = nil
	hr.ContentLength = int64(len(req.Body))
	hr.Header.Set("Authorization", "Bearer "+c.Auth)
	hr.Header.Set("User-Agent", c.UserAgent)
	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	hc := c.httpClient()
	hres, err := hc.Do(hr)
	if err != nil {
		e := transportError(err)
		e.NotSent = !connected.Load() && goesDirect(hc.Transport, hr)
		return nil, e
	}
	defer hres.Body.Close()

	if hres.StatusCode >= 200 && hres.StatusCode < 300 {
		var src io.Reader = hres.Body
		if c.Progress != nil {
			src = &counter{r: src, total: hres.ContentLength, report: func(n, total int64) { c.Progress("download", n, total) }}
		}
		data, err := io.ReadAll(io.LimitReader(src, maxSuccessBody+1))
		if err != nil {
			return nil, transportError(err)
		}
		if len(data) > maxSuccessBody {
			return nil, &Error{Status: hres.StatusCode, Code: "response_too_large", Message: "The API answer is larger than the CLI accepts.", RequestID: hres.Header.Get("X-Request-Id"), Header: hres.Header}
		}
		return &Response{Status: hres.StatusCode, Header: hres.Header, Body: data}, nil
	}

	raw, _ := io.ReadAll(io.LimitReader(hres.Body, maxErrorBody))
	e := &Error{Status: hres.StatusCode, RequestID: hres.Header.Get("X-Request-Id"), Header: hres.Header}
	var parsed struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	// Clean first, then judge: a code made only of control characters is no code at all.
	ok := json.Unmarshal(raw, &parsed) == nil
	code := strings.TrimSpace(Printable(parsed.Error.Code))
	if ok && code != "" {
		e.Code, e.Message = code, Printable(parsed.Error.Message)
	} else {
		e.Code, e.Message = "no_error_body", http.StatusText(hres.StatusCode)
	}
	if s := hres.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.ParseUint(s, 10, 64); err == nil {
			e.RetryAfter, e.HasRetryAfter = maxRetryAfter, true
			if n < uint64(maxRetryAfter/time.Second) {
				e.RetryAfter = time.Duration(n) * time.Second
			}
		} else if errors.Is(err, strconv.ErrRange) {
			e.RetryAfter, e.HasRetryAfter = maxRetryAfter, true
		}
	}
	return nil, e
}

// goesDirect says that rt is net/http's own transport, which reports each connection it uses,
// and that it sends r without a proxy. Nothing is claimed for a request through a proxy.
func goesDirect(rt http.RoundTripper, r *http.Request) bool {
	t, ok := cmp.Or(rt, http.DefaultTransport).(*http.Transport)
	if !ok {
		return false
	}
	if t.Proxy == nil {
		return true
	}
	proxy, err := t.Proxy(r)
	return proxy == nil && err == nil
}

// transportError keeps the cause for errors.Is, but its message is the error text alone.
// Go's url.Error carries only the method and URL, and the URL never holds the key.
func transportError(err error) *Error {
	if errors.Is(err, errRedirect) {
		return &Error{Code: "redirect_refused", Message: errRedirect.Error(), Cause: errRedirect}
	}
	return &Error{Code: "network_error", Message: err.Error(), Cause: err}
}

// counter reports how many bytes have passed through a reader.
type counter struct {
	r      io.Reader
	n      int64
	total  int64
	report func(n, total int64)
}

func (c *counter) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	if k > 0 {
		c.n += int64(k)
		c.report(c.n, c.total)
	}
	return k, err
}

// Printable makes untrusted text safe for one line of a terminal. Manifest labels and codes come
// from inside the file being checked, and error text from the server, so either can be hostile.
// It drops C0, DEL, and C1 characters (escape sequences such as OSC 52, which writes the
// clipboard) and bidi controls (which reorder what is shown), and turns newlines and tabs into
// spaces so a label cannot forge a line such as "success: ...". net/http already refuses control
// characters in headers.
func Printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return -1
		case (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c:
			return -1
		}
		return r
	}, s)
}
