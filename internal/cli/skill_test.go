package cli

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	lpscli "github.com/lensproof/lps-cli"
)

// The agent guide is the contract agents read. These tests fail when it names a command or a
// flag the binary does not accept, or when its exit codes drift from the code. They also fail the
// other way round, when the binary has something the docs leave out:
//   - An exit code with no row in the table, so a script meets a number nothing explains.
//   - An error code that TROUBLESHOOTING.md does not explain.
//   - An error code that asks for a paid rerun, which the agent guide does not name.
//   - A flag that the command's help does not list.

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

// sources is the parsed Go files of the CLI and its API client, and their text. Tests are left
// out, and so is the text of help.go: a name it only talks about is not one lps prints.
func sources(t *testing.T) (files []*ast.File, text string) {
	t.Helper()
	for _, dir := range []string{".", "../api"} {
		paths, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
			if filepath.Base(path) != "help.go" {
				text += string(src)
			}
		}
	}
	if len(files) == 0 {
		t.Fatal("found no source files")
	}
	return files, text
}

// contractCodes is the ErrorCode list of https://sign.lensproof.app/openapi.yaml. lps passes a
// code from the API on as it is, so it can print each of these.
var contractCodes = strings.Fields(`
	unauthorized key_revoked key_expired customer_paused insufficient_credits billing_hold
	credit_limit_reached origin_not_allowed unsupported_request invalid_ai_disclosure
	ai_disclosure_required ai_disclosure_locked invalid_idempotency_key idempotency_key_in_use
	idempotency_key_used idempotency_replay_limit unrecognized_file type_mismatch unreadable_file
	invalid_photo_key invalid_regions_header invalid_form invalid_copies photo_size_unsupported
	photo_type_unsupported photo_not_markable invalid_record_request storage_not_enabled
	sealing_key_changed photo_not_found record_limit_reached copy_too_large location_not_removable
	method_not_allowed file_too_large unsupported_media_type rate_limited_per_minute
	rate_limited_per_day trial_daily_cap signing_failed no_credentials manifest_unreadable
	remote_manifest_not_fetched report_too_large validation_failed validation_timeout
	service_unavailable server_busy not_found internal_error`)

func literal(e ast.Expr) string {
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		s, _ := strconv.Unquote(lit.Value)
		return s
	}
	return ""
}

func name(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

// printedCodes is every error code lps can print, with the exit code constants it is written
// with in the source: those lps makes itself, those classify knows, and those of the contract.
func printedCodes(t *testing.T) map[string][]string {
	t.Helper()
	codes := map[string][]string{}
	for _, code := range contractCodes {
		codes[code] = nil
	}
	files, _ := sources(t)
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if name(n.Fun) == "fail" && len(n.Args) == 3 {
					code := literal(n.Args[1])
					if code == "" {
						t.Errorf("a call of fail in %s has a code this test cannot read", file.Name.Name)
						return true
					}
					codes[code] = append(codes[code], name(n.Args[0]))
				}
			case *ast.CompositeLit:
				var code, exit string
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						switch name(kv.Key) {
						case "Code":
							code = literal(kv.Value)
						case "exit":
							exit = name(kv.Value)
						}
					}
				}
				if code != "" {
					codes[code] = append(codes[code], exit)
				}
			case *ast.AssignStmt:
				for i, left := range n.Lhs {
					if name(left) == "Code" && len(n.Rhs) == len(n.Lhs) && literal(n.Rhs[i]) != "" {
						codes[literal(n.Rhs[i])] = append(codes[literal(n.Rhs[i])], "")
					}
				}
			case *ast.FuncDecl:
				if n.Name.Name == "classify" {
					ast.Inspect(n, func(n ast.Node) bool {
						if c, ok := n.(*ast.CaseClause); ok {
							for _, e := range c.List {
								if code := literal(e); code != "" {
									codes[code] = append(codes[code], "")
								}
							}
						}
						return true
					})
				}
			}
			return true
		})
	}
	for _, known := range []string{"no_records_key", "copy_exists", "deadline_exceeded", "no_error_body", "network_error", "identity_key_unusable"} {
		if _, ok := codes[known]; !ok {
			t.Fatalf("the search for error codes misses %s", known)
		}
	}
	return codes
}

func TestTroubleshootingExplainsEveryCodeLpsCanPrint(t *testing.T) {
	for code := range printedCodes(t) {
		if !strings.Contains(lpscli.Troubleshooting, "`"+code+"`") {
			t.Errorf("lps can print %s, and TROUBLESHOOTING.md does not explain it", code)
		}
	}
}

// After one of these codes the next step can cost money, so an agent has to know each of them.
func TestSkillNamesEveryCodeThatAsksForAPaidRerun(t *testing.T) {
	failures := lpscli.Skill[strings.Index(lpscli.Skill, "## When something fails"):]
	found := 0
	for code, exits := range printedCodes(t) {
		if exit, _ := classify(code, 409); exit != exitNeedsNewKey && !slices.Contains(exits, "exitNeedsNewKey") {
			continue
		}
		found++
		if !strings.Contains(failures, "`"+code+"`") {
			t.Errorf("%s exits %d, and the skill does not name it", code, exitNeedsNewKey)
		}
	}
	if found == 0 {
		t.Fatal("found no code that exits 7")
	}
}

func TestExitTableHasEveryExitCode(t *testing.T) {
	inTable := map[string]bool{}
	for _, e := range exitTable {
		inTable[strconv.Itoa(e.code)] = true
	}
	found := 0
	files, _ := sources(t)
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok && len(v.Values) == 1 && regexp.MustCompile("^exit[A-Z]").MatchString(v.Names[0].Name) {
				if lit, ok := v.Values[0].(*ast.BasicLit); ok && lit.Kind == token.INT {
					found++
					if !inTable[lit.Value] {
						t.Errorf("%s is %s, which exitTable does not explain", v.Names[0].Name, lit.Value)
					}
				}
			}
			return true
		})
	}
	if found != len(exitTable) {
		t.Errorf("%d exit codes in the source, %d in exitTable", found, len(exitTable))
	}
}

// guides is every text a person or an agent copies a command from.
func guides(t *testing.T) map[string]string {
	t.Helper()
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{"README.md": string(readme), "skill": lpscli.Skill, "TROUBLESHOOTING.md": lpscli.Troubleshooting, "lps help": rootHelp}
	for command, spec := range commands {
		texts["lps help "+command] = spec.help
	}
	return texts
}

func TestDocsShowOnlyCommandsThatWork(t *testing.T) {
	// A command in backticks, after a pipe, or on a line of its own in a code block or a help text.
	shown := regexp.MustCompile("(?m)(?:`|^(?: {2}|Usage: )?|[|] )(lps [a-z-][^`\n]*)")
	accepted := map[string]bool{}
	accepts := func(command, flag string) bool {
		ok, asked := accepted[command+flag]
		if !asked {
			ok = newHarness(t, nil).run(command, flag, "1s", "--help") == exitOK
			accepted[command+flag] = ok
		}
		return ok
	}
	for where, text := range guides(t) {
		for _, m := range shown.FindAllStringSubmatch(text, -1) {
			line, _, _ := strings.Cut(m[1], " #")
			line, _, _ = strings.Cut(line, "  ")
			words := strings.Fields(line)[1:]
			command, rest := words[0], words[1:]
			if command == "help" {
				if len(rest) > 0 && rest[0] != "agents" && rest[0] != "troubleshooting" && !strings.HasPrefix(rest[0], "<") {
					if _, ok := commands[rest[0]]; !ok {
						t.Errorf("%s: %q is not a help topic", where, line)
					}
				}
				continue
			}
			if _, ok := commands[command]; !ok {
				if command != "--version" && strings.HasPrefix(m[0], "`") {
					t.Errorf("%s: %q is not a command", where, line)
				}
				continue
			}
			var flags []string // those the action takes, when the line names one
			if command == "records" && len(rest) > 0 && !strings.HasPrefix(rest[0], "<") {
				action := rest[0]
				if action == "key" && len(rest) > 1 {
					action += " " + rest[1]
				}
				spec, ok := recordsActions[strings.TrimRight(action, ".,")]
				if !ok {
					t.Errorf("%s: %q is not an action of lps records", where, line)
					continue
				}
				flags = append([]string{"json", "timeout"}, spec.flags...)
			}
			for _, word := range rest {
				flag := strings.Trim(word, "[].,")
				if !strings.HasPrefix(flag, "-") {
					continue
				}
				if !accepts(command, flag) || flags != nil && !slices.Contains(flags, strings.TrimLeft(flag, "-")) {
					t.Errorf("%s: %q does not take %s", where, line, flag)
				}
			}
		}
	}
}

func TestHelpListsEveryFlagAndAction(t *testing.T) {
	flags := map[string][]string{}
	files, _ := sources(t)
	for _, file := range files {
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(f.Name.Name, "run") {
				continue
			}
			command := strings.ToLower(strings.TrimPrefix(f.Name.Name, "run"))
			ast.Inspect(f, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch name(c.Fun) {
					case "StringVar", "BoolVar", "DurationVar", "IntVar":
						flags[command] = append(flags[command], literal(c.Args[1]))
					case "String", "Bool", "Duration", "Int":
						if len(c.Args) == 3 {
							flags[command] = append(flags[command], literal(c.Args[0]))
						}
					}
				}
				return true
			})
		}
	}
	for command, spec := range commands {
		if command == "sign" && !slices.Contains(flags[command], "dry-run") || command == "login" && !slices.Contains(flags[command], "with-key") {
			t.Fatalf("the search for flags misses those of lps %s: %v", command, flags[command])
		}
		want := append([]string{"json"}, flags[command]...)
		// These two send nothing, so the time limit that every command takes has nothing to limit.
		if command != "formats" && command != "logout" {
			want = append(want, "timeout")
		}
		for _, flag := range want {
			dashes := "--"
			if len(flag) == 1 {
				dashes = "-"
			}
			if !regexp.MustCompile(`(?m)^ {2}(-o, )?` + dashes + flag + `\b`).MatchString(spec.help) {
				t.Errorf("lps help %s does not list %s%s", command, dashes, flag)
			}
		}
	}
	for action := range recordsActions {
		if !strings.Contains(recordsHelp, "\n  lps records "+action+" ") {
			t.Errorf("lps help records does not list %s", action)
		}
	}
}

// checkCodesExist fails for each backticked snake_case error code in text that lps cannot print.
// Validation codes (camelCase.dotted) and env vars do not match the pattern.
func checkCodesExist(t *testing.T, name, text string) {
	t.Helper()
	_, src := sources(t)
	for _, m := range regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)`").FindAllStringSubmatch(text, -1) {
		if !strings.Contains(src, `"`+m[1]+`"`) && !slices.Contains(contractCodes, m[1]) {
			t.Errorf("%s names error code %q, which lps never sends", name, m[1])
		}
	}
}

// An agent reads a field name in the docs and branches on it, so a camelCase name in backticks
// must be a JSON field lps really prints. This caught `retryAfter`, which is retryAfterSeconds.
// Help texts have no backticks, so there every camelCase word counts.
func TestDocsNameOnlyRealJSONFields(t *testing.T) {
	_, src := sources(t)
	for where, text := range guides(t) {
		pattern := "`(?:[a-z]+\\.)?([a-z]+[A-Z][A-Za-z]*)`"
		if strings.HasPrefix(where, "lps help") {
			pattern = `\b([a-z]+[A-Z][A-Za-z]*)\b`
		}
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
			if m[1] == "macOS" || m[1] == "crJSON" {
				continue
			}
			if !strings.Contains(src, `json:"`+m[1]+`"`) && !strings.Contains(src, `json:"`+m[1]+`,`) && !strings.Contains(src, `"`+m[1]+`"`) {
				t.Errorf("%s names JSON field %q, which lps never prints", where, m[1])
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
