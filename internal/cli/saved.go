package cli

// The records saved with Lens Proof, behind the four /v1/records routes. Only sealed records go
// to them, never a label or a plain record. None of the routes is billed or takes an
// Idempotency-Key, and each is safe to repeat, so the published retry rules are all they need.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/records"
)

// callSaved sends one saved record route its JSON.
func (c *cmd) callSaved(ctx context.Context, client *api.Client, path string, body, answer any, usable func() bool) *failure {
	data, err := json.Marshal(body)
	if err != nil {
		return fail(exitInternal, "internal_error", err.Error())
	}
	return c.ask(ctx, client, api.Request{Method: "POST", Path: path, Body: data, Header: map[string]string{"Content-Type": "application/json"}}, answer, usable)
}

// photoRequest is the body of the routes that take one saved photo.
type photoRequest struct {
	PhotoID string `json:"photoId"`
}

// listSaved is the sealed fingerprint of every saved photo, page by page, oldest first.
func (c *cmd) listSaved(ctx context.Context, client *api.Client) (all []records.Record, f *failure) {
	cursor := ""
	for {
		asked := struct {
			Cursor string `json:"cursor,omitempty"`
		}{cursor}
		var page struct {
			Records []records.Record `json:"records"`
			Cursor  string           `json:"cursor"`
			More    *bool            `json:"more"`
		}
		if f := c.callSaved(ctx, client, "/v1/records/list", asked, &page, func() bool {
			// More pages from the same place would never end.
			if page.Records == nil || page.More == nil || *page.More && (page.Cursor == "" || page.Cursor == cursor) {
				return false
			}
			return !slices.ContainsFunc(page.Records, func(r records.Record) bool {
				return !records.IsID(r.PhotoID) || r.OrgID == "" || r.Index == ""
			})
		}); f != nil {
			return nil, f
		}
		all = append(all, page.Records...)
		if !*page.More {
			return all, nil
		}
		cursor = page.Cursor
	}
}

// savedPhoto is one saved photo as /v1/records/read answers it: the photo's part, without its
// fingerprint, and a sealed name for each copy.
type savedPhoto struct {
	records.Record
	Copies []records.Record `json:"copies"`
}

// readSaved gets one saved photo. Each of its copies comes back as a whole copy record.
func (c *cmd) readSaved(ctx context.Context, client *api.Client, photoID string) (p savedPhoto, f *failure) {
	if f = c.callSaved(ctx, client, "/v1/records/read", photoRequest{photoID}, &p, func() bool {
		return p.Version == records.Version && p.PhotoID == photoID && p.OrgID != "" && p.Photo != "" && p.Copies != nil &&
			!slices.ContainsFunc(p.Copies, func(r records.Record) bool { return !records.IsID(r.CopyID) || r.Copy == "" })
	}); f != nil {
		return savedPhoto{}, f
	}
	for i, r := range p.Copies {
		p.Copies[i] = records.Record{Version: p.Version, OrgID: p.OrgID, PhotoID: photoID, CopyID: r.CopyID, Copy: r.Copy}
	}
	slices.SortFunc(p.Copies, func(a, b records.Record) int { return strings.Compare(a.CopyID, b.CopyID) })
	return p, nil
}

// upload is one photo as save sends it, under the id it is saved as: the photo's part, and a
// record for each of its copies.
type upload struct {
	localID string // the photo's id on this computer
	photo   records.Record
	copies  []records.Record
	from    []records.Entry // one of each photo here whose copies go under this id
}

// together says whether the copies u holds may be saved under one photo. They may when lps copy
// made each photo here that they come from, as after a change to the photo's file, or when each
// has the half of the first, whose part of the photo u sends. A photo that was imported can have
// a half that is not the photo's. The error is why one does not open, or that ctx ended.
func (u *upload) together(ctx context.Context, store records.Store, key *records.Key, madeHere map[string]bool) (bool, error) {
	if len(u.from) < 2 {
		return true, nil
	}
	others := false
	for _, e := range u.from {
		made := madeHere[e.PhotoID]
		if made {
			// One id can hold an unsealed photo too, and it can be that one which was made here.
			var err error
			if made, err = likeUnsealed(ctx, store, key, e); err != nil {
				return false, err
			}
		}
		others = others || !made
	}
	if !others {
		return true, nil
	}
	_, first, err := openPrint(store, key, u.from[0])
	if err != nil {
		return false, err
	}
	for _, e := range u.from[1:] {
		_, half, err := openPrint(store, key, e)
		if err != nil {
			return false, err
		}
		if same, err := sameHalf(ctx, first, half); err != nil || !same {
			return same, err
		}
	}
	return true, nil
}

// likeUnsealed says whether the sealed photo at e has the half of the unsealed one under its id.
// It has when there is none.
func likeUnsealed(ctx context.Context, store records.Store, key *records.Key, e records.Entry) (bool, error) {
	if _, err := store.PlainPhotoOf(e.PhotoID); errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	_, unsealed, err := openPrint(store, nil, records.Entry{PhotoID: e.PhotoID})
	if err != nil {
		return false, nil
	}
	_, sealed, err := openPrint(store, key, e)
	if err != nil {
		return false, nil
	}
	return sameHalf(ctx, unsealed, sealed)
}

func sealedLocally(e records.Entry) bool {
	return e.Sealed && e.CopyID != "" && isLocal(e.Record.OrgID)
}

// openedLocal is a "local"-sealed entry whose trace has already been opened on disk, before
// any network call is made to infer the organization id.
type openedLocal struct {
	entry records.Entry
	trace records.Trace
}

// openLocals opens every "local"-sealed entry using key, without needing an organization id.
func openLocals(entries []records.Entry, key *records.Key) (opened []openedLocal, notOpened int, why error) {
	for _, e := range entries {
		if !sealedLocally(e) {
			continue
		}
		trace, err := key.OpenTrace(e.Photo, e.Record)
		if err != nil {
			notOpened, why = notOpened+1, err
			continue
		}
		opened = append(opened, openedLocal{entry: e, trace: trace})
	}
	return opened, notOpened, why
}

// uploads is every sealed copy here, by the photo it is saved under. One sealed with the
// organization id "local" is sealed again for org, in memory, so its photo gets another id.
// notSaved counts those that do not open or seal with key, and why says why one of them failed.
func uploads(entries []records.Entry, locals []openedLocal, key *records.Key, org string) (out []*upload, notSaved int, why error) {
	byID := map[string]*upload{}
	add := func(from records.Entry, photo, copied records.Record) {
		u := byID[copied.PhotoID]
		if u == nil {
			u = &upload{localID: from.PhotoID, photo: photo}
			byID[copied.PhotoID], out = u, append(out, u)
		} else if sealedLocally(u.from[0]) && from.Record.OrgID == localOrg && u.from[0].Record.OrgID != localOrg {
			// The half under "local" was kept first, and the other one beside it.
			u.localID, u.photo = from.PhotoID, photo
		}
		if !slices.ContainsFunc(u.from, func(e records.Entry) bool { return e.PhotoID == from.PhotoID }) {
			u.from = append(u.from, from)
		}
		if !slices.ContainsFunc(u.copies, func(r records.Record) bool { return r.CopyID == copied.CopyID }) {
			u.copies = append(u.copies, copied)
		}
	}
	// What is sealed for an organization already goes first, and is sent as it is.
	for _, e := range entries {
		if !e.Sealed || e.CopyID == "" || sealedLocally(e) {
			continue
		}
		add(e, e.Photo, e.Record)
	}
	for _, item := range locals {
		photo, err := key.Seal(org, item.trace, true)
		if err != nil {
			notSaved, why = notSaved+1, err
			continue
		}
		copied := records.Record{Version: photo.Version, OrgID: photo.OrgID, PhotoID: photo.PhotoID, CopyID: photo.CopyID, Copy: photo.Copy}
		photo.CopyID, photo.Copy = "", ""
		add(item.entry, photo, copied)
	}
	return out, notSaved, why
}

// savedRow is what save did for one photo.
type savedRow struct {
	PhotoID      string `json:"photoId"`
	LocalPhotoID string `json:"localPhotoId"`
	Copies       int    `json:"copies"`
	NewlySaved   int    `json:"newlySaved"`
}

// skippedRow is a photo the API refused, or refused the rest of, while save went on.
type skippedRow struct {
	PhotoID      string `json:"photoId"`
	LocalPhotoID string `json:"localPhotoId"`
	Code         string `json:"code"`
}

// alsoHere names a photo by its id on this computer when it is saved under another.
func alsoHere(photoID, localID string) string {
	if photoID == localID {
		return ""
	}
	return " On this computer it is photo " + localID + "."
}

// sendUpload saves a photo's first record, which carries the photo, and then its other copies.
// row counts what the API said it has. sentOrg is the organization of the record last sent.
func (c *cmd) sendUpload(ctx context.Context, client *api.Client, u *upload, row *savedRow) (sentOrg string, f *failure) {
	for i, record := range u.copies {
		if i == 0 && u.photo.Photo != "" {
			first := u.photo
			first.CopyID, first.Copy = record.CopyID, record.Copy
			record = first
		}
		var answer struct {
			PhotoID string `json:"photoId"`
			Saved   *bool  `json:"saved"`
		}
		if f := c.callSaved(ctx, client, "/v1/records", record, &answer, func() bool {
			return answer.PhotoID == record.PhotoID && answer.Saved != nil
		}); f != nil {
			return record.OrgID, f
		}
		row.Copies++
		if *answer.Saved {
			row.NewlySaved++
		}
	}
	return "", nil
}

// refusesOnePhoto says whether the photos after a refused one can still be saved. An orgId the
// API refuses is that record's own, unless it is the one --org names.
func refusesOnePhoto(code, sentOrg, askedOrg string) bool {
	switch code {
	case "sealing_key_changed", "photo_not_found", "file_too_large":
		return true
	case "invalid_record_request":
		return sentOrg != askedOrg
	}
	return false
}

// usableServerOrg says whether an orgId returned by GET /v1/usage is safe to seal records under.
func usableServerOrg(s string) bool {
	if s == "" || len(s) > 255 || s == localOrg || strings.Contains(s, "|") || api.Printable(s) != s {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsSpace)
}

// inferOrg asks GET /v1/usage for the API key's organization id when saving "local" records
// without --org. Older servers that do not return orgId fall back to asking for --org.
func (c *cmd) inferOrg(ctx context.Context, client *api.Client) (string, *failure) {
	res, err := client.Do(ctx, api.Request{Method: "GET", Path: "/v1/usage"})
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return "", fail(exitInternal, "internal_error", err.Error())
		}
		f := apiFailure(apiErr, ctx)
		if f.exit == exitTryLater {
			f.Hint = "Run the same command again."
		}
		return "", f
	}
	var u struct {
		OrgID  string `json:"orgId"`
		Status string `json:"status"`
	}
	if json.Unmarshal(res.Body, &u) != nil || (u.Status != "trial" && u.Status != "approved") {
		return "", &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200, but not with a usage report.",
			Hint:    "Check LPS_API_ORIGIN, then run the same command again."}
	}
	if u.OrgID == "" {
		return "", fail(exitUsage, "usage", `Some records are sealed with the organization id "local", and this API did not return an organization id, so saving them needs --org <your organization id>. No records were sent.`).
			hint("Run lps help records.")
	}
	if !usableServerOrg(u.OrgID) {
		return "", &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API returned an unusable organization id in its usage report.",
			Hint:    "Pass --org <your organization id>, or run the same command again."}
	}
	return u.OrgID, nil
}

func (c *cmd) recordsSave(ctx context.Context, rf recordsFlags, store records.Store) (map[string]any, *failure) {
	if isLocal(rf.org) || strings.Contains(rf.org, "|") {
		return nil, fail(exitUsage, "usage", fmt.Sprintf("--org %q is not an organization id.", rf.org)).hint("Pass the id of the organization your API key belongs to.")
	}
	entries, err := store.List()
	if err != nil {
		return nil, storeFailure(err)
	}
	key, f := c.recordsKey(rf)
	if f != nil {
		return nil, f
	}
	var client *api.Client
	var locals []openedLocal
	notOpened := 0
	var why error
	org := rf.org
	if slices.ContainsFunc(entries, sealedLocally) {
		if key == nil {
			return nil, fail(exitUsage, "no_records_key", `Records sealed with the organization id "local" are sealed again before they are saved, which needs your records key. Nothing was sent.`).
				hint("Pass --key-file <file> or set " + recordsKeyEnv + ".")
		}
		// Open local records before any network call so a wrong key fails locally.
		locals, notOpened, why = openLocals(entries, key)
		if len(locals) > 0 && org == "" {
			if client, f = c.client(ctx); f != nil {
				return nil, f
			}
			if org, f = c.inferOrg(ctx, client); f != nil {
				return nil, f
			}
		}
	}
	planned, sealFailed, sealWhy := uploads(entries, locals, key, org)
	notOpened += sealFailed
	if why == nil {
		why = sealWhy
	}
	plain := 0
	for _, e := range entries {
		if !e.Sealed {
			plain++
		}
	}

	report, skipped := []savedRow{}, []skippedRow{}
	var stopped, mixed, refused *failure
	if len(planned) > 0 {
		if client == nil {
			if client, f = c.client(ctx); f != nil {
				return nil, f
			}
		}
		madeHere, err := store.MadeHere()
		if err != nil {
			return nil, storeFailure(err)
		}
		for _, u := range planned {
			row := savedRow{PhotoID: u.copies[0].PhotoID, LocalPhotoID: u.localID}
			// Before the first request for the photo. When ctx ends, the send below says so and
			// sends nothing.
			switch same, err := u.together(ctx, store, key, madeHere); {
			case ctx.Err() != nil:
			case err != nil:
				notOpened, why = notOpened+len(u.copies), err
				continue
			case !same:
				here := []string{}
				for _, e := range u.from {
					here = append(here, e.PhotoID)
					skipped = append(skipped, skippedRow{row.PhotoID, e.PhotoID, "photo_key_conflict"})
				}
				mixed = fail(exitRefused, "photo_key_conflict", fmt.Sprintf("Photo %s was not saved: photos %s here are kept with different pictures or fingerprints.", row.PhotoID, strings.Join(here, " and "))).
					hint("lps cannot tell that lps copy made all of them here, and one may not be the picture of this photo. `lps records delete <photoId>` removes the wrong one here, and `lps records list` shows who each has copies for. Then run lps records save again. If both are your own, delete neither: both trace on this computer, and the photo is not saved.")
				continue
			}
			sentOrg, f := c.sendUpload(ctx, client, u, &row)
			if row.Copies > 0 {
				report = append(report, row)
			}
			if f == nil {
				continue
			}
			if refusesOnePhoto(f.Code, sentOrg, org) {
				refused, skipped = f, append(skipped, skippedRow{row.PhotoID, row.LocalPhotoID, f.Code})
				continue
			}
			switch {
			case f.Code == "invalid_record_request":
				if rf.org != "" {
					f.Hint = "Check --org: it must be the organization your API key belongs to."
				} else {
					f.Hint = "The API refused the organization id it returned. Pass --org <your organization id> or run lps status."
				}
			case f.exit == exitTryLater:
				f.Hint = "What was saved stays saved, so run the same command again. Many records take longer than --timeout allows: pass a longer one, such as --timeout 1h."
			}
			stopped = f
			break
		}
	}
	c.status.finish()

	var text strings.Builder
	for _, row := range report {
		fmt.Fprintf(&text, "Saved photo %s: %s, %d new.%s\n", row.PhotoID, countCopies(row.Copies), row.NewlySaved, alsoHere(row.PhotoID, row.LocalPhotoID))
	}
	if plain > 0 {
		c.note(fmt.Sprintf("%d plain record(s) are not sealed and were not saved.", plain))
	}
	ended := cmp.Or(stopped, mixed, refused)
	if notOpened > 0 {
		unopened := openFailure(why)
		unopened.Message = fmt.Sprintf("%s not saved: %v.", countWere(notOpened), why)
		if ended == nil {
			ended = unopened
		} else {
			c.note(unopened.Message)
		}
	}
	if ended != nil {
		if !c.asJSON {
			fmt.Fprint(c.stdout, text.String())
			for _, row := range skipped {
				c.note(fmt.Sprintf("Skipped photo %s: %s.%s", row.PhotoID, row.Code, alsoHere(row.PhotoID, row.LocalPhotoID)))
			}
		}
		c.extra["photos"], c.extra["skipped"] = report, skipped
		return nil, ended
	}
	if len(report) == 0 && !c.asJSON {
		c.note("There is nothing to save.")
	}
	return map[string]any{"action": "save", "photos": report, "plainLeftOut": plain, "_stdoutText": text.String()}, nil
}

func countCopies(n int) string {
	if n == 1 {
		return "1 copy"
	}
	return fmt.Sprintf("%d copies", n)
}

func countWere(n int) string {
	if n == 1 {
		return "1 record was"
	}
	return fmt.Sprintf("%d records were", n)
}

func (c *cmd) recordsListSaved(ctx context.Context) (map[string]any, *failure) {
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	saved, f := c.listSaved(ctx, client)
	if f != nil {
		return nil, f
	}
	type row struct {
		PhotoID string `json:"photoId"`
		OrgID   string `json:"orgId"`
		KeyID   string `json:"keyId"`
	}
	rows := []row{}
	var text strings.Builder
	for _, r := range saved {
		rows = append(rows, row{r.PhotoID, r.OrgID, r.KeyID})
		if text.Len() == 0 {
			fmt.Fprintf(&text, "%-32s %-16s %s\n", "PHOTO", "KEY ID", "ORGANIZATION")
		}
		fmt.Fprintf(&text, "%-32s %-16s %s\n", r.PhotoID, api.Printable(r.KeyID), api.Printable(r.OrgID))
	}
	if len(rows) == 0 && !c.asJSON {
		c.note("No records saved with Lens Proof.")
	}
	return map[string]any{"action": "list", "records": rows, "_stdoutText": text.String()}, nil
}

func (c *cmd) recordsExportSaved(ctx context.Context, path string) (map[string]any, *failure) {
	if f := couldWrite(path); f != nil {
		return nil, f
	}
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	saved, f := c.listSaved(ctx, client)
	if f != nil {
		return nil, f
	}
	export := records.Export{Version: records.Version, Records: []records.Record{}, Labels: []records.Label{}}
	for _, listed := range saved {
		photo, f := c.readSaved(ctx, client, listed.PhotoID)
		if f != nil {
			return nil, f
		}
		part := photo.Record
		part.Index = listed.Index // only the list has it
		export.Records = append(append(export.Records, part), photo.Copies...)
	}
	data, err := json.Marshal(export)
	if err != nil {
		return nil, fail(exitInternal, "internal_error", err.Error())
	}
	if f := writeNew(path, data); f != nil {
		return nil, f
	}
	return map[string]any{"action": "export", "output": path, "photos": len(saved), "records": len(export.Records),
		"_stdout": path, "_stderr": fmt.Sprintf("Wrote %d sealed record(s) of %d saved photo(s) to %s.\n", len(export.Records), len(saved), api.Printable(path)),
	}, nil
}

// couldWrite fails where writeNew to path would, so that nothing is fetched for a file that
// could not be kept.
func couldWrite(path string) *failure {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		err = fs.ErrExist
	case errors.Is(err, fs.ErrNotExist):
		var probe *os.File
		if probe, err = os.CreateTemp(filepath.Dir(path), ".tmp-*"); err == nil {
			probe.Close()
			err = os.Remove(probe.Name())
		}
	}
	return outputFailure(path, err)
}

func (c *cmd) recordsDeleteSaved(ctx context.Context, rf recordsFlags, photoID string) (map[string]any, *failure) {
	if !records.IsID(photoID) {
		return nil, badPhotoID()
	}
	if !rf.yes && (!c.env.StdinTTY || c.asJSON) {
		return nil, needsYes()
	}
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	// What is there is read first, so that it can be named before it goes.
	photo, f := c.readSaved(ctx, client, photoID)
	if f != nil {
		return nil, f
	}
	c.status.finish()
	copyIDs := []string{}
	for _, r := range photo.Copies {
		copyIDs = append(copyIDs, r.CopyID)
	}
	if !c.asJSON {
		fmt.Fprintf(c.stderr, "Photo %s is saved with Lens Proof with %s:\n", photoID, countCopies(len(copyIDs)))
		for _, id := range copyIDs {
			fmt.Fprintf(c.stderr, "  copy %s\n", id)
		}
	}
	if !rf.yes {
		fmt.Fprintf(c.stderr, "Delete photo %s and its %s saved with Lens Proof? Copies without a record elsewhere can no longer be traced. [y/N] ", photoID, countCopies(len(copyIDs)))
		if !c.saidYes(ctx) {
			return map[string]any{"action": "delete", "photoId": photoID, "copyIds": copyIDs, "deleted": false, "_stderr": "Nothing was deleted.\n"}, nil
		}
	}
	// If the answer is lost, the photo may be gone, and nothing else could say which copies it had.
	c.extra["photoId"], c.extra["copyIds"] = photoID, copyIDs
	var answer struct {
		PhotoID string `json:"photoId"`
		Deleted *bool  `json:"deleted"`
	}
	if f := c.callSaved(ctx, client, "/v1/records/delete", photoRequest{photoID}, &answer, func() bool {
		return answer.PhotoID == photoID && answer.Deleted != nil
	}); f != nil {
		return nil, f
	}
	return map[string]any{"action": "delete", "photoId": photoID, "copyIds": copyIDs, "deleted": *answer.Deleted,
		"_stderr": "Photo " + photoID + " is not saved with Lens Proof any more. The records on this computer are kept.\n"}, nil
}
