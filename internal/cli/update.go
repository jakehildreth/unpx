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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/source"
	"unpx/internal/uplock"
)

// updateOptions carries the parsed update/check flags (upstream
// parseUpdateOptions).
var (
	updateAgentCopyRename  = os.Rename
	updateAgentLinkInstall = link.Install
)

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

type updateAgentState string

const (
	updateAgentCurrent    updateAgentState = "current"
	updateAgentDrift      updateAgentState = "agent-copy drift"
	updateAgentUnresolved updateAgentState = "unresolved agent-copy baseline"
	updateAgentPending    updateAgentState = "pending agent-copy refresh"
)

type updateAgentCopy struct {
	agent       string
	path        string
	currentHash string
	baseline    string
	state       updateAgentState
	reconcile   bool
	resolution  string
}

type updateInspection struct {
	state           updateSkillState
	currentHash     string
	remoteHash      string
	fetchedRoot     string
	cleanup         func()
	reconcile       bool
	canonicalAbsent bool
	agentCopies     map[string]*updateAgentCopy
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
		inspection.agentCopies, err = inspectUpdateAgentCopies(name, entry, storeDir, global, inspection.currentHash)
		if err != nil {
			plan.failures = append(plan.failures, updateFailure{name: name, err: err})
			continue
		}
		if inspection.reconcile || inspection.state != updateCurrent || agentCopiesNeedWork(entry, inspection.agentCopies) {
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
			dirty := inspection.reconcile
			workActionable := false
			if inspection.reconcile {
				entry.ComputedHash = inspection.currentHash
				if entry.SourceType != string(source.TypeLocal) {
					entry.RemoteHash = inspection.remoteHash
				}
			}
			switch inspection.state {
			case updateRemote:
				_, _ = fmt.Fprintf(out, "  ↑ %s has an update (remote update)\n", work.name)
				workActionable = true
			case updateLocalDrift:
				_, _ = fmt.Fprintf(out, "  ! %s has local drift\n", work.name)
				workActionable = true
			case updateContentConflict:
				_, _ = fmt.Fprintf(out, "  ! %s has a content conflict\n", work.name)
				workActionable = true
			case updateUnresolvedBaseline:
				_, _ = fmt.Fprintf(out, "  ! %s has an unresolved baseline\n", work.name)
				workActionable = true
			}
			agentHashes := checkedUpdateAgentHashes(inspection.agentCopies)
			for _, agent := range sortedUpdateAgentKeys(inspection.agentCopies) {
				agentCopy := inspection.agentCopies[agent]
				switch agentCopy.state {
				case updateAgentDrift:
					_, _ = fmt.Fprintf(out, "  ! %s@%s has agent-copy drift\n", work.name, agent)
					workActionable = true
				case updateAgentUnresolved:
					_, _ = fmt.Fprintf(out, "  ! %s@%s has an unresolved agent-copy baseline\n", work.name, agent)
					workActionable = true
				case updateAgentPending:
					_, _ = fmt.Fprintf(out, "  ! %s@%s has a pending agent-copy refresh\n", work.name, agent)
					workActionable = true
				}
			}
			for _, agent := range entry.PendingAgentLinks {
				_, _ = fmt.Fprintf(out, "  ! %s@%s has a pending link repair\n", work.name, agent)
				workActionable = true
			}
			if workActionable {
				actionable++
			}
			if !maps.Equal(entry.AgentHashes, agentHashes) {
				entry.AgentHashes = agentHashes
				dirty = true
			}
			if dirty {
				p.lock.Skills[work.name] = entry
				if err := lock.Write(p.lockPath, p.lock); err != nil {
					return actionable, failed, err
				}
			}
			continue
		}

		canonicalReplaced := false
		if inspection.reconcile || work.resolution == "preserve" {
			entry.ComputedHash = inspection.currentHash
			if entry.SourceType != string(source.TypeLocal) {
				entry.RemoteHash = inspection.remoteHash
			}
		} else if inspection.state != updateCurrent {
			_, _ = fmt.Fprintf(out, "Updating %s…\n", work.name)
			if err := reinstallSkill(&work, p.storeDir, nil); err != nil {
				_, _ = fmt.Fprintf(out, "  x failed to update %s: %v\n", work.name, err)
				failed++
				continue
			}
			canonicalReplaced = true
			inspection.currentHash = inspection.remoteHash
			entry.ComputedHash = inspection.remoteHash
			entry.RemoteHash = inspection.remoteHash
		}
		linkHashes, pendingAgentLinks, linkFailures := repairUpdateAgentLinks(&work, p.storeDir, p.global, canonicalReplaced, out)
		agentHashes, pendingAgentCopies, agentFailures := applyUpdateAgentCopies(&work, p.storeDir, canonicalReplaced, out)
		if len(linkHashes) > 0 {
			if agentHashes == nil {
				agentHashes = map[string]string{}
			}
			maps.Copy(agentHashes, linkHashes)
		}
		entry.AgentHashes = agentHashes
		entry.PendingAgentCopies = pendingAgentCopies
		entry.PendingAgentLinks = pendingAgentLinks
		failed += linkFailures + agentFailures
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

func inspectUpdateAgentCopies(name string, entry lock.Entry, storeDir string, global bool, canonicalHash string) (map[string]*updateAgentCopy, error) {
	copies := map[string]*updateAgentCopy{}
	canonicalInfo, err := os.Stat(filepath.Join(storeDir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat canonical content for %s: %w", name, err)
	}
	for _, agent := range entry.Agents {
		agentDir, err := agentSkillsDir(agent, global)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(agentDir, name)
		baseline := entry.AgentHashes[agent]
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if slices.Contains(entry.PendingAgentCopies, agent) && baseline != "" {
				copies[agent] = &updateAgentCopy{agent: agent, path: path, baseline: baseline, state: updateAgentPending}
				continue
			}
			if baseline != "" || entry.Mode == lock.ModeCopy {
				return nil, fmt.Errorf("agent copy for %s@%s is unavailable: %w", name, agent, err)
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect agent copy for %s@%s: %w", name, agent, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		agentInfo, err := os.Stat(path)
		if err != nil {
			if entry.Mode == lock.ModeJunction && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("stat agent copy for %s@%s: %w", name, agent, err)
		}
		if canonicalInfo != nil && os.SameFile(canonicalInfo, agentInfo) {
			continue
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("agent copy for %s@%s is not a directory", name, agent)
		}
		currentHash, err := computeHash(path)
		if err != nil {
			return nil, fmt.Errorf("hash agent copy for %s@%s: %w", name, agent, err)
		}
		agentCopy := &updateAgentCopy{agent: agent, path: path, currentHash: currentHash, baseline: baseline, state: updateAgentCurrent}
		switch {
		case slices.Contains(entry.PendingAgentCopies, agent) && baseline != "" && currentHash == baseline:
			agentCopy.state = updateAgentPending
		case baseline == "" && canonicalHash != "" && currentHash == canonicalHash:
			agentCopy.reconcile = true
		case baseline == "":
			agentCopy.state = updateAgentUnresolved
		case currentHash != baseline:
			agentCopy.state = updateAgentDrift
		}
		copies[agent] = agentCopy
	}
	return copies, nil
}

func agentCopiesNeedWork(entry lock.Entry, copies map[string]*updateAgentCopy) bool {
	if len(entry.PendingAgentLinks) > 0 {
		return true
	}
	if len(entry.AgentHashes) != len(copies) {
		return true
	}
	for agent, agentCopy := range copies {
		if _, ok := entry.AgentHashes[agent]; !ok || agentCopy.state != updateAgentCurrent || agentCopy.reconcile {
			return true
		}
	}
	return false
}

func checkedUpdateAgentHashes(copies map[string]*updateAgentCopy) map[string]string {
	hashes := map[string]string{}
	for agent, agentCopy := range copies {
		switch agentCopy.state {
		case updateAgentCurrent, updateAgentPending:
			if agentCopy.baseline != "" {
				hashes[agent] = agentCopy.baseline
			} else if agentCopy.reconcile {
				hashes[agent] = agentCopy.currentHash
			}
		case updateAgentDrift:
			if agentCopy.baseline != "" {
				hashes[agent] = agentCopy.baseline
			}
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	return hashes
}

func sortedUpdateAgentKeys(copies map[string]*updateAgentCopy) []string {
	keys := make([]string, 0, len(copies))
	for agent := range copies {
		keys = append(keys, agent)
	}
	slices.Sort(keys)
	return keys
}

func updateAgentNeedsResolution(agentCopy *updateAgentCopy) bool {
	return agentCopy.state == updateAgentDrift || agentCopy.state == updateAgentUnresolved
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
	assignedAgents := map[*updateAgentCopy]bool{}
	for _, key := range opts.contentKeys {
		resolution := opts.content[key]
		scope, targetName, qualified := strings.Cut(key, ":")
		if !qualified {
			targetName = key
		}
		name, agent, agentKey := strings.Cut(targetName, "@")
		if name == "" || agentKey && (agent == "" || strings.Contains(agent, "@")) {
			return updateUsagef("unknown skill key %q for --content", key)
		}
		var candidates []target
		if qualified {
			if scope != "global" && scope != "project" || strings.Contains(targetName, ":") {
				return updateUsagef("unknown skill key %q for --content", key)
			}
			for _, candidate := range targets[name] {
				if candidate.plan.scope() == scope {
					candidates = append(candidates, candidate)
				}
			}
		} else {
			candidates = targets[name]
			if len(candidates) > 1 {
				return updateUsagef("skill key %q is ambiguous; use global:%s or project:%s", key, targetName, targetName)
			}
		}
		if len(candidates) != 1 {
			return updateUsagef("unknown skill key %q for --content", key)
		}
		work := candidates[0].work
		if work == nil {
			return updateUsagef("--content is not applicable to %q", key)
		}
		if agentKey {
			agentCopy := work.inspection.agentCopies[agent]
			if agentCopy == nil || !updateAgentNeedsResolution(agentCopy) {
				return updateUsagef("--content is not applicable to %q", key)
			}
			if assignedAgents[agentCopy] {
				return updateUsagef("duplicate --content assignment for %q", key)
			}
			agentCopy.resolution = resolution
			assignedAgents[agentCopy] = true
			continue
		}
		if !updateNeedsResolution(work.entry, work.inspection) {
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
			if updateNeedsResolution(work.entry, work.inspection) && work.resolution == "" {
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
			for _, agent := range sortedUpdateAgentKeys(work.inspection.agentCopies) {
				agentCopy := work.inspection.agentCopies[agent]
				if !updateAgentNeedsResolution(agentCopy) || agentCopy.resolution != "" {
					continue
				}
				key := work.name + "@" + agent
				if !opts.interactive {
					return updateUsagef("update requires --content %s=<replace|preserve> for %q", key, key)
				}
				choice, err := opts.picker.Select("content resolution for "+key, []prompt.Option{
					{Value: "replace", Label: "replace with canonical content"},
					{Value: "preserve", Label: "preserve local content"},
				})
				if err != nil {
					return fmt.Errorf("content resolution for %s: %w", key, err)
				}
				agentCopy.resolution = choice
			}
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
// before deletion. Agent copies are applied independently afterward.
func reinstallSkill(work *updateWork, storeDir string, afterStaging func() error) error {
	storePath := filepath.Join(storeDir, work.name)
	tmp, err := stageSkillForInstall(work.inspection.fetchedRoot, storeDir)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if afterStaging != nil {
		if err := afterStaging(); err != nil {
			return err
		}
	}
	if err := guardUpdateWork(work, storeDir, "update"); err != nil {
		return err
	}
	if err := os.RemoveAll(storePath); err != nil {
		return err
	}
	if err := os.Rename(tmp, storePath); err != nil {
		return fmt.Errorf("rename staged skill into place: %w", err)
	}
	return nil
}

func repairUpdateAgentLinks(work *updateWork, storeDir string, global, canonicalReplaced bool, out io.Writer) (map[string]string, []string, int) {
	if work.entry.Mode == lock.ModeCopy {
		return nil, nil, 0
	}
	hashes := map[string]string{}
	pending := []string{}
	failed := 0
	storePath := filepath.Join(storeDir, work.name)
	for _, agent := range work.entry.Agents {
		repair := canonicalReplaced || slices.Contains(work.entry.PendingAgentLinks, agent)
		if !repair {
			continue
		}
		agentDir, err := agentSkillsDir(agent, global)
		if err != nil {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, err)
			pending = append(pending, agent)
			failed++
			continue
		}
		target := filepath.Join(agentDir, work.name)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		info, lstatErr := os.Lstat(target)
		missing := errors.Is(lstatErr, os.ErrNotExist)
		if lstatErr != nil && !missing {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, lstatErr)
			pending = append(pending, agent)
			failed++
			continue
		}
		if !missing && info.Mode()&os.ModeSymlink == 0 && work.entry.Mode != lock.ModeJunction {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: agent link is unavailable\n", work.name, agent)
			pending = append(pending, agent)
			failed++
			continue
		}
		mode := link.ModeSymlink
		if work.entry.Mode == lock.ModeJunction {
			mode = link.ModeJunction
		}
		result, err := updateAgentLinkInstall(storePath, storePath, target, mode)
		if err != nil {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, err)
			pending = append(pending, agent)
			failed++
			continue
		}
		agentHash, independent, err := hashIndependentAgentResult(result)
		if err != nil {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, err)
			pending = append(pending, agent)
			failed++
			continue
		}
		if independent {
			hashes[agent] = agentHash
		}
	}
	if len(hashes) == 0 {
		hashes = nil
	}
	return hashes, pending, failed
}

func applyUpdateAgentCopies(work *updateWork, storeDir string, canonicalReplaced bool, out io.Writer) (map[string]string, []string, int) {
	hashes := map[string]string{}
	pending := []string{}
	failed := 0
	for _, agent := range sortedUpdateAgentKeys(work.inspection.agentCopies) {
		agentCopy := work.inspection.agentCopies[agent]
		refresh := agentCopy.state == updateAgentPending || canonicalReplaced && agentCopy.state == updateAgentCurrent
		if agentCopy.state == updateAgentCurrent && !refresh {
			if agentCopy.baseline == "" {
				agentCopy.baseline = agentCopy.currentHash
			}
			hashes[agent] = agentCopy.baseline
			continue
		}
		if agentCopy.resolution == "preserve" {
			currentHash, err := rehashUpdateAgentCopy(agentCopy, storeDir, work.name)
			if err != nil {
				_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, err)
				failed++
				if agentCopy.baseline != "" {
					hashes[agent] = agentCopy.baseline
				}
				continue
			}
			agentCopy.currentHash = currentHash
			agentCopy.baseline = currentHash
			hashes[agent] = currentHash
			continue
		}
		if agentCopy.state != updateAgentCurrent && agentCopy.state != updateAgentPending && agentCopy.resolution != "replace" {
			continue
		}
		_, _ = fmt.Fprintf(out, "Updating %s@%s…\n", work.name, agent)
		newHash, err := replaceUpdateAgentCopy(work, agentCopy, storeDir)
		if err != nil {
			_, _ = fmt.Fprintf(out, "  x failed to update %s@%s: %v\n", work.name, agent, err)
			failed++
			if refresh {
				pending = append(pending, agent)
				expectedHash := agentCopy.baseline
				if expectedHash == "" {
					expectedHash = agentCopy.currentHash
				}
				if expectedHash != "" {
					hashes[agent] = expectedHash
				}
			} else if agentCopy.baseline != "" {
				hashes[agent] = agentCopy.baseline
			}
			continue
		}
		agentCopy.currentHash = newHash
		agentCopy.baseline = newHash
		agentCopy.state = updateAgentCurrent
		hashes[agent] = newHash
	}
	if len(hashes) == 0 {
		hashes = nil
	}
	return hashes, pending, failed
}

func rehashUpdateAgentCopy(agentCopy *updateAgentCopy, storeDir, name string) (string, error) {
	info, err := os.Lstat(agentCopy.path)
	if err != nil {
		return "", fmt.Errorf("agent copy is unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("agent copy is no longer an independent directory")
	}
	canonicalInfo, err := os.Stat(filepath.Join(storeDir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat canonical content: %w", err)
	}
	agentInfo, err := os.Stat(agentCopy.path)
	if err != nil {
		return "", fmt.Errorf("stat agent copy: %w", err)
	}
	if canonicalInfo != nil && os.SameFile(canonicalInfo, agentInfo) {
		return "", errors.New("agent copy is no longer independent of canonical content")
	}
	currentHash, err := computeHash(agentCopy.path)
	if err != nil {
		return "", fmt.Errorf("rehash agent copy: %w", err)
	}
	return currentHash, nil
}

func replaceUpdateAgentCopy(work *updateWork, agentCopy *updateAgentCopy, storeDir string) (string, error) {
	canonicalDir := filepath.Join(storeDir, work.name)
	tmp, err := stageSkillWithMarker(filepath.Dir(agentCopy.path), func(tmp string) error {
		_, err := link.Install(canonicalDir, canonicalDir, tmp, link.ModeCopy)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("stage agent copy: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	stagedHash, err := computeHash(tmp)
	if err != nil {
		return "", err
	}
	canonicalHash, err := hashCanonicalSkill(storeDir, work.name)
	if err != nil {
		return "", fmt.Errorf("rehash canonical content: %w", err)
	}
	if canonicalHash != work.inspection.currentHash {
		return "", errors.New("canonical content changed during agent update; rerun")
	}
	if agentCopy.currentHash == "" {
		if _, err := os.Lstat(agentCopy.path); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				return "", errors.New("agent copy reappeared during update; rerun")
			}
			return "", err
		}
	} else {
		currentHash, err := rehashUpdateAgentCopy(agentCopy, storeDir, work.name)
		if err != nil {
			return "", err
		}
		if currentHash != agentCopy.currentHash {
			return "", errors.New("agent copy changed during update; rerun")
		}
	}
	if err := os.RemoveAll(agentCopy.path); err != nil {
		return "", err
	}
	if err := updateAgentCopyRename(tmp, agentCopy.path); err != nil {
		return "", fmt.Errorf("rename staged agent copy: %w", err)
	}
	return stagedHash, nil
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

func cleanupIncompleteStaging(parent string, upstreamOwned map[string]bool, out io.Writer) error {
	entries, err := os.ReadDir(parent)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), ".staging-") || upstreamOwned[e.Name()] {
			continue
		}
		dir := filepath.Join(parent, e.Name())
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
	return nil
}

// repairScope removes only provably unpx-owned incomplete staging artifacts
// and re-links broken agent links/junctions whose target is missing.
func repairScope(lk *lock.File, storeDir string, global bool, out io.Writer) error {
	upstreamOwned, err := upstreamOwnedNames(global)
	if err != nil {
		return err
	}
	if err := cleanupIncompleteStaging(storeDir, upstreamOwned, out); err != nil {
		return err
	}

	cleanedParents := map[string]bool{storeDir: true}
	for name, entry := range lk.Skills {
		storePath := filepath.Join(storeDir, name)
		_, storeErr := os.Stat(filepath.Join(storePath, "SKILL.md"))
		for _, agent := range entry.Agents {
			agentDir, err := agentSkillsDir(agent, global)
			if err != nil {
				continue
			}
			if !cleanedParents[agentDir] {
				if err := cleanupIncompleteStaging(agentDir, upstreamOwned, out); err != nil {
					return err
				}
				cleanedParents[agentDir] = true
			}
			if storeErr != nil {
				continue // nothing to repair from; update handles the reinstall
			}
			target := filepath.Join(agentDir, name)
			if _, err := os.Stat(target); err == nil {
				continue // resolves fine
			}
			fi, lerr := os.Lstat(target)
			if lerr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && entry.Mode != lock.ModeJunction {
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
