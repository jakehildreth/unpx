// Package cli — import.go implements `unpx skills import` (SPEC.md M6):
// copies entries from the upstream locks (global v3, project v1/v2) into the
// unpx lock. Import never moves or rewrites skill files, never writes
// upstream files, and an unknown upstream schema version is a clear error
// (uplock readers already refuse unknown versions loudly). Import is
// idempotent: a second run changes nothing.
package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/uplock"
)

// importOptions carries the parsed import flags.
type importOptions struct {
	global  bool
	project bool
	yes     bool
}

// parseImportArgs parses argv for import.
func parseImportArgs(argv []string) (*importOptions, error) {
	o := &importOptions{}
	for _, a := range argv {
		switch a {
		case "-g", "--global":
			o.global = true
		case "-p", "--project":
			o.project = true
		case "-y", "--yes":
			o.yes = true
		default:
			return nil, fmt.Errorf("unknown flag %q", a)
		}
	}
	return o, nil
}

// runImport is the `import` entry point.
func runImport(argv []string, out, errOut io.Writer) int {
	opts, err := parseImportArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	if err := runImportFlow(opts, out); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return ExitOK
}

// runImportFlow imports the upstream locks for the selected scope(s).
// Neither flag imports both scopes (import is safe to run any time).
func runImportFlow(opts *importOptions, out io.Writer) error {
	both := !opts.global && !opts.project
	if opts.global || both {
		if err := importGlobal(out); err != nil {
			return err
		}
		if err := importProject(out); err != nil {
			return err
		}
	}
	return nil
}

// importGlobal copies upstream global-lock entries into the unpx global lock.
func importGlobal(out io.Writer) error {
	upPath, err := uplock.GlobalLockPath()
	if err != nil {
		return err
	}
	up, err := uplock.ReadGlobal(upPath)
	if err != nil {
		return err
	}
	if len(up.Skills) == 0 {
		return nil
	}

	lp, err := lockPath(true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
		return err
	}
	release, err := lock.Acquire(lp)
	if err != nil {
		return err
	}
	defer release()

	lk, err := lock.Read(lp)
	if err != nil {
		return err
	}
	n := 0
	for name, e := range up.Skills {
		if _, ok := lk.Skills[name]; ok {
			continue // unpx already owns this name; never overwrite
		}
		lk.Skills[name] = lock.Entry{
			Source:       e.Source,
			SourceURL:    e.SourceURL,
			SourceType:   e.SourceType,
			Ref:          e.Ref,
			Commit:       e.Commit,
			SkillPath:    e.SkillPath,
			SkillName:    e.SkillName,
			ComputedHash: e.SkillFolderHash,
			InstallMode:  e.InstallMode,
			Mode:         upstreamMode(e.InstallMode, e.SourceType),
		}
		n++
	}
	if n > 0 {
		if err := lock.Write(lp, lk); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(out, "imported %d global skill(s)\n", n)
	return nil
}

// importProject copies upstream project-lock entries into the unpx project
// lock (v1 entries arrive via the reader's in-memory migration view).
func importProject(out io.Writer) error {
	up, err := uplock.ReadProject("skills-lock.json")
	if err != nil {
		return err
	}
	if len(up.Skills) == 0 {
		return nil
	}

	lp, err := lockPath(false)
	if err != nil {
		return err
	}
	release, err := lock.Acquire(lp)
	if err != nil {
		return err
	}
	defer release()

	lk, err := lock.Read(lp)
	if err != nil {
		return err
	}
	n := 0
	for name, e := range up.Skills {
		if _, ok := lk.Skills[name]; ok {
			continue
		}
		lk.Skills[name] = lock.Entry{
			Source:       e.Source,
			SourceURL:    e.SourceURL,
			SourceType:   e.SourceType,
			Ref:          e.Ref,
			Commit:       e.Commit,
			SkillPath:    e.SkillPath,
			SkillName:    e.SkillName,
			ComputedHash: e.ComputedHash,
			InstallMode:  e.InstallMode,
			Mode:         upstreamMode(e.InstallMode, e.SourceType),
		}
		n++
	}
	if n > 0 {
		if err := lock.Write(lp, lk); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(out, "imported %d project skill(s)\n", n)
	return nil
}

// upstreamMode maps upstream's installMode onto the unpx lock's mode field:
// local sources default to link, copy stays copy, everything else is the
// platform default (symlink/junction decided at install time).
func upstreamMode(installMode, sourceType string) lock.Mode {
	if sourceType == "local" {
		return lock.ModeLink
	}
	if installMode == string(link.ModeCopy) {
		return lock.ModeCopy
	}
	return lock.ModeSymlink
}
