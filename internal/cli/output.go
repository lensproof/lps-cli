package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pendingOutput is a temp file opened next to the final path before any request is sent,
// so an output that cannot be written is found before a signature is spent. commit writes
// the bytes, syncs them, and moves them into place in one step, so the final path holds
// either nothing or the whole file.
type pendingOutput struct {
	tmp   *os.File
	final string
	force bool
	mode  fs.FileMode
}

// flag is the one that set final, which the hints name.
func prepareOutput(input, final, flag string, force bool) (*pendingOutput, *failure) {
	if same(input, final) {
		return nil, fail(exitRefused, "output_is_input", "The output path is the input file. The CLI never overwrites the file it signs.").
			hint("Pass a different path with " + flag + ".")
	}
	fi, err := os.Lstat(final)
	if err == nil && fi.IsDir() {
		return nil, fail(exitRefused, "output_unwritable", final+" is a folder. Nothing was sent.").
			hint("Pass the path of a file, with " + flag + ".")
	}
	if err == nil && !force {
		return nil, fail(exitRefused, "output_exists", final+" already exists. Nothing was sent.").
			hint("Pass a different path with " + flag + ", or add --force to replace it.")
	}
	tmp, err := os.CreateTemp(filepath.Dir(final), ".lps-*.tmp")
	if err != nil {
		return nil, fail(exitRefused, "output_unwritable", fmt.Sprintf("Cannot write to %s: %v. Nothing was sent.", filepath.Dir(final), unwrapPathErr(err))).
			hint("Pass a path in a folder that exists and that you can write to, with " + flag + ".")
	}
	// The output takes the input's permission bits, so a private input stays private, minus
	// what the umask takes away, so it never has more access than a new file would.
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(input); err == nil {
		mode = fi.Mode().Perm() & 0o666 &^ umask()
	}
	return &pendingOutput{tmp: tmp, final: final, force: force, mode: mode}, nil
}

func (p *pendingOutput) abort() {
	p.tmp.Close()
	os.Remove(p.tmp.Name())
}

func (p *pendingOutput) commit(data []byte) error {
	defer os.Remove(p.tmp.Name())
	if _, err := p.tmp.Write(data); err != nil {
		p.tmp.Close()
		return err
	}
	if err := p.tmp.Chmod(p.mode); err != nil {
		p.tmp.Close()
		return err
	}
	if err := p.tmp.Sync(); err != nil {
		p.tmp.Close()
		return err
	}
	if err := p.tmp.Close(); err != nil {
		return err
	}
	if p.force {
		if err := os.Rename(p.tmp.Name(), p.final); err != nil {
			return err
		}
	} else if err := os.Link(p.tmp.Name(), p.final); err != nil {
		// A hard link refuses to replace a file that appeared since prepareOutput. Some file
		// systems have no hard links, so fall back to a check and a rename there.
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s appeared while signing, and the CLI does not replace it without --force", p.final)
		}
		if _, statErr := os.Lstat(p.final); statErr == nil {
			return fmt.Errorf("%s appeared while signing, and the CLI does not replace it without --force", p.final)
		}
		if err := os.Rename(p.tmp.Name(), p.final); err != nil {
			return err
		}
	}
	if dir, err := os.Open(filepath.Dir(p.final)); err == nil {
		dir.Sync()
		dir.Close()
	}
	return nil
}

func same(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil && errB == nil && absA == absB {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// defaultOutputName follows the project's file naming rule, YYYY-MM-DD_<name>, and uses the
// extension of the type the bytes really are.
func defaultOutputName(input, ext string, now time.Time) string {
	base := filepath.Base(input)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	return now.Format("2006-01-02") + "_" + stem + "-signed." + ext
}

func resolveOutput(input, flagOut, ext string, now time.Time) string {
	name := defaultOutputName(input, ext, now)
	if flagOut == "" {
		return filepath.Join(filepath.Dir(input), name)
	}
	if info, err := os.Stat(flagOut); err == nil && info.IsDir() {
		return filepath.Join(flagOut, name)
	}
	return flagOut
}
