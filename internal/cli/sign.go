package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/formats"
	"github.com/lensproof/lps-cli/internal/journal"
)

var (
	aiSources    = []string{"trained_algorithmic_media", "composite_with_trained_algorithmic_media"}
	aiOversights = []string{"fully_autonomous", "prompt_guided", "human_validated"}
)

func runSign(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, co := newFlags(c, signHelp)
	var out, aiSource, aiOversight, idemKey string
	var force, dryRun, newKey bool
	fs.StringVar(&out, "o", "", "")
	fs.StringVar(&out, "output", "", "")
	fs.BoolVar(&force, "force", false, "")
	fs.BoolVar(&dryRun, "dry-run", false, "")
	fs.StringVar(&aiSource, "ai-source", "", "")
	fs.StringVar(&aiOversight, "ai-oversight", "", "")
	fs.StringVar(&idemKey, "idempotency-key", "", "")
	fs.BoolVar(&newKey, "new-key", false, "")
	pos, f, helped := parseArgs(c, fs, args, signHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 1 {
		return nil, fail(exitUsage, "usage", "lps sign takes exactly one file.").hint("Run lps help sign.")
	}
	if aiSource != "" && !oneOf(aiSource, aiSources) {
		return nil, fail(exitUsage, "usage", fmt.Sprintf("--ai-source must be one of %s.", strings.Join(aiSources, ", ")))
	}
	if aiOversight != "" && !oneOf(aiOversight, aiOversights) {
		return nil, fail(exitUsage, "usage", fmt.Sprintf("--ai-oversight must be one of %s.", strings.Join(aiOversights, ", ")))
	}
	if aiOversight != "" && aiSource == "" {
		return nil, fail(exitUsage, "usage", "--ai-oversight needs --ai-source.")
	}
	if idemKey != "" && !validIdempotencyKey(idemKey) {
		return nil, fail(exitUsage, "usage", "--idempotency-key must be 1 to 255 visible ASCII characters with no spaces.")
	}
	if idemKey != "" && newKey {
		return nil, fail(exitUsage, "usage", "Pass --idempotency-key or --new-key, not both.")
	}

	input := pos[0]
	data, format, f := readInput(input, formats.Sign)
	if f != nil {
		return nil, f
	}
	c.subject = shorten(api.Printable(filepath.Base(input)))
	if out == "" {
		// LPS_OUTPUT_DIR sets the folder for signed copies when -o is not given. It must
		// exist: a typo should fail here, before a billed request, not after it.
		if dir := c.env.Getenv(outputDirEnv); dir != "" {
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				return nil, fail(exitUsage, "output_dir_missing", outputDirEnv+" is "+dir+", which is not a folder. Nothing was sent.").
					hint("Create the folder, fix " + outputDirEnv + ", or pass -o.")
			}
			out = dir + string(filepath.Separator)
		}
	}
	final := resolveOutput(input, out, format.Ext, c.env.Now())
	pending, f := prepareOutput(input, final, "-o", force)
	if f != nil {
		return nil, f
	}
	committed := false
	defer func() {
		if !committed {
			pending.abort()
		}
	}()

	plan := map[string]any{"input": input, "output": final, "contentType": format.MIME, "inputBytes": len(data)}
	if dryRun {
		plan["dryRun"] = true
		plan["_stdout"] = final
		plan["_stderr"] = fmt.Sprintf("Dry run: %s is %s, %d bytes, within the limit. Signing would write %s. Nothing was sent.\n", api.Printable(input), format.Label, len(data), api.Printable(final))
		return plan, nil
	}

	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}

	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	// One key per file, on disk before the first byte is sent.
	var j *journal.Journal
	id := journal.ID(client.Origin, data)
	// A key the caller passes means the caller suspects an earlier send, so it is checked like a
	// journal key that may have been billed.
	reused, exposed := false, idemKey != ""
	callerKey := idemKey != ""
	// keyTaken is when this run got the key, read before the journal is, and exposedAt the first
	// send of it that may have been admitted, which only the journal knows.
	keyTaken := c.env.Now()
	var exposedAt time.Time
	var saved *journal.Journal // for the caller's key, which has no entry until it is sent
	if idemKey == "" {
		var err error
		if j, err = c.journal(ctx); err != nil {
			return nil, noJournal(ctx, err, "Set "+stateEnv+" to a folder this user can write. For an approved organization, --idempotency-key with a UUID you keep and reuse on reruns also works; a starter workspace refuses it.")
		}
		lease, err := j.Acquire(ctx, id, newKey)
		var nk *journal.NeedsNewKeyError
		switch {
		case errors.As(err, &nk):
			return nil, needsNewKey(nk)
		case err != nil && ctx.Err() != nil:
			return nil, noJournal(ctx, err, "")
		case err != nil:
			return nil, fail(exitInternal, "journal_error", fmt.Sprintf("%v. Nothing was sent.", err))
		}
		idemKey, reused, exposed, exposedAt = lease.Key, lease.Reused, lease.Exposed, lease.ExposedAt
	} else if saved, _ = c.journal(ctx); saved != nil {
		// Without a state folder there is no record, and the caller keeps the key.
		exposedAt = saved.FirstSent(id, idemKey)
	}
	c.extra["idempotencyKey"] = idemKey
	c.extra["input"] = input
	if reused {
		c.note("Reusing this file's Idempotency-Key from an earlier run.")
	}

	header := map[string]string{"Content-Type": format.MIME, "Idempotency-Key": idemKey}
	if aiSource != "" {
		header["X-Lens-AI-Source"] = aiSource
	}
	if aiOversight != "" {
		header["X-Lens-AI-Oversight"] = aiOversight
	}
	stateless := " If the next run cannot see this run's state folder (" + stateEnv + "), add --idempotency-key " + idemKey + "; that keeps the rerun free for an approved organization only."
	res, f := c.sendBilled(ctx, *client, j, id, api.Request{Method: "POST", Path: "/v1/sign", Body: data, Header: header}, exposed, cmp.Or(exposedAt, keyTaken), callerKey, stateless)
	// With --new-key, the same command again is a new signature, so the rerun has to drop it.
	again := rerunHint
	if newKey {
		again = dropNewKeyHint
	}
	if f != nil {
		if newKey && f.exit == exitTryLater && f.Hint != unsentHint {
			f.Hint = refusedNewKeyHint
			if f.exposed {
				f.Hint = dropNewKeyHint + stateless
			}
		} else if newKey && f.exposed && f.exit != exitNeedsNewKey {
			f.Hint = strings.TrimSpace(f.Hint + " An earlier attempt of this run may have been billed. " + dropNewKeyHint)
		}
		return nil, f
	}
	if callerKey {
		j = saved
	}

	if got, ok := formats.Sniff(res.Body); !ok || got.ID != format.ID {
		if j != nil {
			j.Outcome(id, idemKey, true)
		}
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: fmt.Sprintf("The API answered 200, but the body is not a %s file, so nothing was written.", format.Label),
			Hint:    again}
	}
	_, starter := intHeader(res.Header, "X-Lens-Starter-Remaining")
	if err := pending.commit(res.Body); err != nil {
		if j != nil {
			j.Outcome(id, idemKey, true)
		}
		return nil, fail(exitInternal, "output_write_failed", fmt.Sprintf("The file was signed, but writing %s failed: %v.", final, err)).
			hint("Fix the problem, then " + strings.ToLower(again[:1]) + again[1:])
	}
	committed = true
	if j != nil {
		// A later run can be in another folder. Abs fails only without a working folder.
		path, _ := filepath.Abs(final)
		j.Delivered(id, idemKey, path, starter)
	}

	result := map[string]any{
		"input": input, "output": final, "contentType": format.MIME, "inputBytes": len(data), "bytes": len(res.Body),
		"idempotencyKey": idemKey, "idempotencyKeyReused": reused,
		"requestId": res.RequestID(), "attempts": res.Attempts,
	}
	addLimits(result, res.Header)
	var msg strings.Builder
	p := c.errp
	if p.on {
		fmt.Fprintf(&msg, "%sSigned %s → %s\n", p.mark("✓", p.ok), api.Printable(filepath.Base(input)), p.bold(api.Printable(final)))
		fmt.Fprintln(&msg, p.dim(fmt.Sprintf("  %s · %s · request %s", format.Label, size(int64(len(res.Body))), api.Printable(res.RequestID()))))
	} else {
		fmt.Fprintf(&msg, "Signed %s. Wrote %s (%s, %d bytes). Request id %s.\n", api.Printable(input), api.Printable(final), format.Label, len(res.Body), api.Printable(res.RequestID()))
	}
	if n, ok := result["starterRemaining"].(int); ok {
		fmt.Fprintf(&msg, "%sStarter signatures left: %d. Starter signatures use a test certificate that is not publicly trusted.\n", p.mark("!", p.warn), n)
	}
	if w, ok := result["warnings"].([]string); ok {
		for _, word := range w {
			fmt.Fprintf(&msg, "%s%s %s\n", p.mark("!", p.warn), p.warn("Warning:"), warningText(word))
		}
	}
	result["_stdout"] = final
	result["_stderr"] = msg.String()
	return result, nil
}

// addLimits copies the X-Lens-* usage headers into m.
func addLimits(m map[string]any, h http.Header) {
	if h == nil {
		return
	}
	if n, ok := intHeader(h, "X-Lens-Starter-Remaining"); ok {
		m["starterRemaining"] = n
	}
	limits := map[string]any{}
	for _, window := range []string{"Minute", "Day", "Month"} {
		limit, okL := intHeader(h, "X-Lens-Limit-"+window)
		used, okU := intHeader(h, "X-Lens-Used-"+window)
		if okL || okU {
			limits[strings.ToLower(window)] = map[string]int{"limit": limit, "used": used}
		}
	}
	if len(limits) > 0 {
		m["limits"] = limits
	}
	if w := h.Get("X-Lens-Warnings"); w != "" {
		var words []string
		for _, s := range strings.Split(w, ",") {
			if s = strings.TrimSpace(s); s != "" {
				words = append(words, s)
			}
		}
		m["warnings"] = words
	}
}

func oneOf(s string, options []string) bool {
	for _, o := range options {
		if s == o {
			return true
		}
	}
	return false
}

func validIdempotencyKey(s string) bool {
	if len(s) < 1 || len(s) > 255 {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// staleRunHint is for a run that stops with a key it got too long ago, of which it saw no send
// admitted.
const staleRunHint = "Run the same command again. lps then reads this file's Idempotency-Key anew, and sends it only if that cannot bill the file twice."

// forgottenKeyHint is for a key that may have been billed so long ago that the API may bill it
// as new.
func forgottenKeyHint(callerKey bool) string {
	if callerKey {
		return "This --idempotency-key may have been billed 23 hours ago or more. The API keeps a key for 24 hours and then bills it as new, also when you run this command again, so lps stopped. Run lps usage to see what was billed. To send the file anyway, pass --new-key in place of --idempotency-key. That is billed."
	}
	return "This Idempotency-Key may have been billed 23 hours ago or more. The API keeps a key for 24 hours and then bills it as new, so lps stopped. Run lps usage to see what was billed. To send the file anyway, add --new-key. That is billed."
}

const dropNewKeyHint = "Run the same command again without --new-key. It then uses the Idempotency-Key that lps saved; with --new-key it would be a new, billed signature."

const refusedNewKeyHint = "This run billed nothing. Run the same command again, unchanged."

// rerunHint is what to do after an answer that may have been billed was lost.
const rerunHint = "Run the same command again, unchanged. It sends the same Idempotency-Key, so for an approved organization a billed signature is replayed without a second charge. A starter workspace bills every request."

// unsentHint is for a run in which no send may have been billed and the last one never left.
const unsentHint = "lps could not connect to the API, so nothing was sent. Check the network, then run the same command again."

// maybeAdmitted says whether a request to path that ended in e may have been admitted, and so may
// have bound or spent its key and been billed. It says no only for a request that never left, and
// for a refusal that https://sign.lensproof.app/docs/limits places before admission.
func maybeAdmitted(path string, e *api.Error) bool {
	if e.NotSent {
		return false
	}
	switch e.Status {
	case 400:
		switch e.Code {
		case "unsupported_request", "invalid_photo_key", "invalid_ai_disclosure", "ai_disclosure_required", "ai_disclosure_locked":
			return false
		}
	case 401, 402, 403, 404, 405, 429:
		return false
	case 409:
		// With these the API already holds the key: an earlier send of it was admitted.
		return e.Code == "idempotency_key_in_use" || e.Code == "idempotency_key_used" || e.Code == "idempotency_replay_limit"
	case 415:
		return e.Code != "unsupported_media_type"
	case 503:
		// On /v1/copies a 503 counts when the photo is what broke the service.
		return e.Code != "server_busy" && (e.Code != "service_unavailable" || path != "/v1/sign")
	}
	return true
}

func needsNewKey(nk *journal.NeedsNewKeyError) *failure {
	f := &failure{exit: exitNeedsNewKey, Code: "needs_new_key", Message: "Signing this file again could be billed: " + nk.Error() + ".", PreviousKey: nk.Key}
	switch {
	case nk.Corrupt:
		f.Hint = "If you mean to sign it again, add --new-key. That is a new, billed signature."
	case nk.Delivered:
		f.Message = fmt.Sprintf("This file was already signed and written to %s. Signing it again is billed.", nk.Output)
		f.Hint = "Use the file already written. If you mean to sign it again, add --new-key."
		if len(nk.Fresh) > 0 {
			f.Hint = "Use the file already written. If it is gone, --idempotency-key " + nk.Fresh[0] + " is a free replay for an approved organization, once and within 24 hours of the billed request. --new-key signs it again with a new key, and that is billed."
		}
	case nk.TwoKeys:
		f.Message = "Signing this file again could be billed a second time: " + nk.Error() + ". Nothing was sent."
		f.Hint = "Run lps usage to see how much was billed. To sign it again, add --new-key. That is billed."
		if len(nk.Fresh) > 0 {
			f.Hint = "Run lps usage to see how much was billed. It does not say for which key. --idempotency-key with a key that was billed is a free replay for an approved organization, once and within 24 hours. With a key that was not billed, it is a new, billed signature. The keys, the newest first: " + strings.Join(nk.Fresh, ", ") + ". --new-key signs again with a new key, and that is billed."
		}
	case nk.Starter:
		f.Hint = "Run lps usage to see whether a starter signature was spent. If you mean to sign it again, add --new-key."
	case nk.AgeUnknown:
		f.Hint = "The API keeps a key for 24 hours and then bills it as new. If you first used it less than a day ago, --idempotency-key " + nk.Key + " is a free replay for an approved organization, once. Run lps usage to see what was billed. --new-key signs again with a new key, and that is billed."
	case nk.Ahead:
		f.Hint = "An earlier run sent this file and may have been billed. If the clock of this computer is wrong, set it right and run this again. If not, run lps usage to see what was billed. --new-key signs again with a new key, and that is billed."
	default:
		f.Hint = "An earlier run sent this file 23 hours ago or more and may have been billed. The API keeps a key for 24 hours and then bills it as new. Run lps usage to see what was billed. --new-key signs again with a new key, and that is billed."
	}
	return f
}

// workspaceOf asks the free usage endpoint, once, what kind of workspace the key belongs to:
// "trial", "approved", or "" when usage gives no clear answer.
// workspaceOf asks usage which kind of workspace the key belongs to: "trial", "approved", or
// "" when there is no clear answer. A refusal from the API comes back as the error.
// rememberedWorkspace is workspaceOf, except that an "approved" answer is remembered per origin
// and key ID, so a batch makes about one usage call (usage allows 30 reads a minute).
func rememberedWorkspace(ctx context.Context, c api.Client, cache *journal.Journal) (string, *api.Error) {
	keyID := c.Auth
	if parts := strings.Split(c.Auth, "_"); len(parts) >= 3 {
		keyID = parts[2] // lps_live_<keyId>_<secret>: only the public part names the file
	}
	id := journal.ID(c.Origin, []byte("workspace:"+keyID))
	if cache != nil && cache.Approved(id) {
		return "approved", nil
	}
	w, err := workspaceOf(ctx, c)
	if w == "approved" && cache != nil {
		cache.MarkApproved(id)
	}
	return w, err
}

func workspaceOf(ctx context.Context, c api.Client) (string, *api.Error) {
	c.MayRetry, c.MaxAttempts = nil, 1
	res, err := c.Do(ctx, api.Request{Method: "GET", Path: "/v1/usage"})
	if err != nil {
		var apiErr *api.Error
		errors.As(err, &apiErr)
		return "", apiErr
	}
	var u struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(res.Body, &u) != nil || (u.Status != "trial" && u.Status != "approved") {
		return "", nil
	}
	return u.Status, nil
}

// warningText says an X-Lens-Warnings word in a sentence. JSON keeps the word.
func warningText(word string) string {
	switch word {
	case "limit_near":
		return "this month's requests have reached 80% of the monthly credit limit."
	case "invoice_due_soon":
		return "an invoice is due soon. An organization admin can see it in the developer console, " + consoleURL + "."
	}
	return api.Printable(word) + "."
}

// sendBilled sends one request that may be billed, under the Idempotency-Key in its header, which
// the journal holds as id. exposed says an earlier send of that key may have been billed. since is
// when the first one was, or else when this run got the key. stateless is added to the hint of a
// failure that a rerun can still get back for free.
func (c *cmd) sendBilled(ctx context.Context, client api.Client, j *journal.Journal, id string, req api.Request, exposed bool, since time.Time, callerKey bool, stateless string) (*api.Response, *failure) {
	idemKey := req.Header["Idempotency-Key"]
	workspace := ""
	cache := j
	if cache == nil {
		cache, _ = c.journal(ctx) // a caller key still remembers "approved"; no folder, no memory
	}
	// The API keeps a key for a day, and then bills it as new, so a key this old is not sent
	// even when nothing here saw it admitted: another run on the same file may have sent it.
	// Round(0) makes the age wall time, because Go's monotonic clock stops while a computer sleeps.
	tooOld := func() bool { return !journal.Reusable(since, c.env.Now().Round(0)) }
	if exposed {
		// An earlier run may have been billed for this key. An approved organization gets a
		// free replay, but a starter workspace bills every request, so learn which this is
		// before sending again, and send nothing while that is unknown.
		var usageErr *api.Error
		workspace, usageErr = rememberedWorkspace(ctx, client, cache)
		switch {
		case workspace == "" && usageErr != nil && usageErr.Status != 0 && usageErr.Status != 429 && usageErr.Status < 500:
			// A refusal (a revoked key, a paused account) is the real answer: say that.
			if j != nil {
				j.Outcome(id, idemKey, false)
			}
			return nil, apiFailure(usageErr, ctx)
		case workspace == "trial" && callerKey:
			return nil, fail(exitNeedsNewKey, "idempotency_key_not_honored", "This is a starter workspace, which ignores the Idempotency-Key and bills every request, so --idempotency-key cannot keep a rerun free. Nothing was sent.").
				hint("An earlier send with this key may already have spent a starter signature: run lps usage first. Running the command without --idempotency-key sends the file and spends one starter signature.")
		case workspace == "trial":
			j.MarkStarter(id, idemKey)
			j.Outcome(id, idemKey, false)
			f := fail(exitNeedsNewKey, "needs_new_key", "An earlier run sent this file to a starter workspace, which bills every request, so sending it again would spend another starter signature. Nothing was sent.").
				hint("Run lps usage to see whether a starter signature was spent. If you mean to sign it again, add --new-key.")
			f.PreviousKey = idemKey
			return nil, f
		case workspace == "" && !tooOld():
			if j != nil {
				j.Outcome(id, idemKey, false)
			}
			f := &failure{exit: exitTryLater}
			if usageErr != nil {
				f = apiFailure(usageErr, ctx) // keeps the usage answer's Retry-After and request id
				f.exit = exitTryLater
			}
			f.Code, f.Message = "workspace_unknown", "This file's Idempotency-Key may already have been billed. The usage check did not answer, so the CLI cannot tell whether this is a starter workspace, which bills every request. Nothing was sent."
			f.Hint = "Run the same command again later. For an approved organization it then sends the same Idempotency-Key, which the API replays without a second charge."
			return nil, f
		}
	}
	// sent remembers that some attempt in this run may have been billed. Only the last attempt's
	// error comes back, and a refusal there must not erase an earlier attempt. What an earlier run
	// sent is in the journal already, and what a caller says of their key is not known to be so.
	sent := false
	client.MayRetry = func(ctx context.Context, e *api.Error) bool {
		sent = sent || maybeAdmitted(req.Path, e)
		if tooOld() {
			return false
		}
		if !maybeAdmitted(req.Path, e) {
			return true // it billed nothing
		}
		// A starter workspace ("trial") bills every request, so a maybe-billed send is retried
		// only once usage says this is not one. If usage cannot answer, do not retry: the
		// rerun hint covers an approved organization, and a starter is not charged twice.
		if workspace == "" {
			workspace, _ = rememberedWorkspace(ctx, client, cache)
		}
		return workspace != "" && workspace != "trial"
	}
	// The first send too: the usage check can take long, and the computer can sleep in it.
	if tooOld() {
		if j != nil {
			j.Outcome(id, idemKey, false)
		}
		if !exposed {
			return nil, fail(exitTryLater, "idempotency_key_stale", "lps took this Idempotency-Key 23 hours ago or more, so it did not send it. Nothing was sent.").hint(staleRunHint)
		}
		f := fail(exitNeedsNewKey, "needs_new_key", "This Idempotency-Key may have been billed so long ago that the API may bill it as new, so lps did not send it. Nothing was sent.").hint(forgottenKeyHint(callerKey))
		f.PreviousKey = idemKey
		return nil, f
	}
	if callerKey {
		if cache != nil && cache.Sending(ctx, id, idemKey) == nil {
			j = cache
		} else {
			c.note("This Idempotency-Key could not be saved in the state folder. Keep it: a later run without it does not know of this signature, and would be billed.")
		}
	}
	res, err := client.Do(ctx, req)
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return nil, fail(exitInternal, "internal_error", err.Error())
		}
		failure := apiFailure(apiErr, ctx)
		sent = sent || maybeAdmitted(req.Path, apiErr)
		exposed, failure.exposed = exposed || sent, sent
		if j != nil {
			j.Outcome(id, idemKey, sent)
		}
		switch {
		case workspace == "trial":
			failure.exit = exitNeedsNewKey
			failure.Hint = "This is a starter workspace, which bills every request, so the CLI did not retry. Run lps usage to see whether a starter signature was spent; to sign again, add --new-key."
			if j != nil {
				j.MarkStarter(id, idemKey)
			}
		case apiErr.NotSent && !exposed:
			failure.Hint = unsentHint
		case failure.exit == exitTryLater && !tooOld():
			failure.Hint += stateless
		case failure.exit == exitTryLater && exposed:
			failure.exit, failure.RetryAfter = exitNeedsNewKey, nil
			failure.Hint = forgottenKeyHint(callerKey)
		case failure.exit == exitTryLater:
			failure.Hint = staleRunHint
		}
		addLimits(c.extra, apiErr.Header)
		return nil, failure
	}

	return res, nil
}
