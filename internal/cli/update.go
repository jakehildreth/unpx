// Package cli — update.go implements `unpx skills update` (alias `upgrade`)
// and `unpx skills check` at parity with upstream update.ts @ 57217cf within
// the v1 fetch scope (SPEC.md Source Coverage: HTTP only, no git clone).
//
// Detection: each locked skill's source is re-fetched over HTTP and its
// skill folder re-hashed; a mismatch with the lock's computedHash means an
// update. update reinstalls (copies stay copies per the lock's mode field);
// check only reports and exits 1 when anything is outdated (upstream
// runUpdate check mode). check additionally repairs links/junctions whose
// target is missing and removes unpx-made strays (Failure Atomicity).
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/source"
	"unpx/internal/uplock"
)

// updateOptions carries the parsed update/check flags (upstream
// parseUpdateOptions).
type updateOptions struct {
	global  bool
	project bool
	yes     bool
	skills  []string // positional skill filter
}

// parseUpdateArgs parses argv for update and check.
func parseUpdateArgs(argv []string) (*updateOptions, error) {
	o := &updateOptions{}
	for _, a := range argv {
		switch a {
		case "-g", "--global":
			o.global = true
		case "-p", "--project":
			o.project = true
		case "-y", "--yes":
			o.yes = true
		default:
			if strings.HasPrefix(a, "-") {
				return nil, fmt.Errorf("unknown flag %q", a)
			}
			o.skills = append(o.skills, a)
		}
	}
	return o, nil
}

// runUpdate is the `update` entry point.
func runUpdate(argv []string, out, errOut io.Writer) int {
	return runUpdateCheck(argv, out, errOut, false)
}

// runCheck is the `check` entry point.
func runCheck(argv []string, out, errOut io.Writer) int {
	return runUpdateCheck(argv, out, errOut, true)
}

// runUpdateCheck executes update or check. In check mode nothing is
// installed; outdated skills are reported and the exit code is 1 (upstream
// reportOutdated path). check also repairs broken links and removes strays.
func runUpdateCheck(argv []string, out, errOut io.Writer, checkOnly bool) int {
	opts, err := parseUpdateArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	code, err := runUpdateFlow(opts, out, checkOnly)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return code
}

// matchesFilter reports whether name passes the positional skill filter
// (upstream matchesSkillFilter: substring, case-insensitive).
func matchesFilter(name string, filter []string) bool {
	if len(filter) == 0 {
		return true
	}
	lower := strings.ToLower(name)
	for _, f := range filter {
		if strings.Contains(lower, strings.ToLower(f)) {
			return true
		}
	}
	return false
}

// runUpdateFlow runs update/check over the resolved scope(s) and returns
// the process exit code (0 clean, 1 = outdated skills reported in check
// mode or a runtime failure surfaced per-skill).
func runUpdateFlow(opts *updateOptions, out io.Writer, checkOnly bool) (int, error) {
	scope, err := resolveUpdateScope(opts, out)
	if err != nil {
		return ExitError, err
	}

	outdated := 0
	if scope == "global" || scope == "both" {
		n, err := updateScope(true, opts, out, checkOnly)
		if err != nil {
			return ExitError, err
		}
		outdated += n
	}
	if scope == "project" || scope == "both" {
		n, err := updateScope(false, opts, out, checkOnly)
		if err != nil {
			return ExitError, err
		}
		outdated += n
	}

	if checkOnly && outdated > 0 {
		_, _ = fmt.Fprintf(out, "%d skill(s) can be updated; run unpx skills update to install\n", outdated)
		return ExitError, nil
	}
	return ExitOK, nil
}

// resolveUpdateScope picks global/project/both (upstream
// resolveUpdateScope). With -y or no TTY: project when the cwd has a
// project lock or store skills, else global. Flags win first.
func resolveUpdateScope(opts *updateOptions, _ io.Writer) (string, error) {
	if len(opts.skills) > 0 {
		switch {
		case opts.global:
			return "global", nil
		case opts.project:
			return "project", nil
		default:
			return "both", nil
		}
	}
	if opts.global && opts.project {
		return "both", nil
	}
	if opts.global {
		return "global", nil
	}
	if opts.project {
		return "project", nil
	}
	// Non-interactive default (upstream: hasProjectSkills() ? project : global).
	// unpx's prompt seam is not wired for update yet; follow the -y/non-TTY
	// path unconditionally.
	if hasProjectSkills() {
		return "project", nil
	}
	return "global", nil
}

// hasProjectSkills mirrors upstream hasProjectSkills: the project lock
// exists, or .agents/skills holds a folder with a SKILL.md.
func hasProjectSkills() bool {
	if _, err := os.Stat("unpx-lock.json"); err == nil {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(".agents", "skills"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(".agents", "skills", e.Name(), "SKILL.md")); err == nil {
			return true
		}
	}
	return false
}

// updateScope updates (or check-reports) every locked skill in one scope.
// Returns the number of skills found outdated in check mode.
func updateScope(global bool, opts *updateOptions, out io.Writer, checkOnly bool) (int, error) {
	lp, err := lockPath(global)
	if err != nil {
		return 0, err
	}
	storeDir, err := canonicalSkillsDir(global)
	if err != nil {
		return 0, err
	}

	release, err := lock.Acquire(lp)
	if err != nil {
		return 0, err
	}
	defer release()

	lk, err := lock.Read(lp)
	if err != nil {
		return 0, err
	}

	outdated := 0
	for _, name := range sortedKeys(lk) {
		if !matchesFilter(name, opts.skills) {
			continue
		}
		entry := lk.Skills[name]
		changed, newHash, fetchedRoot, cleanup, err := checkSkillForUpdate(name, entry, storeDir)
		if err != nil {
			_, _ = fmt.Fprintf(out, "  x failed to check %s: %v\n", name, err)
			continue
		}
		if cleanup != nil {
			defer cleanup()
		}
		if !changed {
			continue
		}
		if checkOnly {
			_, _ = fmt.Fprintf(out, "  ↑ %s has an update\n", name)
			outdated++
			continue
		}
		_, _ = fmt.Fprintf(out, "Updating %s…\n", name)
		agentHashes, err := reinstallSkill(name, entry, fetchedRoot, storeDir, global)
		if err != nil {
			return outdated, fmt.Errorf("update %s: %w", name, err)
		}
		entry.ComputedHash = newHash
		if entry.SourceType != string(source.TypeLocal) {
			entry.RemoteHash = newHash
		}
		entry.AgentHashes = agentHashes
		lk.Skills[name] = entry
		if err := lock.Write(lp, lk); err != nil {
			return outdated, err
		}
	}

	if checkOnly {
		if err := repairScope(lk, storeDir, global, out); err != nil {
			return outdated, err
		}
	}
	return outdated, nil
}

// checkSkillForUpdate re-fetches the skill's source and reports whether the
// content changed. Returns the new hash and the fetched skill root (valid
// until cleanup runs) so update can reinstall without a second fetch.
func checkSkillForUpdate(name string, entry lock.Entry, storeDir string) (changed bool, newHash, root string, cleanup func(), err error) {
	// Local sources have no remote to check: drift is the on-disk hash.
	if entry.SourceType == string(source.TypeLocal) {
		storePath := filepath.Join(storeDir, name)
		h, herr := computeHash(storePath)
		if herr != nil {
			// Link mode: hash the linked source.
			resolved, rerr := filepath.EvalSymlinks(storePath)
			if rerr != nil {
				return false, "", "", nil, fmt.Errorf("read local skill: %w", herr)
			}
			h, herr = computeHash(resolved)
			if herr != nil {
				return false, "", "", nil, fmt.Errorf("hash local skill: %w", herr)
			}
		}
		return h != entry.ComputedHash, h, "", nil, nil
	}

	fs, ferr := fetchSource(entry.SourceURL)
	if ferr != nil {
		fs, ferr = fetchSource(entry.Source)
	}
	if ferr != nil {
		return false, "", "", nil, ferr
	}
	if fs.result == nil {
		return false, "", "", nil, errors.New("update requires a remote source")
	}
	cl := func() { _ = os.RemoveAll(fs.result.TempDir) }

	r := fs.result.RootDir
	sub := entry.SkillPath
	if sub == "" {
		sub = fs.src.Subpath
	}
	if sub != "" {
		r = filepath.Join(r, filepath.FromSlash(sub))
		if st, serr2 := os.Stat(r); serr2 != nil || !st.IsDir() {
			cl()
			return false, "", "", nil, fmt.Errorf("skill path %q no longer in source", sub)
		}
	}

	h, herr := computeHash(r)
	if herr != nil {
		cl()
		return false, "", "", nil, herr
	}
	// Also count "store copy vanished" as needing an install.
	_, statErr := os.Stat(filepath.Join(storeDir, name, "SKILL.md"))
	changed = h != entry.ComputedHash || statErr != nil
	return changed, h, r, cl, nil
}

// reinstallSkill replaces the store entry and re-links every agent dir per
// the lock entry's recorded mode (copies stay copies).
func reinstallSkill(name string, entry lock.Entry, fetchedRoot, storeDir string, global bool) (map[string]string, error) {
	storePath := filepath.Join(storeDir, name)

	// Stage, rename into place (Failure Atomicity).
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(storeDir, ".staging-*")
	if err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := copyTreeForAdd(fetchedRoot, tmp); err != nil {
		return nil, fmt.Errorf("stage skill: %w", err)
	}
	if err := os.RemoveAll(storePath); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, storePath); err != nil {
		return nil, fmt.Errorf("rename staged skill into place: %w", err)
	}

	mode := link.ModeSymlink
	if entry.Mode == lock.ModeCopy {
		mode = link.ModeCopy
	}
	agentHashes := make(map[string]string)
	for _, agent := range entry.Agents {
		agentDir, err := agentSkillsDir(agent, global)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(agentDir, name)
		res, err := link.Install(storePath, storePath, target, mode)
		if err != nil {
			return nil, fmt.Errorf("re-link for %s: %w", agent, err)
		}
		agentHash, independent, err := hashIndependentAgentResult(res)
		if err != nil {
			return nil, fmt.Errorf("hash agent copy for %s: %w", agent, err)
		}
		if independent {
			agentHashes[agent] = agentHash
		}
	}
	if len(agentHashes) == 0 {
		return nil, nil
	}
	return agentHashes, nil
}

// upstreamOwnedNames returns the skill names the upstream locks (global or
// project) claim, so check never treats npx skills installs as strays.
func upstreamOwnedNames(global bool) (map[string]bool, error) {
	owned := map[string]bool{}
	if global {
		p, err := uplock.GlobalLockPath()
		if err != nil {
			return nil, err
		}
		f, err := uplock.ReadGlobal(p)
		if err != nil {
			return nil, err
		}
		for name := range f.Skills {
			owned[name] = true
		}
		return owned, nil
	}
	f, err := uplock.ReadProject("skills-lock.json")
	if err != nil {
		return nil, err
	}
	for name := range f.Skills {
		owned[name] = true
	}
	return owned, nil
}

// repairScope removes unpx-made strays (store folders and agent links the
// lock does not list) and re-links broken agent links/junctions whose
// target is missing (SPEC.md Failure Atomicity + M4).
func repairScope(lk *lock.File, storeDir string, global bool, out io.Writer) error {
	// The store is shared with npx skills (Decision 8): names owned by the
	// upstream locks are never strays. Read-only; errors mean "no upstream
	// skills known" only when the file is missing — anything else fails loud.
	upstreamOwned, err := upstreamOwnedNames(global)
	if err != nil {
		return err
	}

	// Store strays: folders with a SKILL.md that neither lock lists.
	entries, err := os.ReadDir(storeDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(storeDir, e.Name())
		if _, ok := lk.Skills[e.Name()]; ok {
			continue
		}
		if upstreamOwned[e.Name()] {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
			continue // not unpx-made; never touch user folders
		}
		_, _ = fmt.Fprintf(out, "  - removing stray %s\n", e.Name())
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove stray %s: %w", e.Name(), err)
		}
	}

	// Agent links: re-link when the link is broken and the store copy exists.
	for name, entry := range lk.Skills {
		storePath := filepath.Join(storeDir, name)
		if _, err := os.Stat(filepath.Join(storePath, "SKILL.md")); err != nil {
			continue // nothing to repair from; update handles the reinstall
		}
		for _, agent := range entry.Agents {
			agentDir, err := agentSkillsDir(agent, global)
			if err != nil {
				continue
			}
			target := filepath.Join(agentDir, name)
			if _, err := os.Stat(target); err == nil {
				continue // resolves fine
			}
			fi, lerr := os.Lstat(target)
			if lerr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() {
				continue // a real file we don't own; leave it
			}
			if lerr != nil && !os.IsNotExist(lerr) {
				continue
			}
			if lerr != nil && os.IsNotExist(lerr) {
				// Nothing there: not a repair, update/install creates it.
				continue
			}
			_, _ = fmt.Fprintf(out, "  + repairing link %s\n", target)
			mode := link.ModeSymlink
			if entry.Mode == lock.ModeCopy {
				mode = link.ModeCopy
			}
			if _, err := link.Install(storePath, storePath, target, mode); err != nil {
				return fmt.Errorf("repair link for %s: %w", agent, err)
			}
		}
	}
	return nil
}
