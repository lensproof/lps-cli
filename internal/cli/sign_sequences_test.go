package cli

// Any sequence of lps sign for one file, on the built command with a simulated API that bills as
// https://sign.lensproof.app/docs/limits says. What it checks after every run:
//   - A run without --new-key is not billed when an earlier run was, unless the user gave that one up. A key that
//     they choose later takes that back.
//   - One run is billed once.
//   - Exit 7 is said only when a send may have been billed, and not while a free replay is there.
//   - "Already signed and written to X" is said only when X was written.
//   - Exit 0 leaves the whole signed file.
//
// Between the runs, days pass, an lps before v0.7.0 sends the file, and the clock is wrong and set right. The user
// has a key that was billed on another computer.
// During a run the answer is lost, the API refuses, the computer sleeps, another lps runs, and lps is killed.

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/journal"
)

type apiKey struct {
	at       time.Time // real time of the billed request
	billed   bool
	replayed bool
	open     bool
	seen     time.Time // the first send, on the clock of the computer
	counted  time.Time // the first one that may have been billed, on that clock
	last     time.Time // the last one
	first    time.Time // when it was first sent, or taken by the old lps
	agreed   bool      // made for --new-key: one more signature is agreed to
	sent     bool      // by a run here
}

type signRun struct {
	name     string
	newKey   bool
	caller   bool
	owed     []string // keys billed before this run started, and not given up
	billed   int
	counted  bool // a send of it may have been billed, as far as lps can know
	killed   bool
	overlaps bool
	how      int // what the API did last, and 1
}

type signWorld struct {
	mu      sync.Mutex // of everything here: a run gives it up, and the API takes it for each request
	t       *testing.T
	rnd     *rand.Rand
	srv     *httptest.Server
	real    time.Time // the API's clock
	skew    time.Duration
	home    string
	file    string
	status  string
	keys    map[string]*apiKey
	order   []string // of keys, the first seen first
	owed    []string // billed keys that the user has not given up
	maybe   bool     // some send since the last --new-key may have been billed, as far as lps can know
	written map[string]bool
	story   []string
	cur     *signRun
	depth   int
	n       int
	hinted  string
	stats   map[string]int
	old     *oldFlight
	met     bool // two runs overlapped since the last --new-key
	calm    bool // one run at a time, a right clock, and a few keys that are used again and again
	problem string
}

type oldFlight struct {
	j       *journal.Journal
	id, key string
}

func (w *signWorld) say(f string, a ...any) {
	w.story = append(w.story, strings.Repeat("    ", w.depth)+fmt.Sprintf(f, a...))
}
func (w *signWorld) fail(f string, a ...any) {
	w.t.Helper()
	if w.depth > 0 { // on a goroutine of the server
		w.problem = fmt.Sprintf(f, a...)
		return
	}
	w.t.Fatalf("%s\n%s", fmt.Sprintf(f, a...), strings.Join(w.story, "\n"))
}
func (w *signWorld) clock() time.Time { return w.real.Add(w.skew) }

func (w *signWorld) short(k string) string {
	if len(k) > 6 {
		return k[:6]
	}
	return k
}

func (w *signWorld) key(key string) *apiKey {
	if w.keys[key] == nil {
		w.keys[key] = &apiKey{first: w.real, seen: w.clock()}
		w.order = append(w.order, key)
	}
	return w.keys[key]
}

// counts says that a send of key in run may have been billed, as far as lps can know.
func (w *signWorld) counts(run *signRun, key string) {
	w.maybe, run.counted = true, true
	if w.keys[key].counted.IsZero() {
		w.keys[key].counted = w.clock()
	}
}

// admit bills or replays key, and says what the API does: "bill", "replay", "used" or "in use".
func (w *signWorld) admit(key string) string {
	k := w.key(key)
	if w.status == "approved" && k.billed && w.real.Sub(k.at) < 24*time.Hour {
		if k.replayed {
			return "used"
		}
		k.replayed = true
		return "replay"
	}
	k.billed, k.at, k.replayed = true, w.real, false
	return "bill"
}

func (w *signWorld) bill(key string) {
	r := w.cur
	r.billed++
	if r.billed > 1 {
		w.problem = fmt.Sprintf("%s was billed twice", r.name)
	}
	agreed := w.keys[key].agreed
	w.keys[key].agreed = false
	hidden := false // the clock was fast at the first send, and set right since: a limit that TROUBLESHOOTING.md names
	for _, at := range []time.Time{w.keys[key].seen, w.keys[key].counted} {
		age := w.clock().Sub(at)
		hidden = hidden || age >= 0 && age < 23*time.Hour && w.real.Sub(w.keys[key].first) >= 23*time.Hour
	}
	if !agreed && !hidden && !r.newKey && !r.caller && len(r.owed) > 0 {
		w.problem = fmt.Sprintf("%s was billed for key %s beside %v, and nobody was asked", r.name, w.short(key), r.owed)
	}
	w.owed = append(w.owed, w.short(key))
}

func (w *signWorld) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	w.mu.Lock()
	defer w.mu.Unlock()
	hang := func() {
		c, _, _ := rw.(http.Hijacker).Hijack()
		c.Close()
	}
	answer := func(status int, code string, headers ...string) {
		for i := 0; i+1 < len(headers); i += 2 {
			rw.Header().Set(headers[i], headers[i+1])
		}
		rw.WriteHeader(status)
		fmt.Fprintf(rw, `{"error":{"code":%q,"message":"x"}}`, code)
	}
	if r.URL.Path == "/v1/usage" {
		switch w.rnd.IntN(6) {
		case 0:
			w.say("usage: no answer")
			hang()
		default:
			w.say("usage: %s", w.status)
			fmt.Fprintf(rw, `{"status":%q}`, w.status)
		}
		return
	}
	key := r.Header.Get("Idempotency-Key")
	run := w.cur
	if w.keys[key] == nil && run.newKey {
		w.key(key).agreed = true
	}
	if k := w.key(key); !k.sent { // a key from another computer is as old as lps knows only from here on
		k.sent, k.first, k.seen = true, w.real, w.clock()
	}
	w.key(key).last = w.clock()
	if run.caller && !w.keys[key].billed {
		w.keys[key].agreed = true // the user chose it
	}
	if k := w.keys[key]; k != nil && k.open && w.status == "approved" {
		w.say("%s sends %s: in use", run.name, w.short(key))
		w.counts(run, key)
		answer(409, "idempotency_key_in_use", "Retry-After", []string{"2", "600"}[w.rnd.IntN(2)])
		return
	}
	kill := w.depth == 0 && !run.overlaps && w.rnd.IntN(6) == 0
	if kill {
		run.killed = true
		w.snapshot()
	}
	how := w.rnd.IntN(10)
	if w.calm && how < 2 {
		how = 4
	}
	if run.how > 0 && w.rnd.IntN(5) > 0 { // what is wrong with the network or the API lasts for a while
		how = run.how - 1
	}
	run.how = how + 1
	switch how {
	case 0, 1:
		codes := []struct {
			s int
			c string
		}{{429, "rate_limited_per_minute"}, {503, "server_busy"}, {403, "customer_paused"}, {402, "billing_hold"}, {401, "unauthorized"}}
		c := codes[w.rnd.IntN(len(codes))]
		w.say("%s sends %s: %d %s", run.name, w.short(key), c.s, c.c)
		w.stats["refused"]++
		w.nested(run)
		answer(c.s, c.c, "Retry-After", []string{"2", "600"}[w.rnd.IntN(2)])
	case 9:
		c := []string{"ai_disclosure_required", "service_unavailable"}[w.rnd.IntN(2)]
		s := map[string]int{"ai_disclosure_required": 400, "service_unavailable": 503}[c]
		w.say("%s sends %s: %d %s (before admission)", run.name, w.short(key), s, c)
		answer(s, c)
	case 2:
		w.say("%s sends %s: never arrived", run.name, w.short(key))
		w.counts(run, key)
		w.stats["never arrived"]++
		w.nested(run)
		hang()
	case 3:
		w.counts(run, key)
		if w.status == "trial" {
			w.admit(key)
			w.bill(key)
			w.say("%s sends %s: 502 signing_failed, a starter signature is spent", run.name, w.short(key))
		} else {
			w.say("%s sends %s: 502 signing_failed", run.name, w.short(key))
		}
		w.nested(run)
		answer(502, "signing_failed")
	default:
		w.counts(run, key)
		did := w.admit(key)
		w.say("%s sends %s: %s", run.name, w.short(key), did)
		if run.caller && !w.met { // the file is signed with this one: what was agreed to before is not what they want now
			for _, s := range w.keys {
				s.agreed = false
			}
			if !slices.Contains(w.owed, w.short(key)) {
				w.owed = append(w.owed, w.short(key))
			}
		}
		w.stats[did]++
		if did == "used" {
			answer(409, "idempotency_key_used")
			return
		}
		if did == "bill" {
			w.bill(key)
		}
		w.keys[key].open = true
		w.nested(run)
		w.keys[key].open = false
		if how < 6 {
			w.say("%s: the answer is lost", run.name)
			w.stats["lost"]++
			hang()
			return
		}
		if w.status == "trial" {
			rw.Header().Set("X-Lens-Starter-Remaining", "3")
		}
		rw.Write(signedJPEG)
	}
}

// nested runs another lps while a request of run is open.
func (w *signWorld) nested(run *signRun) {
	if w.depth > 0 || run.killed || w.calm {
		return
	}
	if w.rnd.IntN(5) == 0 {
		w.other(run)
	}
	if w.n < 3 && w.old == nil && w.rnd.IntN(3) == 0 { // the old lps had looked before this run moved the entries
		run.overlaps, w.met = true, true
		w.oldStarts()
		if w.old != nil && w.rnd.IntN(2) == 0 {
			w.oldEnds()
		}
		w.cur = run
	}
}

func (w *signWorld) other(run *signRun) {
	run.overlaps, w.met = true, true
	w.depth++
	w.stats["overlap"]++
	w.lps(w.rnd.IntN(4) == 0, false)
	w.depth--
	w.cur = run
}

func (w *signWorld) stateDirs() []string {
	return []string{filepath.Join(w.home, "Library", "Application Support"), filepath.Join(w.home, "Library", "Caches"),
		filepath.Join(w.home, ".local"), filepath.Join(w.home, ".cache")}
}

// snapshot keeps the files as they are when the process dies.
func (w *signWorld) snapshot() {
	os.RemoveAll(w.home + ".kill")
	if err := os.CopyFS(w.home+".kill", os.DirFS(w.home)); err != nil {
		w.t.Error(err)
	}
}
func (w *signWorld) restore() {
	for _, d := range w.stateDirs() {
		os.RemoveAll(d)
	}
	if err := os.CopyFS(w.home+".all", os.DirFS(w.home+".kill")); err != nil {
		w.t.Fatal(err)
	}
	os.RemoveAll(w.home)
	if err := os.Rename(w.home+".all", w.home); err != nil {
		w.t.Fatal(err)
	}
	filepath.Walk(w.home, func(p string, i os.FileInfo, err error) error {
		if err == nil && i.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
}

var hintKey = regexp.MustCompile(`--idempotency-key ([0-9a-f-]{36})`)
var writtenTo = regexp.MustCompile(`written to (\S+)\. Signing`)

func (w *signWorld) lps(newKey, caller bool) {
	w.n++
	run := &signRun{name: fmt.Sprintf("run %d", w.n), newKey: newKey, caller: caller}
	out := filepath.Join(w.home, fmt.Sprintf("out-%d.jpg", w.n))
	args := []string{"sign", w.file, "-o", out, "--json"}
	owed, maybe, met := w.owed, w.maybe, w.met
	agreed := map[string]bool{}
	for k, s := range w.keys {
		agreed[k] = s.agreed
	}
	if newKey {
		args = append(args, "--new-key")
		w.owed, w.maybe, w.met = nil, false, w.depth > 0
	}
	if caller {
		args = append(args, "--idempotency-key", w.hinted)
	}
	run.owed = append(run.owed, w.owed...)
	freeKey := ""
	for k, s := range w.keys {
		if s.billed && !s.replayed && !s.open && w.real.Sub(s.at) < 22*time.Hour && w.real.Sub(s.first) < 22*time.Hour && !s.last.After(w.clock()) && !s.seen.After(w.clock()) && len(w.owed) == 1 && w.owed[0] == w.short(k) {
			freeKey = k
		}
	}
	w.cur = run
	w.say("%s: lps sign%s", run.name, strings.Join(args[4:], " "))
	h := &harness{t: w.t, vars: map[string]string{"LENS_PROOF_SIGN_API_KEY": stubAuth, "LPS_API_ORIGIN": w.srv.URL, "HOME": w.home}, now: w.clock()}
	h.now = w.clock()
	slept := false
	h.sleep = func(ctx context.Context, d time.Duration) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.depth == 0 && !run.killed && !w.calm && w.rnd.IntN(6) == 0 {
			w.other(run)
		}
		if !w.calm && w.rnd.IntN(12) == 0 {
			w.say("%s: the computer sleeps for a day", run.name)
			w.real = w.real.Add(25 * time.Hour)
			slept = true
		}
		h.now = w.clock()
		return ctx.Err()
	}
	w.mu.Unlock()
	exit := h.run(args...)
	w.mu.Lock()
	if w.problem != "" && w.depth == 0 {
		w.fail("%s", w.problem)
	}
	if run.killed {
		w.say("%s was killed at its send", run.name)
		w.stats["killed"]++
		w.maybe = true
		w.restore()
		return
	}
	if newKey && !run.overlaps && w.depth == 0 && run.billed == 0 && !w.maybe { // refused: nothing is given up
		w.owed, w.maybe, w.met = owed, maybe, met
	}
	if (newKey || caller) && !run.overlaps && w.depth == 0 && !run.counted { // refused: the user has agreed to nothing new
		for k, s := range w.keys {
			s.agreed = agreed[k]
		}
	}
	m := h.json()
	f, _ := m["error"].(map[string]any)
	msg, _ := f["message"].(string)
	hint, _ := f["hint"].(string)
	w.say("%s: exit %d %v %s | %s", run.name, exit, f["code"], msg, hint)
	w.stats[fmt.Sprintf("exit %d", exit)]++
	if k := hintKey.FindStringSubmatch(hint); k != nil {
		w.hinted = k[1]
	}
	if exit == exitOK {
		if b, _ := os.ReadFile(out); string(b) != string(signedJPEG) {
			w.fail("%s says done, and the file is %q", run.name, b)
		}
		w.written[out] = true
	}
	if at := writtenTo.FindStringSubmatch(msg); at != nil && !w.written[at[1]] {
		w.fail("%s says that %s was written, and it was not", run.name, at[1])
	}
	if exit == exitNeedsNewKey && !w.maybe && !caller && !w.met {
		w.fail("%s asks, and nothing can have been billed", run.name)
	}
	if f["code"] == "needs_new_key" && !newKey && !caller && !slept && !run.overlaps && freeKey != "" && w.status == "approved" && !strings.Contains(msg, "more than one") && !strings.Contains(msg, "already signed and written") && w.depth == 0 && w.skew == 0 && !strings.Contains(hint, freeKey) {
		w.fail("%s refuses, and key %s has a free replay", run.name, w.short(freeKey))
	}
}

func (w *signWorld) oldDir() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(w.home, "Library", "Caches", "lens-proof-sign", "idempotency")
	}
	return filepath.Join(w.home, ".cache", "lens-proof-sign", "idempotency")
}

// oldStarts is lps v0.6.0 taking a key, and oldEnds its send. A run of this lps can come between them.
func (w *signWorld) oldStarts() {
	j, err := journal.Open(w.oldDir(), w.clock)
	if err != nil {
		w.t.Fatal(err)
	}
	data, _ := os.ReadFile(w.file)
	id := journal.ID(w.srv.URL, data)
	l, err := j.Acquire(w.t.Context(), id, false)
	if err != nil {
		w.say("old lps: %v", err)
		return
	}
	w.say("old lps takes %s", w.short(l.Key))
	w.maybe = true
	w.key(l.Key).sent = true
	w.old = &oldFlight{j, id, l.Key}
}

func (w *signWorld) oldEnds() {
	o := w.old
	w.old = nil
	w.cur = &signRun{name: "old lps", newKey: true}
	how := w.rnd.IntN(4)
	w.key(o.key).last = w.clock()
	switch how {
	case 0:
		w.say("old lps sends %s: refused", w.short(o.key))
		o.j.Outcome(o.id, o.key, false)
		return
	case 1:
		w.say("old lps sends %s: never arrived", w.short(o.key))
	default:
		did := w.admit(o.key)
		w.say("old lps sends %s: %s", w.short(o.key), did)
		if did == "bill" {
			w.bill(o.key)
		}
	}
	if how == 3 {
		out := filepath.Join(w.home, "old.jpg")
		w.written[out] = true
		o.j.Delivered(o.id, o.key, out, w.status == "trial")
	} else {
		o.j.Outcome(o.id, o.key, true)
	}
}

func TestAnySequenceOfSignsKeepsThePromises(t *testing.T) {
	from, to := uint64(1), uint64(100)
	if s := os.Getenv("LPS_SEQUENCES"); s != "" { // for a longer search
		a, b, _ := strings.Cut(s, "-")
		from, _ = strconv.ParseUint(a, 10, 64)
		to, _ = strconv.ParseUint(b, 10, 64)
		if from == 0 || to < from {
			t.Fatal("LPS_SEQUENCES is the first and the last sequence, such as 1-2000")
		}
	}
	stats, mu := map[string]int{}, sync.Mutex{}
	t.Cleanup(func() { t.Log(stats) })
	for seed := from; seed <= to; seed++ {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			w := &signWorld{t: t, rnd: rand.New(rand.NewPCG(seed, 7)), real: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
				keys: map[string]*apiKey{}, written: map[string]bool{}, status: "approved", stats: map[string]int{}}
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				for k, n := range w.stats {
					stats[k] += n
				}
			}()
			w.home = filepath.Join(t.TempDir(), "home")
			os.MkdirAll(w.home, 0o700)
			w.file = filepath.Join(w.home, "a.jpg")
			os.WriteFile(w.file, jpeg, 0o600)
			if w.rnd.IntN(3) == 0 {
				w.status = "trial"
			}
			w.srv = httptest.NewServer(w)
			defer w.srv.Close()
			w.mu.Lock()
			defer w.mu.Unlock()
			w.calm = w.rnd.IntN(2) == 0
			if w.status == "approved" && (w.calm || w.rnd.IntN(3) == 0) {
				*w.key("job-42-elsewhere") = apiKey{billed: true, at: w.real.Add(-time.Duration(w.rnd.IntN(23)) * time.Hour)}
			}
			for range 3 {
				if w.calm {
					break
				}
				if w.rnd.IntN(3) == 0 && w.old == nil {
					w.oldStarts()
				}
				if w.old != nil && w.rnd.IntN(2) == 0 {
					w.oldEnds()
				}
			}
			steps := 5 + w.rnd.IntN(8)
			if w.calm {
				steps += 4
			}
			for range steps {
				w.real = w.real.Add(time.Minute)
				if w.calm {
					switch n := w.rnd.IntN(12); {
					case n < 2:
						w.say("ten hours pass")
						w.real = w.real.Add(10 * time.Hour)
					case n < 6:
						w.lps(true, false)
					case n < 9 && len(w.order) > 0 && w.status == "approved":
						w.hinted = w.order[w.rnd.IntN(min(2, len(w.order)))]
						w.lps(false, true)
					default:
						w.lps(false, false)
					}
					continue
				}
				switch n := w.rnd.IntN(15); {
				case n == 0:
					w.say("a day passes")
					w.real = w.real.Add(25 * time.Hour)
				case n == 1:
					w.say("twelve hours pass")
					w.real = w.real.Add(12 * time.Hour)
				case n == 2 && w.old != nil:
					w.oldEnds()
				case n == 3 && w.skew == 0:
					w.skew = 48 * time.Hour
					w.say("the clock is two days fast")
				case n == 4 && w.skew > 0:
					w.skew = 0
					w.say("the clock is set right")
				case n == 5 && w.hinted != "" && w.status == "approved":
					w.lps(false, true)
				case n == 6 || n == 12:
					w.lps(true, false)
				case n > 12 && len(w.keys) > 0 && w.status == "approved": // each run prints its key, so the user has them all
					w.hinted = w.order[w.rnd.IntN(len(w.order))]
					w.lps(false, true)
				default:
					w.lps(false, false)
				}
			}
		})
	}
}
