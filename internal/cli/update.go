// Package cli — update.go implements `unpx skills update` (alias `upgrade`)
// and `unpx skills check` at parity with upstream update.ts @ 57217cf within
// the v1 fetch scope (SPEC.md Source Coverage: HTTP only, no git clone).
//
// Detection compares current canonical and fetched content with independent
// schema v2 baselines. update installs routine remote updates and applies
// explicit replace/preserve resolutions; check reports every actionable state
// without changing canonical content. check additionally repairs broken
// links/junctions and removes only unpx-owned staging artifacts.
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
	"unpx/internal/prompt"
	"unpx/internal/source"
	"unpx/internal/uplock"
)

// updateOptions carries the parsed update/check flags (upstream
// parseUpdateOptions).
type updateOptions struct {
	global      bool
	project     bool
	yes         bool
	skills      []string // positional skill filter
	content     map[string]string
	contentKeys []string
	interactive bool
	picker      adoptPicker
}

type updateUsageError struct{ message string }

func (e *updateUsageError) Error() string { return e.message }

func updateUsagef(format string, args ...any) error {
	return &updateUsageError{message: fmt.Sprintf(format, args...)}
}

type updateSkillState string

const (
	updateCurrent            updateSkillState = "current"
	updateRemote             updateSkillState = "remote update"
	updateLocalDrift         updateSkillState = "local drift"
	updateContentConflict    updateSkillState = "content conflict"
	updateUnresolvedBaseline updateSkillState = "unresolved baseline"
)

type updateInspection struct {
	state           updateSkillState
	currentHash     string
	remoteHash      string
	fetchedRoot     string
	cleanup         func()
	reconcile       bool
	canonicalAbsent bool
}

// parseUpdateArgs parses argv for update and check.
func parseUpdateArgs(argv []string) (*updateOptions, error) {
	o := &updateOptions{content: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "-g", "--global":
			o.global = true
		case "-p", "--project":
			o.project = true
		case "-y", "--yes":
			o.yes = true
		case "--content":
			if i+1 == len(argv) {
				return nil, errors.New("--content requires a value")
			}
			i++
			if err := o.addContent(argv[i]); err != nil {
				return nil, err
			}
		default:
			if strings.HasPrefix(a, "--content=") {
				if err := o.addContent(strings.TrimPrefix(a, "--content=")); err != nil {
					return nil, err
				}
				continue
			}
			if strings.HasPrefix(a, "-") {
				return nil, fmt.Errorf("unknown flag %q", a)
			}
			o.skills = append(o.skills, a)
		}
	}
	return o, nil
}

func (o *updateOptions) addContent(assignment string) error {
	key, resolution, ok := strings.Cut(assignment, "=")
	if !ok || key == "" || resolution != "replace" && resolution != "preserve" {
		return fmt.Errorf("invalid --content assignment %q; use <skill>=<replace|preserve>", assignment)
	}
	if _, exists := o.content[key]; exists {
		return fmt.Errorf("duplicate --content assignment for %q", key)
	}
	o.content[key] = resolution
	o.contentKeys = append(o.contentKeys, key)
	return nil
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
	if checkOnly && len(opts.content) > 0 {
		_, _ = fmt.Fprintln(errOut, "--content is only valid for update")
		return ExitUsage
	}
	opts.interactive, opts.picker = adoptInteraction()
	code, err := runUpdateFlow(opts, out, checkOnly)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		var usage *updateUsageError
		if errors.As(err, &usage) {
			return ExitUsage
		}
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
	var globals []bool
	if scope == "global" || scope == "both" {
		globals = append(globals, true)
	}
	if scope == "project" || scope == "both" {
		globals = append(globals, false)
	}
	plans := make([]*updateScopePlan, 0, len(globals))
	for _, global := range globals {
		plan, err := prepareUpdateScope(global, opts)
		if err != nil {
			return ExitError, err
		}
		plans = append(plans, plan)
		defer plan.cleanup()
	}
	if !checkOnly {
		if err := resolveUpdateWorks(opts, plans); err != nil {
			return ExitError, err
		}
	}

	actionable, failed := 0, 0
	for _, plan := range plans {
		n, f, err := plan.execute(out, checkOnly)
		if err != nil {
			return ExitError, err
		}
		actionable += n
		failed += f
	}
	if checkOnly && actionable+failed > 0 {
		_, _ = fmt.Fprintf(out, "%d skill(s) can be updated; run unpx skills update to install\n", actionable+failed)
		return ExitError, nil
	}
	if failed > 0 {
		return ExitError, nil
	}
	return ExitOK, nil
}

// resolveUpdateScope picks global/project/both (upstream
// resolveUpdateScope). With -y or no TTY: project when the cwd has a
// project lock or store skills, else global. Flags win first.
func resolveUpdateScope(opts *updateOptions, _ io.Writer) (string, error) {
	if opts.global && opts.project {
		return "both", nil
	}
	if opts.global {
		return "global", nil
	}
	if opts.project {
		return "project", nil
	}
	if len(opts.skills) > 0 {
		return "both", nil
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

type updateScopePlan struct {
	global   bool
	lockPath string
	storeDir string
	lock     *lock.File
	release  func()
	selected map[string]bool
	works    []updateWork
	failures []updateFailure
	cleanups []func()
}

type updateFailure struct {
	name string
	err  error
}

type updateWork struct {
	name       string
	entry      lock.Entry
	inspection *updateInspection
	resolution string
}

func prepareUpdateScope(global bool, opts *updateOptions) (*updateScopePlan, error) {
	lp, err := lockPath(global)
	if err != nil {
		return nil, err
	}
	storeDir, err := canonicalSkillsDir(global)
	if err != nil {
		return nil, err
	}
	release, err := lock.Acquire(lp)
	if err != nil {
		return nil, err
	}
	lk, err := lock.Read(lp)
	if err != nil {
		release()
		return nil, err
	}
	plan := &updateScopePlan{
		global: global, lockPath: lp, storeDir: storeDir, lock: lk, release: release,
		selected: map[string]bool{},
	}
	for _, name := range sortedKeys(lk) {
		if !matchesFilter(name, opts.skills) {
			continue
		}
		plan.selected[name] = true
		entry := lk.Skills[name]
		inspection, err := inspectSkillForUpdate(name, entry, storeDir)
		if err != nil {
			plan.failures = append(plan.failures, updateFailure{name: name, err: err})
			continue
		}
		if inspection.cleanup != nil {
			plan.cleanups = append(plan.cleanups, inspection.cleanup)
		}
		if inspection.reconcile || inspection.state != updateCurrent {
			plan.works = append(plan.works, updateWork{name: name, entry: entry, inspection: inspection})
		}
	}
	return plan, nil
}

func (p *updateScopePlan) cleanup() {
	for _, cleanup := range p.cleanups {
		cleanup()
	}
	p.release()
}

func (p *updateScopePlan) execute(out io.Writer, checkOnly bool) (int, int, error) {
	actionable := 0
	for _, failure := range p.failures {
		_, _ = fmt.Fprintf(out, "  x failed to check %s: %v\n", failure.name, failure.err)
	}
	failed := len(p.failures)
	for _, work := range p.works {
		entry := work.entry
		inspection := work.inspection
		if !checkOnly || inspection.reconcile {
			if err := guardUpdateWork(&work, p.storeDir, updateAction(checkOnly)); err != nil {
				_, _ = fmt.Fprintf(out, "  x failed to %s %s: %v\n", updateAction(checkOnly), work.name, err)
				failed++
				continue
			}
		}
		if checkOnly {
			if inspection.reconcile {
				entry.ComputedHash = inspection.currentHash
				if entry.SourceType != string(source.TypeLocal) {
					entry.RemoteHash = inspection.remoteHash
				}
				p.lock.Skills[work.name] = entry
				if err := lock.Write(p.lockPath, p.lock); err != nil {
					return actionable, failed, err
				}
				continue
			}
			switch inspection.state {
			case updateRemote:
				_, _ = fmt.Fprintf(out, "  ↑ %s has an update (remote update)\n", work.name)
			case updateLocalDrift:
				_, _ = fmt.Fprintf(out, "  ! %s has local drift\n", work.name)
			case updateContentConflict:
				_, _ = fmt.Fprintf(out, "  ! %s has a content conflict\n", work.name)
			case updateUnresolvedBaseline:
				_, _ = fmt.Fprintf(out, "  ! %s has an unresolved baseline\n", work.name)
			}
			actionable++
			continue
		}

		if inspection.reconcile || work.resolution == "preserve" {
			entry.ComputedHash = inspection.currentHash
			if entry.SourceType != string(source.TypeLocal) {
				entry.RemoteHash = inspection.remoteHash
			}
		} else {
			_, _ = fmt.Fprintf(out, "Updating %s…\n", work.name)
			agentHashes, err := reinstallSkill(&work, p.storeDir, p.global, nil)
			if err != nil {
				_, _ = fmt.Fprintf(out, "  x failed to update %s: %v\n", work.name, err)
				failed++
				continue
			}
			entry.ComputedHash = inspection.remoteHash
			entry.RemoteHash = inspection.remoteHash
			entry.AgentHashes = agentHashes
		}
		p.lock.Skills[work.name] = entry
		if err := lock.Write(p.lockPath, p.lock); err != nil {
			return actionable, failed, err
		}
	}
	if checkOnly {
		if err := repairScope(p.lock, p.storeDir, p.global, out); err != nil {
			return actionable, failed, err
		}
	}
	return actionable, failed, nil
}

func resolveUpdateWorks(opts *updateOptions, plans []*updateScopePlan) error {
	type target struct {
		plan *updateScopePlan
		work *updateWork
	}
	targets := map[string][]target{}
	for _, plan := range plans {
		byName := make(map[string]*updateWork, len(plan.works))
		for i := range plan.works {
			byName[plan.works[i].name] = &plan.works[i]
		}
		for name := range plan.selected {
			targets[name] = append(targets[name], target{plan: plan, work: byName[name]})
		}
	}

	assigned := map[*updateWork]bool{}
	for _, key := range opts.contentKeys {
		resolution := opts.content[key]
		scope, name, qualified := strings.Cut(key, ":")
		var candidates []target
		if qualified {
			if scope != "global" && scope != "project" || name == "" || strings.Contains(name, ":") {
				return updateUsagef("unknown skill key %q for --content", key)
			}
			for _, candidate := range targets[name] {
				if candidate.plan.scope() == scope {
					candidates = append(candidates, candidate)
				}
			}
		} else {
			name = key
			candidates = targets[name]
			if len(candidates) > 1 {
				return updateUsagef("skill key %q is ambiguous; use global:%s or project:%s", key, name, name)
			}
		}
		if len(candidates) != 1 {
			return updateUsagef("unknown skill key %q for --content", key)
		}
		work := candidates[0].work
		if work == nil || !updateNeedsResolution(work.entry, work.inspection) {
			return updateUsagef("--content is not applicable to %q", key)
		}
		if assigned[work] {
			return updateUsagef("duplicate --content assignment for %q", key)
		}
		if err := validateUpdateResolution(work, resolution); err != nil {
			return updateUsagef("--content is not applicable to %q: %v", key, err)
		}
		work.resolution = resolution
		assigned[work] = true
	}

	for _, plan := range plans {
		for i := range plan.works {
			work := &plan.works[i]
			if !updateNeedsResolution(work.entry, work.inspection) || work.resolution != "" {
				continue
			}
			if !opts.interactive {
				return updateUsagef("update requires --content %s=<replace|preserve> for %q", work.name, work.name)
			}
			choice, err := opts.picker.Select("content resolution for "+work.name, []prompt.Option{
				{Value: "replace", Label: "replace with remote content"},
				{Value: "preserve", Label: "preserve local content"},
			})
			if err != nil {
				return fmt.Errorf("content resolution for %s: %w", work.name, err)
			}
			if err := validateUpdateResolution(work, choice); err != nil {
				return fmt.Errorf("content resolution for %s: %w", work.name, err)
			}
			work.resolution = choice
		}
	}
	return nil
}

func validateUpdateResolution(work *updateWork, resolution string) error {
	if resolution != "replace" && resolution != "preserve" {
		return fmt.Errorf("unknown resolution %q", resolution)
	}
	if resolution == "replace" && work.entry.SourceType == string(source.TypeLocal) {
		return errors.New("local source has no remote content")
	}
	if resolution == "preserve" && work.inspection.currentHash == "" {
		return errors.New("canonical content is unavailable")
	}
	return nil
}

func (p *updateScopePlan) scope() string {
	if p.global {
		return "global"
	}
	return "project"
}

func updateAction(checkOnly bool) string {
	if checkOnly {
		return "check"
	}
	return "update"
}

func guardUpdateWork(work *updateWork, storeDir, action string) error {
	changed, err := refreshUpdateWork(work, storeDir)
	if err != nil {
		return err
	}
	if changed && !work.inspection.reconcile && work.resolution != "preserve" {
		return fmt.Errorf("canonical content changed during %s; rerun", action)
	}
	return nil
}

// refreshUpdateWork rehashes and reclassifies canonical content before an
// acknowledgment and again after staging immediately before replacement.
func refreshUpdateWork(work *updateWork, storeDir string) (bool, error) {
	currentHash, hashErr := hashCanonicalSkill(storeDir, work.name)
	_, lstatErr := os.Lstat(filepath.Join(storeDir, work.name))
	physicallyAbsent := errors.Is(lstatErr, os.ErrNotExist)
	if lstatErr != nil && !physicallyAbsent {
		return false, fmt.Errorf("inspect canonical path: %w", lstatErr)
	}
	if hashErr != nil && !errors.Is(hashErr, os.ErrNotExist) {
		return false, fmt.Errorf("rehash canonical content: %w", hashErr)
	}
	inspection := work.inspection
	if physicallyAbsent {
		if work.resolution == "preserve" {
			return false, fmt.Errorf("canonical content is unavailable: %w", os.ErrNotExist)
		}
		if inspection.canonicalAbsent && work.resolution == "replace" {
			return false, nil
		}
		if inspection.canonicalAbsent {
			return false, fmt.Errorf("canonical content is unavailable: %w", os.ErrNotExist)
		}
		inspection.canonicalAbsent = true
		inspection.currentHash = ""
		if work.entry.SourceType == string(source.TypeLocal) {
			classifyLocalContent(work.entry, inspection)
		} else {
			classifyRemoteContent(work.entry, inspection, os.ErrNotExist)
		}
		return true, nil
	}
	if hashErr != nil {
		return false, fmt.Errorf("rehash canonical content: %w", hashErr)
	}
	if currentHash == inspection.currentHash && !inspection.canonicalAbsent {
		return false, nil
	}
	inspection.canonicalAbsent = false
	inspection.currentHash = currentHash
	if work.entry.SourceType == string(source.TypeLocal) {
		classifyLocalContent(work.entry, inspection)
	} else {
		classifyRemoteContent(work.entry, inspection, nil)
	}
	return true, nil
}

func updateNeedsResolution(entry lock.Entry, inspection *updateInspection) bool {
	if inspection.state == updateLocalDrift || inspection.state == updateContentConflict || inspection.state == updateUnresolvedBaseline {
		return true
	}
	return inspection.state == updateRemote && entry.ComputedHash != entry.RemoteHash
}

func hashCanonicalSkill(storeDir, name string) (string, error) {
	storePath := filepath.Join(storeDir, name)
	currentHash, err := computeHash(storePath)
	if err == nil {
		return currentHash, nil
	}
	resolved, resolveErr := filepath.EvalSymlinks(storePath)
	if resolveErr != nil {
		return "", err
	}
	return computeHash(resolved)
}

func classifyLocalContent(entry lock.Entry, inspection *updateInspection) {
	inspection.state = updateCurrent
	inspection.reconcile = false
	if entry.ComputedHash == "" {
		inspection.state = updateUnresolvedBaseline
	} else if inspection.currentHash != entry.ComputedHash {
		inspection.state = updateLocalDrift
	}
}

func classifyRemoteContent(entry lock.Entry, inspection *updateInspection, currentErr error) {
	inspection.state = updateCurrent
	inspection.reconcile = false
	if entry.ComputedHash == "" || entry.RemoteHash == "" {
		if currentErr == nil && inspection.currentHash == inspection.remoteHash {
			inspection.reconcile = true
		} else {
			inspection.state = updateUnresolvedBaseline
		}
		return
	}
	localDrift := currentErr != nil || inspection.currentHash != entry.ComputedHash
	remoteUpdate := inspection.remoteHash != entry.RemoteHash
	switch {
	case localDrift && remoteUpdate:
		inspection.state = updateContentConflict
	case localDrift:
		inspection.state = updateLocalDrift
	case remoteUpdate:
		inspection.state = updateRemote
	}
}

// inspectSkillForUpdate hashes canonical and fetched content once and
// classifies their differences against the independent schema v2 baselines.
func inspectSkillForUpdate(name string, entry lock.Entry, storeDir string) (*updateInspection, error) {
	inspection := &updateInspection{state: updateCurrent}
	currentHash, currentErr := hashCanonicalSkill(storeDir, name)
	inspection.currentHash = currentHash
	_, lstatErr := os.Lstat(filepath.Join(storeDir, name))
	inspection.canonicalAbsent = errors.Is(lstatErr, os.ErrNotExist)

	if entry.SourceType == string(source.TypeLocal) {
		if currentErr != nil {
			return nil, fmt.Errorf("hash local skill: %w", currentErr)
		}
		classifyLocalContent(entry, inspection)
		return inspection, nil
	}

	fs, err := fetchSource(entry.SourceURL)
	if err != nil {
		fs, err = fetchSource(entry.Source)
	}
	if err != nil {
		return nil, err
	}
	if fs.result == nil {
		return nil, errors.New("update requires a remote source")
	}
	inspection.cleanup = func() { _ = os.RemoveAll(fs.result.TempDir) }

	root, err := filepath.EvalSymlinks(fs.result.RootDir)
	if err != nil {
		inspection.cleanup()
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		inspection.cleanup()
		return nil, err
	}
	sub := entry.SkillPath
	if sub == "" {
		sub = fs.src.Subpath
	}
	if sub != "" {
		resolved, ok := realPathWithinRoot(root, filepath.Join(root, filepath.FromSlash(sub)))
		if !ok {
			inspection.cleanup()
			return nil, fmt.Errorf("skill path %q escapes fetched source", sub)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			inspection.cleanup()
			return nil, fmt.Errorf("skill path %q no longer in source", sub)
		}
		if !info.IsDir() {
			resolved, ok = realPathWithinRoot(root, filepath.Dir(resolved))
			if !ok {
				inspection.cleanup()
				return nil, fmt.Errorf("skill path %q escapes fetched source", sub)
			}
		}
		root = resolved
	}

	remoteHash, err := computeHash(root)
	if err != nil {
		inspection.cleanup()
		return nil, err
	}
	inspection.remoteHash = remoteHash
	inspection.fetchedRoot = root
	if (entry.ComputedHash == "" || entry.RemoteHash == "") && currentErr != nil {
		inspection.cleanup()
		return nil, fmt.Errorf("canonical content is unavailable: %w", currentErr)
	}
	classifyRemoteContent(entry, inspection, currentErr)
	return inspection, nil
}

// reinstallSkill stages first, then guards canonical content immediately
// before deletion. afterStaging is the deterministic concurrent-edit seam.
func reinstallSkill(work *updateWork, storeDir string, global bool, afterStaging func() error) (map[string]string, error) {
	name := work.name
	entry := work.entry
	storePath := filepath.Join(storeDir, name)

	tmp, err := stageSkillForInstall(work.inspection.fetchedRoot, storeDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if afterStaging != nil {
		if err := afterStaging(); err != nil {
			return nil, err
		}
	}
	if err := guardUpdateWork(work, storeDir, "update"); err != nil {
		return nil, err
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

// upstreamOwnedNames returns skills owned by the shared store's upstream locks.
func upstreamOwnedNames(global bool) (map[string]bool, error) {
	owned := map[string]bool{}
	if global {
		path, err := uplock.GlobalLockPath()
		if err != nil {
			return nil, err
		}
		file, err := uplock.ReadGlobal(path)
		if err != nil {
			return nil, err
		}
		for name := range file.Skills {
			owned[name] = true
		}
		return owned, nil
	}
	file, err := uplock.ReadProject("skills-lock.json")
	if err != nil {
		return nil, err
	}
	for name := range file.Skills {
		owned[name] = true
	}
	return owned, nil
}

// provableIncompleteStaging requires both unpx's interrupted-copy marker and
// the absence of a valid skill. A staging-like directory name proves neither.
func provableIncompleteStaging(dir string) bool {
	valid, _, err := inspectAdoptCanonical(dir)
	if err != nil || valid {
		return false
	}
	marker, err := os.ReadFile(dir + stagingMarkerName)
	return err == nil && string(marker) == stagingMarkerContent
}

// repairScope removes only provably unpx-owned incomplete staging artifacts
// and re-links broken agent links/junctions whose target is missing.
func repairScope(lk *lock.File, storeDir string, global bool, out io.Writer) error {
	upstreamOwned, err := upstreamOwnedNames(global)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(storeDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), ".staging-") || upstreamOwned[e.Name()] {
			continue
		}
		dir := filepath.Join(storeDir, e.Name())
		if !provableIncompleteStaging(dir) {
			continue
		}
		_, _ = fmt.Fprintf(out, "  - removing incomplete staging %s\n", e.Name())
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove incomplete staging %s: %w", e.Name(), err)
		}
		if err := os.Remove(dir + stagingMarkerName); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove staging metadata for %s: %w", e.Name(), err)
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
