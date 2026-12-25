package cli

// The records saved with Lens Proof, behind the four /v1/records routes. Only sealed records go
// to them, never a label or a plain record. None of the routes is billed or takes an
// Idempotency-Key, and each is safe to repeat, so the published retry rules are all they need.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
}

func sealedLocally(e records.Entry) bool {
	return e.Sealed && e.CopyID != "" && e.Record.OrgID == localOrg
}

// uploads is every sealed copy here, by the photo it is saved under. One sealed with the
// organization id "local" is sealed again for org, in memory, so its photo gets another id.
// notSaved counts those that do not open with key, and why says why one of them does not.
func uploads(entries []records.Entry, key *records.Key, org string) (out []*upload, notSaved int, why error) {
	byID := map[string]*upload{}
	// What is sealed for an organization already goes first, and is sent as it is.
	for _, locally := range []bool{false, true} {
		for _, e := range entries {
			// A plain record is never sent, and a photo with no copy has nothing to trace.
			if !e.Sealed || e.CopyID == "" || sealedLocally(e) != locally {
				continue
			}
			photo, copied := e.Photo, e.Record
			if locally {
				trace, err := key.OpenTrace(photo, copied)
				if err == nil {
					photo, err = key.Seal(org, trace, true)
				}
				if err != nil {
					notSaved, why = notSaved+1, err
					continue
				}
				copied = records.Record{Version: photo.Version, OrgID: photo.OrgID, PhotoID: photo.PhotoID, CopyID: photo.CopyID, Copy: photo.Copy}
				photo.CopyID, photo.Copy = "", ""
			}
			u := byID[copied.PhotoID]
			if u == nil {
				u = &upload{localID: e.PhotoID, photo: photo}
				byID[copied.PhotoID], out = u, append(out, u)
			}
			if !slices.ContainsFunc(u.copies, func(r records.Record) bool { return r.CopyID == copied.CopyID }) {
				u.copies = append(u.copies, copied)
			}
		}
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

func (c *cmd) recordsSave(ctx context.Context, rf recordsFlags, store records.Store) (map[string]any, *failure) {
	if rf.org == localOrg || strings.Contains(rf.org, "|") {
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
	if slices.ContainsFunc(entries, sealedLocally) {
		if rf.org == "" {
			return nil, fail(exitUsage, "usage", `Some records are sealed with the organization id "local", so saving them needs --org <your organization id>. Nothing was sent.`).
				hint("Run lps help records.")
		}
		if key == nil {
			return nil, fail(exitUsage, "no_records_key", `Records sealed with the organization id "local" are sealed again before they are saved, which needs your records key. Nothing was sent.`).
				hint("Pass --key-file <file> or set " + recordsKeyEnv + ".")
		}
	}
	planned, notOpened, why := uploads(entries, key, rf.org)
	plain := 0
	for _, e := range entries {
		if !e.Sealed {
			plain++
		}
	}

	report, skipped := []savedRow{}, []skippedRow{}
	var stopped, refused *failure
	if len(planned) > 0 {
		client, f := c.client(ctx)
		if f != nil {
			return nil, f
		}
		for _, u := range planned {
			row := savedRow{PhotoID: u.copies[0].PhotoID, LocalPhotoID: u.localID}
			sentOrg, f := c.sendUpload(ctx, client, u, &row)
			if row.Copies > 0 {
				report = append(report, row)
			}
			if f == nil {
				continue
			}
			if refusesOnePhoto(f.Code, sentOrg, rf.org) {
				refused, skipped = f, append(skipped, skippedRow{row.PhotoID, row.LocalPhotoID, f.Code})
				continue
			}
			switch {
			case f.Code == "invalid_record_request":
				f.Hint = "Check --org: it must be the organization your API key belongs to."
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
	ended := stopped
	if ended == nil {
		ended = refused
	}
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
