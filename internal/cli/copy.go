package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/c2pa"
	"github.com/lensproof/lps-cli/internal/formats"
	"github.com/lensproof/lps-cli/internal/journal"
	"github.com/lensproof/lps-cli/internal/records"
)

type copyFlags struct {
	output, label, keyFile, photoKeyFrom, aiSource, aiOversight string
	plain, newCopy                                              bool
}

// maxLabel keeps a label far below the size at which the records folder refuses it, which would
// be found only after the copy was billed.
const maxLabel = 64 << 10

type photoRef struct {
	ids []string // every id this file's records may be kept under
	all []string // these, and every other id here of the photo key, to look for labels
	key string
	// onDisk says the key was found in records kept for this file.
	onDisk bool
	org    string // the organization --photo-key-from's sealed record names
}

func runCopy(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	set, co := newFlags(c, copyHelp)
	var cf copyFlags
	set.StringVar(&cf.output, "o", "", "")
	set.StringVar(&cf.output, "output", "", "")
	set.StringVar(&cf.label, "for", "", "")
	set.StringVar(&cf.keyFile, "key-file", "", "")
	set.StringVar(&cf.photoKeyFrom, "photo-key-from", "", "")
	set.StringVar(&cf.aiSource, "ai-source", "", "")
	set.StringVar(&cf.aiOversight, "ai-oversight", "", "")
	set.BoolVar(&cf.plain, "plain-record", false, "")
	set.BoolVar(&cf.newCopy, "new-copy", false, "")
	pos, f, helped := parseArgs(c, set, args, copyHelp)
	if helped || f != nil {
		return nil, f
	}
	usage := func(message string) (map[string]any, *failure) {
		return nil, fail(exitUsage, "usage", message).hint("Run lps help copy.")
	}
	switch {
	case len(pos) != 1:
		return usage("lps copy takes exactly one photo.")
	case strings.TrimSpace(cf.label) == "":
		return usage("lps copy needs --for <label>, to say who the copy is for.")
	case !utf8.ValidString(cf.label):
		return usage("--for is not UTF-8 text.")
	case len(cf.label) > maxLabel:
		return usage(fmt.Sprintf("--for is longer than %d bytes. Nothing was sent.", maxLabel))
	case cf.aiSource != "" && !oneOf(cf.aiSource, aiSources):
		return usage(fmt.Sprintf("--ai-source must be one of %s.", strings.Join(aiSources, ", ")))
	case cf.aiOversight != "" && !oneOf(cf.aiOversight, aiOversights):
		return usage(fmt.Sprintf("--ai-oversight must be one of %s.", strings.Join(aiOversights, ", ")))
	case cf.aiOversight != "" && cf.aiSource == "":
		return usage("--ai-oversight needs --ai-source.")
	}

	input := pos[0]
	data, format, f := readInput(input, formats.Sign)
	if f != nil {
		return nil, f
	}
	if format.ID != "jpeg" && format.ID != "png" {
		return nil, fail(exitRefused, "unsupported_photo_type", fmt.Sprintf("Copies can be made of JPEG and PNG photos, and %s is %s. Nothing was sent.", input, format.Label))
	}
	c.subject = shorten(api.Printable(filepath.Base(input)))

	var key *records.Key
	if !cf.plain {
		if key, f = c.recordsKey(recordsFlags{keyFile: cf.keyFile}); f != nil {
			return nil, f
		}
		if key == nil {
			return nil, fail(exitUsage, "no_records_key", "There is no records key, so the trace record could not be sealed. Nothing was sent.").
				hint("Run lps records key new <file> and set " + recordsKeyEnv + " to it, or add --plain-record to keep the record unsealed.")
		}
	}
	dir, err := recordsDir(runtime.GOOS, c.env.Getenv)
	if err != nil {
		return nil, storeFailure(err)
	}
	store := records.Store{Dir: dir}
	if err := store.Prepare(); err != nil {
		return nil, storeFailure(err)
	}

	digest := sha256.Sum256(data)
	fileDigest := hexenc.EncodeToString(digest[:])
	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	// Held to the end: a rotation between the send and the read back of the record it keeps
	// would leave a billed copy unwritten.
	release, f := c.shareStore(ctx, store, "Nothing was sent.")
	if f != nil {
		return nil, f
	}
	defer release()
	if f := refuseReplaced(store, key); f != nil {
		return nil, f
	}
	// A new photo's key comes with its first answer, so a second copy of it waits for that.
	unlock, err := store.Lock(ctx, fileDigest, func() { c.note("Waiting for another lps copy of this photo.") })
	switch {
	case ctx.Err() != nil:
		return nil, fail(exitTryLater, "photo_busy", "Another lps copy of this photo is still running. Nothing was sent.").hint("Run the same command again when it has finished.")
	case err != nil:
		return nil, storeFailure(err)
	}
	defer unlock()
	ref, givenKey, f := findPhotoKey(store, key, fileDigest, cf.photoKeyFrom)
	if f != nil {
		return nil, f
	}
	if ref.onDisk {
		unlock()
	}

	pending, f := c.prepareCopyOutput(input, cf.output)
	if f != nil {
		return nil, f
	}
	committed := false
	defer func() {
		if !committed {
			pending.abort()
		}
	}()

	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	j, err := c.journal(ctx)
	if err != nil {
		return nil, noJournal(ctx, err, "Set "+stateEnv+" to a folder this user can write.")
	}
	name, _ := json.Marshal([]string{"/v1/copies", fileDigest, cf.label, cf.aiSource, cf.aiOversight, givenKey})
	photo, _ := json.Marshal([]string{"/v1/copies", fileDigest})
	which := journal.Copy{Photo: journal.ID(client.Origin, photo), Open: journal.ID(client.Origin, name)}
	if givenKey != "" {
		bare, _ := json.Marshal([]string{"/v1/copies", fileDigest, cf.label, cf.aiSource, cf.aiOversight, ""})
		which.Bare = journal.ID(client.Origin, bare)
	}
	if key != nil {
		which.Key = key
	}
	found, unlockCopies, err := j.FindCopy(ctx, which, func(copyID string) bool { return isLabelled(store, ref.all, copyID) }, cf.newCopy)
	defer unlockCopies()
	id := found.ID
	if !cf.newCopy && !j.MaybeSent(id) {
		if f := hasLabel(store, key, ref.all, cf.label); f != nil {
			return nil, f
		}
	}
	var lease journal.Lease
	keyTaken := c.env.Now()
	if err == nil {
		lease, err = j.AcquireCopy(found, which, cf.newCopy)
	}
	unlockCopies()
	var nk *journal.NeedsNewKeyError
	switch {
	case errors.As(err, &nk):
		if other := cmp.Or(nk.KeyID, nk.OtherKeyID); other != "" {
			c.extra["recordsKeyId"] = other
		}
		return nil, copyNeedsNew(nk)
	case err != nil && ctx.Err() != nil:
		return nil, fail(exitTryLater, "photo_busy", "Another lps copy is still starting. Nothing was sent.").hint("Run the same command again when it has started.")
	case err != nil:
		return nil, fail(exitInternal, "journal_error", fmt.Sprintf("%v. Nothing was sent.", err))
	}
	c.extra["idempotencyKey"] = lease.Key
	c.extra["input"] = input
	if lease.Reused {
		c.note("Reusing this copy's Idempotency-Key from an earlier run.")
	}

	header := map[string]string{"Content-Type": format.MIME, "Idempotency-Key": lease.Key}
	for name, value := range map[string]string{"X-Lens-Photo-Key": ref.key, "X-Lens-AI-Source": cf.aiSource, "X-Lens-AI-Oversight": cf.aiOversight} {
		if value != "" {
			header[name] = value
		}
	}
	// Under GODEBUG, net/http logs headers and answers, which hold the photo key here.
	log.SetOutput(io.Discard)
	res, f := c.sendBilled(ctx, *client, j, id, api.Request{Method: "POST", Path: "/v1/copies", Body: data, Header: header}, lease.Exposed, cmp.Or(lease.ExposedAt, keyTaken), false, "")
	if f != nil {
		f.Hint = strings.ReplaceAll(f.Hint, "--new-key", "--new-copy")
		if cf.newCopy && f.exit == exitTryLater && f.Hint != unsentHint {
			f.Hint = refusedNewKeyHint
		}
		if cf.newCopy && f.exit == exitTryLater && f.exposed {
			f.Hint = "Run the same command again without --new-copy. It then uses the Idempotency-Key that lps saved; with --new-copy it would be a new, billed copy."
		} else if cf.newCopy && f.exposed && f.exit != exitNeedsNewKey {
			f.Hint = strings.TrimSpace(f.Hint + " An earlier attempt of this run may have been billed. Run the same command again without --new-copy. It then uses the Idempotency-Key that lps saved.")
		}
		if f.Code == "photo_not_markable" {
			f.Hint = "Try once more: each copy gets a new mark. A starter workspace needs --new-copy for that."
		}
		return nil, f
	}

	// With --new-copy, the same command again is a new copy, so the rerun has to drop it.
	again := "run the same command again. It sends the same Idempotency-Key."
	if cf.newCopy {
		again = "run the same command again without --new-copy. It then uses the Idempotency-Key that lps saved; with --new-copy it would be a new, billed copy."
	}
	answer, got, ok := readCopyAnswer(res)
	if !ok {
		j.Outcome(id, lease.Key, true)
		return nil, &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200, but the answer is not a trace record and a marked photo, so nothing was written.",
			Hint:    "For an approved organization the copy can be made again without a second charge: " + again}
	}
	// The record says where the copy goes, so the copy is named before its record is kept.
	now := c.env.Now()
	final := pending.final
	if pending.dir != "" {
		stem := strings.TrimSuffix(filepath.Base(input), filepath.Ext(input))
		// A file system takes 255 bytes, and the date and the copy's id need some of them.
		for len(stem) > 180 {
			_, n := utf8.DecodeLastRuneInString(stem)
			stem = stem[:len(stem)-n]
		}
		final = filepath.Join(pending.dir, now.Format("2006-01-02")+"_"+stem+"-copy-"+answer.copyID[:8]+"."+got.Ext)
	}
	pending.final = final
	// Abs fails only without a working folder, where no relative path could be written either.
	path, _ := filepath.Abs(final)
	// A copy whose credentials cannot be read is made all the same, and has no ID.
	manifestID, _ := c2pa.ActiveManifest(answer.copied)
	details := records.Details{PhotoName: filepath.Base(input), CopyPath: path, Made: now.UTC(), ManifestID: manifestID}
	// The copy is billed by now, so keeping its record is not stopped half way.
	photoID, copyID, kept, err := keepRecord(context.WithoutCancel(ctx), store, key, ref, fileDigest, cf.label, details, answer)
	if err != nil {
		j.Outcome(id, lease.Key, true)
		return nil, fail(exitInternal, "record_write_failed", fmt.Sprintf("The copy was made, but its trace record could not be kept, so the copy was not written: %v.", err)).
			hint("Fix the records folder, then " + again)
	}
	_, starter := intHeader(res.Header, "X-Lens-Starter-Remaining")
	if err := pending.commit(answer.copied); err != nil {
		j.Outcome(id, lease.Key, true)
		return nil, fail(exitInternal, "output_write_failed", fmt.Sprintf("The copy was made and its record kept, but writing %s failed: %v.", final, unwrapPathErr(err))).
			hint("Fix the problem, then " + again)
	}
	committed = true
	if err := j.DeliveredCopy(id, lease.Key, copyID, path, starter); err != nil {
		c.note(fmt.Sprintf("The journal could not be updated: %v.", err))
	}

	result := map[string]any{
		"input": input, "output": final, "bytes": len(answer.copied), "contentType": got.MIME,
		"photoId": photoID, "copyId": copyID, "record": kept, "records": filepath.Join(dir, photoID),
		"idempotencyKey": lease.Key, "idempotencyKeyReused": lease.Reused, "requestId": res.RequestID(), "attempts": res.Attempts,
	}
	if manifestID != "" {
		result["manifestId"] = manifestID
	}
	addLimits(result, res.Header)
	var msg strings.Builder
	p := c.errp
	fmt.Fprintf(&msg, "%sWrote %s, copy %s of photo %s. Its trace record is in %s.\n", p.mark("✓", p.ok), api.Printable(final), copyID, photoID, api.Printable(filepath.Join(dir, photoID)))
	switch kept {
	case "plain":
		c.say(&msg, result, "The record, the label, the photo's file name, the copy's path, its manifest ID and the time are kept unsealed, in files only you can read.")
	case "local":
		why := "The record is sealed under a local id, not under your organization: it traces on this computer. To save it with Lens Proof, run lps records save --org <your organization id>, which seals it for your organization as it saves it."
		if !answer.hasRecord {
			why += " Add your public key in the developer console, " + consoleURL + ", to get records sealed for your organization."
		}
		c.say(&msg, result, why)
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

func (c *cmd) say(msg *strings.Builder, result map[string]any, text string) {
	if c.asJSON {
		c.notices = append(c.notices, text)
		return
	}
	fmt.Fprintf(msg, "%s%s\n", c.errp.mark("!", c.errp.warn), text)
}

func findPhotoKey(store records.Store, key *records.Key, digest, from string) (ref photoRef, given string, f *failure) {
	indexed, err := store.Lookup(digest)
	if err != nil {
		return ref, "", storeFailure(err)
	}
	ref.ids = slices.Clone(indexed)
	// The key is sent with the photo, so every record kept for this file has to give the same one.
	first := ""
	for _, id := range indexed {
		entries, err := store.Photo(id)
		if err != nil {
			return ref, "", storeFailure(err)
		}
		// Every entry of one form has the same photo, so one of each form is enough.
		for _, sealed := range []bool{true, false} {
			i := slices.IndexFunc(entries, func(e records.Entry) bool { return e.Sealed == sealed })
			if i < 0 {
				continue
			}
			photoKey, f := storedPhotoKey(store, key, entries[i])
			if f != nil {
				return ref, "", f
			}
			if ref.onDisk && photoKey != ref.key {
				where := "photo " + id
				if first != id {
					where = "photos " + first + " and " + id
				}
				return ref, "", keptInTheWay("The records kept here hold two photo keys for this file, under " + where + ".")
			}
			ref.key, ref.onDisk, first = photoKey, true, id
		}
	}
	if from != "" {
		in, err := readRecordInput(from)
		if err != nil {
			return ref, "", unreadable(err)
		}
		photoID, photoKey := in.trace.PhotoID, in.trace.Key
		if in.sealed {
			if key == nil {
				return ref, "", fail(exitUsage, "no_records_key", from+" is sealed, so its photo key needs your records key. Nothing was sent.").hint("Leave out --plain-record.")
			}
			raw, _, err := key.OpenPhoto(in.photo)
			if err != nil {
				return ref, "", openFailure(err)
			}
			photoID, photoKey = in.photo.PhotoID, base64.StdEncoding.EncodeToString(raw)
			ref.org = in.photo.OrgID
		}
		if raw, err := base64.StdEncoding.DecodeString(photoKey); err != nil || len(raw) != 32 || !records.IsID(photoID) {
			return ref, "", unreadable(fmt.Errorf("%s holds no photo key", from))
		}
		if ref.key != "" && ref.key != photoKey {
			return ref, "", fail(exitRefused, "photo_key_conflict", "This photo already has a photo key, and "+from+" holds another. Nothing was sent.").
				hint("Leave out --photo-key-from.")
		}
		ref.key = photoKey
		ref.ids = append(ref.ids, photoID)
		sum := sha256.Sum256([]byte(photoKey))
		given = hexenc.EncodeToString(sum[:])
	}
	if raw, err := base64.StdEncoding.DecodeString(ref.key); err == nil && ref.key != "" {
		aside, all, err := keptApart(store, raw, ref.key)
		if err != nil {
			return ref, "", storeFailure(err)
		}
		ref.ids = append(append(ref.ids, records.PhotoID(raw, localOrg)), aside...)
		ref.all = all
	}
	slices.Sort(ref.ids)
	ref.ids = slices.Compact(ref.ids)
	ref.all = append(ref.all, ref.ids...)
	slices.Sort(ref.all)
	ref.all = slices.Compact(ref.all)
	if f := checkKept(store, key, ref); f != nil || key == nil || sealedTo(store, key, indexed, false) || sealedTo(store, key, ref.all, true) {
		return ref, given, f
	}
	// Without a record of this photo that this key opens, or one that names the organization, the new record can
	// land under any id of this photo key. An unsealed one lies beside a sealed one, so a plain copy needs no such
	// check.
	for _, id := range ref.all {
		if slices.Contains(ref.ids, id) {
			continue
		}
		if f := checkKept(store, key, photoRef{ids: []string{id}, key: ref.key}); f != nil {
			if f.Code == "record_other_key" {
				f.hint("The new copy's record can belong with the records of photo " + id + " here. To move those to this key, run lps records rotate, with the key file that they are sealed to as --key-file and this one as --to-key.")
			}
			return ref, given, f
		}
	}
	return ref, given, nil
}

// sealedTo says that a record under one of ids is sealed to key, and with named, that it names an organization.
func sealedTo(store records.Store, key *records.Key, ids []string, named bool) bool {
	return slices.ContainsFunc(ids, func(id string) bool {
		entries, _ := store.Photo(id)
		return slices.ContainsFunc(entries, func(e records.Entry) bool {
			return e.Sealed && e.Photo.KeyID == key.ID() && !(named && isLocal(e.Photo.OrgID))
		})
	})
}

// fileForgotten is what a delete takes that an import does not give back: which file the photo
// was, and with it the photo key of the next copy.
const fileForgotten = " After a delete, lps no longer knows which file the photo was. To copy that file again, add --photo-key-from <a record of it>. Without it the copy gets a new photo key and can be billed again."

// refuseReplaced refuses a key that lps records rotate has replaced: the copy's record would stay
// behind on it, where the new key cannot trace it.
func refuseReplaced(store records.Store, key *records.Key) *failure {
	if key == nil {
		return nil
	}
	by, err := store.ReplacedBy(key.ID())
	switch {
	case err != nil:
		return storeFailure(err)
	case by != "":
		return fail(exitRefused, "records_key_replaced", fmt.Sprintf("lps records rotate replaced this records key, key id %s, with key id %s. Nothing was sent.", key.ID(), by)).
			hint("Set " + recordsKeyEnv + " to the new key file, or pass it with --key-file.")
	}
	return nil
}

// keptInTheWay is the refusal when what is kept here would not let a copy be traced or kept.
func keptInTheWay(what string) *failure {
	return fail(exitRefused, "photo_key_conflict", what+" Nothing was sent.").
		hint("`lps records delete <photoId>` removes every record of that photo here. If some are your own, first run `lps records export -o <new file>`, which leaves out unsealed records, and import that file after the delete." + fileForgotten)
}

// checkKept refuses before the send when a kept photo record that the new copy would join does
// not open with this key, or is not of the photo key in ref, because the copy could then not be
// kept or traced. ref has no photo key when the copy exists already and is being imported.
func checkKept(store records.Store, key *records.Key, ref photoRef) *failure {
	for _, id := range ref.ids {
		if ref.key != "" {
			p, err := store.PlainPhotoOf(id)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return storeFailure(err)
			}
			if err == nil && p.Key != ref.key {
				return keptInTheWay("An unsealed record kept here under photo " + id + " has another photo key than this copy would use.")
			}
		}
		entries, err := store.Photo(id)
		if err != nil {
			return storeFailure(err)
		}
		for _, e := range entries {
			if !e.Sealed || e.Photo.Photo == "" {
				continue
			}
			photoKey, f := storedPhotoKey(store, key, e)
			if f != nil {
				return f
			}
			if photoKey == "" {
				return keptInTheWay("The record kept here for photo " + id + " has no photo key, so no copy can be kept with it.")
			}
			if _, err := key.OpenIndex(e.Photo); err != nil {
				return openFailure(err)
			}
			break
		}
	}
	return nil
}

func storedPhotoKey(store records.Store, key *records.Key, e records.Entry) (string, *failure) {
	if !e.Sealed {
		p, err := store.PlainPhotoOf(e.PhotoID)
		if err != nil {
			return "", storeFailure(err)
		}
		return p.Key, nil
	}
	if key == nil {
		return "", fail(exitUsage, "no_records_key", "This photo's record is sealed, so another copy of it needs your records key. Nothing was sent.").
			hint("Leave out --plain-record and set " + recordsKeyEnv + ".")
	}
	raw, _, err := key.OpenPhoto(e.Photo)
	if err != nil {
		return "", openFailure(err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

func hasLabel(store records.Store, key *records.Key, ids []string, label string) *failure {
	for _, id := range ids {
		entries, err := store.Photo(id)
		if err != nil {
			return storeFailure(err)
		}
		for _, e := range entries {
			text := e.PlainLabel
			if e.Label != nil && key == nil {
				return fail(exitUsage, "no_records_key", "A copy of this photo is kept here sealed, and it may be for the same person. Reading that needs your records key. Nothing was sent.").
					hint("Leave out --plain-record and set " + recordsKeyEnv + ". To make a copy without this check, add --new-copy. That is billed.")
			}
			if e.Label != nil {
				opened, err := key.OpenLabel(*e.Label)
				// A label that does not open may be this one, so nothing is sent. One sealed to
				// another key is what a rotation that stopped half way leaves.
				if err != nil {
					f := openFailure(err)
					if errors.Is(err, records.ErrOtherKey) {
						f.hint("If lps records rotate was stopped, run it again until it exits 0. To make a copy without this check, add --new-copy. That is billed.")
					}
					return f
				}
				text = opened
			}
			if text == label {
				f := fail(exitNeedsNewKey, "copy_exists", "This photo already has a copy for this label, copy "+e.CopyID+". Nothing was sent.")
				// The label is kept before the file is written, so the file may not be there.
				way := "If you have that copy, use it."
				if _, details := labelOf(e, key); details != nil && details.CopyPath != "" {
					way = fmt.Sprintf("lps was to write that copy to %q", details.CopyPath) + ". If it is there, use it. If it was never written, run the command that made it again, without --new-copy. lps then writes it at no charge, or says why it cannot."
				}
				return f.hint(way + " To make another one, add --new-copy. That is billed.")
			}
		}
	}
	return nil
}

// isLabelled says that the copy is kept under one of ids, with who it is for. hasLabel reads that.
func isLabelled(store records.Store, ids []string, copyID string) bool {
	for _, id := range ids {
		entries, _ := store.Photo(id) // hasLabel fails on a folder that cannot be read
		for _, e := range entries {
			if e.CopyID == copyID && (e.Label != nil || e.PlainLabel != "") {
				return true
			}
		}
	}
	return false
}

func copyNeedsNew(nk *journal.NeedsNewKeyError) *failure {
	if nk.KeyID != "" {
		return &failure{exit: exitNeedsNewKey, Code: "needs_new_key",
			Message: "Making this copy could be billed a second time: " + nk.Error() + ". Nothing was sent.",
			Hint:    "Run it with that records key, and without --plain-record. If lps records rotate replaced that key, run the same rotate again first. If you know that this copy is another one, add --new-copy. That is billed."}
	}
	if nk.Delivered {
		return &failure{exit: exitNeedsNewKey, Code: "copy_exists", PreviousKey: nk.Key,
			Message: fmt.Sprintf("This copy was already made and written to %s. Nothing was sent.", nk.Output),
			Hint:    "Use the file already written. To make another copy, add --new-copy. That is billed."}
	}
	if nk.OtherPhotoKey && nk.Reusable {
		way := "without --photo-key-from"
		if nk.Given {
			way = "with the --photo-key-from that was given then"
		}
		return &failure{exit: exitNeedsNewKey, Code: "needs_new_key", PreviousKey: nk.Key,
			Message: "Making this copy could be billed a second time: " + nk.Error() + ". Nothing was sent.",
			Hint:    "Run the same command " + way + ". It sends the same Idempotency-Key. To make another copy, add --new-copy. That is billed."}
	}
	return &failure{exit: exitNeedsNewKey, Code: "needs_new_key", PreviousKey: nk.Key,
		Message: "Making this copy again could be billed: " + nk.Error() + ". Nothing was sent.",
		Hint:    "Run lps usage to see what was billed. To make the copy anyway, add --new-copy. That is billed."}
}

type copyOutput struct {
	*pendingOutput
	dir string
}

func (c *cmd) prepareCopyOutput(input, out string) (copyOutput, *failure) {
	var dir string
	switch info, err := os.Stat(out); {
	case out == "":
		if dir = c.env.Getenv(outputDirEnv); dir == "" {
			dir = filepath.Dir(input)
		} else if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return copyOutput{}, fail(exitUsage, "output_dir_missing", outputDirEnv+" is "+dir+", which is not a folder. Nothing was sent.").
				hint("Create the folder, fix " + outputDirEnv + ", or pass -o.")
		}
	case err == nil && info.IsDir():
		dir = out
	}
	final := out
	if dir != "" {
		final = filepath.Join(dir, ".lps-name-follows")
	}
	if _, err := os.Lstat(final); dir == "" && err == nil {
		return copyOutput{}, fail(exitRefused, "output_exists", final+" already exists, and lps copy never replaces a file. Nothing was sent.").hint("Pass a path that does not exist, with -o.")
	}
	pending, f := prepareOutput(input, final, "-o", false)
	if f != nil {
		return copyOutput{}, f
	}
	return copyOutput{pendingOutput: pending, dir: dir}, nil
}

type copyAnswer struct {
	trace     records.Trace
	copyID    string
	record    *records.Record
	hasRecord bool
	copied    []byte
}

func readCopyAnswer(res *api.Response) (a copyAnswer, got formats.Format, ok bool) {
	_, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		return a, got, false
	}
	parts := map[string][]byte{}
	for r := multipart.NewReader(bytes.NewReader(res.Body), params["boundary"]); ; {
		p, err := r.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return a, got, false
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return a, got, false
		}
		parts[p.FormName()] = data
	}
	if json.Unmarshal(parts["trace"], &a.trace) != nil || !records.IsID(a.trace.PhotoID) || a.trace.Check() != nil {
		return a, got, false
	}
	// Check has decoded both.
	photoKey, _ := base64.StdEncoding.DecodeString(a.trace.Key)
	name, _ := hexenc.DecodeString(a.trace.Name)
	a.copyID = records.CopyID(photoKey, name)
	if raw, found := parts["record"]; found {
		a.hasRecord = true
		var r records.Record
		if json.Unmarshal(raw, &r) == nil {
			a.record = &r
		}
	}
	a.copied = parts["copy"]
	got, ok = formats.Sniff(a.copied)
	return a, got, ok && (got.ID == "jpeg" || got.ID == "png")
}

// keepRecord keeps the record of a copy that lps copy made, the file it was made from, and who
// it is for with its details.
func keepRecord(ctx context.Context, store records.Store, key *records.Key, ref photoRef, digest, label string, details records.Details, a copyAnswer) (photoID, copyID, kept string, err error) {
	photoID, kept, err = keepTrace(ctx, store, key, ref, a)
	if err != nil {
		return "", "", "", err
	}
	return photoID, a.copyID, kept, errors.Join(store.SetIndex(digest, photoID), keepLabel(store, key, photoID, a.copyID, label, &details))
}

// keepTrace keeps one trace record, sealed to key or unsealed without one, and reads it back.
// lps copy and lps records import both keep a record only through it. It keeps the record with
// its own half of the photo, beside another one when there is another.
func keepTrace(ctx context.Context, store records.Store, key *records.Key, ref photoRef, a copyAnswer) (photoID, kept string, err error) {
	photoKey, err := base64.StdEncoding.DecodeString(a.trace.Key)
	if err != nil {
		return "", "", err
	}
	own := traceHalf(a.trace)
	half := joiner{store: store, key: key, own: own}
	defer holdPhotos(ctx, store)()
	if key == nil {
		// A photo's file that is there stays, so it has to be of this key: before a copy is
		// written beside it, and once it has been.
		otherKey := func(id string) error {
			return fmt.Errorf("the record kept under photo %s has another photo key, and `lps records delete %s` removes all records of that photo here", id, id)
		}
		ids := func(yield func(string) bool) {
			if !yield(a.trace.PhotoID) {
				return
			}
			for org := range orgTexts("", own.picture) {
				if !yield(records.PhotoID(photoKey, org)) {
					return
				}
			}
		}
		for id := range ids {
			// A sealed one cannot be opened here, but its id says which key it is of.
			sealed, err := store.SealedOf(id, "")
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", "", err
			}
			if err == nil && records.PhotoID(photoKey, sealed.OrgID) != id {
				return "", "", otherKey(id)
			}
			there, err := store.PlainPhotoOf(id)
			if err == nil && there.Key != a.trace.Key {
				return "", "", otherKey(id)
			}
			if err == nil {
				same, err := half.joins(ctx, records.Entry{PhotoID: id})
				if err != nil {
					return "", "", err
				}
				if !same {
					continue
				}
			}
			a.trace.PhotoID = id
			break
		}
		if err := store.AddPlain(a.trace); err != nil {
			return "", "", err
		}
		there, err := store.PlainPhotoOf(a.trace.PhotoID)
		if err == nil && there.Key != a.trace.Key {
			err = otherKey(a.trace.PhotoID)
		}
		if err != nil {
			return "", "", err
		}
		return a.trace.PhotoID, "plain", nil
	}
	// Only a photo of this same key and half lends its organization. For any other, this copy is
	// a first one, and its record has to carry the photo's half.
	org := ""
	for _, id := range ref.ids {
		entries, err := store.Photo(id)
		if err != nil {
			return "", "", err
		}
		// A plain record can lie under the same id, so the sealed one is looked for.
		i := slices.IndexFunc(entries, func(e records.Entry) bool { return e.Sealed })
		if i < 0 || records.PhotoID(photoKey, entries[i].Photo.OrgID) != id {
			continue
		}
		same, err := half.joins(ctx, entries[i])
		if err != nil {
			return "", "", err
		}
		if same {
			org = entries[i].Photo.OrgID
			break
		}
	}
	// Without the photo's half on disk, this record has to carry it.
	have := org != ""
	if !have {
		org = ref.org
	}
	var record records.Record
	usable := false
	if have || org == "" {
		record, usable = usableRecord(key, org, a)
	}
	if !have {
		if usable {
			org = record.OrgID
		}
		// Another half can be kept under the id this record would get.
		for text := range orgTexts(org, own.picture) {
			there := records.Entry{PhotoID: records.PhotoID(photoKey, text), Sealed: true}
			there.Photo, err = store.SealedOf(there.PhotoID, "")
			taken := !errors.Is(err, fs.ErrNotExist)
			if taken {
				if err != nil {
					return "", "", err
				}
				if have, err = half.joins(ctx, there); err != nil {
					return "", "", err
				}
			}
			if !taken || have {
				usable = usable && text == org
				org = text
				break
			}
		}
	}
	if !usable {
		if record, err = key.Seal(org, a.trace, !have); err != nil {
			return "", "", err
		}
	}
	kept = "sealed"
	if isLocal(record.OrgID) {
		kept = "local"
	}
	if err := store.Add(record); err != nil {
		return "", "", err
	}
	// A photo's record that was already there stays, so read back what the copy will rely on.
	if err := readBack(store, key, record, a.trace); err != nil {
		return "", "", err
	}
	return record.PhotoID, kept, nil
}

// keepLabel keeps who a copy is for, and its details when there are any, sealed to key or
// unsealed without one. A label that is there stays.
func keepLabel(store records.Store, key *records.Key, photoID, copyID, label string, details *records.Details) error {
	if key == nil {
		return store.AddPlainLabel(photoID, copyID, label, details)
	}
	sealed, err := key.SealLabel(photoID, copyID, label)
	if err == nil && details != nil {
		sealed, err = key.SealDetails(sealed, *details)
	}
	if err != nil {
		return err
	}
	return store.AddLabel(sealed)
}

func readBack(store records.Store, key *records.Key, record records.Record, trace records.Trace) error {
	entries, err := store.Photo(record.PhotoID)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.CopyID == record.CopyID && e.Sealed {
			if opened, err := key.OpenTrace(e.Photo, e.Record); err == nil && opened.Name == trace.Name && opened.Key == trace.Key {
				return nil
			}
		}
	}
	return errors.New("the record kept for this copy does not open with your records key")
}

func usableRecord(key *records.Key, org string, a copyAnswer) (records.Record, bool) {
	if a.record == nil || org == localOrg {
		return records.Record{}, false
	}
	r := *a.record
	want := org
	if want == "" {
		want = r.OrgID
	}
	ours, err := key.Seal(want, a.trace, false)
	if err != nil || r.OrgID != want || r.Version != records.Version || r.PhotoID != ours.PhotoID || r.CopyID != ours.CopyID {
		return records.Record{}, false
	}
	photoKey, err := base64.StdEncoding.DecodeString(a.trace.Key)
	if err != nil {
		return records.Record{}, false
	}
	if name, err := records.OpenCopy(photoKey, r); err != nil || name != a.trace.Name {
		return records.Record{}, false
	}
	if org != "" {
		return r, true
	}
	opened, err := key.OpenTrace(r, r)
	if err != nil || opened.Picture != a.trace.Picture || opened.FingerprintModel != a.trace.FingerprintModel || !sameJSON(opened.Fingerprint, a.trace.Fingerprint) {
		return records.Record{}, false
	}
	return r, true
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y bytes.Buffer
	return json.Compact(&x, a) == nil && json.Compact(&y, b) == nil && bytes.Equal(x.Bytes(), y.Bytes())
}
