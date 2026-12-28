// Package cli is the lps command: sign, validate, usage, and formats against the Lens Proof
// Sign API. It turns the published rules for API callers into behavior, so a person or an
// agent gets them without writing them:
//
//   - The key comes from LENS_PROOF_SIGN_API_KEY or the OS keychain, never a flag, and is
//     never printed.
//   - The bytes decide the type, and size and writability are checked before any request,
//     because the API counts refused-after-admission requests against the caller.
//   - Each file gets one Idempotency-Key, kept on disk before the first send and after
//     delivery, so a rerun after a lost answer is a free replay for an approved
//     organization. A new billed signature of the same file needs --new-key.
//   - Data goes to stdout (the output path, or one JSON object with --json), progress to
//     stderr, and the exit code names the outcome.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	lpscli "github.com/lensproof/lps-cli"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/formats"
	"github.com/lensproof/lps-cli/internal/journal"
)

// Version is set at build time with -ldflags "-X github.com/lensproof/lps-cli/internal/cli.Version=v0.1.0".
// It must stay a constant-initialized string, or -X cannot set it. Read it through version().
var Version = "dev"

// version is what lps reports. A go install build has no -X, so the module version Go records in
// the binary stands in.
func version() string {
	return resolveVersion(Version, mainModuleVersion())
}

func mainModuleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return ""
}

// resolveVersion keeps an -X value, else takes a real module version such as v0.1.0 (or a
// pseudo-version from go install @main). "(devel)" is what a source-tree build records.
func resolveVersion(ldflag, module string) string {
	if ldflag != "dev" {
		return ldflag
	}
	if strings.HasPrefix(module, "v") {
		return module
	}
	return ldflag
}

const (
	defaultOrigin  = "https://sign-api.lensproof.app"
	consoleURL     = "https://sign.lensproof.app/developers"
	keyEnv         = "LENS_PROOF_SIGN_API_KEY"
	outputDirEnv   = "LPS_OUTPUT_DIR"
	originEnv      = "LPS_API_ORIGIN"
	stateEnv       = "LPS_STATE_DIR"
	defaultTimeout = 5 * time.Minute
)

// Exit codes. Agents branch on these, so they never change meaning. exitTable describes them
// once for the help text and for skills/lps/SKILL.md, which a test keeps in step.
const (
	exitOK                 = 0
	exitInternal           = 1
	exitUsage              = 2
	exitAuth               = 3
	exitAccount            = 4
	exitRefused            = 5
	exitTryLater           = 6
	exitNeedsNewKey        = 7
	exitNoCredentials      = 9
	exitValidationFailures = 10
	// lps trace's two answers that are not a match.
	exitLead    = 11
	exitNoMatch = 12
)

// keyShape is the API's key format (https://sign.lensproof.app/docs/authentication).
var keyShape = regexp.MustCompile(`^lps_live_[0-9a-f]{16}_[A-Za-z0-9_-]{43}$`)

var exitTable = []struct {
	code          int
	meaning, next string
}{
	{exitOK, "Done", "Report the result."},
	{exitInternal, "lps failed", "Report `error.code` and `requestId`."},
	{exitUsage, "Bad command or flag; nothing sent", "Fix the command."},
	{exitAuth, "No usable API key", "Ask the person to run `lps login` in their own terminal."},
	{exitAccount, "The organization cannot sign now", "Tell the person; an admin acts."},
	{exitRefused, "The file or request was refused", "Report `error.code`; do not retry unchanged."},
	{exitTryLater, "No usable answer yet", "Rerun the same command later. Leave out `--new-key` or `--new-copy` when `error.hint` says so."},
	{exitNeedsNewKey, "Signing or copying this file again is billed", "Ask the person before adding `--new-key`, or `--new-copy` for `lps copy`."},
	{exitNoCredentials, "No Content Credentials in the file", "Report it."},
	{exitValidationFailures, "Failure codes present (`--fail-on-failure`)", "Report the codes."},
	{exitLead, "`lps trace` found a lead only", "Say that it is unconfirmed and not evidence against anyone."},
	{exitNoMatch, "`lps trace` found no mark", "Say that the picture can still be one of the copies. A `photoId` with it is not a match."},
}

func exitCodesText() string {
	var b strings.Builder
	for _, e := range exitTable {
		fmt.Fprintf(&b, "  %-3d %s. %s\n", e.code, e.meaning, e.next)
	}
	return strings.ReplaceAll(b.String(), "`", "")
}

type Env struct {
	Getenv func(string) string
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Stdout io.Writer
	Stderr io.Writer
	// StdoutTTY and StderrTTY say a person's terminal is on the other end, which allows
	// color and the status line (ui.go).
	StdoutTTY, StderrTTY bool
	// Width is the stderr terminal's column count, 0 when unknown (then 80 is assumed).
	Width func() int
	// Stdin carries a key for lps login --with-key. StdinTTY says a person is typing there.
	Stdin    io.Reader
	StdinTTY bool
	// ReadSecret prompts on the terminal and reads one line with echo off.
	ReadSecret func(ctx context.Context, prompt string) (string, error)
	// Keyring keeps keys saved by lps login. Nil when the system has none lps can use.
	Keyring Keyring
}

// failure is every way a command can end without success.
type failure struct {
	exit        int
	Code        string `json:"code"`
	Message     string `json:"message"`
	Hint        string `json:"hint,omitempty"`
	Status      int    `json:"status,omitempty"`
	RequestID   string `json:"requestId,omitempty"`
	RetryAfter  *int   `json:"retryAfterSeconds,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	PreviousKey string `json:"previousIdempotencyKey,omitempty"`
	exposed     bool   // a send of this run may have been billed
}

func fail(exit int, code, message string) *failure {
	return &failure{exit: exit, Code: code, Message: message}
}

func (f *failure) hint(h string) *failure { f.Hint = h; return f }

type cmd struct {
	env    Env
	name   string
	asJSON bool
	// notices are progress and caveats: stderr for people, a "notices" field in --json.
	notices []string
	stdout  io.Writer
	stderr  io.Writer
	// key is the API key in use. The redactors hold the same pointer, so a key read from the
	// keychain or a login prompt is hidden in output from the moment it is known.
	key *string
	// keySource is where key came from: "env", "keychain", or "" before it is found.
	keySource string
	// out and errp color stdout and stderr; status is the live line on stderr (ui.go).
	out, errp paint
	status    *statusLine
	// subject names the file a command works on, for the status line.
	subject string
	// extra holds fields that an error answer still reports, such as the idempotency key.
	extra map[string]any
}

func Run(ctx context.Context, args []string, env Env) int {
	if env.Now == nil {
		env.Now = time.Now
	}
	key := new(string)
	*key = strings.TrimSpace(env.Getenv(keyEnv))
	stdout := newRedactor(env.Stdout, key)
	stderr := newRedactor(env.Stderr, key)
	defer stdout.Flush()
	defer stderr.Flush()
	// net/http debug output (GODEBUG=http2debug) goes through package log and names the
	// Authorization header, so it goes through the redactor too.
	// Under --json stderr stays empty, so the log goes nowhere.
	if wantsJSON(args) {
		log.SetOutput(io.Discard)
	} else {
		log.SetOutput(stderr)
	}
	// Never back to raw stderr: an HTTP goroutine still winding down could log the key.
	defer log.SetOutput(io.Discard)

	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 1 {
			if args[1] == "agents" {
				fmt.Fprint(stdout, lpscli.Skill)
				return exitOK
			}
			if args[1] == "troubleshooting" {
				fmt.Fprint(stdout, lpscli.Troubleshooting)
				return exitOK
			}
			if c, ok := commands[args[1]]; ok {
				fmt.Fprint(stdout, c.help)
				return exitOK
			}
		}
		fmt.Fprint(stdout, rootHelp)
		return exitOK
	}
	if args[0] == "--version" || args[0] == "version" {
		if wantsJSON(args) {
			writeJSON(stdout, map[string]any{"ok": true, "command": "version", "version": version()})
			return exitOK
		}
		fmt.Fprintf(stdout, "lps %s\n", version())
		return exitOK
	}
	spec, ok := commands[args[0]]
	if !ok {
		c := &cmd{env: env, name: args[0], stdout: stdout, stderr: stderr}
		c.asJSON = wantsJSON(args)
		return c.emitFailure(fail(exitUsage, "unknown_command", fmt.Sprintf("Unknown command %q.", args[0])).hint("Run lps help to see the commands."))
	}
	c := &cmd{env: env, name: args[0], stdout: stdout, stderr: stderr, key: key, extra: map[string]any{}}
	if *key != "" {
		c.keySource = "env"
	}
	result, f := spec.run(ctx, c, args[1:])
	c.status.finish()
	if f != nil {
		if f.exit == exitAuth && c.keySource == "keychain" && c.name != "login" {
			f.Hint = "The key saved in the " + c.env.Keyring.Name() + " was refused. Run lps login to save a new key, or lps logout to remove it."
		}
		return c.emitFailure(f)
	}
	if result == nil {
		return exitOK // the command printed its help
	}
	return c.emitSuccess(result)
}

type command struct {
	help string
	run  func(ctx context.Context, c *cmd, args []string) (map[string]any, *failure)
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"sign":     {signHelp, runSign},
		"validate": {validateHelp, runValidate},
		"usage":    {usageHelp, runUsage},
		"formats":  {formatsHelp, runFormats},
		"login":    {loginHelp, runLogin},
		"status":   {statusHelp, runStatus},
		"logout":   {logoutHelp, runLogout},
		"records":  {recordsHelp, runRecords},
		"copy":     {copyHelp, runCopy},
		"trace":    {traceHelp, runTrace},
	}
}

func (c *cmd) emitSuccess(result map[string]any) int {
	exit := exitOK
	if v, ok := result["_exit"].(int); ok {
		exit = v
		delete(result, "_exit")
	}
	if c.asJSON {
		out := map[string]any{"ok": true, "command": c.name}
		for k, v := range result {
			if !strings.HasPrefix(k, "_") {
				out[k] = v
			}
		}
		if exit != exitOK {
			out["exitCode"] = exit
		}
		if len(c.notices) > 0 {
			out["notices"] = c.notices
		}
		writeJSON(c.stdout, out)
		return exit
	}
	if line, ok := result["_stdout"].(string); ok && !(c.env.StdoutTTY && c.env.StderrTTY) {
		// Raw for $(lps sign ...); cleaned only when a person reads it on a terminal.
		if c.env.StdoutTTY {
			line = api.Printable(line)
		}
		fmt.Fprintln(c.stdout, line)
	}
	if text, ok := result["_stdoutText"].(string); ok {
		fmt.Fprint(c.stdout, text)
	}
	if text, ok := result["_stderr"].(string); ok {
		fmt.Fprint(c.stderr, text)
	}
	return exit
}

func (c *cmd) emitFailure(f *failure) int {
	if c.asJSON {
		out := map[string]any{"ok": false, "command": c.name, "exitCode": f.exit, "error": f}
		for k, v := range c.extra {
			out[k] = v
		}
		if len(c.notices) > 0 {
			out["notices"] = c.notices
		}
		writeJSON(c.stdout, out)
		return f.exit
	}
	// Messages quote file names, and codes, request ids, and error text come from the server,
	// so every human line is cleaned here, in one place. JSON above keeps the values.
	p := c.errp
	fmt.Fprintf(c.stderr, "%s%s %s\n", p.mark("✗", p.bad), p.bad("Error:"), api.Printable(f.Message))
	if f.Status != 0 {
		line := fmt.Sprintf("  API answer: %d %s", f.Status, api.Printable(f.Code))
		if f.RequestID != "" {
			line += ", request id " + api.Printable(f.RequestID)
		}
		fmt.Fprintln(c.stderr, p.dim(line))
	}
	if f.RetryAfter != nil {
		fmt.Fprintf(c.stderr, "  Try again in %d seconds.\n", *f.RetryAfter)
	}
	if f.Hint != "" {
		fmt.Fprintf(c.stderr, "  %s%s\n", p.mark("→", p.accent), api.Printable(f.Hint))
	}
	return f.exit
}

func (c *cmd) note(msg string) {
	if !c.asJSON {
		msg = api.Printable(msg)
	}
	switch {
	case c.asJSON:
		c.notices = append(c.notices, msg)
	case c.status != nil && c.status.on:
		c.status.println(c.errp.mark("›", c.errp.dim) + c.errp.dim(msg))
	default:
		fmt.Fprintln(c.stderr, msg)
	}
}

// progress feeds the status line, or is nil when there is none to draw.
func (c *cmd) progress() func(string, int64, int64) {
	if c.status == nil || !c.status.on {
		return nil
	}
	return func(phase string, done, total int64) { c.status.set(c.phaseLabel(phase), done, total) }
}

// phaseLabel is what the status line says during each phase of a request.
func (c *cmd) phaseLabel(phase string) string {
	if c.name == "login" || c.name == "status" {
		return "Checking your key"
	}
	if c.name == "records" {
		return "Working with saved records"
	}
	switch phase {
	case "upload":
		return "Uploading " + c.subject
	case "download":
		if c.name == "sign" {
			return "Receiving the signed copy"
		}
		if c.name == "copy" {
			return "Receiving the marked copy"
		}
		return "Receiving the answer"
	}
	switch c.name {
	case "sign":
		return "Signing " + c.subject
	case "copy":
		return "Marking " + c.subject
	case "trace":
		return "Tracing " + c.subject
	case "validate":
		return "Validating " + c.subject
	}
	return "Checking usage"
}

// terminalControls are the C1 controls and the bidi controls, which a terminal obeys and the JSON
// encoder writes as they are.
var terminalControls = regexp.MustCompile(`[\x{80}-\x{9f}\x{61c}\x{200e}\x{200f}\x{202a}-\x{202e}\x{2066}-\x{2069}]`)

// writeJSON writes v as JSON, with each of terminalControls as an escape. A parser reads the same
// text back.
func writeJSON(w io.Writer, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	w.Write(terminalControls.ReplaceAllFunc(b.Bytes(), func(control []byte) []byte {
		r, _ := utf8.DecodeRune(control)
		return fmt.Appendf(nil, `\u%04x`, r)
	}))
}

// redactor replaces the API key wherever it appears, including a key that arrives split
// across Write calls. Nothing should ever print the key; this is the last line of defense if
// something does. A tail that could be the start of the key is held back until the next
// Write or Flush shows what it is, so Run flushes both redactors before it returns.
type redactor struct {
	w    io.Writer
	key  *string
	mu   sync.Mutex
	held []byte
}

func newRedactor(w io.Writer, key *string) *redactor { return &redactor{w: w, key: key} }

func (r *redactor) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.w.Write(r.scrub(append(r.held, p...), false)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush writes out any held-back tail, which by now is not part of a key.
func (r *redactor) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if out := r.scrub(nil, true); len(out) > 0 {
		r.w.Write(out)
	}
}

// scrub redacts buf and, unless final, keeps in r.held the tail that could still grow into a
// key. It hides the active key and anything shaped like any API key, so a key typed into argv
// by mistake is hidden though it is not the active one. Every occurrence is found, including
// ones that overlap, and overlapping occurrences collapse into one "[redacted]", so no part of
// a key survives next to another. Occurrences that merely touch each get their own.
func (r *redactor) scrub(buf []byte, final bool) []byte {
	if buf == nil {
		buf = r.held
	}
	key := []byte(*r.key)
	r.held = nil

	var spans [][2]int
	for pos := 0; len(key) > 0 && pos < len(buf); {
		i := bytes.Index(buf[pos:], key)
		if i < 0 {
			break
		}
		spans = append(spans, [2]int{pos + i, pos + i + len(key)})
		pos += i + 1
	}
	for pos := 0; pos < len(buf); {
		loc := keyShapeAnywhere.FindIndex(buf[pos:])
		if loc == nil {
			break
		}
		spans = append(spans, [2]int{pos + loc[0], pos + loc[1]})
		pos += loc[0] + 1
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	var merged [][2]int
	for _, sp := range spans {
		if n := len(merged); n > 0 && sp[0] < merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], sp[1])
		} else {
			merged = append(merged, sp)
		}
	}

	hold := len(buf)
	if !final {
		if len(key) > 0 {
			for n := min(len(key)-1, len(buf)); n > 0; n-- {
				if bytes.HasPrefix(key, buf[len(buf)-n:]) {
					hold = len(buf) - n
					break
				}
			}
		}
		for i := max(0, len(buf)-(keyShapeLen-1)); i < hold; i++ {
			if partialKeyShape(buf[i:]) {
				hold = i
				break
			}
		}
		// A tail that starts inside a match could grow it, so hold the whole match.
		for _, sp := range merged {
			if sp[0] < hold && hold < sp[1] {
				hold = sp[0]
			}
		}
	}

	var out []byte
	at := 0
	for _, sp := range merged {
		if sp[1] > hold {
			break
		}
		out = append(append(out, buf[at:sp[0]]...), "[redacted]"...)
		at = sp[1]
	}
	out = append(out, buf[at:hold]...)
	if hold < len(buf) {
		r.held = append([]byte(nil), buf[hold:]...)
	}
	return out
}

// keyShapeAnywhere finds a key-shaped string inside other text, including a key cut short with
// at least 20 of its 43 secret characters, as a paste can be; keyShape is the full format
// anchored, for checking a whole value.
var keyShapeAnywhere = regexp.MustCompile(`lps_live_[0-9a-f]{16}_[A-Za-z0-9_-]{20,43}`)

const keyShapeLen = len("lps_live_") + 16 + 1 + 43

// partialKeyShape says whether b is a proper prefix of some key-shaped string.
func partialKeyShape(b []byte) bool {
	const lit = "lps_live_"
	if len(b) >= keyShapeLen {
		return false
	}
	if len(b) <= len(lit) {
		return strings.HasPrefix(lit, string(b))
	}
	if !bytes.HasPrefix(b, []byte(lit)) {
		return false
	}
	b = b[len(lit):]
	n := 0
	for n < len(b) && n < 16 && (b[n] >= '0' && b[n] <= '9' || b[n] >= 'a' && b[n] <= 'f') {
		n++
	}
	if n < 16 {
		return n == len(b)
	}
	b = b[16:]
	if len(b) == 0 {
		return true
	}
	if b[0] != '_' {
		return false
	}
	for _, c := range b[1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// redactKeys is data with the active key and anything key-shaped replaced, for bytes that go
// to a file, where the output redactors do not reach.
func redactKeys(data []byte, key *string) []byte {
	var b bytes.Buffer
	r := newRedactor(&b, key)
	r.Write(data)
	r.Flush()
	return b.Bytes()
}

// parse lets flags appear before or after the positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

type common struct {
	timeout time.Duration
}

func newFlags(c *cmd, help string) (*flag.FlagSet, *common) {
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	co := &common{}
	fs.BoolVar(&c.asJSON, "json", false, "")
	fs.DurationVar(&co.timeout, "timeout", defaultTimeout, "")
	return fs, co
}

// wantsJSON reads --json the way the flag package will: -json, --json, and either one with
// =true or another true value. It runs before flags are parsed, so even a flag error and Go's
// own log lines follow the JSON contract.
func wantsJSON(args []string) bool {
	on := false
	for _, a := range args {
		if a == "--" {
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name != "json" || !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "---") {
			continue
		}
		on = true
		if hasValue {
			on, _ = strconv.ParseBool(value)
		}
	}
	return on
}

func parseArgs(c *cmd, fs *flag.FlagSet, args []string, help string) ([]string, *failure, bool) {
	// Find --json first, so a flag error is still reported as JSON.
	c.asJSON = wantsJSON(args)
	c.setupUI()
	pos, err := parse(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(c.stdout, help)
		return nil, nil, true
	}
	if err != nil {
		return nil, fail(exitUsage, "usage", err.Error()).hint("Run lps help " + c.name + "."), false
	}
	if t := fs.Lookup("timeout"); t != nil {
		if d, _ := t.Value.(flag.Getter).Get().(time.Duration); d <= 0 {
			return nil, fail(exitUsage, "usage", "--timeout must be more than 0."), false
		}
	}
	return pos, nil, false
}

func (c *cmd) client(ctx context.Context) (*api.Client, *failure) {
	origin, f := c.origin()
	if f != nil {
		return nil, f
	}
	if f := c.findKey(ctx, origin); f != nil {
		return nil, f
	}
	if !keyShape.MatchString(*c.key) {
		return nil, fail(exitAuth, "malformed_api_key", "The key from "+c.sourceName()+" does not look like a Lens Proof Sign API key.").
			hint("A key looks like lps_live_ followed by 16 hex digits, an underscore, and 43 more characters. Copy it again from the developer console, " + consoleURL + ".")
	}
	return c.clientWith(origin, *c.key), nil
}

// clientWith is an API client that sends key, for login to check a key before saving it.
func (c *cmd) clientWith(origin, key string) *api.Client {
	return &api.Client{
		Origin:    origin,
		Auth:      key,
		UserAgent: "lens-proof-sign-cli/" + version(),
		Sleep:     c.env.Sleep,
		Notify:    c.note,
		Progress:  c.progress(),
	}
}

func (c *cmd) origin() (string, *failure) {
	raw := strings.TrimSpace(c.env.Getenv(originEnv))
	if raw == "" {
		return defaultOrigin, nil
	}
	bad := func(why string) *failure {
		return fail(exitUsage, "invalid_origin", fmt.Sprintf("%s %q %s.", originEnv, raw, why)).
			hint("Use an https origin with no path, such as " + defaultOrigin + ", or unset " + originEnv + ".")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", bad("is not a URL")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", bad("must be only a scheme and host")
	}
	// One origin, one spelling: the journal and the keychain are keyed by it, so
	// "https://Sign-API.lensproof.app:443" must not mint a second key for the same API.
	host, port := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), u.Port()
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String() // [0:0:0:0:0:0:0:1] and [::1] are one host
	}
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	u.Host = host
	if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	if port != "" {
		u.Host += ":" + port
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(host) {
			return "", bad("must use https, so the key is never sent in clear text")
		}
	default:
		return "", bad("must use https")
	}
	origin := u.Scheme + "://" + u.Host
	if origin != defaultOrigin {
		c.note(fmt.Sprintf("Using API origin %s from %s.", origin, originEnv))
	}
	return origin, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// input reads a file and checks it the way the API will, before anything is sent.
func readInput(path string, purpose formats.Purpose) ([]byte, formats.Format, *failure) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, formats.Format{}, fail(exitRefused, "input_unreadable", fmt.Sprintf("Cannot read %s: %v.", path, unwrapPathErr(err)))
	}
	if !info.Mode().IsRegular() {
		return nil, formats.Format{}, fail(exitRefused, "input_unreadable", path+" is not a regular file.")
	}
	largest := int64(0)
	for _, f := range formats.All {
		largest = max(largest, f.Cap(purpose))
	}
	if info.Size() > largest {
		return nil, formats.Format{}, tooLarge(path, info.Size(), largest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, formats.Format{}, fail(exitRefused, "input_unreadable", fmt.Sprintf("Cannot read %s: %v.", path, unwrapPathErr(err)))
	}
	format, ok := formats.Sniff(data)
	if !ok {
		return nil, formats.Format{}, fail(exitRefused, "unrecognized_file", path+" is not a file type Lens Proof Sign accepts. Nothing was sent.").
			hint("Run lps formats to see the accepted types. The file's contents decide its type, not its name.")
	}
	if int64(len(data)) > format.Cap(purpose) {
		return nil, formats.Format{}, tooLarge(path, int64(len(data)), format.Cap(purpose))
	}
	return data, format, nil
}

func tooLarge(path string, size, limit int64) *failure {
	return fail(exitRefused, "file_too_large", fmt.Sprintf("%s is %d bytes, over the %d byte limit for its type. Nothing was sent.", path, size, limit))
}

func unwrapPathErr(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// apiFailure turns an API error into a failure with the exit code and a next step.
func apiFailure(e *api.Error, ctx context.Context) *failure {
	f := &failure{Code: e.Code, Message: e.Message, Status: e.Status, RequestID: e.RequestID, Attempts: e.Attempts}
	if e.HasRetryAfter {
		s := int(e.RetryAfter / time.Second)
		f.RetryAfter = &s
	}
	if e.Status == 0 {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			f.Code, f.Message = "interrupted", "Stopped before the API answered."
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			f.Code, f.Message = "deadline_exceeded", "The --timeout ran out before the API answered."
		}
	}
	f.exit, f.Hint = classify(f.Code, e.Status)
	return f
}

func classify(code string, status int) (int, string) {
	switch code {
	case "unauthorized", "key_revoked", "key_expired":
		return exitAuth, "Check " + keyEnv + ", or create a new key in the developer console, " + consoleURL + "."
	case "insufficient_credits":
		return exitAccount, "The starter signatures are used up. Ask for API access in the developer console, " + consoleURL + "."
	case "billing_hold", "credit_limit_reached", "customer_paused":
		return exitAccount, "An organization admin can see why in the developer console, " + consoleURL + "."
	case "identity_key_unusable":
		// Matched on the code: /v1/sign also answers 409 idempotency_key_in_use, which retries.
		return exitAccount, "The organization's identity signing key in its AWS account is disabled, scheduled for deletion, missing, or not allowed. Every signature fails until an organization admin re-enables or replaces it. This request was not charged; stop the batch."
	case "identity_signer_unreachable":
		return exitTryLater, "The organization's identity signer in AWS did not answer. Run the same command again later; it sends the same Idempotency-Key."
	case "identity_certificate_expired":
		return exitAccount, "The organization's identity certificate has expired. Every signature fails until an organization admin renews it. Stop the batch."
	case "idempotency_key_used":
		return exitNeedsNewKey, "This key's one free replay is spent. Signing the file again is a new, billed signature: add --new-key only if you mean that."
	case "idempotency_replay_limit":
		return exitNeedsNewKey, "The organization used today's free replays. After 00:00 UTC the same command can replay free while the key's 24 hours last; --new-key signs again now and is billed."
	case "no_credentials":
		return exitNoCredentials, ""
	case "response_too_large":
		return exitInternal, "This answer may be a billed signature, but no signed file from the API is this large, so check " + originEnv + ". A rerun sends the same Idempotency-Key."
	case "storage_not_enabled":
		return exitRefused, "An organization admin can turn storage on in the developer console, " + consoleURL + "."
	case "record_limit_reached":
		return exitRefused, "To make room, delete saved photos with lps records delete <photoId> --remote, or contact Lens Proof."
	case "sealing_key_changed":
		return exitRefused, "It is sealed to a key that is not your organization's current key, so it cannot be saved. Keep it and that key file: it still traces on this computer."
	case "photo_not_found":
		return exitRefused, "lps records list --remote shows the saved photo ids."
	case "redirect_refused":
		return exitRefused, "Check " + originEnv + ". The API never redirects, so a redirect means the origin is wrong or something in between is answering."
	}
	switch {
	case status == 0, status == 429, status >= 500, code == "idempotency_key_in_use":
		return exitTryLater, rerunHint
	case status == 403 && code == "origin_not_allowed":
		return exitRefused, ""
	}
	return exitRefused, "Change the request before trying again. Run lps help for the accepted options."
}

func (c *cmd) journal(ctx context.Context) (*journal.Journal, error) {
	dir, was, err := stateDir(runtime.GOOS, c.env.Getenv)
	if err != nil {
		return nil, err
	}
	j, err := journal.Open(dir, c.env.Now)
	if err != nil {
		return nil, err
	}
	if was != "" {
		if err := j.TakeOver(ctx, was); err != nil {
			return nil, err
		}
		// Past --timeout nothing is sent, so no key may be recorded as sent.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return j, nil
}

// noJournal says why nothing was sent when journal failed. hint is for a folder that cannot be used.
func noJournal(ctx context.Context, err error, hint string) *failure {
	var move *journal.MoveError
	switch {
	case ctx.Err() != nil:
		return fail(exitTryLater, "photo_busy", "The saved Idempotency-Keys were not ready before the --timeout ran out, or lps was stopped. Nothing was sent.").hint("Run the same command again. If another lps is running, wait for it, or give a longer --timeout.")
	case errors.As(err, &move):
		return fail(exitUsage, "journal_unavailable", fmt.Sprintf("T%s. Nothing was sent.", strings.TrimPrefix(err.Error(), "t"))).
			hint("Fix that folder, then run the same command again. Do not use another " + stateEnv + " or a new key to get past this: a file whose answer was lost could then be billed again.")
	}
	return fail(exitUsage, "journal_unavailable", fmt.Sprintf("Cannot keep the Idempotency-Key on disk: %v. Nothing was sent.", err)).hint(hint)
}

// stateDir is where the Idempotency-Keys are kept: a folder that nothing empties on its own. was is
// the cache folder that an lps before v0.7.0 used, which cleaner apps empty. It is "" when
// LPS_STATE_DIR is set.
func stateDir(goos string, getenv func(string) string) (dir, was string, err error) {
	if dir := getenv(stateEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			// A relative folder is a different journal from each working directory, so a rerun
			// from elsewhere would mint a new key and could be billed again.
			return "", "", fmt.Errorf("%s is %q, which is not an absolute path", stateEnv, dir)
		}
		return dir, "", nil
	}
	home := getenv("HOME")
	state, cache := filepath.Join(home, ".local", "state"), filepath.Join(home, ".cache")
	if goos == "darwin" {
		cache = filepath.Join(home, "Library", "Caches")
	} else {
		if base := getenv("XDG_STATE_HOME"); filepath.IsAbs(base) {
			state = base
		}
		if base := getenv("XDG_CACHE_HOME"); filepath.IsAbs(base) {
			cache = base
		}
	}
	dir = filepath.Join(state, "lps")
	if goos == "darwin" {
		dir = filepath.Join(home, "Library", "Application Support", "lps", "state")
	}
	if !filepath.IsAbs(dir) {
		return "", "", fmt.Errorf("HOME is not an absolute path, so there is no state folder; set %s", stateEnv)
	}
	if filepath.IsAbs(cache) {
		was = filepath.Join(cache, "lens-proof-sign", "idempotency")
	}
	return dir, was, nil
}

func intHeader(h interface{ Get(string) string }, name string) (int, bool) {
	v := h.Get(name)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}
