package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/formats"
)

func runValidate(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, co := newFlags(c, validateHelp)
	var reportPath string
	var force, failOnFailure, full bool
	fs.BoolVar(&full, "full", false, "")
	fs.StringVar(&reportPath, "report", "", "")
	fs.BoolVar(&force, "force", false, "")
	fs.BoolVar(&failOnFailure, "fail-on-failure", false, "")
	pos, f, helped := parseArgs(c, fs, args, validateHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 1 {
		return nil, fail(exitUsage, "usage", "lps validate takes exactly one file.").hint("Run lps help validate.")
	}
	input := pos[0]
	data, format, f := readInput(input, formats.Validate)
	if f != nil {
		return nil, f
	}
	c.subject = shorten(api.Printable(filepath.Base(input)))
	var pending *pendingOutput
	if reportPath != "" {
		if pending, f = prepareOutput(input, reportPath, "--report", force); f != nil {
			return nil, f
		}
		defer pending.abort()
	}
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	c.extra["input"] = input
	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	res, err := client.Do(ctx, api.Request{Method: "POST", Path: "/v1/validate", Body: data, Header: map[string]string{"Content-Type": format.MIME}})
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return nil, fail(exitInternal, "internal_error", err.Error())
		}
		f := apiFailure(apiErr, ctx)
		if f.Code == "no_credentials" {
			f.Message = input + " has no Content Credentials."
		}
		return nil, f
	}

	var report struct {
		Manifests []struct {
			Label             string `json:"label"`
			ValidationResults any    `json:"validationResults"`
		} `json:"manifests"`
	}
	var raw map[string]any
	if json.Unmarshal(res.Body, &report) != nil || json.Unmarshal(res.Body, &raw) != nil {
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200, but the body is not a JSON validation report.", Hint: "Run the same command again."}
	}
	if pending != nil {
		if err := pending.commit(redactKeys(res.Body, c.key)); err != nil {
			return nil, fail(exitInternal, "output_write_failed", fmt.Sprintf("Writing %s failed: %v.", reportPath, err))
		}
	}

	type manifest struct {
		Label         string   `json:"label"`
		Success       []string `json:"success"`
		Informational []string `json:"informational"`
		Failure       []string `json:"failure"`
	}
	var manifests []manifest
	anyFailure := false
	var text strings.Builder
	p := c.out
	fmt.Fprintf(&text, "%s has Content Credentials with %d manifest(s). Status codes from the c2pa-rs validator in the Lens Proof Sign API:\n", p.bold(api.Printable(input)), len(report.Manifests))
	for _, m := range report.Manifests {
		codes := map[string][]string{}
		collectCodes(m.ValidationResults, "", codes)
		mf := manifest{Label: m.Label, Success: nonNil(codes["success"]), Informational: nonNil(codes["informational"]), Failure: nonNil(codes["failure"])}
		anyFailure = anyFailure || len(mf.Failure) > 0
		manifests = append(manifests, mf)
		fmt.Fprintf(&text, "  %s\n", p.bold(api.Printable(mf.Label)))
		for _, kind := range []struct {
			name  string
			codes []string
			color func(string) string
		}{{"success", mf.Success, p.ok}, {"informational", mf.Informational, p.warn}, {"failure", mf.Failure, p.bad}} {
			if len(kind.codes) == 0 {
				fmt.Fprintf(&text, "    %s: %s\n", kind.name, p.dim("none"))
			} else {
				fmt.Fprintf(&text, "    %s: %s\n", kind.name, kind.color(api.Printable(strings.Join(kind.codes, ", "))))
			}
		}
	}
	text.WriteString(p.dim("These codes describe the file's credentials, signer certificate, and time-stamp as this validator sees them under its trust lists. They say nothing about whether the content is true.") + "\n")
	if reportPath != "" {
		fmt.Fprintf(&text, "Wrote the full report to %s.\n", api.Printable(reportPath))
	}

	result := map[string]any{"input": input, "requestId": res.RequestID(), "manifests": manifests, "_stdoutText": text.String()}
	if full {
		result["report"] = raw
	}
	if reportPath != "" {
		result["reportPath"] = reportPath
	}
	if failOnFailure && anyFailure {
		result["_exit"] = exitValidationFailures
	}
	return result, nil
}

// collectCodes gathers status codes from any success, informational, or failure array in a
// crJSON validationResults object, at any depth, in order and without repeats.
func collectCodes(v any, key string, out map[string][]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			collectCodes(child, k, out)
		}
	case []any:
		for _, item := range t {
			if obj, ok := item.(map[string]any); ok {
				if code, ok := obj["code"].(string); ok && (key == "success" || key == "informational" || key == "failure") {
					if !contains(out[key], code) {
						out[key] = append(out[key], code)
					}
					continue
				}
			}
			collectCodes(item, key, out)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func runUsage(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, co := newFlags(c, usageHelp)
	pos, f, helped := parseArgs(c, fs, args, usageHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 0 {
		return nil, fail(exitUsage, "usage", "lps usage takes no arguments.")
	}
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	res, err := client.Do(ctx, api.Request{Method: "GET", Path: "/v1/usage"})
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return nil, fail(exitInternal, "internal_error", err.Error())
		}
		return nil, apiFailure(apiErr, ctx)
	}
	var usage map[string]any
	if json.Unmarshal(res.Body, &usage) != nil {
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(), Message: "The API answered 200, but the body is not JSON.", Hint: "Run the same command again."}
	}
	var text strings.Builder
	if orgID, ok := usage["orgId"].(string); ok {
		if org := strings.TrimSpace(api.Printable(orgID)); org != "" {
			fmt.Fprintf(&text, "Organization: %s\n", org)
		}
	}
	num := func(k string) string {
		if v, ok := usage[k].(float64); ok {
			return fmt.Sprintf("%d", int64(v))
		}
		return "not set"
	}
	if usage["status"] == "trial" {
		fmt.Fprintf(&text, "Starter workspace. Starter signatures left: %s.\n", num("starterRemaining"))
	} else {
		fmt.Fprintf(&text, "Approved organization.\n")
		if limits, ok := usage["limits"].(map[string]any); ok {
			get := func(k string) string {
				if v, ok := limits[k].(float64); ok {
					return fmt.Sprintf("%d", int64(v))
				}
				return "none"
			}
			fmt.Fprintf(&text, "Today: %s of %s requests. This minute: %s of %s.\n", num("usedToday"), get("perDay"), num("usedThisMinute"), get("perMinute"))
			fmt.Fprintf(&text, "This month: %s requests admitted, monthly credit limit %s.\n", num("admittedThisMonth"), get("monthlyCreditLimit"))
		}
		fmt.Fprintf(&text, "Signed this month: %s. Included each month: %s.\n", num("signedThisMonth"), num("includedMonthly"))
	}
	if usage["hold"] != nil {
		fmt.Fprintln(&text, "Signing is on hold. An organization admin can see why in the developer console, "+consoleURL+".")
	}
	if w, ok := usage["warnings"].([]any); ok {
		for _, word := range w {
			fmt.Fprintf(&text, "Warning: %s\n", warningText(fmt.Sprint(word)))
		}
	}
	return map[string]any{"requestId": res.RequestID(), "usage": usage, "_stdoutText": text.String()}, nil
}

func runFormats(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	fs, _ := newFlags(c, formatsHelp)
	pos, f, helped := parseArgs(c, fs, args, formatsHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	if len(pos) != 0 {
		return nil, fail(exitUsage, "usage", "lps formats takes no arguments.")
	}
	type row struct {
		ID               string `json:"id"`
		Label            string `json:"label"`
		ContentType      string `json:"contentType"`
		Extension        string `json:"extension"`
		SignMaxBytes     int64  `json:"signMaxBytes"`
		ValidateMaxBytes int64  `json:"validateMaxBytes"`
	}
	var rows []row
	var text strings.Builder
	fmt.Fprintf(&text, "%-6s %-17s %14s %14s\n", "TYPE", "CONTENT-TYPE", "SIGN LIMIT", "VALIDATE LIMIT")
	for _, f := range formats.All {
		rows = append(rows, row{f.ID, f.Label, f.MIME, f.Ext, f.MaxBytes, f.ValidateMaxBytes})
		fmt.Fprintf(&text, "%-6s %-17s %14d %14d\n", f.Label, f.MIME, f.MaxBytes, f.ValidateMaxBytes)
	}
	text.WriteString("Limits are in bytes. The file's contents decide its type, not its name.\n")
	return map[string]any{"formats": rows, "_stdoutText": text.String()}, nil
}
