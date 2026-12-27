package cli

// Ways saving records with Lens Proof, and using the saved ones, can hurt a user:
//   - A plain record, a label, a photo key or a copy's name leaves the computer.
//   - A record sealed with the organization id "local" goes up as it is, and the API refuses it.
//   - A later copy goes up before the photo's first record, and is refused.
//   - Saving again makes a second record, or a half-done run cannot be finished.
//   - One photo the API refuses stops every photo after it, or a wrong --org is tried on all.
//   - A save that left records out looks like a save of everything.
//   - Of several photos the API refuses, only the last is named, so the others look saved.
//   - It sends something before every check it can make on this computer has passed.
//   - It deletes saved records without a yes, or before it has said what they are.
//   - An export fetched half is written as if it were whole, or replaces a file.
//   - A list stops after its first page, or never stops.
//   - A trace misses a copy made on another computer, counts one twice, or loses the label
//     that is here because the saved record has another photo id.
//   - A trace says a copy was not opened when it was compared.
//   - A delete whose answer is lost does not say which copies it may have deleted.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lensproof/lps-cli/internal/records"
)

// cabinet stands in for the four saved record routes, by the rules the API publishes: only the
// key's organization, a photo's first record before its other copies, a new photo only under
// the organization's current key, and nothing saved is ever replaced.
type cabinet struct {
	t          *testing.T
	org, keyID string
	page       int      // records in a list page, 100 when 0
	photos     []*shelf // oldest first
}

type shelf struct {
	photo  records.Record // the photo's part, with its index
	copies []records.Record
}

func (c *cabinet) find(photoID string) (int, *shelf) {
	i := slices.IndexFunc(c.photos, func(s *shelf) bool { return s.photo.PhotoID == photoID })
	if i < 0 {
		return i, nil
	}
	return i, c.photos[i]
}

func (c *cabinet) save(r records.Record) (saved bool, refused reply) {
	if r.Version != 1 || r.OrgID != c.org || !records.IsID(r.PhotoID) || (r.Copy == "") != (r.CopyID == "") {
		return false, reply{status: 400, code: "invalid_record_request"}
	}
	_, s := c.find(r.PhotoID)
	if s == nil {
		switch {
		case r.Index == "":
			return false, reply{status: 404, code: "photo_not_found"}
		case r.KeyID != c.keyID:
			return false, reply{status: 409, code: "sealing_key_changed"}
		case r.Photo == "" || r.Suite == "":
			return false, reply{status: 400, code: "invalid_record_request"}
		}
		s = &shelf{photo: r}
		s.photo.CopyID, s.photo.Copy = "", ""
		c.photos, saved = append(c.photos, s), true
	}
	if r.Copy != "" && !slices.ContainsFunc(s.copies, func(k records.Record) bool { return k.CopyID == r.CopyID }) {
		s.copies, saved = append(s.copies, records.Record{CopyID: r.CopyID, Copy: r.Copy}), true
	}
	return saved, reply{}
}

func (c *cabinet) answer(r got) reply {
	refuse := func(status int, code string) reply { return reply{status: status, code: code} }
	if r.header.Get("Content-Type") != "application/json" {
		return refuse(415, "unsupported_media_type")
	}
	if r.header.Get("Idempotency-Key") != "" {
		c.t.Errorf("%s takes no Idempotency-Key", r.path)
	}
	decode := func(v any) bool {
		d := json.NewDecoder(bytes.NewReader(r.body))
		d.DisallowUnknownFields()
		return d.Decode(v) == nil
	}
	var id struct {
		PhotoID string `json:"photoId"`
	}
	switch r.path {
	case "/v1/records":
		var record records.Record
		if !decode(&record) {
			return refuse(400, "invalid_record_request")
		}
		saved, refused := c.save(record)
		if refused.status != 0 {
			return refused
		}
		return answered(map[string]any{"photoId": record.PhotoID, "copyId": record.CopyID, "saved": saved})
	case "/v1/records/list":
		var page struct {
			Cursor string `json:"cursor"`
			Limit  int    `json:"limit"`
		}
		if !decode(&page) {
			return refuse(400, "invalid_record_request")
		}
		size := c.page
		if size == 0 {
			size = 100
		}
		from, _ := strconv.Atoi(page.Cursor)
		listed := []records.Record{}
		for _, s := range c.photos[min(from, len(c.photos)):min(from+size, len(c.photos))] {
			p := s.photo
			listed = append(listed, records.Record{OrgID: p.OrgID, PhotoID: p.PhotoID, KeyID: p.KeyID, Suite: p.Suite, Index: p.Index})
		}
		var cursor any
		if from+len(listed) > 0 {
			cursor = strconv.Itoa(from + len(listed))
		}
		return answered(map[string]any{"records": listed, "cursor": cursor, "more": len(listed) == size})
	case "/v1/records/read":
		if !decode(&id) {
			return refuse(400, "invalid_record_request")
		}
		_, s := c.find(id.PhotoID)
		if s == nil {
			return refuse(404, "photo_not_found")
		}
		p := s.photo
		return answered(map[string]any{"version": 1, "orgId": p.OrgID, "photoId": p.PhotoID, "keyId": p.KeyID, "suite": p.Suite, "photo": p.Photo, "copies": s.copies})
	case "/v1/records/delete":
		if !decode(&id) {
			return refuse(400, "invalid_record_request")
		}
		i, s := c.find(id.PhotoID)
		if s != nil {
			c.photos = slices.Delete(c.photos, i, i+1)
		}
		return answered(map[string]any{"photoId": id.PhotoID, "deleted": s != nil})
	}
	return refuse(404, "not_found")
}

type savedHarness struct {
	*traceHarness
	cab *cabinet
	// instead answers a request in place of the stand-ins, when it says so.
	instead func(got) (reply, bool)
}

func newSavedHarness(t *testing.T) *savedHarness {
	h := &savedHarness{traceHarness: newTraceHarness(t)}
	h.cab = &cabinet{t: t, org: "org_01TEST", keyID: h.key.ID()}
	h.api.answer = func(r got) reply {
		if h.instead != nil {
			if rp, ok := h.instead(r); ok {
				return rp
			}
		}
		if strings.HasPrefix(r.path, "/v1/records") {
			return h.cab.answer(r)
		}
		if r.path == "/v1/usage" {
			return answered(map[string]any{"orgId": h.cab.org, "status": "approved"})
		}
		return h.tr.answer(r)
	}
	return h
}

// put saves one copy of a photo with Lens Proof, as another computer would have.
func (h *savedHarness) put(s shot) (string, records.Record) {
	h.t.Helper()
	trace := h.trace(s, h.cab.org)
	r, err := h.key.Seal(h.cab.org, trace, true)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, refused := h.cab.save(r); refused.status != 0 {
		h.t.Fatal(refused.code)
	}
	return trace.Name, r
}

// saveCopy saves a copy that is already recorded here, as lps records save would have.
func (h *savedHarness) saveCopy(trace records.Trace) records.Record {
	h.t.Helper()
	r, err := h.key.Seal(h.cab.org, trace, true)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, refused := h.cab.save(r); refused.status != 0 {
		h.t.Fatal(refused.code)
	}
	return r
}

func (h *savedHarness) do(exit int, code string, args ...string) map[string]any {
	h.t.Helper()
	got := h.run(append(args, "--json")...)
	m := h.json()
	if got != exit || errCode(m) != code {
		h.t.Fatalf("%v: exit %d %q, want %d %q\n%s", args, got, errCode(m), exit, code, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		h.t.Errorf("%v: stderr under --json: %s", args, h.stderr.String())
	}
	h.noSecrets("")
	return m
}

func (h *savedHarness) storeFiles() map[string]string {
	h.t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(h.store.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return files
}

// sealedLabels is every label in the store in its sealed form, which stays here too.
func (h *savedHarness) sealedLabels() []string {
	var found []string
	for path, data := range h.storeFiles() {
		var l records.Label
		if strings.HasSuffix(path, ".label") && json.Unmarshal([]byte(data), &l) == nil && l.Suite != "" {
			found = append(found, l.Label)
		}
	}
	return found
}

// opened is the copy names that the saved records of one photo hold.
func (h *savedHarness) opened(photoID string) []string {
	h.t.Helper()
	_, s := h.cab.find(photoID)
	if s == nil {
		h.t.Fatalf("photo %s is not saved", photoID)
	}
	var names []string
	for _, k := range s.copies {
		k.Version, k.OrgID, k.PhotoID = 1, s.photo.OrgID, photoID
		trace, err := h.key.OpenTrace(s.photo, k)
		if err != nil {
			h.t.Fatalf("a saved copy does not open: %v", err)
		}
		names = append(names, trace.Name)
	}
	slices.Sort(names)
	return names
}

func sorted(names ...string) []string { slices.Sort(names); return names }

func rows(t *testing.T, m map[string]any, field string) map[string]map[string]any {
	t.Helper()
	list, ok := m[field].([]any)
	if !ok {
		t.Fatalf("no %s in %v", field, m)
	}
	byID := map[string]map[string]any{}
	for _, row := range list {
		r := row.(map[string]any)
		byID[r["photoId"].(string)] = r
	}
	return byID
}

func TestSaveSealsLocalRecordsForTheOrganizationAndIsSafeToRepeat(t *testing.T) {
	h := newSavedHarness(t)
	a, b := newShot(1, toward(0.9)), newShot(2, toward(0.5))
	dana, _ := h.sealed(a, "local", label)
	sam, _ := h.sealed(a, "local", "Sam Roe")
	kim, kimRecord := h.sealed(b, "org_01TEST", "Kim Poe")
	_, plain := h.plain(newShot(3, toward(0.1)), "org_01TEST", "Pat Doe")
	labels, before := h.sealedLabels(), h.storeFiles()
	savedA, hereA := records.PhotoID(a.key, "org_01TEST"), records.PhotoID(a.key, "local")

	m := h.do(exitOK, "", "records", "save", "--org", "org_01TEST", "--key-file", h.vars["LPS_RECORDS_KEY"])
	photos := rows(t, m, "photos")
	if len(photos) != 2 || photos[savedA]["localPhotoId"] != hereA || photos[savedA]["copies"] != 2.0 || photos[savedA]["newlySaved"] != 2.0 ||
		photos[kimRecord.PhotoID]["localPhotoId"] != kimRecord.PhotoID || photos[kimRecord.PhotoID]["copies"] != 1.0 || m["plainLeftOut"] != 1.0 {
		t.Fatalf("%v", m)
	}
	if got := h.opened(savedA); !slices.Equal(got, sorted(dana, sam)) || !slices.Equal(h.opened(kimRecord.PhotoID), []string{kim}) || len(h.cab.photos) != 2 {
		t.Fatalf("saved other than the records here: %d photos", len(h.cab.photos))
	}
	// Only a photo's first record carries the photo.
	first := map[string]bool{}
	for _, r := range h.api.requests() {
		var sent records.Record
		if r.path != "/v1/records" || json.Unmarshal(r.body, &sent) != nil {
			t.Fatalf("sent %s", r.path)
		}
		if whole := sent.Photo != "" && sent.Index != ""; whole == first[sent.PhotoID] {
			t.Errorf("photo %s: the photo's part is not on its first record alone", sent.PhotoID)
		}
		first[sent.PhotoID] = true
	}
	words := append([]string{label, "Sam Roe", "Kim Poe", "Pat Doe", plain.PhotoID, plain.Key, plain.Name, hereA}, append(labels, h.names...)...)
	if len(labels) != 3 {
		t.Fatal("the test lost the sealed labels it looks for")
	}
	h.nothingOf(append(words, h.keys...)...)

	sent := len(h.api.requests())
	again := rows(t, h.do(exitOK, "", "records", "save", "--org", "org_01TEST"), "photos")
	if again[savedA]["newlySaved"] != 0.0 || again[savedA]["copies"] != 2.0 || len(h.cab.photos) != 2 || len(h.opened(savedA)) != 2 || len(h.api.requests()) != 2*sent {
		t.Fatalf("%v", again)
	}
	if after := h.storeFiles(); len(after) != len(before) {
		t.Fatal("save changed the records here")
	} else {
		for path, data := range after {
			if before[path] != data {
				t.Error("save changed", path)
			}
		}
	}

	// People see the id each photo is saved under.
	if code := h.run("records", "save", "--org", "org_01TEST"); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	for _, want := range []string{savedA, hereA, kimRecord.PhotoID} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("stdout lacks %s: %s", want, h.stdout.String())
		}
	}
	if !strings.Contains(h.stderr.String(), "1 plain record") {
		t.Errorf("it does not say what stayed here: %s", h.stderr.String())
	}
	h.noSecrets("")
}

func TestSaveSendsNothingUntilItsChecksPass(t *testing.T) {
	h := newSavedHarness(t)
	quiet := func() {
		t.Helper()
		if n := len(h.api.requests()); n != 0 {
			t.Fatalf("sent %d requests", n)
		}
	}
	// Nothing here needs no API key, and a plain record is never sent.
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	h.do(exitOK, "", "records", "save")
	h.plain(newShot(1, toward(0.9)), "org_01TEST", label)
	if m := h.do(exitOK, "", "records", "save", "--org", "org_01TEST"); m["plainLeftOut"] != 1.0 || len(m["photos"].([]any)) != 0 {
		t.Fatalf("%v", m)
	}
	h.vars["LENS_PROOF_SIGN_API_KEY"] = stubAuth
	quiet()

	h.sealed(newShot(2, toward(0.9)), "org_01TEST", "")
	h.sealed(newShot(3, toward(0.9)), "local", label)
	h.do(exitUsage, "usage", "records", "save", "--org", "local")
	h.do(exitUsage, "usage", "records", "save", "--org", "org|1")
	h.do(exitUsage, "usage", "records", "save", "extra", "--org", "org_01TEST")
	h.do(exitUsage, "usage", "records", "save", "--org", "org_01TEST", "--remote")
	h.do(exitRefused, "key_file_unreadable", "records", "save", "--org", "org_01TEST", "--key-file", filepath.Join(h.dir, "nope.pem"))
	h.do(exitRefused, "key_file_shared", "records", "save", "--org", "org_01TEST", "--key-file", h.suspect)
	keyFile := h.vars["LPS_RECORDS_KEY"]
	delete(h.vars, "LPS_RECORDS_KEY")
	h.do(exitUsage, "no_records_key", "records", "save", "--org", "org_01TEST")
	// Even without --org, a missing records key is caught locally before asking /v1/usage.
	h.do(exitUsage, "no_records_key", "records", "save")
	h.vars["LPS_RECORDS_KEY"] = keyFile
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	h.do(exitAuth, "missing_api_key", "records", "save", "--org", "org_01TEST")
	h.do(exitAuth, "missing_api_key", "records", "save")
	h.vars["LENS_PROOF_SIGN_API_KEY"] = stubAuth
	h.vars["LPS_RECORDS_DIR"] = "relative"
	h.do(exitRefused, "records_folder_unusable", "records", "save", "--org", "org_01TEST")
	quiet()
}

func TestSaveInfersOrgIDFromUsageForLocalRecords(t *testing.T) {
	t.Run("local records infer orgId from GET /v1/usage when --org is omitted", func(t *testing.T) {
		h := newSavedHarness(t)
		shotA := newShot(1, toward(0.9))
		name, _ := h.sealed(shotA, "local", label)
		savedA := records.PhotoID(shotA.key, "org_01TEST")

		m := h.do(exitOK, "", "records", "save")
		photos := rows(t, m, "photos")
		if photos[savedA] == nil || photos[savedA]["copies"] != 1.0 {
			t.Fatalf("photos = %v", m)
		}
		if !slices.Equal(h.opened(savedA), []string{name}) {
			t.Fatalf("saved copies = %v, want [%s]", h.opened(savedA), name)
		}
		reqs := h.api.requests()
		if len(reqs) != 2 || reqs[0].path != "/v1/usage" || reqs[1].path != "/v1/records" {
			t.Fatalf("requests = %v", reqs)
		}
	})

	t.Run("explicit --org overrides and makes no /v1/usage call", func(t *testing.T) {
		h := newSavedHarness(t)
		h.sealed(newShot(2, toward(0.9)), "local", label)
		h.do(exitOK, "", "records", "save", "--org", "org_01TEST")
		if n := len(h.sentTo("/v1/usage")); n != 0 {
			t.Fatalf("sent %d /v1/usage requests when --org was passed", n)
		}
	})

	t.Run("older server without orgId falls back to asking for --org", func(t *testing.T) {
		h := newSavedHarness(t)
		h.sealed(newShot(3, toward(0.9)), "local", label)
		h.instead = func(r got) (reply, bool) {
			if r.path == "/v1/usage" {
				return answered(map[string]any{"status": "approved"}), true
			}
			return reply{}, false
		}
		refused := h.do(exitUsage, "usage", "records", "save")
		if message := refused["error"].(map[string]any)["message"].(string); !strings.Contains(message, "--org") {
			t.Errorf("it does not say how: %s", message)
		}
		if len(h.sentTo("/v1/records")) != 0 {
			t.Fatal("sent records despite missing orgId")
		}
	})

	t.Run("usage errors stop before sending any record", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			rp   reply
			exit int
			code string
		}{
			{"unauthorized", reply{status: 401, code: "unauthorized"}, exitAuth, "unauthorized"},
			{"captive portal html", reply{body: []byte("<html>login</html>")}, exitTryLater, "unexpected_response"},
			{"malformed orgId local", answered(map[string]any{"orgId": "local", "status": "approved"}), exitTryLater, "unexpected_response"},
			{"malformed orgId pipe", answered(map[string]any{"orgId": "org|1", "status": "approved"}), exitTryLater, "unexpected_response"},
			{"malformed orgId whitespace", answered(map[string]any{"orgId": "org_01 bad", "status": "approved"}), exitTryLater, "unexpected_response"},
			{"malformed orgId control", answered(map[string]any{"orgId": "org_01\x1b[2J", "status": "approved"}), exitTryLater, "unexpected_response"},
			{"malformed orgId oversized", answered(map[string]any{"orgId": strings.Repeat("a", 256), "status": "approved"}), exitTryLater, "unexpected_response"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newSavedHarness(t)
				h.sealed(newShot(4, toward(0.9)), "local", label)
				h.instead = func(r got) (reply, bool) {
					return tc.rp, r.path == "/v1/usage"
				}
				h.do(tc.exit, tc.code, "records", "save")
				if len(h.sentTo("/v1/records")) != 0 {
					t.Fatal("sent records after /v1/usage failed")
				}
			})
		}
	})

	t.Run("transient usage failure does not show a billed-signature hint", func(t *testing.T) {
		h := newSavedHarness(t)
		h.sealed(newShot(4, toward(0.9)), "local", label)
		h.instead = func(r got) (reply, bool) {
			return reply{status: 503, code: "service_unavailable"}, r.path == "/v1/usage"
		}
		m := h.do(exitTryLater, "service_unavailable", "records", "save")
		if hint, _ := m["error"].(map[string]any)["hint"].(string); strings.Contains(hint, "Idempotency-Key") || strings.Contains(hint, "billed") {
			t.Fatalf("unexpected billed hint on /v1/usage failure: %q", hint)
		}
	})

	t.Run("unopenable local records fail locally without asking /v1/usage", func(t *testing.T) {
		h := newSavedHarness(t)
		stranger, _ := records.NewKey()
		h.keepSealed(stranger, h.trace(newShot(7, toward(0.9)), "local"), "local", "")
		delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
		h.do(exitRefused, "record_other_key", "records", "save")
		if n := len(h.api.requests()); n != 0 {
			t.Fatalf("sent %d requests when no local record opened", n)
		}
	})

	t.Run("if the inferred orgId is refused, save stops after the first photo", func(t *testing.T) {
		h := newSavedHarness(t)
		h.sealed(newShot(5, toward(0.9)), "local", label)
		h.sealed(newShot(6, toward(0.5)), "local", label)
		h.instead = func(r got) (reply, bool) {
			if r.path == "/v1/usage" {
				return answered(map[string]any{"orgId": "org_WRONG", "status": "approved"}), true
			}
			return reply{}, false
		}
		m := h.do(exitRefused, "invalid_record_request", "records", "save")
		if n := len(h.sentTo("/v1/records")); n != 1 {
			t.Fatalf("sent %d record requests, want 1 (stop on inferred org mismatch)", n)
		}
		if hint, _ := m["error"].(map[string]any)["hint"].(string); strings.HasPrefix(hint, "Check --org:") {
			t.Fatalf("misleading hint when --org was not passed: %q", hint)
		}
	})
}

// Records already sealed for an organization go up as they are, so they need no key file.
func TestSaveNeedsNoKeyForRecordsSealedForTheOrganization(t *testing.T) {
	h := newSavedHarness(t)
	name, record := h.sealed(newShot(1, toward(0.9)), "org_01TEST", label)
	delete(h.vars, "LPS_RECORDS_KEY")
	h.do(exitOK, "", "records", "save")
	if len(h.cab.photos) != 1 || !slices.Equal(h.opened(record.PhotoID), []string{name}) {
		t.Fatal("not saved")
	}
}

// lps records seal can leave one copy here twice. It goes up once, as the one already sealed.
func TestSaveSendsACopyKeptTwiceOnce(t *testing.T) {
	h := newSavedHarness(t)
	trace := h.trace(newShot(1, toward(0.9)), "org_01TEST")
	forOrg := h.keepSealed(h.key, trace, "org_01TEST", "")
	h.keepSealed(h.key, trace, "local", "")
	m := h.do(exitOK, "", "records", "save", "--org", "org_01TEST")
	if photos := rows(t, m, "photos"); len(photos) != 1 || photos[forOrg.PhotoID]["localPhotoId"] != forOrg.PhotoID || photos[forOrg.PhotoID]["copies"] != 1.0 {
		t.Fatalf("%v", m)
	}
	if n := len(h.api.requests()); n != 1 || !strings.Contains(string(h.api.requests()[0].body), forOrg.Copy) {
		t.Fatalf("%d requests", n)
	}
}

func TestSaveKeepsGoingPastAPhotoTheAPIRefuses(t *testing.T) {
	h := newSavedHarness(t)
	old, _ := records.NewKey()
	stale := newShot(1, toward(0.9))
	var staleID string
	for range 2 {
		staleID = h.keepSealed(old, h.trace(stale, "org_01TEST"), "org_01TEST", "").PhotoID
	}
	var good []string
	for n := range 4 {
		_, r := h.sealed(newShot(byte(2+n), toward(0.5)), "org_01TEST", "")
		good = append(good, r.PhotoID)
	}
	m := h.do(exitRefused, "sealing_key_changed", "records", "save")
	saved := rows(t, m, "photos")
	for _, id := range good {
		if saved[id] == nil || len(h.opened(id)) != 1 {
			t.Errorf("photo %s was not saved", id)
		}
	}
	// The refused photo's other copy is not tried: it could only be refused.
	if len(saved) != 4 || saved[staleID] != nil || len(h.api.requests()) != 5 {
		t.Fatalf("%d saved in %d requests", len(saved), len(h.api.requests()))
	}
	if code := h.run("records", "save"); code != exitRefused || !strings.Contains(h.stdout.String(), good[3]) || !strings.Contains(h.stderr.String(), "sealing_key_changed") {
		t.Fatalf("exit %d\n%s\n%s", code, h.stdout.String(), h.stderr.String())
	}
	// The key may never have been registered, so the hint must not say it once was.
	if !strings.Contains(h.stderr.String(), "not your organization's current key") {
		t.Errorf("hint: %s", h.stderr.String())
	}
}

func TestSaveNamesEveryPhotoItSkips(t *testing.T) {
	h := newSavedHarness(t)
	old, _ := records.NewKey()
	stale := h.keepSealed(old, h.trace(newShot(1, toward(0.9)), "org_01TEST"), "org_01TEST", "").PhotoID
	big, good := newShot(2, toward(0.9)), newShot(3, toward(0.9))
	_, bigHere := h.sealed(big, "local", "")
	h.sealed(good, "local", "")
	bigID, goodID := records.PhotoID(big.key, "org_01TEST"), records.PhotoID(good.key, "org_01TEST")
	stopAt := ""
	h.instead = func(r got) (reply, bool) {
		var sent records.Record
		json.Unmarshal(r.body, &sent)
		switch sent.PhotoID {
		case bigID:
			return reply{status: 413, code: "file_too_large"}, true
		case stopAt:
			return reply{status: 403, code: "storage_not_enabled"}, true
		}
		return reply{}, false
	}
	save := []string{"records", "save", "--org", "org_01TEST"}

	m := h.do(exitRefused, "file_too_large", save...)
	skipped := rows(t, m, "skipped")
	if len(skipped) != 2 || skipped[stale]["code"] != "sealing_key_changed" || skipped[stale]["localPhotoId"] != stale ||
		skipped[bigID]["code"] != "file_too_large" || skipped[bigID]["localPhotoId"] != bigHere.PhotoID {
		t.Fatalf("skipped = %v", m["skipped"])
	}
	if photos := rows(t, m, "photos"); len(photos) != 1 || photos[goodID] == nil {
		t.Fatalf("photos = %v", m["photos"])
	}
	if code := h.run(save...); code != exitRefused {
		t.Fatal(code)
	}
	for _, want := range []string{stale, "sealing_key_changed", bigID, bigHere.PhotoID, "file_too_large"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("stderr lacks %s: %s", want, h.stderr.String())
		}
	}

	// What was skipped is named too when a later photo stops the run. The stale one goes first,
	// because it is sealed for the organization already.
	stopAt = goodID
	if skipped := rows(t, h.do(exitRefused, "storage_not_enabled", save...), "skipped"); skipped[stale] == nil || skipped[goodID] != nil {
		t.Fatalf("skipped = %v", skipped)
	}
}

func TestSaveStopsAtARefusalThatWouldRepeat(t *testing.T) {
	for what, c := range map[string]struct {
		org   string
		reply *reply
		exit  int
		code  string
		hint  string
	}{
		"a wrong --org":     {org: "org_WRONG", exit: exitRefused, code: "invalid_record_request", hint: "--org"},
		"storage is off":    {org: "org_01TEST", reply: &reply{status: 403, code: "storage_not_enabled"}, exit: exitRefused, code: "storage_not_enabled", hint: "admin"},
		"the store is full": {org: "org_01TEST", reply: &reply{status: 409, code: "record_limit_reached"}, exit: exitRefused, code: "record_limit_reached", hint: "delete"},
		"a bad API key":     {org: "org_01TEST", reply: &reply{status: 401, code: "unauthorized"}, exit: exitAuth, code: "unauthorized"},
		"no such route":     {org: "org_01TEST", reply: &reply{status: 404, code: "not_found"}, exit: exitRefused, code: "not_found"},
	} {
		h := newSavedHarness(t)
		h.sealed(newShot(1, toward(0.9)), "local", "")
		h.sealed(newShot(2, toward(0.5)), "local", "")
		if c.reply != nil {
			h.instead = func(got) (reply, bool) { return *c.reply, true }
		}
		m := h.do(c.exit, c.code, "records", "save", "--org", c.org)
		if n := len(h.api.requests()); n != 1 {
			t.Errorf("%s: %d requests", what, n)
		}
		if hint, _ := m["error"].(map[string]any)["hint"].(string); !strings.Contains(hint, c.hint) {
			t.Errorf("%s: hint %q", what, hint)
		}
	}
}

func TestSaveSaysWhichRecordsDoNotOpen(t *testing.T) {
	h := newSavedHarness(t)
	stranger, _ := records.NewKey()
	h.keepSealed(stranger, h.trace(newShot(1, toward(0.9)), "local"), "local", "")
	h.do(exitRefused, "record_other_key", "records", "save", "--org", "org_01TEST")
	if n := len(h.api.requests()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}

	b := newShot(2, toward(0.9))
	name, _ := h.sealed(b, "local", "")
	saved := records.PhotoID(b.key, "org_01TEST")
	m := h.do(exitRefused, "record_other_key", "records", "save", "--org", "org_01TEST")
	if message := m["error"].(map[string]any)["message"].(string); !strings.Contains(message, "1 record was not saved") {
		t.Errorf("%s", message)
	}
	if photos := rows(t, m, "photos"); len(photos) != 1 || photos[saved] == nil || !slices.Equal(h.opened(saved), []string{name}) {
		t.Fatalf("%v", m)
	}
}

func TestSaveFinishesWhenRunAgain(t *testing.T) {
	h := newSavedHarness(t)
	var names []string
	a := newShot(1, toward(0.9))
	for range 3 {
		name, _ := h.sealed(a, "local", "")
		names = append(names, name)
	}
	saved := records.PhotoID(a.key, "org_01TEST")

	// A limit, a busy server and a lost answer are waited out, as published.
	n := 0
	h.instead = func(r got) (reply, bool) {
		n++
		switch n {
		case 1:
			return reply{status: 429, code: "rate_limited_per_minute", headers: map[string]string{"Retry-After": "7"}}, true
		case 3:
			return reply{status: 503, code: "server_busy", headers: map[string]string{"Retry-After": "1"}}, true
		case 4:
			h.cab.answer(r) // saved, and the answer lost
			return reply{hangUp: true}, true
		case 6, 7, 8, 9, 10:
			return reply{status: 500, code: "internal_error"}, true
		}
		return reply{}, false
	}
	m := h.do(exitTryLater, "internal_error", "records", "save", "--org", "org_01TEST")
	if got := rows(t, m, "photos")[saved]; got == nil || got["copies"] != 2.0 {
		t.Fatalf("it does not say what was saved before it stopped: %v", m)
	}
	if hint := m["error"].(map[string]any)["hint"].(string); !strings.Contains(hint, "again") || !strings.Contains(hint, "--timeout") {
		t.Errorf("hint: %s", hint)
	}
	if len(h.opened(saved)) != 2 {
		t.Fatal("the stand-in lost a copy")
	}
	h.instead = nil
	again := rows(t, h.do(exitOK, "", "records", "save", "--org", "org_01TEST"), "photos")
	if again[saved]["copies"] != 3.0 || again[saved]["newlySaved"] != 1.0 || !slices.Equal(h.opened(saved), sorted(names...)) || len(h.cab.photos) != 1 {
		t.Fatalf("%v", again)
	}
}

func TestSaveTakesNoAnswerItCannotUse(t *testing.T) {
	for _, body := range []string{`<html>`, `{}`, `{"photoId":"` + strings.Repeat("0", 32) + `","saved":true}`} {
		h := newSavedHarness(t)
		h.sealed(newShot(1, toward(0.9)), "local", "")
		h.instead = func(got) (reply, bool) { return reply{body: []byte(body)}, true }
		m := h.do(exitTryLater, "unexpected_response", "records", "save", "--org", "org_01TEST")
		if len(m["photos"].([]any)) != 0 {
			t.Errorf("%s: counted as saved: %v", body, m)
		}
	}
}

func TestListRemoteShowsEverySavedPhoto(t *testing.T) {
	h := newSavedHarness(t)
	if m := h.do(exitOK, "", "records", "list", "--remote"); len(m["records"].([]any)) != 0 {
		t.Fatalf("%v", m)
	}
	if code := h.run("records", "list", "--remote"); code != exitOK || !strings.Contains(h.stderr.String(), "No records saved") {
		t.Fatal(code, h.stderr.String())
	}
	var ids []string
	for n := range 5 {
		_, r := h.put(newShot(byte(n), toward(0.9)))
		ids = append(ids, r.PhotoID)
	}
	h.cab.page = 2
	delete(h.vars, "LPS_RECORDS_KEY") // a list shows ids, which nothing has to open
	before := len(h.api.requests())
	saved := rows(t, h.do(exitOK, "", "records", "list", "--remote"), "records")
	for _, id := range ids {
		if saved[id]["orgId"] != "org_01TEST" || saved[id]["keyId"] != h.key.ID() {
			t.Errorf("%s: %v", id, saved[id])
		}
	}
	pages := h.api.requests()[before:]
	if len(saved) != 5 || len(pages) != 3 {
		t.Fatalf("%d photos in %d requests", len(saved), len(pages))
	}
	for i, cursor := range []string{"", "2", "4"} {
		var sent struct{ Cursor string }
		if json.Unmarshal(pages[i].body, &sent); sent.Cursor != cursor {
			t.Errorf("page %d asked from %q", i, sent.Cursor)
		}
	}
	if code := h.run("records", "list", "--remote"); code != exitOK || !strings.Contains(h.stdout.String(), ids[4]) {
		t.Fatal(code, h.stdout.String())
	}
}

func TestListRemoteStopsAtAPageItCannotUse(t *testing.T) {
	entry := `{"orgId":"o","photoId":"` + strings.Repeat("a", 32) + `","keyId":"k","suite":"s","index":"AA=="}`
	for what, body := range map[string]string{
		"not JSON":             "<html>",
		"no records":           `{}`,
		"no more":              `{"records":[],"cursor":null}`,
		"an id that is a path": `{"records":[{"orgId":"o","photoId":"../x","keyId":"k","suite":"s","index":"AA=="}],"cursor":"1","more":false}`,
		"more, with no cursor": `{"records":[` + entry + `],"cursor":null,"more":true}`,
		"more, at one cursor":  `{"records":[` + entry + `],"cursor":"c1","more":true}`,
	} {
		h := newSavedHarness(t)
		h.instead = func(got) (reply, bool) { return reply{body: []byte(body)}, true }
		m := h.do(exitTryLater, "unexpected_response", "records", "list", "--remote")
		if m["records"] != nil || len(h.api.requests()) > 2 {
			t.Errorf("%s: %d requests, %v", what, len(h.api.requests()), m)
		}
	}
}

func TestExportRemoteWritesEverySavedRecordStillSealed(t *testing.T) {
	h := newSavedHarness(t)
	h.cab.page = 1
	a, b := newShot(1, toward(0.9)), newShot(2, toward(0.5))
	one, _ := h.put(a)
	two, recordA := h.put(a)
	three, recordB := h.put(b)
	h.sealed(newShot(3, toward(0.9)), "local", label)
	out := filepath.Join(h.dir, "saved.json")

	m := h.do(exitOK, "", "records", "export", "--remote", "-o", out)
	if m["records"] != 5.0 || m["photos"] != 2.0 || m["output"] != out {
		t.Fatalf("%v", m)
	}
	info, err := os.Stat(out)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("the export is missing, or readable by others", err)
	}
	data, _ := os.ReadFile(out)
	var export records.Export
	if json.Unmarshal(data, &export) != nil || export.Version != 1 || len(export.Records) != 5 || len(export.Labels) != 0 {
		t.Fatalf("%s", data)
	}
	// The photo's part comes before its copies, and each copy opens with it.
	photo := map[string]records.Record{}
	var names []string
	for _, r := range export.Records {
		if r.Photo != "" {
			photo[r.PhotoID] = r
			continue
		}
		trace, err := h.key.OpenTrace(photo[r.PhotoID], r)
		if err != nil {
			t.Fatalf("a copy does not open: %v", err)
		}
		names = append(names, trace.Name)
	}
	if !slices.Equal(sorted(names...), sorted(one, two, three)) || len(photo) != 2 || photo[recordA.PhotoID].Index == "" || photo[recordB.PhotoID].Index == "" {
		t.Fatalf("%d copies of %d photos", len(names), len(photo))
	}
	for _, secret := range append(append([]string{label}, h.names...), h.keys...) {
		if strings.Contains(string(data), secret) {
			t.Error("something unsealed is in the export")
		}
	}
	h.nothingOf("Dana")
}

func TestExportRemoteSendsNothingForAFileItCannotKeep(t *testing.T) {
	h := newSavedHarness(t)
	h.put(newShot(1, toward(0.9)))
	existing := h.file("there.json", []byte("mine"))
	locked := filepath.Join(h.dir, "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	h.do(exitRefused, "output_exists", "records", "export", "--remote", "-o", existing)
	h.do(exitRefused, "output_unwritable", "records", "export", "--remote", "-o", filepath.Join(h.dir, "nope", "x.json"))
	if os.Getuid() != 0 {
		h.do(exitRefused, "output_unwritable", "records", "export", "--remote", "-o", filepath.Join(locked, "x.json"))
	}
	h.do(exitRefused, "output_unwritable", "records", "export", "--remote", "-o", filepath.Join(h.dir, strings.Repeat("n", 300)))
	h.do(exitUsage, "usage", "records", "export", "--remote")
	if data, _ := os.ReadFile(existing); string(data) != "mine" || len(h.api.requests()) != 0 {
		t.Fatalf("sent %d requests", len(h.api.requests()))
	}
}

func TestExportRemoteWritesNothingWhenARequestFails(t *testing.T) {
	for what, bad := range map[string]reply{
		"a read refused":         {status: 404, code: "photo_not_found"},
		"a read of another":      {body: []byte(`{"version":1,"orgId":"o","photoId":"` + strings.Repeat("0", 32) + `","keyId":"k","suite":"s","photo":"AA==","copies":[]}`)},
		"a read with no photo":   {body: []byte(`{}`)},
		"a copy that is no copy": {},
	} {
		h := newSavedHarness(t)
		_, r := h.put(newShot(1, toward(0.9)))
		if what == "a copy that is no copy" {
			bad = reply{body: []byte(`{"version":1,"orgId":"o","photoId":"` + r.PhotoID + `","keyId":"k","suite":"s","photo":"AA==","copies":[{"copyId":"../x","copy":"AA=="}]}`)}
		}
		h.instead = func(g got) (reply, bool) { return bad, g.path == "/v1/records/read" }
		out := filepath.Join(h.dir, "saved.json")
		if code := h.run("records", "export", "--remote", "-o", out, "--json"); code == exitOK {
			t.Errorf("%s: exit 0", what)
		}
		if left, _ := filepath.Glob(filepath.Join(h.dir, "*.json")); len(left) != 0 {
			t.Errorf("%s: wrote %v", what, left)
		}
	}
}

func TestDeleteRemoteAsksFirstAndNamesWhatItDeletes(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	_, first := h.put(a)
	_, second := h.put(a)
	_, other := h.put(newShot(2, toward(0.5)))
	h.sealed(a, "org_01TEST", label) // the same photo, also recorded here
	here := len(h.storeFiles())
	id := first.PhotoID
	saved := func() bool { _, s := h.cab.find(id); return s != nil }

	h.do(exitUsage, "confirmation_needed", "records", "delete", id, "--remote")
	h.stdin = "y\n" // piped, not typed
	if code := h.run("records", "delete", id, "--remote"); code != exitUsage {
		t.Fatal(code)
	}
	h.stdinTTY = true
	h.do(exitUsage, "confirmation_needed", "records", "delete", id, "--remote") // no prompt under --json
	if n := len(h.api.requests()); n != 0 {
		t.Fatalf("sent %d requests before it could ask", n)
	}
	for _, answer := range []string{"\n", "n\n", "no\n", ""} {
		h.stdin = answer
		code := h.run("records", "delete", id, "--remote")
		said := h.stderr.String()
		if code != exitOK || !saved() || !strings.Contains(said, "Nothing was deleted") || len(h.sentTo("/v1/records/delete")) != 0 {
			t.Fatalf("answer %q: exit %d, %s", answer, code, said)
		}
		for _, want := range []string{id, first.CopyID, second.CopyID, "2 copies", "saved with Lens Proof"} {
			if !strings.Contains(said, want) {
				t.Fatalf("it asks without naming %q: %s", want, said)
			}
		}
		h.noSecrets("")
	}
	h.stdin = "y\n"
	if code := h.run("records", "delete", id, "--remote"); code != exitOK || saved() {
		t.Fatal(code, h.stderr.String())
	}
	if _, s := h.cab.find(other.PhotoID); s == nil || len(h.storeFiles()) != here {
		t.Fatal("more than the saved records of that photo are gone")
	}
	h.stdinTTY = false
	before := len(h.sentTo("/v1/records/delete"))
	h.do(exitRefused, "photo_not_found", "records", "delete", id, "--remote", "--yes")
	h.do(exitUsage, "usage", "records", "delete", "../..", "--remote", "--yes")
	if len(h.sentTo("/v1/records/delete")) != before {
		t.Fatal("it deleted what it could not name")
	}
	h.nothingOf("Dana")
}

func TestDeleteRemoteWithYesNamesItBeforeTheRequest(t *testing.T) {
	h := newSavedHarness(t)
	_, r := h.put(newShot(1, toward(0.9)))
	var said string
	h.instead = func(g got) (reply, bool) {
		if g.path == "/v1/records/delete" {
			said = h.stderr.String()
		}
		return reply{}, false
	}
	if code := h.run("records", "delete", r.PhotoID, "--remote", "--yes"); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	if !strings.Contains(said, r.PhotoID) || !strings.Contains(said, r.CopyID) {
		t.Fatalf("said before the request: %q", said)
	}
	_, r = h.put(newShot(2, toward(0.9)))
	m := h.do(exitOK, "", "records", "delete", r.PhotoID, "--remote", "--yes")
	if copies, _ := m["copyIds"].([]any); m["deleted"] != true || m["photoId"] != r.PhotoID || len(copies) != 1 || copies[0] != r.CopyID {
		t.Fatalf("%v", m)
	}
}

func TestDeleteRemoteDeletesNothingItCannotName(t *testing.T) {
	for what, bad := range map[string]reply{
		"no answer it can use": {body: []byte(`{}`)},
		"another photo":        {body: []byte(`{"version":1,"orgId":"o","photoId":"` + strings.Repeat("0", 32) + `","keyId":"k","suite":"s","photo":"AA==","copies":[]}`)},
		"the read fails":       {status: 500, code: "internal_error"},
	} {
		h := newSavedHarness(t)
		_, r := h.put(newShot(1, toward(0.9)))
		h.instead = func(g got) (reply, bool) { return bad, g.path == "/v1/records/read" }
		if code := h.run("records", "delete", r.PhotoID, "--remote", "--yes"); code != exitTryLater || len(h.sentTo("/v1/records/delete")) != 0 {
			t.Errorf("%s: exit %d, %d deletes", what, code, len(h.sentTo("/v1/records/delete")))
		}
	}
}

func TestDeleteRemoteClaimsNothingFromAnAnswerItCannotUse(t *testing.T) {
	for _, body := range []string{`{}`, `<html>`, `{"photoId":"` + strings.Repeat("0", 32) + `","deleted":true}`} {
		h := newSavedHarness(t)
		_, r := h.put(newShot(1, toward(0.9)))
		h.instead = func(g got) (reply, bool) { return reply{body: []byte(body)}, g.path == "/v1/records/delete" }
		m := h.do(exitTryLater, "unexpected_response", "records", "delete", r.PhotoID, "--remote", "--yes")
		// Once it may be gone, this is the last chance to say which copies it had.
		if copies, _ := m["copyIds"].([]any); m["deleted"] != nil || m["photoId"] != r.PhotoID || len(copies) != 1 || copies[0] != r.CopyID {
			t.Errorf("%s: %v", body, m)
		}
	}
}

func TestTraceRemoteFindsACopyMadeOnAnotherComputer(t *testing.T) {
	h := newSavedHarness(t)
	a, under := newShot(1, toward(0.9)), newShot(2, toward(0.5))
	name, record := h.put(a)
	other, _ := h.put(a)
	_, far := h.put(under)
	h.tr.shows, h.tr.matched = a.picture, name

	m := h.expect(exitOK, "", h.suspect, "--remote")
	if m["name"] != name || m["photoId"] != record.PhotoID || m["copyId"] != record.CopyID || m["label"] != nil || m["copiesChecked"] != 2.0 {
		t.Fatalf("%v", m)
	}
	if got := h.paths(); !slices.Equal(got, []string{"/v1/records/list", "/v1/fingerprints", "/v1/records/read", "/v1/matches", "/v1/traces"}) {
		t.Fatalf("sent %v", got)
	}
	if body := string(h.sentTo("/v1/records/read")[0].body); strings.Contains(body, far.PhotoID) {
		t.Error("it read a photo that does not look like the picture")
	}
	if sent := copiesOf(t, h.sentTo("/v1/traces")[0]); !slices.Equal(sorted(sent.Names...), sorted(name, other)) {
		t.Errorf("traces got %d names", len(sent.Names))
	}
	h.noSecrets(name)

	// The same without --remote compares only what is here, and asks no record route.
	before := len(h.api.requests())
	h.expect(exitRefused, "record_not_found", h.suspect)
	if len(h.api.requests()) != before {
		t.Fatal("sent without --remote")
	}
}

func TestTraceRemoteCountsACopyOnceAndKeepsWhatIsHere(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	dana := h.trace(a, "local")
	h.keepSealed(h.key, dana, "local", label)
	savedDana := h.saveCopy(dana)
	elsewhere, savedOther := h.put(a)
	_, plainTrace := h.plain(newShot(2, toward(0.6)), "org_01TEST", "Patricia")
	h.saveCopy(plainTrace)
	h.tr.shows = a.picture
	hereDana := records.PhotoID(a.key, "local")

	h.tr.matched = dana.Name
	m := h.expect(exitOK, "", h.suspect, "--remote")
	if m["label"] != label || m["photoId"] != hereDana || m["copyId"] != savedDana.CopyID || m["copiesChecked"] != 2.0 {
		t.Fatalf("%v", m)
	}
	if refs := formOf(t, h.sentTo("/v1/matches")[0])["reference"]; len(refs) != 2 {
		t.Fatalf("two photos went out as %d", len(refs))
	}
	if sent := copiesOf(t, h.sentTo("/v1/traces")[0]); !slices.Equal(sorted(sent.Names...), sorted(dana.Name, elsewhere)) {
		t.Fatalf("the API refuses a name sent twice, and needs each once: %d names", len(sent.Names))
	}
	if got := h.paths(); !slices.Equal(got, []string{"/v1/records/list", "/v1/fingerprints", "/v1/matches", "/v1/records/read", "/v1/traces"}) {
		t.Fatalf("sent %v", got)
	}
	h.noSecrets(dana.Name)

	h.tr.matched = elsewhere
	m = h.expect(exitOK, "", h.suspect, "--remote")
	if m["name"] != elsewhere || m["photoId"] != savedOther.PhotoID || m["label"] != nil || m["copiesChecked"] != 2.0 || m["recordsNotOpened"] != 0.0 {
		t.Fatalf("%v", m)
	}
	h.nothingOf("Dana", "Patricia", hereDana)
}

// The copy id does not depend on the organization, so it finds the label that is here even
// when the record here does not open and the saved one, under another photo id, does.
// A saved record that does not open costs nothing when the same copy is kept here.
func TestTraceRemoteDoesNotCountACopyItComparedAsUnopened(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	trace := h.trace(a, h.cab.org)
	h.keepSealed(h.key, trace, h.cab.org, "")
	saved := h.saveCopy(trace)
	h.cab.photos[0].copies[0].Copy = base64.StdEncoding.EncodeToString(make([]byte, 60))
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	m := h.expect(exitOK, "", h.suspect, "--remote")
	if m["copyId"] != saved.CopyID || m["copiesChecked"] != 1.0 || m["recordsNotOpened"] != 0.0 {
		t.Fatalf("%v", m)
	}
}

func TestTraceRemoteFindsTheLabelByCopyID(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	trace := h.trace(a, "local")
	old, _ := records.NewKey()
	r := h.keepSealed(old, trace, "local", "")
	l, err := h.key.SealLabel(r.PhotoID, r.CopyID, label)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddLabel(l); err != nil {
		t.Fatal(err)
	}
	saved := h.saveCopy(trace)
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	m := h.expect(exitOK, "", h.suspect, "--remote")
	if m["label"] != label || m["photoId"] != saved.PhotoID || m["copiesChecked"] != 1.0 || m["recordsNotOpened"] != 0.0 {
		t.Fatalf("%v", m)
	}
	h.nothingOf("Dana")
}

func TestTraceRemoteSaysWhatItCouldNotCompare(t *testing.T) {
	h := newSavedHarness(t)
	notPicture, old := newShot(1, toward(0.99)), newShot(2, toward(0.98))
	notPicture.picture = []byte("<svg>not a picture</svg>")
	old.model = "sscd-0"
	h.put(notPicture)
	h.put(old)
	stranger, _ := records.NewKey()
	theirs, err := stranger.Seal("org_01TEST", h.trace(newShot(3, toward(0.97)), "org_01TEST"), true)
	if err != nil {
		t.Fatal(err)
	}
	h.cab.keyID = stranger.ID()
	if _, refused := h.cab.save(theirs); refused.status != 0 {
		t.Fatal(refused.code)
	}
	h.cab.keyID = h.key.ID()
	// Five that can be compared, behind the one whose picture cannot be.
	var shots []shot
	for n := range 6 {
		s := newShot(byte(10+n), toward(0.9-0.01*float64(n)))
		h.put(s)
		shots = append(shots, s)
	}
	m := h.expect(12, "", h.suspect, "--remote")
	if m["recordsNotOpened"] != 2.0 || m["recordsSkippedForModel"] != 1.0 {
		t.Fatalf("%v", m)
	}
	references := formOf(t, h.sentTo("/v1/matches")[0])["reference"]
	if len(references) != 5 {
		t.Fatalf("sent %d references", len(references))
	}
	for i := range references {
		if !bytes.Equal(references[i], shots[i].picture) {
			t.Errorf("reference %d is not the photo that scores %d", i, i)
		}
	}
	if n := len(h.sentTo("/v1/records/read")); n != 6 {
		t.Errorf("read %d photos, want the five and the one with no picture", n)
	}
	h.nothingOf("not a picture")
}

func TestTraceRemoteSendsThePictureOnlyWhenItCanAnswer(t *testing.T) {
	h := newSavedHarness(t)
	h.expect(exitRefused, "record_not_found", h.suspect, "--remote")
	if got := h.paths(); !slices.Equal(got, []string{"/v1/records/list"}) {
		t.Fatalf("sent %v", got)
	}
	keyFile := h.vars["LPS_RECORDS_KEY"]
	delete(h.vars, "LPS_RECORDS_KEY")
	before := len(h.api.requests())
	h.expect(exitUsage, "no_records_key", h.suspect, "--remote")
	// A plain record traces without a key, but the saved ones are sealed.
	h.plain(newShot(1, toward(0.9)), "org_01TEST", "")
	h.expect(exitUsage, "no_records_key", h.suspect, "--remote")
	if len(h.api.requests()) != before {
		t.Fatal("sent without a key")
	}
	h.vars["LPS_RECORDS_KEY"] = keyFile
	h.instead = func(got) (reply, bool) { return reply{status: 403, code: "key_revoked"}, true }
	h.expect(exitAuth, "key_revoked", h.suspect, "--remote")
	if len(h.sentTo("/v1/fingerprints")) != 0 {
		t.Fatal("the picture left before the saved records could be read")
	}
}

func TestTraceRemoteFailsWholeWhenARecordCannotBeRead(t *testing.T) {
	for _, form := range []string{"only saved", "also here"} {
		h := newSavedHarness(t)
		a := newShot(1, toward(0.9))
		if form == "also here" {
			name, _ := h.sealed(a, "local", label)
			h.tr.matched = name
		}
		h.put(a)
		h.tr.shows = a.picture
		h.instead = func(g got) (reply, bool) {
			return reply{status: 500, code: "internal_error"}, g.path == "/v1/records/read"
		}
		m := h.expect(exitTryLater, "internal_error", h.suspect, "--remote")
		if m["verdict"] != nil || m["label"] != nil {
			t.Errorf("%s: %v", form, m)
		}
	}
}

func TestTraceRemoteKeepsTheLogOutOfTheOutput(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.put(a)
	h.tr.shows, h.tr.matched = a.picture, name
	h.api.before = func() { log.Print("wire dump: secret") }
	if code := h.run("trace", h.suspect, "--remote"); code != exitOK || strings.Contains(h.stderr.String()+h.stdout.String(), "wire dump") {
		t.Fatal(code, h.stderr.String())
	}
}

func TestHelpCoversSavedRecords(t *testing.T) {
	h := newHarness(t, nil)
	for args, want := range map[string][]string{
		"records": {"lps records save --org", "--remote"},
		"trace":   {"--remote"},
	} {
		if code := h.run("help", args); code != exitOK {
			t.Fatal(code)
		}
		for _, word := range want {
			if !strings.Contains(h.stdout.String(), word) {
				t.Errorf("lps help %s lacks %q", args, word)
			}
		}
	}
}
