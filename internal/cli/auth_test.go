package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lensproof/lps-cli/internal/keyring"
)

type memKeyring struct {
	items   map[string]string
	failSet bool
}

func (m *memKeyring) Name() string { return "test keychain" }
func (m *memKeyring) Get(o string) (string, error) {
	if v, ok := m.items[o]; ok {
		return v, nil
	}
	return "", keyring.ErrNotFound
}
func (m *memKeyring) Set(o, k string) error {
	if m.failSet {
		return errors.New("locked")
	}
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[o] = k
	return nil
}
func (m *memKeyring) Delete(o string) error {
	if _, ok := m.items[o]; !ok {
		return keyring.ErrNotFound
	}
	delete(m.items, o)
	return nil
}

var (
	loginKey   = "lps_live_" + strings.Repeat("ab", 8) + "_" + strings.Repeat("L", 43)
	trialUsage = reply{body: []byte(`{"status":"trial","starterRemaining":7}`)}
)

// loginHarness has no key in the environment, like a fresh machine.
func loginHarness(t *testing.T, api *fakeAPI) (*harness, *memKeyring) {
	h := newHarness(t, api)
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	kr := &memKeyring{}
	h.keyring = kr
	return h, kr
}

func TestLoginAtATerminalChecksThenSavesThenEveryCommandUsesIt(t *testing.T) {
	api := newAPI(t, trialUsage, trialUsage)
	h, kr := loginHarness(t, api)
	h.stdinTTY = true
	h.secret = func(context.Context, string) (string, error) { return loginKey + "\n", nil }
	if code := h.run("login"); code != 0 {
		t.Fatalf("login exit %d: %s", code, h.stderr.String())
	}
	if kr.items[api.srv.URL] != loginKey {
		t.Fatalf("not saved for the origin: %v", kr.items)
	}
	if got := api.requests(); len(got) != 1 || got[0].path != "/v1/usage" || got[0].header.Get("Authorization") != "Bearer "+loginKey {
		t.Fatalf("key not checked with usage first: %+v", got)
	}
	if strings.Contains(h.stdout.String()+h.stderr.String(), loginKey[20:]) {
		t.Fatal("login printed the key")
	}
	if !strings.Contains(h.stderr.String(), "7 starter signatures left") {
		t.Fatalf("summary: %q", h.stderr.String())
	}
	// The next command finds the key in the keychain.
	if code := h.run("status", "--json"); code != 0 || h.json()["source"] != "keychain" {
		t.Fatalf("status exit %d: %s", code, h.stdout.String())
	}
}

func TestLoginRefusesWithoutATerminal(t *testing.T) {
	// An agent has no terminal: it must ask the person, not drive login.
	h, kr := loginHarness(t, nil)
	h.stdin = loginKey + "\n"
	if code := h.run("login", "--json"); code != 2 || errCode(h.json()) != "needs_terminal" {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	if len(kr.items) != 0 {
		t.Fatal("saved a key")
	}
}

func TestLoginWithKeyReadsStdinForCI(t *testing.T) {
	api := newAPI(t, reply{body: []byte(`{"status":"approved"}`)})
	h, kr := loginHarness(t, api)
	h.stdin = loginKey + "\n"
	if code := h.run("login", "--with-key", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	m := h.json()
	if kr.items[api.srv.URL] != loginKey || m["workspace"] != "approved" || m["key"] != "lps_live_abab…" {
		t.Fatalf("result %v, saved %v", m, kr.items)
	}
}

func TestLoginWithKeyAtATerminalStillPrompts(t *testing.T) {
	api := newAPI(t, trialUsage)
	h, kr := loginHarness(t, api)
	h.stdinTTY = true
	prompted := false
	h.secret = func(context.Context, string) (string, error) { prompted = true; return loginKey, nil }
	if code := h.run("login", "--with-key"); code != 0 || !prompted || kr.items[api.srv.URL] != loginKey {
		t.Fatalf("exit %d, prompted %v", code, prompted)
	}
}

func TestLoginSavesNothingTheAPIRefuses(t *testing.T) {
	for _, rp := range []reply{
		{status: 401, code: "unauthorized"},
		{status: 403, code: "key_revoked"},
		{status: 403, code: "key_expired"},
	} {
		api := newAPI(t, rp)
		h, kr := loginHarness(t, api)
		h.stdin = loginKey
		code := h.run("login", "--with-key", "--json")
		if code != 3 || len(kr.items) != 0 || !strings.Contains(h.stdout.String(), "Nothing was saved") {
			t.Fatalf("%s: exit %d, saved %v: %s", rp.code, code, kr.items, h.stdout.String())
		}
	}
}

func TestLoginRefusesAMalformedKeyWithoutSending(t *testing.T) {
	api := newAPI(t)
	h, kr := loginHarness(t, api)
	h.stdin = "sk-not-a-lens-key\n"
	if code := h.run("login", "--with-key", "--json"); code != 3 || errCode(h.json()) != "malformed_api_key" || len(api.requests()) != 0 || len(kr.items) != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestLoginNeverTakesTheKeyAsAnArgument(t *testing.T) {
	h, _ := loginHarness(t, nil)
	if code := h.run("login", loginKey, "--json"); code != 2 || strings.Contains(h.stdout.String(), loginKey[20:]) {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestLoginWithoutAKeychainRefusesAndNeverWritesAFile(t *testing.T) {
	h, _ := loginHarness(t, nil)
	h.keyring = nil
	h.stdin = loginKey
	if code := h.run("login", "--with-key", "--json"); code != 2 || errCode(h.json()) != "no_keychain" {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestLoginReportsAKeychainThatDidNotSave(t *testing.T) {
	api := newAPI(t, trialUsage)
	h, kr := loginHarness(t, api)
	kr.failSet = true
	h.stdin = loginKey
	if code := h.run("login", "--with-key", "--json"); code != 1 || errCode(h.json()) != "keychain_write_failed" {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestEnvironmentKeyWinsOverTheKeychain(t *testing.T) {
	api := newAPI(t, trialUsage)
	h, kr := loginHarness(t, api)
	kr.items = map[string]string{api.srv.URL: loginKey}
	h.vars["LENS_PROOF_SIGN_API_KEY"] = stubAuth
	if code := h.run("status", "--json"); code != 0 || h.json()["source"] != "env" {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	if got := api.requests()[0].header.Get("Authorization"); got != "Bearer "+stubAuth {
		t.Fatal("sent the keychain key, not the environment's")
	}
}

func TestKeychainKeyIsRedactedLikeAnEnvironmentKey(t *testing.T) {
	// The API echoes the key in an error: it must come out as [redacted].
	api := newAPI(t, reply{status: 403, body: []byte(`{"error":{"code":"forbidden","message":"bad key ` + loginKey + `"}}`)})
	h, kr := loginHarness(t, api)
	kr.items = map[string]string{api.srv.URL: loginKey}
	h.run("usage")
	if strings.Contains(h.stderr.String(), loginKey) || !strings.Contains(h.stderr.String(), "[redacted]") {
		t.Fatalf("stderr %q", h.stderr.String())
	}
}

func TestRefusedKeychainKeyPointsAtLogin(t *testing.T) {
	api := newAPI(t, reply{status: 401, code: "unauthorized"})
	h, kr := loginHarness(t, api)
	kr.items = map[string]string{api.srv.URL: loginKey}
	if code := h.run("usage", "--json"); code != 3 || !strings.Contains(h.stdout.String(), "lps login") {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestNoKeyAnywhereSaysRunLogin(t *testing.T) {
	h, _ := loginHarness(t, newAPI(t))
	if code := h.run("status", "--json"); code != 3 || errCode(h.json()) != "missing_api_key" || !strings.Contains(h.stdout.String(), "lps login") {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
}

func TestKeysAreSavedPerOrigin(t *testing.T) {
	h, kr := loginHarness(t, newAPI(t))
	kr.items = map[string]string{"https://sign-api.lensproof.app": loginKey}
	if code := h.run("status", "--json"); code != 3 || errCode(h.json()) != "missing_api_key" {
		t.Fatalf("production key answered for a test origin: exit %d", code)
	}
}

func TestLogoutRemovesAndIsSafeToRepeat(t *testing.T) {
	api := newAPI(t)
	h, kr := loginHarness(t, api)
	kr.items = map[string]string{api.srv.URL: loginKey}
	if code := h.run("logout", "--json"); code != 0 || h.json()["removed"] != true || len(kr.items) != 0 {
		t.Fatalf("exit %d: %s", code, h.stdout.String())
	}
	if code := h.run("logout", "--json"); code != 0 || h.json()["removed"] != false {
		t.Fatalf("second logout exit %d: %s", code, h.stdout.String())
	}
	if len(api.requests()) != 0 {
		t.Fatal("logout called the API")
	}
}

func TestLoginRedactsAKeyTheAPIEchoes(t *testing.T) {
	api := newAPI(t, reply{status: 401, body: []byte(`{"error":{"code":"unauthorized","message":"unknown key ` + loginKey + `"}}`)})
	h, _ := loginHarness(t, api)
	h.stdin = loginKey
	h.run("login", "--with-key")
	if strings.Contains(h.stderr.String(), loginKey) || !strings.Contains(h.stderr.String(), "[redacted]") {
		t.Fatalf("stderr %q", h.stderr.String())
	}
}

func TestLoginSavesOnlyAfterARealUsageAnswer(t *testing.T) {
	// A captive portal or a wrong origin can answer 200 with a web page.
	api := newAPI(t, reply{body: []byte("<html>sign in to the wifi</html>")})
	h, kr := loginHarness(t, api)
	h.stdin = loginKey
	if code := h.run("login", "--with-key", "--json"); code != 6 || errCode(h.json()) != "unexpected_response" || len(kr.items) != 0 {
		t.Fatalf("exit %d, saved %v: %s", code, kr.items, h.stdout.String())
	}
}

func TestStatusAndLoginReportOrgIDWhenPresentAndFallBackWhenAbsent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		wantOrgID string
	}{
		{"approved with orgId", `{"orgId":"org_01TEST","status":"approved"}`, "org_01TEST"},
		{"trial with orgId", `{"orgId":"org_01TRIAL","status":"trial","starterRemaining":5}`, "org_01TRIAL"},
		{"older server without orgId", `{"status":"approved"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newAPI(t, reply{body: []byte(tc.body)}, reply{body: []byte(tc.body)}, reply{body: []byte(tc.body)}, reply{body: []byte(tc.body)})
			h := newHarness(t, api)
			if code := h.run("status", "--json"); code != 0 {
				t.Fatalf("status --json exit %d: %s", code, h.stdout.String())
			}
			m := h.json()
			got, has := m["orgId"]
			if tc.wantOrgID == "" {
				if has {
					t.Fatalf("status --json unexpectedly included orgId: %v", m)
				}
			} else if got != tc.wantOrgID {
				t.Fatalf("status --json orgId = %v, want %q", got, tc.wantOrgID)
			}

			if code := h.run("status"); code != 0 {
				t.Fatalf("status exit %d: %s", code, h.stderr.String())
			}
			if tc.wantOrgID == "" {
				if strings.Contains(h.stdout.String(), "Organization:") {
					t.Fatalf("status printed Organization without orgId: %q", h.stdout.String())
				}
			} else if !strings.Contains(h.stdout.String(), "Organization: "+tc.wantOrgID) {
				t.Fatalf("status stdout missing orgId %q: %q", tc.wantOrgID, h.stdout.String())
			}

			lh, _ := loginHarness(t, api)
			lh.stdin = loginKey + "\n"
			if code := lh.run("login", "--with-key", "--json"); code != 0 {
				t.Fatalf("login --json exit %d: %s", code, lh.stdout.String())
			}
			lm := lh.json()
			gotLogin, hasLogin := lm["orgId"]
			if tc.wantOrgID == "" {
				if hasLogin {
					t.Fatalf("login --json unexpectedly included orgId: %v", lm)
				}
			} else if gotLogin != tc.wantOrgID {
				t.Fatalf("login --json orgId = %v, want %q", gotLogin, tc.wantOrgID)
			}

			lh.stdin = loginKey + "\n"
			if code := lh.run("login", "--with-key"); code != 0 {
				t.Fatalf("login human exit %d: %s", code, lh.stderr.String())
			}
			if tc.wantOrgID == "" {
				if strings.Contains(lh.stderr.String(), "Organization:") {
					t.Fatalf("login printed Organization without orgId: %q", lh.stderr.String())
				}
			} else if !strings.Contains(lh.stderr.String(), "Organization: "+tc.wantOrgID) {
				t.Fatalf("login stderr missing orgId %q: %q", tc.wantOrgID, lh.stderr.String())
			}
		})
	}
}
