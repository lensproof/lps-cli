package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/keyring"
)

// Keyring is where lps login keeps keys: the OS credential store, one key per API origin.
type Keyring = keyring.Store

// findKey fills c.key when the environment did not: from the keyring entry for origin.
func (c *cmd) findKey(ctx context.Context, origin string) *failure {
	if *c.key != "" {
		return nil
	}
	missing := fail(exitAuth, "missing_api_key", "No API key: "+keyEnv+" is not set and no key is saved for "+origin+".").
		hint("Run lps login in your terminal, or set " + keyEnv + ". Create a key in the developer console, " + consoleURL + ". Never paste a key into a chat.")
	if c.env.Keyring == nil {
		return missing.hint("Set " + keyEnv + ". This system has no keychain lps can use. Create a key in the developer console, " + consoleURL + ". Never paste a key into a chat.")
	}
	k, err := keyring.Bind(c.env.Keyring, ctx).Get(origin)
	if errors.Is(err, keyring.ErrNotFound) {
		return missing
	}
	if err != nil {
		return fail(exitAuth, "keychain_unavailable", "Could not read the key from the "+c.env.Keyring.Name()+": "+err.Error()).
			hint("Unlock the keychain and run the command again, or set " + keyEnv + ".")
	}
	*c.key, c.keySource = k, "keychain"
	return nil
}

func (c *cmd) sourceName() string {
	if c.keySource == "keychain" {
		return "the " + c.env.Keyring.Name()
	}
	return keyEnv
}

// maskKey shows enough of a key to tell keys apart: its public id, never its secret part.
func maskKey(k string) string {
	if len(k) < len("lps_live_")+4 {
		return "lps_live_…"
	}
	return k[:len("lps_live_")+4] + "…"
}

// readLine reads one line of at most 4096 bytes, and gives up when ctx ends: a pipe that never
// delivers a newline must not make lps ignore Ctrl-C. The reading goroutine is left behind on
// cancel, which is fine because lps exits right after.
func readLine(ctx context.Context, r io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(r, 4096)).ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func runLogin(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, co := newFlags(c, loginHelp)
	withKey := fs.Bool("with-key", false, "")
	pos, f, helped := parseArgs(c, fs, args, loginHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 0 {
		return nil, fail(exitUsage, "usage", "lps login takes no arguments. It never takes a key as an argument.").
			hint("Run lps login and paste the key at the prompt, or pipe it: op read <ref> | lps login --with-key")
	}
	origin, f := c.origin()
	if f != nil {
		return nil, f
	}
	if c.env.Keyring == nil {
		return nil, fail(exitUsage, "no_keychain", "This system has no keychain lps can use, so lps login cannot save a key.").
			hint("Set " + keyEnv + " from a secret manager instead. lps never writes a key to a plain file.")
	}

	var key string
	switch {
	case c.env.StdinTTY:
		line, err := c.env.ReadSecret(ctx, "Paste your API key (lps_live_…), then press Enter. It will not be shown: ")
		if err != nil {
			return nil, fail(exitUsage, "no_key_entered", "No key was read: "+err.Error())
		}
		key = line
	case *withKey:
		line, err := readLine(ctx, c.env.Stdin)
		if ctx.Err() != nil {
			return nil, fail(exitUsage, "no_key_entered", "No key was read: "+ctx.Err().Error())
		}
		if err != nil && line == "" {
			return nil, fail(exitUsage, "no_key_entered", "No key arrived on stdin.").
				hint("Pipe the key in: op read <ref> | lps login --with-key")
		}
		key = line
	default:
		// An agent has no terminal. Login is for the person: an agent never handles the key.
		return nil, fail(exitUsage, "needs_terminal", "lps login needs a person at a terminal.").
			hint("Ask the person to run lps login in their own terminal. To pass a key from a secret manager in CI: op read <ref> | lps login --with-key")
	}
	key = strings.TrimSpace(key)
	*c.key = key // hidden in all output from here on
	if !keyShape.MatchString(key) {
		return nil, fail(exitAuth, "malformed_api_key", "That does not look like a Lens Proof Sign API key. Nothing was saved.").
			hint("A key looks like lps_live_ followed by 16 hex digits, an underscore, and 43 more characters. Copy it again from the developer console, " + consoleURL + ".")
	}

	// Check the key with the free usage endpoint before saving it.
	client := c.clientWith(origin, key)
	tctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	c.subject = "your key"
	res, err := client.Do(tctx, api.Request{Method: "GET", Path: "/v1/usage"})
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return nil, fail(exitInternal, "internal_error", err.Error())
		}
		f := apiFailure(apiErr, tctx)
		f.Message += " Nothing was saved."
		return nil, f
	}
	var u struct {
		OrgID            string   `json:"orgId"`
		Status           string   `json:"status"`
		StarterRemaining *float64 `json:"starterRemaining"`
	}
	if json.Unmarshal(res.Body, &u) != nil || (u.Status != "trial" && u.Status != "approved") {
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200, but not with a usage report, so the key was not checked. Nothing was saved.",
			Hint:    "Check LPS_API_ORIGIN, then run lps login again."}
	}

	c.status.set("Saving it in the "+c.env.Keyring.Name(), 0, 0)
	if err := keyring.Bind(c.env.Keyring, ctx).Set(origin, key); err != nil {
		return nil, fail(exitInternal, "keychain_write_failed", "The key works, but the "+c.env.Keyring.Name()+" did not save it: "+err.Error()).
			hint("Unlock the keychain and run lps login again, or set " + keyEnv + ".")
	}
	if c.keySource == "env" {
		c.note(keyEnv + " is also set. It takes precedence over the saved key until you unset it.")
	}

	result := map[string]any{"saved": true, "store": c.env.Keyring.Name(), "origin": origin, "key": maskKey(key)}
	p := c.errp
	var msg strings.Builder
	msg.WriteString(p.mark("✓", p.ok) + "Saved your key " + maskKey(key) + " in the " + c.env.Keyring.Name() + " for " + origin + ".\n")
	if u.OrgID != "" {
		result["orgId"] = u.OrgID
		if org := strings.TrimSpace(api.Printable(u.OrgID)); org != "" {
			msg.WriteString(p.dim("  Organization: "+org) + "\n")
		}
	}
	switch u.Status {
	case "trial":
		result["workspace"] = "trial"
		left := "some"
		if u.StarterRemaining != nil {
			result["starterRemaining"] = int(*u.StarterRemaining)
			left = strconv.Itoa(int(*u.StarterRemaining))
		}
		msg.WriteString(p.dim("  Starter workspace · "+left+" starter signatures left · test certificate") + "\n")
	case "approved":
		result["workspace"] = "approved"
		msg.WriteString(p.mark("!", p.warn) + "This key belongs to an approved organization. Each new signature is billed.\n")
	}
	msg.WriteString(p.dim("  Try it: lps sign <file>") + "\n")
	result["_stderr"] = msg.String()
	return result, nil
}

func runStatus(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, co := newFlags(c, statusHelp)
	pos, f, helped := parseArgs(c, fs, args, statusHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 0 {
		return nil, fail(exitUsage, "usage", "lps status takes no arguments.")
	}
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	result := map[string]any{"origin": client.Origin, "key": maskKey(*c.key), "source": c.keySource}
	if c.keySource == "keychain" {
		result["store"] = c.env.Keyring.Name()
	}
	tctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	res, err := client.Do(tctx, api.Request{Method: "GET", Path: "/v1/usage"})
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return nil, fail(exitInternal, "internal_error", err.Error())
		}
		return nil, apiFailure(apiErr, tctx)
	}
	var u struct {
		OrgID  string `json:"orgId"`
		Status string `json:"status"`
	}
	if json.Unmarshal(res.Body, &u) != nil || (u.Status != "trial" && u.Status != "approved") {
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200, but not with a usage report, so the key was not checked.",
			Hint:    "Check LPS_API_ORIGIN, then run lps status again."}
	}
	if u.OrgID != "" {
		result["orgId"] = u.OrgID
	}
	result["workspace"] = u.Status
	p := c.out
	var text strings.Builder
	text.WriteString(p.mark("✓", p.ok) + "Signed in to " + client.Origin + " with " + maskKey(*c.key) + ".\n")
	from := keyEnv
	if c.keySource == "keychain" {
		from = "the " + c.env.Keyring.Name()
	}
	text.WriteString(p.dim("  Key from "+from) + "\n")
	if org := strings.TrimSpace(api.Printable(u.OrgID)); org != "" {
		text.WriteString(p.dim("  Organization: "+org) + "\n")
	}
	switch u.Status {
	case "trial":
		text.WriteString(p.dim("  Starter workspace: test certificate. Run lps usage for what is left.") + "\n")
	case "approved":
		text.WriteString(p.dim("  Approved organization: each new signature is billed.") + "\n")
	}
	result["_stdoutText"] = text.String()
	return result, nil
}

func runLogout(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, _ := newFlags(c, logoutHelp)
	pos, f, helped := parseArgs(c, fs, args, logoutHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 0 {
		return nil, fail(exitUsage, "usage", "lps logout takes no arguments.")
	}
	origin, f := c.origin()
	if f != nil {
		return nil, f
	}
	if c.env.Keyring == nil {
		return nil, fail(exitUsage, "no_keychain", "This system has no keychain lps can use, so there is no saved key to remove.").
			hint("lps uses " + keyEnv + " here. Unset it to stop using the key.")
	}
	err := keyring.Bind(c.env.Keyring, ctx).Delete(origin)
	removed := err == nil
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return nil, fail(exitAuth, "keychain_unavailable", "Could not remove the key from the "+c.env.Keyring.Name()+": "+err.Error())
	}
	p := c.errp
	var msg strings.Builder
	if removed {
		msg.WriteString(p.mark("✓", p.ok) + "Removed the saved key for " + origin + " from the " + c.env.Keyring.Name() + ".\n")
		msg.WriteString(p.dim("  The key still works until it is revoked in the developer console, "+consoleURL+".") + "\n")
	} else {
		msg.WriteString("No key was saved for " + origin + ". Nothing to remove.\n")
	}
	if c.keySource == "env" {
		c.note(keyEnv + " is still set, so lps keeps using that key until you unset it.")
	}
	return map[string]any{"removed": removed, "origin": origin, "_stderr": msg.String()}, nil
}
