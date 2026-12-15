package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	lpscli "github.com/lensproof/lps-cli"
)

// The agent guide is the contract agents read. These tests fail when it names a command or a
// flag the binary does not accept, or when its exit codes drift from the code.

func TestHelpAgentsPrintsTheSkill(t *testing.T) {
	h := newHarness(t, nil)
	code := h.run("help", "agents")
	if code != exitOK || h.stdout.String() != lpscli.Skill {
		t.Fatalf("exit %d, printed %d bytes, want the %d-byte skill", code, h.stdout.Len(), len(lpscli.Skill))
	}
}

func TestSkillExitTableMatchesCode(t *testing.T) {
	s := lpscli.Skill
	i, j := strings.Index(s, "<!-- exit-codes:start -->\n"), strings.Index(s, "<!-- exit-codes:end -->")
	if i < 0 || j < i {
		t.Fatal("skill has no exit-codes block")
	}
	got := s[i+len("<!-- exit-codes:start -->\n") : j]
	if got != exitCodesMarkdown() {
		t.Fatalf("skill exit table drifted from exitTable; replace it with:\n%s", exitCodesMarkdown())
	}
}

func TestSkillNamesOnlyRealCommands(t *testing.T) {
	for _, m := range regexp.MustCompile("`lps ([a-z]+)").FindAllStringSubmatch(lpscli.Skill, -1) {
		if _, ok := commands[m[1]]; !ok && m[1] != "help" {
			t.Errorf("skill names lps %s, which is not a command", m[1])
		}
	}
}

func TestSkillNamesOnlyRealFlags(t *testing.T) {
	// `-o <path>` takes a value; every other flag the skill names is a switch.
	flags := regexp.MustCompile("`(-{1,2}[a-z][a-z-]*)( <[a-z]+>)?`").FindAllStringSubmatch(lpscli.Skill, -1)
	if len(flags) == 0 {
		t.Fatal("found no flags in the skill")
	}
	for _, m := range flags {
		args := []string{m[1]}
		if m[2] != "" {
			args = append(args, "x")
		}
		accepted := false
		for name := range commands {
			h := newHarness(t, nil)
			if code := h.run(append(append([]string{name}, args...), "--help")...); code == exitOK {
				accepted = true
				break
			}
		}
		if !accepted {
			t.Errorf("no command accepts %s", strings.Join(args, " "))
		}
	}
}

func exitCodesMarkdown() string {
	var b strings.Builder
	b.WriteString("| Code | Meaning | Next |\n| --- | --- | --- |\n")
	for _, e := range exitTable {
		fmt.Fprintf(&b, "| %d | %s | %s |\n", e.code, e.meaning, e.next)
	}
	return b.String()
}

func TestSkillNamesOnlyRealErrorCodes(t *testing.T) {
	// An agent branches on these codes; a code the CLI never sends is a dead branch.
	i := strings.Index(lpscli.Skill, "## When something fails")
	if i < 0 {
		t.Fatal("skill has no failure section")
	}
	checkCodesExist(t, "skill", lpscli.Skill[i:])
}

func TestTroubleshootingNamesOnlyRealCodesAndCommands(t *testing.T) {
	checkCodesExist(t, "TROUBLESHOOTING.md", lpscli.Troubleshooting)
	for _, m := range regexp.MustCompile("`lps ([a-z]+)").FindAllStringSubmatch(lpscli.Troubleshooting, -1) {
		if _, ok := commands[m[1]]; !ok && m[1] != "help" {
			t.Errorf("TROUBLESHOOTING.md names lps %s, which does not exist", m[1])
		}
	}
	if code := Run(context.Background(), []string{"help", "troubleshooting"}, Env{Getenv: func(string) string { return "" }, Stdout: io.Discard, Stderr: io.Discard}); code != 0 {
		t.Fatalf("lps help troubleshooting exit %d", code)
	}
}

// checkCodesExist fails for each backticked snake_case error code in text that no Go file of
// the CLI sends. Validation codes (camelCase.dotted) and env vars do not match the pattern.
func checkCodesExist(t *testing.T, name, text string) {
	t.Helper()
	var src strings.Builder
	for _, dir := range []string{".", "../api"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") {
				b, _ := os.ReadFile(f)
				src.Write(b)
			}
		}
	}
	for _, m := range regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)`").FindAllStringSubmatch(text, -1) {
		if !strings.Contains(src.String(), `"`+m[1]+`"`) {
			t.Errorf("%s names error code %q, which lps never sends", name, m[1])
		}
	}
}

// An agent reads a field name in the docs and branches on it, so a camelCase name in backticks
// must be a JSON field lps really prints. This caught `retryAfter`, which is retryAfterSeconds.
func TestDocsNameOnlyRealJSONFields(t *testing.T) {
	var src strings.Builder
	for _, dir := range []string{".", "../api"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") {
				b, _ := os.ReadFile(f)
				src.Write(b)
			}
		}
	}
	for name, text := range map[string]string{"skill": lpscli.Skill, "TROUBLESHOOTING.md": lpscli.Troubleshooting} {
		for _, m := range regexp.MustCompile("`(?:[a-z]+\\.)?([a-z]+[A-Z][A-Za-z]*)`").FindAllStringSubmatch(text, -1) {
			if !strings.Contains(src.String(), `json:"`+m[1]+`"`) && !strings.Contains(src.String(), `json:"`+m[1]+`,`) && !strings.Contains(src.String(), `"`+m[1]+`"`) {
				t.Errorf("%s names JSON field %q, which lps never prints", name, m[1])
			}
		}
	}
}

// keychain_unavailable is one code, so it is one exit code, whichever command hits it.
func TestKeychainUnavailableHasOneExitCode(t *testing.T) {
	h := newHarness(t, nil)
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	h.keyring = &brokenKeyring{}
	exits := map[string]int{}
	for _, cmd := range []string{"status", "usage", "logout"} {
		exits[cmd] = h.run(cmd, "--json")
		if errCode(h.json()) != "keychain_unavailable" {
			t.Fatalf("%s: %s", cmd, h.stdout.String())
		}
	}
	if exits["status"] != exitAuth || exits["usage"] != exitAuth || exits["logout"] != exitAuth {
		t.Fatalf("exit codes differ: %v", exits)
	}
}

type brokenKeyring struct{ memKeyring }

func (*brokenKeyring) Get(string) (string, error) { return "", errors.New("locked") }
func (*brokenKeyring) Delete(string) error        { return errors.New("locked") }

func TestVersionJSON(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{{"--version", "--json"}, {"version", "--json"}} {
		if code := h.run(args...); code != exitOK {
			t.Fatalf("%v: exit %d", args, code)
		}
		if m := h.json(); m["ok"] != true || m["command"] != "version" || m["version"] != version() {
			t.Fatalf("%v: json = %v", args, m)
		}
	}
	if code := h.run("--version"); code != exitOK || h.stdout.String() != "lps "+version()+"\n" {
		t.Fatalf("plain: %q", h.stdout.String())
	}
}

// Help is text, also with --json. The root help says so, so an agent never waits for JSON.
func TestHelpIsTextOnlyAndSaysSo(t *testing.T) {
	if !strings.Contains(rootHelp, "print text, even with --json") {
		t.Fatal("root help does not say that help is text even with --json")
	}
	h := newHarness(t, nil)
	for _, args := range [][]string{{"help", "--json"}, {"sign", "--help", "--json"}} {
		if code := h.run(args...); code != exitOK || strings.HasPrefix(strings.TrimSpace(h.stdout.String()), "{") {
			t.Fatalf("%v: exit %d, %q", args, code, h.stdout.String())
		}
	}
}

func TestResolveVersion(t *testing.T) {
	for _, c := range []struct{ ldflag, module, want string }{
		{"v0.1.0", "v0.0.9", "v0.1.0"}, // the release build's -X wins
		{"dev", "v0.1.0", "v0.1.0"},    // go install ...@v0.1.0
		{"dev", "v0.1.1-0.20261215000000-abcdef123456", "v0.1.1-0.20261215000000-abcdef123456"}, // go install ...@main
		{"dev", "(devel)", "dev"}, // go build in the source tree
		{"dev", "", "dev"},        // no build info
	} {
		if got := resolveVersion(c.ldflag, c.module); got != c.want {
			t.Errorf("resolveVersion(%q, %q) = %q, want %q", c.ldflag, c.module, got, c.want)
		}
	}
}
