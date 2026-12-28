package cli

// With --new-key, a hint that says "run the same command again" makes yet another key, and a
// signature that was already billed is billed again. Ways the hint can fail a user:
//   - A lost or unusable answer tells them to repeat the flag.
//   - A refusal that billed nothing tells them to drop the flag, and nothing is then sent.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignNewKeyHintDropsTheFlagOnlyAfterASendThatMayBeBilled(t *testing.T) {
	for name, c := range map[string]struct {
		second reply
		drop   bool
	}{
		"unusable answer":          {reply{body: []byte("not a picture")}, true},
		"server error":             {reply{status: 500, code: "internal_error"}, true},
		"refused before admission": {reply{status: 503, code: "server_busy", headers: map[string]string{"Retry-After": "600"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, reply{body: signedJPEG}, c.second, c.second, c.second, c.second, c.second, c.second)
			h := newHarness(t, api)
			photo := h.file("cat.jpg", jpeg)
			if exit := h.run("sign", photo, "--json"); exit != exitOK {
				t.Fatal(exit, h.stdout.String())
			}
			h.stdout.Reset()
			if exit := h.run("sign", photo, "--new-key", "-o", h.dir+"/again.jpg", "--json"); exit == exitOK {
				t.Fatal("the second run succeeded")
			}
			if got := strings.Contains(h.stdout.String(), "without --new-key"); got != c.drop {
				t.Errorf("says to drop --new-key: %v, want %v\n%s", got, c.drop, h.stdout.String())
			}
			if !c.drop && strings.Contains(h.stdout.String(), "same Idempotency-Key") {
				t.Errorf("with --new-key, the rerun has a new key: %s", h.stdout.String())
			}
		})
	}
}

func usageOf(status string) reply { return reply{body: []byte(`{"status":"` + status + `"}`)} }

// The user agreed to one more signature, and the API refused it. The next run is about the file from
// before, and not a bill that the user no longer expects.
func TestSignAfterARefusedNewKeyIsAboutTheSendBefore(t *testing.T) {
	refused := reply{status: 402, code: "credit_limit_reached"}
	for name, c := range map[string]struct {
		first   reply
		newKey  []string
		later   time.Duration
		exit    int
		billing string // the key of the last run
	}{
		"lost":                    {reply{status: 502, code: "signing_failed"}, []string{"--new-key"}, time.Hour, exitOK, "the first one"},
		"lost, own key":           {reply{status: 502, code: "signing_failed"}, []string{"--idempotency-key", "job-42"}, time.Hour, exitOK, "the first one"},
		"delivered, two days ago": {reply{body: signedJPEG}, []string{"--new-key"}, 48 * time.Hour, exitNeedsNewKey, "none"},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t)
			now := c.first
			api.answer = func(r got) reply {
				if r.path == "/v1/usage" {
					return usageOf("approved")
				}
				return now
			}
			h := newHarness(t, api)
			photo := h.file("cat.jpg", jpeg)
			sign := func(more ...string) int {
				h.stdout.Reset()
				return h.run(append([]string{"sign", photo, "--json", "--force"}, more...)...)
			}
			sign()
			first := signKeys(api)[0]
			h.pass(c.later)
			now = refused
			if exit := sign(c.newKey...); exit == exitOK {
				t.Fatal("the refused run succeeded")
			}
			now = reply{body: signedJPEG}
			before := len(signKeys(api))
			if exit := sign(); exit != c.exit {
				t.Fatalf("exit %d, want %d: %s", exit, c.exit, h.stdout.String())
			}
			if keys := signKeys(api)[before:]; c.billing == "none" && len(keys) > 0 || c.billing != "none" && keys[0] != first {
				t.Errorf("sent %v, want %s, %s", keys, c.billing, first)
			}
		})
	}
}

// A signature made with the caller's key counts as any other, also with the key that lps itself names
// after a refusal.
func TestSignRemembersTheCallersKey(t *testing.T) {
	for _, hinted := range []bool{false, true} {
		t.Run(fmt.Sprint("hinted ", hinted), func(t *testing.T) {
			api := newAPI(t)
			refusing := hinted
			api.answer = func(r got) reply {
				switch {
				case r.path == "/v1/usage":
					return usageOf("approved")
				case refusing:
					return reply{status: 429, code: "rate_limited_per_day", headers: map[string]string{"Retry-After": "600"}}
				}
				return reply{body: signedJPEG}
			}
			h := newHarness(t, api)
			photo, key := h.file("cat.jpg", jpeg), "job-42"
			if hinted {
				h.run("sign", photo, "--json")
				key, refusing = signKeys(api)[0], false
			}
			if exit := h.run("sign", photo, "--idempotency-key", key, "--json"); exit != exitOK {
				t.Fatal(exit, h.stdout.String())
			}
			before := len(signKeys(api))
			h.stdout.Reset()
			h.run("sign", photo, "-o", filepath.Join(h.dir, "b.jpg"), "--json")
			message, _ := failureOf(h.json())
			if keys := signKeys(api)[before:]; hinted && (len(keys) != 1 || keys[0] != key) {
				t.Errorf("sent %v within the day, want a free replay of %s", keys, key)
			} else if !hinted && (len(keys) > 0 || !strings.Contains(message, "already signed and written")) {
				t.Errorf("sent %v, and only the caller knows how old %s is: %s", keys, key, message)
			}
			h.pass(48 * time.Hour)
			for _, more := range [][]string{nil, {"--idempotency-key", key}} {
				before = len(signKeys(api))
				h.stdout.Reset()
				exit := h.run(append([]string{"sign", photo, "--json", "--force"}, more...)...)
				if n := len(signKeys(api)) - before; n != 0 || exit != exitNeedsNewKey {
					t.Errorf("two days later, with %v: exit %d and %d sends, and nobody was asked\n%s", more, exit, n, h.stdout.String())
				}
			}
		})
	}
}

// The question names the file that is there, or the user pays for one that they have.
func TestSignNamesTheFileThatTheCallersKeySigned(t *testing.T) {
	api := newAPI(t)
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("approved")
		}
		return reply{body: signedJPEG}
	}
	h := newHarness(t, api)
	photo, out := h.file("cat.jpg", jpeg), filepath.Join(h.dir, "signed.jpg")
	if exit := h.run("sign", photo, "--idempotency-key", "job-42", "-o", out, "--json"); exit != exitOK {
		t.Fatal(exit, h.stdout.String())
	}
	h.pass(48 * time.Hour)
	h.stdout.Reset()
	h.run("sign", photo, "--json")
	if message, _ := failureOf(h.json()); !strings.Contains(message, "already signed and written to "+out) {
		t.Errorf("%s is there, and lps says %q", out, message)
	}
}

// A key that is too old does not hide another one that can still be free.
func TestSignNamesTheKeyThatCanStillBeFree(t *testing.T) {
	api := newAPI(t)
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("approved")
		}
		return reply{status: 502, code: "signing_failed"}
	}
	h := newHarness(t, api)
	photo := h.file("cat.jpg", jpeg)
	h.run("sign", photo, "--json")
	first := signKeys(api)[0]
	h.pass(20 * time.Hour)
	h.run("sign", photo, "--new-key", "--json")
	keys := signKeys(api)
	second := keys[len(keys)-1]
	h.pass(time.Hour)
	h.run("sign", photo, "--idempotency-key", first, "--json")
	h.pass(3 * time.Hour)
	before := len(signKeys(api))
	h.stdout.Reset()
	exit := h.run("sign", photo, "--json")
	if _, hint := failureOf(h.json()); exit != exitNeedsNewKey || len(signKeys(api)) != before || !strings.Contains(hint, second) || strings.Contains(hint, first) {
		t.Errorf("exit %d, and of %s (24 hours old) and %s (4 hours old) the hint names: %q", exit, first, second, hint)
	}
}

// Without a record, a later run signs again and is billed. The caller has to know.
func TestSignSaysThatTheCallersKeyIsNotSaved(t *testing.T) {
	for _, writable := range []bool{true, false} {
		api := newAPI(t)
		api.answer = func(r got) reply {
			if r.path == "/v1/usage" {
				return usageOf("approved")
			}
			return reply{body: signedJPEG}
		}
		h := newHarness(t, api)
		photo := h.file("cat.jpg", jpeg)
		if !writable {
			h.vars["LPS_STATE_DIR"] = h.file("not-a-folder", nil)
		}
		if exit := h.run("sign", photo, "--idempotency-key", "job-42"); exit != exitOK {
			t.Fatal(exit, h.stderr.String())
		}
		if got := strings.Contains(h.stderr.String(), "could not be saved"); got == writable {
			t.Errorf("writable %v: %s", writable, h.stderr.String())
		}
	}
}

// A send that lies ahead was not sent "more than a day ago", and the clock is what the user can put right.
func TestSignSaysThatTheClockWasSetBack(t *testing.T) {
	api := newAPI(t)
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("approved")
		}
		return reply{status: 502, code: "signing_failed"}
	}
	h := newHarness(t, api)
	photo := h.file("cat.jpg", jpeg)
	h.run("sign", photo, "--json")
	h.pass(-2 * time.Hour)
	before := len(signKeys(api))
	h.stdout.Reset()
	exit := h.run("sign", photo, "--json")
	message, hint := failureOf(h.json())
	if exit != exitNeedsNewKey || len(signKeys(api)) != before || strings.Contains(message+hint, "ago") || !strings.Contains(hint, "clock") {
		t.Errorf("exit %d: %s %s", exit, message, hint)
	}
}

// The API counts a key's day from its first send, whoever chose the key for a later one.
func TestSignKeepsTheAgeOfAKeyThatTheCallerSendsAgain(t *testing.T) {
	api := newAPI(t)
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("approved")
		}
		return reply{status: 502, code: "signing_failed"}
	}
	h := newHarness(t, api)
	photo := h.file("cat.jpg", jpeg)
	h.run("sign", photo, "--json")
	key := signKeys(api)[0]
	h.pass(20 * time.Hour)
	h.run("sign", photo, "--idempotency-key", key, "--json")
	h.pass(10 * time.Hour)
	before := len(signKeys(api))
	h.stdout.Reset()
	if exit := h.run("sign", photo, "--json"); exit != exitNeedsNewKey || len(signKeys(api)) != before {
		t.Errorf("30 hours after the first send: exit %d, sent %v, and the API can bill it again", exit, signKeys(api)[before:])
	}
}

// A starter workspace bills every request. The signature from before counts again when --new-key sent nothing.
func TestSignRemembersTheFileAfterAnOfflineNewKey(t *testing.T) {
	api := newAPI(t)
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("trial")
		}
		return reply{body: signedJPEG}
	}
	h := newHarness(t, api)
	photo := h.file("cat.jpg", jpeg)
	h.run("sign", photo, "--json")
	online := goOffline(t, api)
	h.stdout.Reset()
	if exit := h.run("sign", photo, "--new-key", "--force", "--json"); exit != exitTryLater {
		t.Fatal(exit, h.stdout.String())
	}
	if _, hint := failureOf(h.json()); !strings.Contains(hint, "nothing was sent") {
		t.Errorf("offline hint = %q", hint)
	}
	online()
	h.stdout.Reset()
	if exit := h.run("sign", photo, "--force", "--json"); exit != exitNeedsNewKey || len(signKeys(api)) != 1 {
		t.Errorf("exit %d and %d signatures, and nobody was asked\n%s", exit, len(signKeys(api)), h.stdout.String())
	}
}

// lps can refuse the caller's key before it sends anything: it is too old, or usage gives no answer, or the
// workspace is a starter one. Then the next run is still about what was there before.
func TestSignForgetsACallersKeyThatWasNotSent(t *testing.T) {
	for name, c := range map[string]struct {
		usage reply
		later time.Duration
		exit  int
	}{
		"too old":           {usageOf("approved"), 48 * time.Hour, exitNeedsNewKey},
		"no answer":         {reply{status: 500, code: "internal_error"}, time.Hour, exitTryLater},
		"starter workspace": {usageOf("trial"), time.Hour, exitNeedsNewKey},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t)
			usage, answer := usageOf("approved"), reply{status: 502, code: "signing_failed"}
			api.answer = func(r got) reply {
				if r.path == "/v1/usage" {
					return usage
				}
				return answer
			}
			h := newHarness(t, api)
			photo := h.file("cat.jpg", jpeg)
			h.run("sign", photo, "--json") // the older key, lost
			older := signKeys(api)[0]
			h.pass(c.later)
			answer = reply{body: signedJPEG}
			if exit := h.run("sign", photo, "--new-key", "--json"); exit != exitOK {
				t.Fatal(exit, h.stdout.String())
			}
			sent := len(signKeys(api))
			newer := signKeys(api)[sent-1]
			if name == "too old" {
				h.pass(25 * time.Hour)
			}
			remembered, _ := filepath.Glob(filepath.Join(h.state, "*.approved"))
			for _, f := range remembered { // so that lps asks usage
				os.Remove(f)
			}
			usage = c.usage
			h.stdout.Reset()
			if exit := h.run("sign", photo, "--idempotency-key", older, "--json", "--force"); exit != c.exit || len(signKeys(api)) != sent {
				t.Fatalf("exit %d, want %d and no send: %s", exit, c.exit, h.stdout.String())
			}
			h.stdout.Reset()
			usage = usageOf("approved")
			h.run("sign", photo, "--json", "--force")
			keys := signKeys(api)[sent:]
			if name == "too old" {
				if message, _ := failureOf(h.json()); len(keys) != 0 || !strings.Contains(message, "already signed and written") {
					t.Errorf("sent %v, and says %q, but the newer file is there", keys, message)
				}
			} else if len(keys) != 1 || keys[0] != newer {
				t.Errorf("sent %v, want the newer key %s", keys, newer)
			}
		})
	}
}

// billingAPI is the API of docs/limits for an approved organization: a key is forgotten 24 hours after its billed
// request, and has one free replay until then. bills counts the billed requests of each key.
func billingAPI(t *testing.T) (h *harness, api *fakeAPI, bills map[string]int, say func(reply)) {
	api = newAPI(t)
	h = newHarness(t, api)
	bills = map[string]int{}
	at, replayed, now := map[string]time.Time{}, map[string]bool{}, reply{body: signedJPEG}
	api.answer = func(r got) reply {
		key := r.header.Get("Idempotency-Key")
		switch known := h.now.Sub(at[key]) < 24*time.Hour; {
		case r.path == "/v1/usage":
			return usageOf("approved")
		case now.status == 429 || now.hangUp: // not admitted
		case known && replayed[key]:
			return reply{status: 409, code: "idempotency_key_used"}
		case known:
			replayed[key] = true
		default:
			bills[key]++
			at[key], replayed[key] = h.now, false
		}
		return now
	}
	return h, api, bills, func(r reply) { now = r }
}

// The API counts a key's day from its first send, also when newer keys have pushed it out of the entry.
func TestSignKeepsTheAgeOfAKeyThatNewerOnesReplaced(t *testing.T) {
	h, api, bills, say := billingAPI(t)
	photo := h.file("cat.jpg", jpeg)
	sign := func(more ...string) int {
		h.stdout.Reset()
		return h.run(append([]string{"sign", photo, "--json", "--force"}, more...)...)
	}
	say(reply{body: []byte("cut off")})
	sign()
	first := signKeys(api)[0]
	say(reply{body: signedJPEG})
	for range 2 {
		h.pass(time.Hour)
		sign("--new-key")
	}
	h.pass(18 * time.Hour)
	if exit := sign("--idempotency-key", first); exit != exitOK || bills[first] != 1 {
		t.Fatalf("exit %d, and billed %d times, want the free replay", exit, bills[first])
	}
	h.pass(10 * time.Hour)
	for _, more := range [][]string{nil, {"--idempotency-key", first}} {
		if exit := sign(more...); exit != exitNeedsNewKey || bills[first] != 1 {
			t.Errorf("30 hours after its first send, with %v: exit %d, and billed %d times", more, exit, bills[first])
		}
	}
}

// A send that the API refused, or that never left, changes nothing: neither which key is next, nor the question.
func TestSignIsAsBeforeAfterACallersKeyWasRefused(t *testing.T) {
	for _, offline := range []bool{false, true} {
		for _, asked := range []bool{false, true} {
			t.Run(fmt.Sprint("offline ", offline, ", with a question ", asked), func(t *testing.T) {
				h, api, _, say := billingAPI(t)
				photo := h.file("cat.jpg", jpeg)
				sign := func(more ...string) int {
					h.stdout.Reset()
					return h.run(append([]string{"sign", photo, "--json", "--force"}, more...)...)
				}
				say(reply{hangUp: true})
				sign()
				first := signKeys(api)[0]
				h.pass(time.Minute)
				if asked { // two keys as an older lps leaves them
					entries, _ := filepath.Glob(filepath.Join(h.state, "*.json"))
					one, _ := os.ReadFile(entries[0])
					at := h.now.UTC().Format(time.RFC3339Nano)
					two := fmt.Sprintf(`{"idempotencyKey":"job-7","exposedAt":%q,"touchedAt":%q,"others":[%s]}`, at, at, one)
					if err := os.WriteFile(entries[0], []byte(two), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					say(reply{body: signedJPEG})
					sign("--new-key")
				}
				second := signKeys(api)[len(signKeys(api))-1]
				say(reply{status: 429, code: "rate_limited_per_day", headers: map[string]string{"Retry-After": "600"}})
				online := func() {}
				if offline {
					online = goOffline(t, api)
				}
				if exit := sign("--idempotency-key", first); exit == exitOK {
					t.Fatal("the refused run succeeded")
				}
				online()
				say(reply{body: signedJPEG})
				before := len(signKeys(api))
				exit := sign()
				switch keys := signKeys(api)[before:]; {
				case asked && (exit != exitNeedsNewKey || len(keys) > 0):
					t.Errorf("exit %d, sent %v: the question is gone, and nothing was sent since", exit, keys)
				case !asked && (len(keys) != 1 || keys[0] != second):
					t.Errorf("exit %d, sent %v, want a free replay of %s", exit, keys, second)
				}
			})
		}
	}
}

// Where else the caller used the key, and when, only they know. A day after that it is billed as new.
func TestSignDoesNotTakeAKeyFromElsewhereForANewOne(t *testing.T) {
	h, api, bills, say := billingAPI(t)
	photo := h.file("cat.jpg", jpeg)
	say(reply{body: []byte("cut off")})
	h.run("sign", photo, "--json")
	key := signKeys(api)[0]
	say(reply{body: signedJPEG})
	h.vars["LPS_STATE_DIR"] = filepath.Join(h.dir, "another-computer")
	h.pass(20 * time.Hour)
	out := filepath.Join(h.dir, "there.jpg")
	if exit := h.run("sign", photo, "--idempotency-key", key, "-o", out, "--json"); exit != exitOK || bills[key] != 1 {
		t.Fatal(exit, bills)
	}
	h.pass(10 * time.Hour)
	h.stdout.Reset()
	exit := h.run("sign", photo, "--json")
	if message, _ := failureOf(h.json()); exit != exitNeedsNewKey || bills[key] != 1 || !strings.Contains(message, out) {
		t.Errorf("exit %d, billed %d times: %s", exit, bills[key], message)
	}
}

// That it can be older than lps knows stays with the key, also when newer ones have pushed it out of the entry.
func TestSignKnowsAKeyFromElsewhereAgain(t *testing.T) {
	for _, between := range []int{0, 2} {
		h, _, bills, say := billingAPI(t)
		photo := h.file("cat.jpg", jpeg)
		say(reply{body: []byte("cut off")})
		state := h.vars["LPS_STATE_DIR"]
		h.vars["LPS_STATE_DIR"] = filepath.Join(h.dir, "another-computer")
		h.run("sign", photo, "--idempotency-key", "job-42", "--json")
		h.vars["LPS_STATE_DIR"] = state
		h.pass(5 * time.Hour)
		h.run("sign", photo, "--idempotency-key", "job-42", "--json")
		for range between {
			h.pass(time.Minute)
			h.run("sign", photo, "--new-key", "--json")
		}
		h.run("sign", photo, "--idempotency-key", "job-42", "--json")
		h.pass(21 * time.Hour)
		if exit := h.run("sign", photo, "--json"); exit != exitNeedsNewKey || bills["job-42"] != 1 {
			t.Errorf("%d keys between: exit %d, and the key is billed %d times", between, exit, bills["job-42"])
		}
	}
}

// The run was billed for all lps knows, whatever the API said last. The same command again is billed once more.
func TestSignNewKeyLostAndThenRefusedSaysToDropTheFlag(t *testing.T) {
	h, api, _, say := billingAPI(t)
	say(reply{status: 502, code: "signing_failed"})
	h.sleep = func(context.Context, time.Duration) error {
		say(reply{status: 429, code: "rate_limited_per_day"})
		answer := api.answer
		api.answer = func(r got) reply {
			if r.path == "/v1/usage" {
				return answer(r)
			}
			return reply{status: 403, code: "customer_paused"}
		}
		return nil
	}
	exit := h.run("sign", h.file("cat.jpg", jpeg), "--new-key", "--json")
	if _, hint := failureOf(h.json()); exit != exitAccount || !strings.Contains(hint, "without --new-key") || !strings.Contains(hint, "admin") {
		t.Errorf("exit %d: %q", exit, hint)
	}
}

// After a lost send of the caller's own key, the question is about what there is: that key, or a file signed before.
func TestSignSaysWhatIsThereAfterACallersKeyWasLost(t *testing.T) {
	for _, before := range []bool{false, true} {
		h, _, _, say := billingAPI(t)
		photo, out := h.file("cat.jpg", jpeg), filepath.Join(h.dir, "signed.jpg")
		want := []string{"with a key that you gave", "--idempotency-key job-42 is a free replay"}
		if before {
			h.run("sign", photo, "-o", out, "--json")
			h.pass(48 * time.Hour)
			want = []string{"already signed and written to " + out}
		}
		say(reply{hangUp: true})
		h.run("sign", photo, "--idempotency-key", "job-42", "--json")
		h.stdout.Reset()
		exit := h.run("sign", photo, "--json")
		message, hint := failureOf(h.json())
		for _, part := range want {
			if exit != exitNeedsNewKey || !strings.Contains(message+" "+hint, part) {
				t.Errorf("signed before %v: exit %d, %q is not in: %s %s", before, exit, part, message, hint)
			}
		}
	}
}
