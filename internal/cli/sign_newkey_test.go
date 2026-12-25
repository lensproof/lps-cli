package cli

// With --new-key, a hint that says "run the same command again" makes yet another key, and a
// signature that was already billed is billed again. Ways the hint can fail a user:
//   - A lost or unusable answer tells them to repeat the flag.
//   - A refusal that billed nothing tells them to drop the flag, and nothing is then sent.

import (
	"strings"
	"testing"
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
		})
	}
}
