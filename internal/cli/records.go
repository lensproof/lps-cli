package cli

// lps records works on the records key file, on the records kept on this computer (rotate.go
// moves those to another key), and, with save and --remote, on those saved with Lens Proof
// (saved.go). Nothing else sends anything, and none of it prints a photo key, a private key,
// or a copy's name.

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/records"
)

const (
	recordsDirEnv = "LPS_RECORDS_DIR"
	recordsKeyEnv = "LPS_RECORDS_KEY"
	// localOrg is the organization of a record sealed before lps knows which one it is for.
	localOrg = "local"
)

type recordsFlags struct {
	output, org, keyID, keyFile, toKey, label string
	yes, remote, plain                        bool
}

// oneOrMore is the args of an action that takes one argument or more.
const oneOrMore = -1

// recordsActions are the flags each action takes, besides --json and --timeout.
var recordsActions = map[string]struct {
	args  int
	flags []string
}{
	"key new":    {1, nil},
	"key answer": {3, []string{"key-file"}},
	"seal":       {1, []string{"o", "output", "org", "key-id", "key-file"}},
	"open":       {1, []string{"o", "output", "key-file"}},
	"list":       {0, []string{"key-file", "remote"}},
	"save":       {0, []string{"org", "key-file"}},
	"export":     {0, []string{"o", "output", "remote"}},
	"delete":     {1, []string{"yes", "remote"}},
	"rotate":     {0, []string{"key-file", "to-key"}},
	"import":     {oneOrMore, []string{"for", "plain-record", "key-file"}},
}

func runRecords(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	set, co := newFlags(c, recordsHelp)
	var rf recordsFlags
	set.StringVar(&rf.output, "o", "", "")
	set.StringVar(&rf.output, "output", "", "")
	set.StringVar(&rf.org, "org", "", "")
	set.StringVar(&rf.keyID, "key-id", "", "")
	set.StringVar(&rf.keyFile, "key-file", "", "")
	set.StringVar(&rf.toKey, "to-key", "", "")
	set.BoolVar(&rf.yes, "yes", false, "")
	set.BoolVar(&rf.remote, "remote", false, "")
	set.StringVar(&rf.label, "for", "", "")
	set.BoolVar(&rf.plain, "plain-record", false, "")
	pos, f, helped := parseArgs(c, set, args, recordsHelp)
	if helped {
		return nil, nil
	}
	if f != nil {
		return nil, f
	}
	usage := func(message string) (map[string]any, *failure) {
		return nil, fail(exitUsage, "usage", message).hint("Run lps help records.")
	}
	if len(pos) == 0 {
		return usage("lps records needs an action.")
	}
	action, rest := pos[0], pos[1:]
	if action == "key" && len(rest) > 0 {
		action, rest = "key "+rest[0], rest[1:]
	}
	spec, ok := recordsActions[action]
	if !ok {
		return usage(fmt.Sprintf("lps records has no action %q.", action))
	}
	switch {
	case spec.args == oneOrMore && len(rest) == 0:
		return usage(fmt.Sprintf("lps records %s takes one argument or more.", action))
	case spec.args != oneOrMore && len(rest) != spec.args:
		return usage(fmt.Sprintf("lps records %s takes %d argument(s).", action, spec.args))
	}
	var wrong string
	forGiven := false
	set.Visit(func(fl *flag.Flag) {
		forGiven = forGiven || fl.Name == "for"
		if fl.Name != "json" && fl.Name != "timeout" && !slices.Contains(spec.flags, fl.Name) {
			wrong = fl.Name
		}
	})
	if wrong != "" {
		return usage(fmt.Sprintf("lps records %s does not take --%s.", action, wrong))
	}
	if forGiven && (strings.TrimSpace(rf.label) == "" || !utf8.ValidString(rf.label)) {
		return usage("--for needs a label, in UTF-8 text.")
	}
	if slices.Contains(spec.flags, "o") && rf.output == "" {
		return usage(fmt.Sprintf("lps records %s needs -o <new file>.", action))
	}
	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()

	switch action {
	case "key new":
		return c.recordsKeyNew(rest[0])
	case "key answer":
		return c.recordsKeyAnswer(rf, rest[0], rest[1], rest[2])
	case "seal":
		return c.recordsSeal(rf, rest[0])
	case "open":
		return c.recordsOpen(rf, rest[0])
	}
	// What is saved with Lens Proof does not depend on the records folder.
	if rf.remote {
		switch action {
		case "list":
			return c.recordsListSaved(ctx)
		case "export":
			return c.recordsExportSaved(ctx, rf.output)
		}
		return c.recordsDeleteSaved(ctx, rf, rest[0])
	}
	dir, err := recordsDir(runtime.GOOS, c.env.Getenv)
	if err != nil {
		return nil, storeFailure(err)
	}
	store := records.Store{Dir: dir}
	switch action {
	case "list":
		return c.recordsList(rf, store)
	case "save":
		return c.recordsSave(ctx, rf, store)
	case "export":
		return c.recordsExport(rf, store)
	case "rotate":
		return c.recordsRotate(ctx, rf, store)
	case "import":
		return c.recordsImport(ctx, rf, store, rest)
	}
	return c.recordsDelete(ctx, rf, store, rest[0])
}

// recordsDir is where records live: a data folder, which nothing empties on its own.
func recordsDir(goos string, getenv func(string) string) (string, error) {
	if dir := getenv(recordsDirEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			// A relative folder is another store from each working directory.
			return "", fmt.Errorf("%s is %q, which is not an absolute path", recordsDirEnv, dir)
		}
		return dir, nil
	}
	home := getenv("HOME")
	if base := getenv("XDG_DATA_HOME"); goos != "darwin" && filepath.IsAbs(base) {
		return filepath.Join(base, "lps", "records"), nil
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("HOME is not set, so there is no records folder; set %s", recordsDirEnv)
	}
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "lps", "records"), nil
	}
	return filepath.Join(home, ".local", "share", "lps", "records"), nil
}

func storeFailure(err error) *failure {
	way := "Set " + recordsDirEnv + " to an absolute path of a folder you can write to."
	if errors.Is(err, records.ErrDamaged) {
		way = "Put back your backup of that file, or of its folder. If you have none, move the whole folder that it is in out of the records folder, keep it, and import an export or the trace records with lps records import. What is not brought back, lps does not know: it can bill a copy again that you have."
	}
	return fail(exitRefused, "records_folder_unusable", fmt.Sprintf("The records folder cannot be used: %v.", err)).hint(way)
}

// lockStore takes a lock on the whole records folder with take, and says that it waits. When
// --timeout runs out first, the records are busy: busy says who has them, and left what that
// means for this command.
func (c *cmd) lockStore(ctx context.Context, take func(context.Context, func()) (func(), error), waiting, busy, left string) (func(), *failure) {
	unlock, err := take(ctx, func() { c.note(waiting) })
	switch {
	case err == nil:
		return unlock, nil
	case errors.Is(err, context.DeadlineExceeded):
		return nil, fail(exitTryLater, "records_busy", busy+" "+left).hint("Run the same command again when it has finished.")
	case errors.Is(err, context.Canceled):
		return nil, fail(exitTryLater, "interrupted", "Stopped while waiting for the records. "+left)
	}
	return nil, storeFailure(err)
}

// shareStore keeps lps records rotate and delete out until the returned unlock is called.
func (c *cmd) shareStore(ctx context.Context, store records.Store, left string) (func(), *failure) {
	return c.lockStore(ctx, store.ShareStore, "Waiting for lps records rotate or delete to finish.", "lps records rotate or delete is still changing these records.", left)
}

// holdStore keeps every other lps run off these records until the returned unlock is called.
func (c *cmd) holdStore(ctx context.Context, store records.Store, left string) (func(), *failure) {
	return c.lockStore(ctx, store.HoldStore, "Waiting for the other lps runs that use these records.", "Another lps is still using these records.", left)
}

// keyPath is the key file named by --key-file or else LPS_RECORDS_KEY, or "".
func (c *cmd) keyPath(rf recordsFlags) string {
	return cmp.Or(rf.keyFile, c.env.Getenv(recordsKeyEnv))
}

// recordsKey loads the key file of keyPath, or nil when there is none.
func (c *cmd) recordsKey(rf recordsFlags) (*records.Key, *failure) {
	path := c.keyPath(rf)
	if path == "" {
		return nil, nil
	}
	return loadKey(path)
}

// loadKey reads the private key file at path, and words why it cannot be used.
func loadKey(path string) (*records.Key, *failure) {
	key, err := records.LoadKey(path)
	switch {
	case errors.Is(err, records.ErrKeyFileShared):
		return nil, fail(exitRefused, "key_file_shared", err.Error())
	case err != nil:
		return nil, fail(exitRefused, "key_file_unreadable", fmt.Sprintf("Cannot use the key file: %v.", err))
	}
	return key, nil
}

func (c *cmd) neededKey(rf recordsFlags) (*records.Key, *failure) {
	key, f := c.recordsKey(rf)
	if f == nil && key == nil {
		f = fail(exitUsage, "no_records_key", "This needs your records key file.").
			hint("Pass --key-file <file> or set " + recordsKeyEnv + ". lps records key new <file> makes one.")
	}
	return key, f
}

func openFailure(err error) *failure {
	switch {
	case errors.Is(err, records.ErrOtherKey):
		return fail(exitRefused, "record_other_key", err.Error()+".").hint("Pass the key file this was sealed to, with --key-file.")
	case errors.Is(err, records.ErrDoesNotOpen):
		return fail(exitRefused, "record_does_not_open", err.Error()+".")
	}
	return unreadable(err)
}

func unreadable(err error) *failure {
	return fail(exitRefused, "record_unreadable", fmt.Sprintf("Cannot read the record: %v.", err))
}

// writeNew writes a new file that only this user can read, and never replaces one.
func writeNew(path string, data []byte) *failure {
	return outputFailure(path, records.WriteNewFile(path, data))
}

// outputFailure words why a new file at path cannot be written, or is nil.
func outputFailure(path string, err error) *failure {
	switch {
	case errors.Is(err, fs.ErrExist):
		return fail(exitRefused, "output_exists", path+" already exists, and lps records never writes over a file you name.").hint("Pass a path that does not exist.")
	case err != nil:
		return fail(exitRefused, "output_unwritable", fmt.Sprintf("Cannot write %s: %v.", path, unwrapPathErr(err))).hint("Pass a path in a folder that exists and that you can write to.")
	}
	return nil
}

func (c *cmd) recordsKeyNew(path string) (map[string]any, *failure) {
	key, err := records.NewKey()
	if err != nil {
		return nil, fail(exitInternal, "internal_error", err.Error())
	}
	if f := writeNew(path, key.PrivatePEM()); f != nil {
		return nil, f
	}
	public := string(key.PublicPEM())
	return map[string]any{"action": "key new", "file": path, "keyId": key.ID(), "publicKey": public,
		"_stdoutText": public,
		"_stderr":     fmt.Sprintf("Wrote %s, key id %s. Keep it safe and backed up: without it nobody can open your records, Lens Proof included.\nPaste the public key above into the developer console, %s.\n", api.Printable(path), key.ID(), consoleURL),
	}, nil
}

func (c *cmd) recordsKeyAnswer(rf recordsFlags, orgID, keyID, challenge string) (map[string]any, *failure) {
	key, f := c.neededKey(rf)
	if f != nil {
		return nil, f
	}
	answer, err := key.AnswerChallenge(orgID, keyID, challenge)
	if err != nil {
		return nil, openFailure(err)
	}
	// The answer comes from whoever made the challenge, so it is cleaned for a terminal.
	return map[string]any{"action": "key answer", "answer": answer, "_stdoutText": api.Printable(answer) + "\n"}, nil
}

// recordInput is a record file as given: sealed, with the photo's part it belongs to, or a trace
// record.
type recordInput struct {
	sealed        bool
	photo, copied records.Record
	trace         records.Trace
}

// readRecordInput reads a trace record or a sealed record. A copy's file in the records folder holds
// only the copy, so the photo's file beside it is read too.
func readRecordInput(path string) (in recordInput, err error) {
	data, err := records.ReadFile(path)
	if err != nil {
		return in, err
	}
	var probe struct{ OrgID, Name, Key string }
	if json.Unmarshal(data, &probe) != nil || probe.OrgID == "" && probe.Name == "" {
		return in, fmt.Errorf("%s is not a trace record or a sealed record", path)
	}
	beside := func(name string, v any) error {
		data, err := records.ReadFile(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			return fmt.Errorf("%s holds only the copy, and the photo's part is not beside it: %w", path, err)
		}
		return json.Unmarshal(data, v)
	}
	if probe.OrgID != "" {
		in.sealed = true
		if err := json.Unmarshal(data, &in.copied); err != nil {
			return in, err
		}
		in.photo = in.copied
		if in.photo.Photo == "" {
			err = beside("photo.json", &in.photo)
		}
		return in, err
	}
	if probe.Key == "" {
		var photo records.PlainPhoto
		if err := beside("photo.plain.json", &photo); err != nil {
			return in, err
		}
		in.trace = records.Trace{Version: photo.Version, PhotoID: photo.PhotoID, Key: photo.Key, Picture: photo.Picture, FingerprintModel: photo.FingerprintModel, Fingerprint: photo.Fingerprint}
	}
	// The copy's own fields lie over the photo's.
	photoID := in.trace.PhotoID
	if err := json.Unmarshal(data, &in.trace); err != nil {
		return in, err
	}
	if photoID != "" && in.trace.PhotoID != photoID {
		return in, fmt.Errorf("%s and the photo's part beside it are not one record", path)
	}
	return in, nil
}

func (c *cmd) recordsSeal(rf recordsFlags, path string) (map[string]any, *failure) {
	key, f := c.neededKey(rf)
	if f != nil {
		return nil, f
	}
	if rf.keyID != "" && rf.keyID != key.ID() {
		return nil, fail(exitRefused, "record_other_key", fmt.Sprintf("--key-id is %q, and this key file is %s. Nothing was written.", rf.keyID, key.ID()))
	}
	in, err := readRecordInput(path)
	if err != nil {
		return nil, unreadable(err)
	}
	if in.sealed {
		if in.trace, err = key.OpenTrace(in.photo, in.copied); err != nil {
			return nil, openFailure(err)
		}
	}
	org := rf.org
	if org == "" {
		org = localOrg
	}
	sealed, err := key.Seal(org, in.trace, true)
	if err != nil {
		return nil, unreadable(err)
	}
	out, err := json.Marshal(sealed)
	if err != nil {
		return nil, fail(exitInternal, "internal_error", err.Error())
	}
	if f := writeNew(rf.output, out); f != nil {
		return nil, f
	}
	return map[string]any{"action": "seal", "output": rf.output, "orgId": org, "keyId": key.ID(), "photoId": sealed.PhotoID, "copyId": sealed.CopyID,
		"_stdout": rf.output, "_stderr": fmt.Sprintf("Sealed to key %s for organization %s. Wrote %s.\n", key.ID(), api.Printable(org), api.Printable(rf.output)),
	}, nil
}

func (c *cmd) recordsOpen(rf recordsFlags, path string) (map[string]any, *failure) {
	key, f := c.neededKey(rf)
	if f != nil {
		return nil, f
	}
	in, err := readRecordInput(path)
	if err == nil && !in.sealed {
		err = fmt.Errorf("%s is not sealed", path)
	}
	if err != nil {
		return nil, unreadable(err)
	}
	trace, err := key.OpenTrace(in.photo, in.copied)
	if err != nil {
		return nil, openFailure(err)
	}
	out, err := json.Marshal(trace)
	if err != nil {
		return nil, fail(exitInternal, "internal_error", err.Error())
	}
	if f := writeNew(rf.output, out); f != nil {
		return nil, f
	}
	return map[string]any{"action": "open", "output": rf.output, "photoId": in.copied.PhotoID, "copyId": in.copied.CopyID,
		"_stdout": rf.output, "_stderr": fmt.Sprintf("Wrote the trace record to %s. It is a secret: anyone who has it can trace the photo's copies.\n", api.Printable(rf.output)),
	}, nil
}

type listRow struct {
	PhotoID string `json:"photoId"`
	CopyID  string `json:"copyId,omitempty"`
	Date    string `json:"date"`
	Sealed  bool   `json:"sealed"`
	Label   string `json:"label,omitempty"`
}

func (c *cmd) recordsList(rf recordsFlags, store records.Store) (map[string]any, *failure) {
	key, f := c.recordsKey(rf)
	if f != nil {
		return nil, f
	}
	entries, err := store.List()
	if err != nil {
		return nil, storeFailure(err)
	}
	rows := []listRow{}
	unread := 0
	var text strings.Builder
	for _, e := range entries {
		row := listRow{PhotoID: e.PhotoID, CopyID: e.CopyID, Date: e.Modified.Format("2006-01-02"), Sealed: e.Sealed, Label: e.PlainLabel}
		if e.Label != nil && key != nil {
			if row.Label, err = key.OpenLabel(*e.Label); err != nil {
				unread++
			}
		}
		rows = append(rows, row)
		if text.Len() == 0 {
			fmt.Fprintf(&text, "%-32s %-32s %-10s %-6s %s\n", "PHOTO", "COPY", "DATE", "FORM", "LABEL")
		}
		form := "sealed"
		if !row.Sealed {
			form = "plain"
		}
		fmt.Fprintf(&text, "%-32s %-32s %-10s %-6s %s\n", row.PhotoID, row.CopyID, row.Date, form, api.Printable(row.Label))
	}
	if unread > 0 {
		c.note(fmt.Sprintf("%d label(s) do not open with this key file.", unread))
	}
	if len(rows) == 0 && !c.asJSON {
		c.note("No records in " + store.Dir + ".")
	}
	return map[string]any{"action": "list", "folder": store.Dir, "records": rows, "_stdoutText": text.String()}, nil
}

func (c *cmd) recordsExport(rf recordsFlags, store records.Store) (map[string]any, *failure) {
	export, plain, err := store.Export()
	if err != nil {
		return nil, storeFailure(err)
	}
	data, err := json.Marshal(export)
	if err != nil {
		return nil, fail(exitInternal, "internal_error", err.Error())
	}
	if f := writeNew(rf.output, data); f != nil {
		return nil, f
	}
	if plain > 0 {
		c.note(fmt.Sprintf("%d plain record(s) are not sealed and were left out.", plain))
	}
	return map[string]any{"action": "export", "output": rf.output, "records": len(export.Records), "labels": len(export.Labels), "plainLeftOut": plain,
		"_stdout": rf.output, "_stderr": fmt.Sprintf("Wrote %d sealed record(s) and %d sealed label(s) to %s.\n", len(export.Records), len(export.Labels), api.Printable(rf.output)),
	}, nil
}

func badPhotoID() *failure {
	return fail(exitUsage, "usage", "A photo id is 32 characters, 0 to 9 and a to f.").hint("lps records list shows them.")
}

// needsYes is the answer to a delete that cannot ask.
func needsYes() *failure {
	return fail(exitUsage, "confirmation_needed", "Deleting records cannot be undone, so it needs a yes. Nothing was deleted.").
		hint("Add --yes, or run it at a terminal without --json.")
}

func (c *cmd) recordsDelete(ctx context.Context, rf recordsFlags, store records.Store, photoID string) (map[string]any, *failure) {
	if !records.IsID(photoID) {
		return nil, badPhotoID()
	}
	found, err := store.Has(photoID)
	if err != nil {
		return nil, storeFailure(err)
	}
	if !found {
		return nil, fail(exitRefused, "record_not_found", "No records for photo "+photoID+" on this computer.").hint("lps records list shows them.")
	}
	if !rf.yes {
		if !c.env.StdinTTY || c.asJSON {
			return nil, needsYes()
		}
		fmt.Fprintf(c.stderr, "Delete every record of photo %s on this computer? Copies without a record elsewhere can no longer be traced. [y/N] ", photoID)
		if !c.saidYes(ctx) {
			return map[string]any{"action": "delete", "photoId": photoID, "deleted": false, "_stderr": "Nothing was deleted.\n"}, nil
		}
	}
	// A rotation running beside this could put a file back after it was deleted, and an import
	// could write copies whose photo's part this then takes away.
	unlock, f := c.holdStore(ctx, store, "Nothing was deleted.")
	if f != nil {
		return nil, f
	}
	defer unlock()
	deleted, err := store.Delete(photoID)
	if err != nil {
		return nil, storeFailure(err)
	}
	return map[string]any{"action": "delete", "photoId": photoID, "deleted": deleted, "_stderr": "Deleted the records of photo " + photoID + ".\n"}, nil
}

// saidYes reads one line. Ctrl-C and the time limit count as no.
func (c *cmd) saidYes(ctx context.Context) bool {
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(c.env.Stdin).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case line := <-answer:
		return (line == "y" || line == "yes") && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
