// Package cli — adopt.go implements npx ownership adoption. The import command
// remains as an alias, but both commands use this flow and its versioned output.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unpx/internal/fetch"
	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/source"
	"unpx/internal/uplock"

	"golang.org/x/term"
)

type adoptOptions struct {
	global   bool
	project  bool
	yes      bool
	all      bool
	json     bool
	skills   []string
	sources  map[string]string
	paths    map[string]string
	contents map[string]string
}

type adoptError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func (e *adoptError) Error() string { return e.Message }

type adoptInconsistency struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type adoptPlanEntry struct {
	Selector        string  `json:"selector"`
	Name            string  `json:"name"`
	Scope           string  `json:"scope"`
	Origin          string  `json:"origin"`
	Source          *string `json:"source"`
	Path            *string `json:"path"`
	ContentAction   *string `json:"contentAction"`
	OwnershipAction *string `json:"ownershipAction"`
}

type adoptResult struct {
	adoptPlanEntry
	Status          string      `json:"status"`
	OwnershipResult *string     `json:"ownershipResult"`
	SkipReason      *string     `json:"skipReason"`
	Error           *adoptError `json:"error"`
}

type adoptSummary struct {
	Adopted int `json:"adopted"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

type adoptEnvelope struct {
	Version int              `json:"version"`
	Command string           `json:"command"`
	Plan    []adoptPlanEntry `json:"plan"`
	Results []adoptResult    `json:"results"`
	Errors  []adoptError     `json:"errors"`
	Summary adoptSummary     `json:"summary"`
}

type adoptCandidate struct {
	Name          string
	Scope         string
	Origin        string
	CanonicalPath string
	Valid         bool
	InvalidCause  string
	Entry         lock.Entry
	NpxRecord     json.RawMessage
	SourceBaseURL string
	UnpxEntry     lock.Entry
	HasUnpx       bool
	RecoveryPath  string
}

func (c *adoptCandidate) Selector() string {
	return c.Scope + ":" + c.Origin + ":" + c.Name
}

func (c *adoptCandidate) Global() bool { return c.Scope == "global" }

type adoptPrepared struct {
	candidate     *adoptCandidate
	entry         lock.Entry
	canonicalHash string
	resolution    adoptResolution
	fetchOpts     fetch.Options
}

type adoptPicker interface {
	Select(message string, opts []prompt.Option) (string, error)
	MultiSelect(message string, opts []prompt.Option) ([]string, error)
	Confirm(message string, initial bool) (bool, error)
	Input(message string) (string, error)
}

// adoptInteraction is the single CLI-boundary interaction injection seam.
var adoptInteraction = func() (bool, adoptPicker) {
	return term.IsTerminal(int(os.Stdin.Fd())), prompt.NewPicker()
}

var (
	adoptAgentHash = computeHash
	adoptReadDir   = os.ReadDir
	adoptReadFile  = os.ReadFile
)

var adoptLockWrites = struct {
	unpx func(string, *lock.File) error
	npx  func(string, *uplock.RawFile) error
}{unpx: lock.Write, npx: uplock.WriteRaw}

var adoptLockReads = struct {
	unpx func(string) (*lock.File, error)
	npx  func(string, bool) (*uplock.RawFile, error)
}{unpx: lock.Read, npx: uplock.ReadRaw}

var adoptLockAcquires = struct {
	unpx func(string) (func(), error)
	npx  func(string) (func(), error)
}{unpx: lock.Acquire, npx: uplock.Acquire}

func newAdoptEnvelope() *adoptEnvelope {
	return &adoptEnvelope{
		Version: 1,
		Command: "adopt",
		Plan:    []adoptPlanEntry{},
		Results: []adoptResult{},
		Errors:  []adoptError{},
	}
}

func adoptUsage(code, message string, details map[string]any) *adoptError {
	if details == nil {
		details = map[string]any{}
	}
	return &adoptError{Code: code, Message: message, Details: details}
}

func parseAdoptArgs(argv []string) (*adoptOptions, *adoptError) {
	opts := &adoptOptions{sources: map[string]string{}, paths: map[string]string{}, contents: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch arg {
		case "-g", "--global":
			opts.global = true
		case "-p", "--project":
			opts.project = true
		case "-y", "--yes":
			opts.yes = true
		case "--all":
			opts.all = true
		case "--json":
			opts.json = true
		case "--source", "--path", "--content":
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "-") {
				return nil, adoptUsage("missing-flag-value", fmt.Sprintf("%s requires a value", arg), nil)
			}
			i++
			if err := addAdoptAssignment(opts, arg, argv[i]); err != nil {
				return nil, err
			}
		default:
			if strings.HasPrefix(arg, "--source=") || strings.HasPrefix(arg, "--path=") || strings.HasPrefix(arg, "--content=") {
				flag, value, _ := strings.Cut(arg, "=")
				if value == "" {
					return nil, adoptUsage("missing-flag-value", fmt.Sprintf("%s requires a value", flag), nil)
				}
				if err := addAdoptAssignment(opts, flag, value); err != nil {
					return nil, err
				}
				continue
			}
			if strings.HasPrefix(arg, "-") {
				return nil, adoptUsage("unknown-flag", fmt.Sprintf("unknown flag %q", arg), nil)
			}
			opts.skills = append(opts.skills, arg)
		}
	}
	if opts.all && len(opts.skills) > 0 {
		return nil, adoptUsage("conflicting-selection", "positional skills and --all are mutually exclusive", nil)
	}
	return opts, nil
}

func addAdoptAssignment(opts *adoptOptions, flag, input string) *adoptError {
	key, value, ok := strings.Cut(input, "=")
	expected := "<owner/repo>"
	values := opts.sources
	if flag == "--path" {
		expected = "<repo/path>"
		values = opts.paths
	}
	if flag == "--content" {
		expected = "<replace|preserve>"
		values = opts.contents
	}
	if !ok || key == "" || value == "" {
		return adoptUsage("invalid-assignment", fmt.Sprintf("invalid %s assignment %q; use <skill>=%s", flag, input, expected), nil)
	}
	if _, exists := values[key]; exists {
		return adoptUsage("duplicate-input-key", fmt.Sprintf("duplicate %s assignment for %q", flag, key), nil)
	}
	values[key] = value
	return nil
}

func runAdopt(argv []string, out, errOut io.Writer) int {
	jsonRequested := false
	for _, arg := range argv {
		if arg == "--json" {
			jsonRequested = true
			break
		}
	}
	envelope := newAdoptEnvelope()
	opts, parseErr := parseAdoptArgs(argv)
	if parseErr != nil {
		return finishAdoptUsage(jsonRequested, parseErr, out, errOut)
	}

	interactive, picker := adoptInteraction()
	if opts.json {
		interactive = false
	}
	fetchOpts := fetch.Options{}
	if interactive {
		fetchOpts = sourceFetchOptions()
	}
	if !interactive {
		if len(opts.skills) == 0 && !opts.all {
			return finishAdoptUsage(opts.json, adoptUsage("missing-selection", "adopt requires positional skills or --all outside an interactive terminal", nil), out, errOut)
		}
		if !opts.global && !opts.project {
			return finishAdoptUsage(opts.json, adoptUsage("missing-scope", "adopt requires -g/--global or -p/--project outside an interactive terminal", nil), out, errOut)
		}
		if !opts.yes {
			return finishAdoptUsage(opts.json, adoptUsage("missing-confirmation", "adopt requires -y/--yes outside an interactive terminal", nil), out, errOut)
		}
	}

	scopes, cancelled, promptErr := adoptScopes(opts, interactive, picker)
	if promptErr != nil {
		return finishAdoptRuntime(opts.json, promptErr, out, errOut)
	}
	if cancelled {
		return finishAdoptEmpty(opts.json, out)
	}

	candidates, err := discoverAdoptCandidates(scopes)
	if err != nil {
		return finishAdoptRuntime(opts.json, &adoptError{Code: "lock-read-failed", Message: err.Error(), Details: map[string]any{}}, out, errOut)
	}
	selected, cancelled, selectErr := selectAdoptCandidates(opts, candidates, picker)
	if selectErr != nil {
		return finishAdoptSelectionError(opts.json, selectErr, out, errOut)
	}
	if cancelled || len(selected) == 0 {
		return finishAdoptEmpty(opts.json, out)
	}
	sourceAssignments, pathAssignments, contentAssignments, inputErr := validateAdoptAssignments(opts, selected)
	if inputErr != nil {
		return finishAdoptUsage(opts.json, inputErr, out, errOut)
	}
	for _, candidate := range selected {
		if candidate.RecoveryPath == "" {
			continue
		}
		key := candidate.Name
		if _, ok := opts.contents[key]; !ok {
			key = candidate.Selector()
		}
		if decision, assigned := opts.contents[key]; assigned && decision != "replace" {
			return finishAdoptUsage(opts.json, adoptUsage("inapplicable-input-key", fmt.Sprintf("--content %s is not applicable to interrupted replacement for %q", decision, key), nil), out, errOut)
		}
		sourceKey := candidate.Name
		if _, ok := opts.sources[sourceKey]; !ok {
			sourceKey = candidate.Selector()
		}
		if _, assigned := opts.sources[sourceKey]; assigned {
			return finishAdoptUsage(opts.json, adoptUsage("inapplicable-input-key", fmt.Sprintf("--source is not applicable to interrupted replacement for %q", sourceKey), nil), out, errOut)
		}
		pathKey := candidate.Name
		if _, ok := opts.paths[pathKey]; !ok {
			pathKey = candidate.Selector()
		}
		if _, assigned := opts.paths[pathKey]; assigned {
			return finishAdoptUsage(opts.json, adoptUsage("inapplicable-input-key", fmt.Sprintf("--path is not applicable to interrupted replacement for %q", pathKey), nil), out, errOut)
		}
	}

	prepared := make(map[string]adoptPrepared)
	for _, candidate := range selected {
		prepareAdoptCandidate(candidate, envelope, prepared, fetchOpts, sourceAssignments, pathAssignments, contentAssignments, interactive, picker)
	}
	for _, candidate := range selected {
		if candidate.Origin != "untracked" {
			continue
		}
		item, actionable := prepared[candidate.Selector()]
		if !actionable || item.resolution.Action != "" {
			continue
		}
		key := candidate.Name
		if _, ok := opts.contents[key]; !ok {
			key = candidate.Selector()
		}
		if _, assigned := opts.contents[key]; assigned {
			return finishAdoptUsage(opts.json, adoptUsage("inapplicable-input-key", fmt.Sprintf("--content is not applicable to %q", key), nil), out, errOut)
		}
	}
	if !opts.json && len(envelope.Plan) > 0 {
		printAdoptPlan(out, envelope.Plan)
	}

	if len(envelope.Plan) > 0 && interactive && !opts.yes {
		confirmed, err := picker.Confirm("apply this adoption plan? [y/N]", false)
		if err != nil && !errors.Is(err, prompt.ErrCancelled) {
			return finishAdoptRuntime(opts.json, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}, out, errOut)
		}
		if errors.Is(err, prompt.ErrCancelled) || !confirmed {
			for i := range envelope.Results {
				if envelope.Results[i].Status != "" {
					continue
				}
				envelope.Results[i].Status = "skipped"
				envelope.Results[i].OwnershipResult = new("unchanged")
				envelope.Results[i].SkipReason = new("user-skipped")
			}
			return finishAdoptSelected(opts.json, envelope, out, errOut)
		}
	}

	for i := range envelope.Results {
		result := &envelope.Results[i]
		if result.Status != "" {
			continue
		}
		item := prepared[result.Selector]
		executeAdopt(item, result)
	}
	return finishAdoptSelected(opts.json, envelope, out, errOut)
}

func finishAdoptSelectionError(jsonMode bool, err *adoptError, out, errOut io.Writer) int {
	if err.Code == "interaction-failed" {
		return finishAdoptRuntime(jsonMode, err, out, errOut)
	}
	return finishAdoptUsage(jsonMode, err, out, errOut)
}

func finishAdoptUsage(jsonMode bool, err *adoptError, out, errOut io.Writer) int {
	envelope := newAdoptEnvelope()
	envelope.Errors = append(envelope.Errors, *err)
	if jsonMode {
		_ = json.NewEncoder(out).Encode(envelope)
	} else {
		_, _ = fmt.Fprintln(errOut, err.Message)
	}
	return ExitUsage
}

func finishAdoptRuntime(jsonMode bool, err *adoptError, out, errOut io.Writer) int {
	envelope := newAdoptEnvelope()
	envelope.Errors = append(envelope.Errors, *err)
	if jsonMode {
		_ = json.NewEncoder(out).Encode(envelope)
	} else {
		_, _ = fmt.Fprintln(errOut, err.Message)
	}
	return ExitError
}

func finishAdoptEmpty(jsonMode bool, out io.Writer) int {
	if jsonMode {
		_ = json.NewEncoder(out).Encode(newAdoptEnvelope())
	} else {
		_, _ = fmt.Fprintln(out, "no adoption candidates found")
	}
	return ExitOK
}

func finishAdoptSelected(jsonMode bool, envelope *adoptEnvelope, out, _ io.Writer) int {
	envelope.Summary = adoptSummary{}
	for _, result := range envelope.Results {
		switch result.Status {
		case "adopted":
			envelope.Summary.Adopted++
		case "skipped":
			envelope.Summary.Skipped++
		case "failed":
			envelope.Summary.Failed++
		}
	}
	if jsonMode {
		_ = json.NewEncoder(out).Encode(envelope)
	} else {
		printAdoptResults(out, envelope.Results)
		_, _ = fmt.Fprintf(out, "adoption summary: %d adopted, %d skipped, %d failed\n",
			envelope.Summary.Adopted, envelope.Summary.Skipped, envelope.Summary.Failed)
	}
	if envelope.Summary.Failed > 0 {
		return ExitError
	}
	return ExitOK
}

func adoptScopes(opts *adoptOptions, interactive bool, picker adoptPicker) ([]bool, bool, *adoptError) {
	if opts.global || opts.project {
		var scopes []bool
		if opts.global {
			scopes = append(scopes, true)
		}
		if opts.project {
			scopes = append(scopes, false)
		}
		return scopes, false, nil
	}
	choice, err := picker.Select("adoption scope", []prompt.Option{
		{Value: "global", Label: "global"},
		{Value: "project", Label: "project"},
		{Value: "both", Label: "both"},
	})
	if errors.Is(err, prompt.ErrCancelled) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	if !interactive {
		return nil, false, &adoptError{Code: "missing-scope", Message: "adopt requires -g/--global or -p/--project outside an interactive terminal", Details: map[string]any{}}
	}
	switch choice {
	case "global":
		return []bool{true}, false, nil
	case "project":
		return []bool{false}, false, nil
	default:
		return []bool{true, false}, false, nil
	}
}

func discoverAdoptCandidates(scopes []bool) ([]*adoptCandidate, error) {
	var candidates []*adoptCandidate
	for _, global := range scopes {
		scopeCandidates, err := discoverAdoptScope(global)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, scopeCandidates...)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Selector() < candidates[j].Selector() })
	return candidates, nil
}

func discoverAdoptScope(global bool) ([]*adoptCandidate, error) {
	scope := "project"
	if global {
		scope = "global"
	}
	unpxPath, err := lockPath(global)
	if err != nil {
		return nil, err
	}
	unpxLock, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		return nil, err
	}
	npxPath, err := adoptNpxLockPath(global)
	if err != nil {
		return nil, err
	}
	store, err := canonicalSkillsDir(global)
	if err != nil {
		return nil, err
	}

	byName := make(map[string]*adoptCandidate)
	for name, entry := range unpxLock.Skills {
		byName[name] = &adoptCandidate{
			Name: name, Scope: scope, Origin: "unpx", CanonicalPath: filepath.Join(store, name),
			UnpxEntry: entry, HasUnpx: true,
		}
	}
	npxLock, err := uplock.ReadRaw(npxPath, global)
	if err != nil {
		return nil, err
	}
	for name, raw := range npxLock.Skills {
		entry, sourceBaseURL, err := adoptNpxEntry(raw, global)
		if err != nil {
			return nil, fmt.Errorf("parse upstream skill %q: %w", name, err)
		}
		candidate := byName[name]
		if candidate == nil {
			candidate = &adoptCandidate{Name: name, Scope: scope, CanonicalPath: filepath.Join(store, name)}
			byName[name] = candidate
		}
		candidate.Origin = "npx"
		candidate.Entry = entry
		candidate.NpxRecord = raw
		candidate.SourceBaseURL = sourceBaseURL
	}

	entries, err := os.ReadDir(store)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read skills directory: %w", err)
	}
	for _, entry := range entries {
		path := filepath.Join(store, entry.Name())
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		candidate := byName[entry.Name()]
		if candidate == nil {
			candidate = &adoptCandidate{Name: entry.Name(), Scope: scope, Origin: "untracked", CanonicalPath: path}
			byName[entry.Name()] = candidate
		}
	}
	recoveryPaths, err := discoverAdoptRecoveryPaths(global)
	if err != nil {
		return nil, err
	}
	for name, metadataPath := range recoveryPaths {
		candidate := byName[name]
		if candidate == nil {
			candidate = &adoptCandidate{Name: name, Scope: scope, CanonicalPath: filepath.Join(store, name)}
			byName[name] = candidate
		}
		candidate.Origin = "untracked"
		candidate.RecoveryPath = metadataPath
		candidate.CanonicalPath = filepath.Join(store, name)
	}

	candidates := make([]*adoptCandidate, 0, len(byName))
	for _, candidate := range byName {
		if candidate.RecoveryPath != "" {
			candidate.Valid = true
			candidate.InvalidCause = ""
		} else {
			candidate.Valid, candidate.InvalidCause = validateAdoptCanonical(candidate.CanonicalPath)
		}
		candidates = append(candidates, candidate)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
	return candidates, nil
}

func adoptNpxEntry(raw json.RawMessage, global bool) (lock.Entry, string, error) {
	if global {
		var entry uplock.GlobalEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			return lock.Entry{}, "", err
		}
		return lock.Entry{
			Source: entry.Source, SourceURL: entry.SourceURL, SourceType: entry.SourceType,
			Ref: entry.Ref, Commit: entry.Commit, SkillPath: entry.SkillPath, SkillName: entry.SkillName,
			InstallMode: entry.InstallMode, Mode: upstreamMode(entry.InstallMode, entry.SourceType),
		}, entry.SourceBaseURL, nil
	}
	var entry uplock.ProjectEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return lock.Entry{}, "", err
	}
	return lock.Entry{
		Source: entry.Source, SourceURL: entry.SourceURL, SourceType: entry.SourceType,
		Ref: entry.Ref, Commit: entry.Commit, SkillPath: entry.SkillPath, SkillName: entry.SkillName,
		InstallMode: entry.InstallMode, Mode: upstreamMode(entry.InstallMode, entry.SourceType),
	}, "", nil
}

func sameAdoptJSON(a, b json.RawMessage) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func upstreamMode(installMode, sourceType string) lock.Mode {
	if sourceType == "local" {
		return lock.ModeLink
	}
	if installMode == string(link.ModeCopy) {
		return lock.ModeCopy
	}
	return lock.ModeSymlink
}

func adoptNpxLockPath(global bool) (string, error) {
	if global {
		return uplock.GlobalLockPath()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, "skills-lock.json"), nil
}

func validateAdoptCanonical(path string) (bool, string) {
	valid, cause, err := inspectAdoptCanonical(path)
	if err != nil {
		return false, err.Error()
	}
	return valid, cause
}

func inspectAdoptCanonical(path string) (bool, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "skill directory does not exist", nil
		}
		return false, "", fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.IsDir() {
		return false, "skill directory does not exist", nil
	}
	entries, err := adoptReadDir(path)
	if err != nil {
		return false, "", fmt.Errorf("read %s: %w", path, err)
	}
	skillFile := ""
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), "SKILL.md") {
			continue
		}
		candidate := filepath.Join(path, entry.Name())
		info, err := os.Stat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, "", fmt.Errorf("stat %s: %w", candidate, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if entry.Name() == "SKILL.md" {
			skillFile = candidate
			break
		}
		if skillFile == "" {
			skillFile = candidate
		}
	}
	if skillFile == "" {
		return false, "SKILL.md is missing", nil
	}
	data, err := adoptReadFile(skillFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "SKILL.md is missing", nil
		}
		return false, "", fmt.Errorf("read %s: %w", skillFile, err)
	}
	if _, ok := parseListSkillDefinition(string(data)); !ok {
		return false, "SKILL.md frontmatter is invalid", nil
	}
	return true, "", nil
}

func selectAdoptCandidates(opts *adoptOptions, candidates []*adoptCandidate, picker adoptPicker) ([]*adoptCandidate, bool, *adoptError) {
	if len(opts.skills) == 0 {
		available := adoptDiscoverable(candidates)
		if opts.all {
			return available, false, nil
		}
		if len(available) == 0 {
			return nil, false, nil
		}
		options := make([]prompt.Option, 0, len(available))
		for _, candidate := range available {
			options = append(options, prompt.Option{Value: candidate.Selector(), Label: candidate.Name, Hint: candidate.Origin})
		}
		values, err := picker.MultiSelect("select skills to adopt", options)
		if errors.Is(err, prompt.ErrCancelled) {
			return nil, true, nil
		}
		if err != nil {
			return nil, false, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
		}
		chosen := make(map[string]bool, len(values))
		for _, value := range values {
			chosen[value] = true
		}
		var selected []*adoptCandidate
		for _, candidate := range available {
			if chosen[candidate.Selector()] {
				selected = append(selected, candidate)
			}
		}
		return selected, false, nil
	}

	seen := make(map[string]bool)
	var selected []*adoptCandidate
	for _, input := range opts.skills {
		matches, err := matchAdoptSelector(input, candidates)
		if err != nil {
			return nil, false, err
		}
		for _, candidate := range matches {
			if !seen[candidate.Selector()] {
				seen[candidate.Selector()] = true
				selected = append(selected, candidate)
			}
		}
	}
	return selected, false, nil
}

func adoptDiscoverable(candidates []*adoptCandidate) []*adoptCandidate {
	available := make([]*adoptCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Origin != "unpx" && candidate.Valid {
			available = append(available, candidate)
		}
	}
	return available
}

func matchAdoptSelector(input string, candidates []*adoptCandidate) ([]*adoptCandidate, *adoptError) {
	var matches []*adoptCandidate
	if strings.Contains(input, ":") {
		parts := strings.Split(input, ":")
		if len(parts) != 3 || parts[0] != "global" && parts[0] != "project" ||
			len(parts) == 3 && parts[1] != "npx" && parts[1] != "untracked" && parts[1] != "unpx" ||
			len(parts) == 3 && parts[2] == "" {
			return nil, adoptUsage("invalid-selector", fmt.Sprintf("invalid skill selector %q; use <scope>:<origin>:<name>", input), nil)
		}
		for _, candidate := range candidates {
			if candidate.Scope == parts[0] && candidate.Origin == parts[1] && candidate.Name == parts[2] {
				matches = append(matches, candidate)
			}
		}
	} else {
		for _, candidate := range candidates {
			if candidate.Name == input {
				matches = append(matches, candidate)
			}
		}
	}
	if len(matches) == 0 {
		return nil, adoptUsage("unknown-selector", fmt.Sprintf("skill %q is not an adoption candidate", input), nil)
	}
	if len(matches) > 1 {
		qualified := make([]string, 0, len(matches))
		for _, candidate := range matches {
			qualified = append(qualified, candidate.Selector())
		}
		sort.Strings(qualified)
		return nil, adoptUsage("ambiguous-selector",
			fmt.Sprintf("skill %q is ambiguous; use one of: %s", input, strings.Join(qualified, ", ")),
			map[string]any{"candidates": qualified})
	}
	return matches, nil
}

func prepareAdoptRecovery(candidate *adoptCandidate, envelope *adoptEnvelope, prepared map[string]adoptPrepared, fetchOpts fetch.Options) {
	base := adoptPlanEntry{Selector: candidate.Selector(), Name: candidate.Name, Scope: candidate.Scope, Origin: candidate.Origin}
	result := adoptResult{adoptPlanEntry: base}
	replacement, err := readAdoptReplacement(candidate.RecoveryPath, candidate.Global())
	if err != nil {
		result.Status = "failed"
		result.OwnershipResult = new("unknown")
		result.Error = adoptContentRollbackError(candidate, adoptResolution{}, "read replacement metadata", err,
			adoptInconsistency{Code: "replacement-metadata", Message: "recovery metadata is invalid or unavailable"})
		envelope.Results = append(envelope.Results, result)
		return
	}
	metadata := replacement.metadata
	if metadata.Source != "" {
		base.Source = new(metadata.Source)
	}
	if metadata.SkillPath != "" {
		base.Path = new(metadata.SkillPath)
	}
	base.ContentAction = new("replace")
	base.OwnershipAction = new("record")
	resolution := adoptResolution{
		Source: metadata.Source, Path: metadata.SkillPath, Action: "replace",
		LocalHash: metadata.LocalHash, Hash: metadata.RemoteHash,
	}
	entry := lock.Entry{
		Source: metadata.Source, SourceType: string(source.TypeGitHub), SkillPath: metadata.SkillPath,
		ComputedHash: metadata.RemoteHash, RemoteHash: metadata.RemoteHash, Mode: lock.ModeSymlink,
	}
	if metadata.Entry != nil {
		entry = *metadata.Entry
	}
	prepared[candidate.Selector()] = adoptPrepared{candidate: candidate, entry: entry, canonicalHash: metadata.LocalHash, resolution: resolution, fetchOpts: fetchOpts}
	result.adoptPlanEntry = base
	envelope.Plan = append(envelope.Plan, base)
	envelope.Results = append(envelope.Results, result)
}

func prepareAdoptCandidate(candidate *adoptCandidate, envelope *adoptEnvelope, prepared map[string]adoptPrepared, fetchOpts fetch.Options, sourceAssignments, pathAssignments, contentAssignments map[string]string, interactive bool, picker adoptPicker) {
	base := adoptPlanEntry{Selector: candidate.Selector(), Name: candidate.Name, Scope: candidate.Scope, Origin: candidate.Origin}
	result := adoptResult{adoptPlanEntry: base}
	if candidate.Origin == "unpx" {
		base.ContentAction = new("unchanged")
		base.OwnershipAction = new("skip")
		result.adoptPlanEntry = base
		result.Status = "skipped"
		result.OwnershipResult = new("already-unpx")
		result.SkipReason = new("already-adopted")
		envelope.Results = append(envelope.Results, result)
		return
	}
	if candidate.RecoveryPath != "" {
		prepareAdoptRecovery(candidate, envelope, prepared, fetchOpts)
		return
	}
	if candidate.Entry.Source != "" {
		base.Source = new(candidate.Entry.Source)
	}
	if candidate.Entry.SkillPath != "" {
		base.Path = new(candidate.Entry.SkillPath)
	}
	result.adoptPlanEntry = base
	if !candidate.Valid {
		result.Status = "failed"
		result.OwnershipResult = new("unchanged")
		result.Error = &adoptError{
			Code:    "invalid-canonical-skill",
			Message: fmt.Sprintf("canonical skill for %q is missing or invalid: %s", candidate.Selector(), candidate.InvalidCause),
			Details: map[string]any{},
		}
		envelope.Results = append(envelope.Results, result)
		return
	}
	if candidate.Origin == "untracked" {
		resolution, adoptErr := resolveAdoptUntracked(candidate, fetchOpts, sourceAssignments, pathAssignments, interactive, picker)
		if adoptErr != nil && adoptErr.Code == "content-required" {
			resolution, adoptErr = chooseAdoptContent(candidate, resolution, contentAssignments[candidate.Selector()], interactive, picker)
		}
		if adoptErr != nil {
			if sourceName, ok := adoptErr.Details["source"].(string); ok && sourceName != "" {
				base.Source = new(sourceName)
			}
			if repoPath, ok := adoptErr.Details["path"].(string); ok && repoPath != "" {
				base.Path = new(repoPath)
			}
			result.adoptPlanEntry = base
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = adoptErr
			envelope.Results = append(envelope.Results, result)
			return
		}
		if resolution.Skip {
			result.Status = "skipped"
			result.OwnershipResult = new("unchanged")
			result.SkipReason = new("user-skipped")
			envelope.Results = append(envelope.Results, result)
			return
		}
		agents, agentHashes, err := discoverAdoptAgentCopies(candidate)
		if err != nil {
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = &adoptError{
				Code:    "ownership-verification-failed",
				Message: fmt.Sprintf("failed to verify ownership for %q: %v", candidate.Selector(), err),
				Details: map[string]any{},
			}
			envelope.Results = append(envelope.Results, result)
			return
		}
		action := resolution.Action
		if action == "" {
			action = "exact"
		}
		localHash := resolution.LocalHash
		if localHash == "" {
			localHash = resolution.Hash
		}
		computedHash := resolution.Hash
		if action == "preserve" {
			computedHash = localHash
		}
		base.Source = new(resolution.Source)
		base.Path = new(resolution.Path)
		base.ContentAction = new(action)
		base.OwnershipAction = new("record")
		entry := lock.Entry{
			Source: resolution.Source, SourceURL: resolution.SourceURL, SourceType: string(source.TypeGitHub),
			SkillPath: resolution.Path, ComputedHash: computedHash, RemoteHash: resolution.Hash,
			Agents: agents, AgentHashes: agentHashes, Mode: lock.ModeSymlink,
		}
		if len(agentHashes) > 0 {
			entry.Mode = lock.ModeCopy
		} else if len(agents) > 0 {
			entry.Mode = lock.ModeSymlink
		}
		prepared[candidate.Selector()] = adoptPrepared{candidate: candidate, entry: entry, canonicalHash: localHash, resolution: resolution, fetchOpts: fetchOpts}
		result.adoptPlanEntry = base
		envelope.Plan = append(envelope.Plan, base)
		envelope.Results = append(envelope.Results, result)
		return
	}

	base.ContentAction = new("unchanged")
	if candidate.HasUnpx {
		localHash, err := hashAdoptCanonical(candidate)
		if err != nil {
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = &adoptError{
				Code:    "invalid-canonical-skill",
				Message: fmt.Sprintf("canonical skill for %q is missing or invalid: %v", candidate.Selector(), err),
				Details: map[string]any{},
			}
			envelope.Results = append(envelope.Results, result)
			return
		}
		base.OwnershipAction = new("remove-npx")
		prepared[candidate.Selector()] = adoptPrepared{candidate: candidate, canonicalHash: localHash}
	} else {
		entry, err := buildAdoptedEntry(candidate, fetchOpts)
		if err != nil {
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = err
			envelope.Results = append(envelope.Results, result)
			return
		}
		base.OwnershipAction = new("transfer")
		prepared[candidate.Selector()] = adoptPrepared{candidate: candidate, entry: entry, canonicalHash: entry.ComputedHash}
	}
	result.adoptPlanEntry = base
	envelope.Plan = append(envelope.Plan, base)
	envelope.Results = append(envelope.Results, result)
}

func chooseAdoptContent(candidate *adoptCandidate, resolution adoptResolution, decision string, interactive bool, picker adoptPicker) (adoptResolution, *adoptError) {
	if decision == "" && interactive {
		choice, err := picker.Select("content resolution for "+candidate.Selector(), []prompt.Option{
			{Value: "replace", Label: "replace with remote content"},
			{Value: "preserve", Label: "preserve local content"},
		})
		if errors.Is(err, prompt.ErrCancelled) {
			return adoptResolution{Skip: true}, nil
		}
		if err != nil {
			return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path})}
		}
		decision = choice
	}
	if decision != "replace" && decision != "preserve" {
		return resolution, adoptContentRequired(candidate, resolution)
	}
	resolution.Action = decision
	return resolution, nil
}

func buildAdoptedEntry(candidate *adoptCandidate, fetchOpts fetch.Options) (lock.Entry, *adoptError) {
	entry := candidate.Entry
	localHash, err := hashAdoptCanonical(candidate)
	if err != nil {
		return lock.Entry{}, &adoptError{
			Code:    "invalid-canonical-skill",
			Message: fmt.Sprintf("canonical skill for %q is missing or invalid: %v", candidate.Selector(), err),
			Details: map[string]any{},
		}
	}
	entry.ComputedHash = localHash
	agents, agentHashes, err := discoverAdoptAgentCopies(candidate)
	if err != nil {
		return lock.Entry{}, &adoptError{
			Code:    "ownership-verification-failed",
			Message: fmt.Sprintf("failed to verify ownership for %q: %v", candidate.Selector(), err),
			Details: map[string]any{},
		}
	}
	entry.Agents = agents
	entry.AgentHashes = agentHashes
	if entry.SourceType == string(source.TypeLocal) {
		entry.RemoteHash = ""
		return entry, nil
	}
	remoteHash, adoptErr := fetchAdoptRemoteHash(candidate, fetchOpts)
	if adoptErr != nil {
		return lock.Entry{}, adoptErr
	}
	entry.RemoteHash = remoteHash
	return entry, nil
}

func hashAdoptCanonical(candidate *adoptCandidate) (string, error) {
	resolved, err := filepath.EvalSymlinks(candidate.CanonicalPath)
	if err != nil {
		return "", err
	}
	return computeHash(resolved)
}

func discoverAdoptAgentCopies(candidate *adoptCandidate) ([]string, map[string]string, error) {
	dirs, err := listAgentDirectories(candidate.Global(), filepath.Dir(candidate.CanonicalPath), nil)
	if err != nil {
		return nil, nil, err
	}
	canonicalReal, err := filepath.EvalSymlinks(candidate.CanonicalPath)
	if err != nil {
		return nil, nil, err
	}
	agentSet := make(map[string]bool)
	hashes := make(map[string]string)
	for _, dir := range sortedListAgentDirectories(dirs) {
		path := filepath.Join(dir, candidate.Name)
		valid, _, err := inspectAdoptCanonical(path)
		if err != nil {
			return nil, nil, err
		}
		if !valid {
			continue
		}
		for _, agent := range dirs[dir] {
			agentSet[agent] = true
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, nil, err
		}
		if resolved == canonicalReal {
			continue
		}
		hash, err := adoptAgentHash(path)
		if err != nil {
			return nil, nil, fmt.Errorf("hash %s: %w", path, err)
		}
		for _, agent := range dirs[dir] {
			hashes[agent] = hash
		}
	}
	agents := make([]string, 0, len(agentSet))
	for agent := range agentSet {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	if len(hashes) == 0 {
		hashes = nil
	}
	return agents, hashes, nil
}

func fetchAdoptRemoteHash(candidate *adoptCandidate, fetchOpts fetch.Options) (string, *adoptError) {
	entry := candidate.Entry
	input := entry.SourceURL
	if entry.SourceType == string(source.TypeWellKnown) && candidate.SourceBaseURL != "" {
		input = candidate.SourceBaseURL
	}
	if input == "" {
		input = entry.Source
	}
	if input == "" {
		return "", &adoptError{
			Code:    "source-unsupported",
			Message: fmt.Sprintf("unsupported source %q for %q: source metadata is empty", input, candidate.Selector()),
			Details: map[string]any{"source": nil, "path": nil},
		}
	}
	var fetched *fetchedSource
	var err error
	switch source.Type(entry.SourceType) {
	case source.TypeWellKnown:
		fetched, err = fetchAdoptWellKnown(candidate, input, fetchOpts)
	case source.TypeDownload:
		var result *fetch.Result
		result, err = fetch.Download(input, fetchOpts)
		fetched = &fetchedSource{src: &source.Source{Type: source.TypeDownload, URL: input}, result: result}
	default:
		if entry.Ref != "" && !strings.Contains(input, "#") && !strings.Contains(input, "/tree/") {
			input += "#" + url.QueryEscape(entry.Ref)
		}
		fetched, err = fetchSourceWithOptions(input, fetchOpts)
	}
	if err != nil {
		code := "source-fetch-failed"
		message := fmt.Sprintf("failed to fetch source %q for %q: %v", entry.Source, candidate.Selector(), err)
		if errors.Is(err, errSourceUnsupported) || errors.Is(err, fetch.ErrGitNotSupported) {
			code = "source-unsupported"
			message = fmt.Sprintf("unsupported source %q for %q: %v", entry.Source, candidate.Selector(), err)
		}
		return "", &adoptError{Code: code, Message: message, Details: adoptSourceDetails(entry)}
	}
	if fetched.result == nil {
		return "", &adoptError{
			Code:    "source-unsupported",
			Message: fmt.Sprintf("unsupported source %q for %q: remote content is unavailable", entry.Source, candidate.Selector()),
			Details: adoptSourceDetails(entry),
		}
	}
	defer func() { _ = os.RemoveAll(fetched.result.TempDir) }()

	root, err := adoptRemoteSkillRoot(candidate, fetched)
	if err != nil {
		return "", &adoptError{
			Code:    "source-discovery-failed",
			Message: fmt.Sprintf("failed to discover skill %q in source %q: %v", candidate.Name, entry.Source, err),
			Details: adoptSourceDetails(entry),
		}
	}
	hash, err := computeHash(root)
	if err != nil {
		return "", &adoptError{
			Code:    "source-fetch-failed",
			Message: fmt.Sprintf("failed to fetch source %q for %q: %v", entry.Source, candidate.Selector(), err),
			Details: adoptSourceDetails(entry),
		}
	}
	return hash, nil
}

func fetchAdoptWellKnown(candidate *adoptCandidate, baseURL string, opts fetch.Options) (*fetchedSource, error) {
	index, err := fetch.DiscoverWellKnown(baseURL)
	if err != nil {
		return nil, err
	}
	originalName := candidate.Entry.SkillName
	if originalName == "" {
		originalName = candidate.Name
	}
	var match *fetch.WellKnownEntry
	for i := range index.Entries {
		entry := &index.Entries[i]
		if entry.Name != originalName && entry.Name != candidate.Name {
			continue
		}
		if match != nil {
			return nil, errors.New("multiple matching skills in well-known index")
		}
		match = entry
	}
	if match == nil {
		return nil, fmt.Errorf("installed skill %q not found in well-known index", candidate.Name)
	}
	result, err := fetch.WellKnownSkill(*match, opts)
	if err != nil {
		return nil, err
	}
	return &fetchedSource{src: &source.Source{Type: source.TypeWellKnown, URL: baseURL}, result: result}, nil
}

func adoptSourceDetails(entry lock.Entry) map[string]any {
	details := map[string]any{"source": nil, "path": nil}
	if entry.Source != "" {
		details["source"] = entry.Source
	}
	if entry.SkillPath != "" {
		details["path"] = entry.SkillPath
	}
	return details
}

func adoptRemoteSkillRoot(candidate *adoptCandidate, fetched *fetchedSource) (string, error) {
	root, err := filepath.EvalSymlinks(fetched.result.RootDir)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	subpath := candidate.Entry.SkillPath
	if subpath == "" {
		subpath = fetched.src.Subpath
	}
	if subpath != "" {
		resolved, ok := realPathWithinRoot(root, filepath.Join(root, filepath.FromSlash(subpath)))
		if !ok {
			return "", fmt.Errorf("skill path %q no longer in source", subpath)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			resolved = filepath.Dir(resolved)
		}
		return resolved, nil
	}

	originalName := candidate.Entry.SkillName
	if originalName == "" {
		originalName = candidate.Name
	}
	dirs := discoverSkillDirs(root)
	var matches []string
	for _, dir := range dirs {
		if skillFrontmatterName(dir) == originalName || filepath.Base(dir) == originalName || filepath.Base(dir) == candidate.Name {
			matches = append(matches, dir)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", errors.New("multiple matching skill directories")
	}
	if len(dirs) == 1 {
		return dirs[0], nil
	}
	return "", errors.New("installed skill not found")
}

func executeAdoptUntracked(item adoptPrepared, result *adoptResult) {
	candidate := item.candidate
	if candidate.RecoveryPath != "" {
		outcome, recoveryErr := recoverAdoptBackup(candidate)
		if recoveryErr != nil {
			result.Status = "failed"
			result.OwnershipResult = new(outcome.ownership)
			result.Error = recoveryErr
			return
		}
		if outcome.state == "completed" {
			result.Status = "adopted"
			result.OwnershipResult = new("recorded")
			return
		}
		if item.resolution.Source == "" || item.resolution.Path == "" {
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = adoptContentStageError(candidate, errors.New("remote source metadata is unavailable for adoption retry"))
			return
		}
		agents, agentHashes, err := discoverAdoptAgentCopies(candidate)
		if err != nil {
			failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: %v", candidate.Selector(), err), "unchanged", nil)
			return
		}
		item.entry.Agents = agents
		item.entry.AgentHashes = agentHashes
		if len(agentHashes) > 0 {
			item.entry.Mode = lock.ModeCopy
		}
		item.canonicalHash = item.resolution.LocalHash
		candidate.RecoveryPath = ""
	}
	unpxPath, err := lockPath(candidate.Global())
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	if err := os.MkdirAll(filepath.Dir(unpxPath), 0o755); err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	release, err := lock.Acquire(unpxPath)
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %s", candidate.Selector(), adoptLockCause(err)), "unchanged", nil)
		return
	}
	defer release()
	unpxLock, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		failAdopt(result, "lock-read-failed", fmt.Sprintf("failed to read unpx lock for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	if _, exists := unpxLock.Skills[candidate.Name]; exists {
		result.Status = "skipped"
		result.OwnershipResult = new("already-unpx")
		result.SkipReason = new("already-adopted")
		return
	}
	if valid, cause := validateAdoptCanonical(candidate.CanonicalPath); !valid {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical skill changed during adoption: %s", candidate.Selector(), cause), "unchanged", nil)
		return
	}
	currentHash, err := hashAdoptCanonical(candidate)
	if err != nil || currentHash != item.canonicalHash {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical content changed during adoption", candidate.Selector()), "unchanged", nil)
		return
	}
	var replacement *adoptReplacement
	if item.resolution.Action == "replace" {
		var adoptErr *adoptError
		replacement, adoptErr = applyAdoptReplacement(candidate, item.resolution, item.fetchOpts, item.entry)
		if adoptErr != nil {
			if len(adoptErr.Details) == 0 {
				adoptErr.Details = adoptSourceDetails(lock.Entry{Source: item.resolution.Source, SkillPath: item.resolution.Path})
			}
			result.Status = "failed"
			result.OwnershipResult = new("unchanged")
			result.Error = adoptErr
			return
		}
	}
	unpxLock.Skills[candidate.Name] = item.entry
	if err := adoptLockWrites.unpx(unpxPath, unpxLock); err != nil {
		observed, readErr := adoptLockReads.unpx(unpxPath)
		if readErr != nil {
			failAdopt(result, "ownership-transfer-failed", fmt.Sprintf("ownership transfer failed for %q during write unpx lock: %v", candidate.Selector(), readErr), "unknown", map[string]any{"operation": "write unpx lock", "inconsistencies": []adoptInconsistency{}})
			return
		}
		if _, recorded := observed.Skills[candidate.Name]; recorded {
			if rollbackErr := rollbackAdoptedUntracked(candidate, unpxPath, observed, replacement, item.resolution); rollbackErr != nil {
				result.Status = "failed"
				result.OwnershipResult = new(adoptRollbackOwnership(rollbackErr))
				result.Error = rollbackErr
				return
			}
			failAdopt(result, "lock-write-failed", fmt.Sprintf("failed to write unpx lock for %q: %v", candidate.Selector(), err), "rolled-back", adoptTransferDetails("write unpx lock", nil))
			return
		}
		if replacement != nil {
			if rollbackErr := replacement.rollback(candidate, item.resolution); rollbackErr != nil {
				result.Status = "failed"
				result.OwnershipResult = new("unchanged")
				result.Error = rollbackErr
				return
			}
		}
		failAdopt(result, "lock-write-failed", fmt.Sprintf("failed to write unpx lock for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	observed, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: %v", candidate.Selector(), err), "unknown", nil)
		return
	}
	observedEntry, recorded := observed.Skills[candidate.Name]
	if !recorded {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: unpx record is missing after write", candidate.Selector()), "unknown", nil)
		return
	}
	if !adoptLockEntriesEqual(observedEntry, item.entry) {
		if rollbackErr := rollbackAdoptedUntracked(candidate, unpxPath, observed, replacement, item.resolution); rollbackErr != nil {
			result.Status = "failed"
			result.OwnershipResult = new(adoptRollbackOwnership(rollbackErr))
			result.Error = rollbackErr
			return
		}
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: unpx record does not match the adopted ownership", candidate.Selector()), "rolled-back", adoptTransferDetails("verify unpx record", nil))
		return
	}
	if replacement != nil {
		canonicalHash, hashErr := adoptContentHash(replacement.metadata.CanonicalPath)
		if hashErr != nil || canonicalHash != item.entry.ComputedHash {
			if rollbackErr := rollbackAdoptedUntracked(candidate, unpxPath, observed, replacement, item.resolution); rollbackErr != nil {
				result.Status = "failed"
				result.OwnershipResult = new(adoptRollbackOwnership(rollbackErr))
				result.Error = rollbackErr
				return
			}
			failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical content does not match the adopted baseline", candidate.Selector()), "rolled-back", adoptTransferDetails("verify canonical content", nil))
			return
		}
		if err := replacement.cleanup(item.entry.ComputedHash); err != nil {
			failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: backup cleanup failed: %v", candidate.Selector(), err), "recorded", nil)
			return
		}
	}
	result.Status = "adopted"
	result.OwnershipResult = new("recorded")
}

func adoptRollbackOwnership(err *adoptError) string {
	switch err.Code {
	case "ownership-rollback-failed":
		return "recorded"
	case "content-rollback-failed":
		return "unchanged"
	case "lock-read-failed":
		return "unknown"
	default:
		return "rolled-back"
	}
}

func rollbackAdoptedUntracked(candidate *adoptCandidate, unpxPath string, observed *lock.File, replacement *adoptReplacement, resolution adoptResolution) *adoptError {
	delete(observed.Skills, candidate.Name)
	if err := adoptLockWrites.unpx(unpxPath, observed); err != nil {
		verified, readErr := adoptLockReads.unpx(unpxPath)
		if readErr != nil {
			return &adoptError{
				Code:    "lock-read-failed",
				Message: fmt.Sprintf("failed to read unpx lock for %q: %v", candidate.Selector(), readErr),
				Details: map[string]any{"operation": "read unpx lock after failed rollback", "inconsistencies": []adoptInconsistency{{Code: "lock-read-failed", Message: "unpx lock state could not be verified after rollback"}}},
			}
		}
		if _, remains := verified.Skills[candidate.Name]; remains {
			return &adoptError{
				Code:    "ownership-rollback-failed",
				Message: fmt.Sprintf("ownership rollback failed for %q: %v", candidate.Selector(), err),
				Details: map[string]any{"operation": "rollback unpx lock", "inconsistencies": []adoptInconsistency{{Code: "unpx-record", Message: "unpx ownership record remains"}}},
			}
		}
	}
	if replacement != nil {
		return replacement.rollback(candidate, resolution)
	}
	return nil
}

func executeAdopt(item adoptPrepared, result *adoptResult) {
	candidate := item.candidate
	if candidate.Origin == "untracked" {
		executeAdoptUntracked(item, result)
		return
	}
	unpxPath, err := lockPath(candidate.Global())
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	npxPath, err := adoptNpxLockPath(candidate.Global())
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	if err := os.MkdirAll(filepath.Dir(unpxPath), 0o755); err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "unchanged", nil)
		return
	}
	releaseUnpx, err := lock.Acquire(unpxPath)
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %s", candidate.Selector(), adoptLockCause(err)), "unchanged", nil)
		return
	}
	defer releaseUnpx()
	releaseNpx, err := uplock.Acquire(npxPath)
	if err != nil {
		failAdopt(result, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %s", candidate.Selector(), adoptLockCause(err)), "unchanged", nil)
		return
	}
	defer releaseNpx()

	unpxLock, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		failAdopt(result, "lock-read-failed", fmt.Sprintf("failed to read unpx lock for %q: %v", candidate.Selector(), err), "unknown", nil)
		return
	}
	npxLock, err := adoptLockReads.npx(npxPath, candidate.Global())
	if err != nil {
		failAdopt(result, "lock-read-failed", fmt.Sprintf("failed to read npx lock for %q: %v", candidate.Selector(), err), "unknown", nil)
		return
	}
	currentNpx, npxOwned := npxLock.Skills[candidate.Name]
	if !npxOwned || !sameAdoptJSON(currentNpx, candidate.NpxRecord) {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: selected npx record changed during adoption", candidate.Selector()), "unchanged", nil)
		return
	}
	previous, hadUnpx := unpxLock.Skills[candidate.Name]
	if candidate.HasUnpx && !hadUnpx {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: existing unpx record disappeared", candidate.Selector()), "unknown", nil)
		return
	}
	if valid, _ := validateAdoptCanonical(candidate.CanonicalPath); !valid {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical skill changed during adoption", candidate.Selector()), "unchanged", nil)
		return
	}
	currentHash, err := hashAdoptCanonical(candidate)
	if err != nil || currentHash != item.canonicalHash {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical content changed during adoption", candidate.Selector()), "unchanged", nil)
		return
	}
	if !hadUnpx {
		unpxLock.Skills[candidate.Name] = item.entry
		if err := adoptLockWrites.unpx(unpxPath, unpxLock); err != nil {
			recoverAdoptUnpxWriteFailure(item, result, unpxPath, npxPath, previous, hadUnpx, err)
			return
		}
	}

	delete(npxLock.Skills, candidate.Name)
	if err := adoptLockWrites.npx(npxPath, npxLock); err != nil {
		recoverAdoptWriteFailure(item, result, unpxPath, npxPath, previous, hadUnpx, !hadUnpx, err)
		return
	}

	verifiedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
	verifiedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
	if unpxErr != nil || npxErr != nil {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: locks could not be re-read", candidate.Selector()), "unknown", nil)
		return
	}
	_, unpxOwned := verifiedUnpx.Skills[candidate.Name]
	_, npxStillOwned := verifiedNpx.Skills[candidate.Name]
	if !unpxOwned || npxStillOwned {
		ownership := "transferred"
		if candidate.HasUnpx {
			ownership = "dual-tracked"
		}
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: final lock state is inconsistent", candidate.Selector()), ownership, nil)
		return
	}
	result.Status = "adopted"
	if candidate.HasUnpx {
		result.OwnershipResult = new("npx-removed")
	} else {
		result.OwnershipResult = new("transferred")
	}
}

func recoverAdoptUnpxWriteFailure(item adoptPrepared, result *adoptResult, unpxPath, npxPath string, previous lock.Entry, hadUnpx bool, writeErr error) {
	candidate := item.candidate
	inconsistencies := make([]adoptInconsistency, 0)
	details := map[string]any{"operation": "write unpx lock", "inconsistencies": inconsistencies}
	observedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
	observedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
	if unpxErr != nil || npxErr != nil {
		failAdopt(result, "ownership-transfer-failed", fmt.Sprintf("ownership transfer failed for %q during write unpx lock: %v", candidate.Selector(), writeErr), "unknown", details)
		return
	}
	_, unpxOwned := observedUnpx.Skills[candidate.Name]
	_, npxOwned := observedNpx.Skills[candidate.Name]
	if !unpxOwned {
		ownership := "unchanged"
		if !npxOwned {
			ownership = "unknown"
		}
		failAdopt(result, "lock-write-failed", fmt.Sprintf("failed to write unpx lock for %q: %v", candidate.Selector(), writeErr), ownership, details)
		return
	}
	if !npxOwned {
		ownership := "transferred"
		if hadUnpx {
			ownership = "npx-removed"
		}
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: unpx write returned an error after npx ownership was removed", candidate.Selector()), ownership, details)
		return
	}

	if hadUnpx {
		observedUnpx.Skills[candidate.Name] = previous
	} else {
		delete(observedUnpx.Skills, candidate.Name)
	}
	rollbackErr := adoptLockWrites.unpx(unpxPath, observedUnpx)
	afterRollback, readErr := adoptLockReads.unpx(unpxPath)
	restored := false
	if readErr == nil {
		current, ok := afterRollback.Skills[candidate.Name]
		restored = hadUnpx && ok && reflect.DeepEqual(current, previous) || !hadUnpx && !ok
	}
	if restored {
		failAdopt(result, "lock-write-failed", fmt.Sprintf("failed to write unpx lock for %q: %v", candidate.Selector(), writeErr), "rolled-back", details)
		return
	}
	if rollbackErr != nil {
		inconsistencies = append(inconsistencies, adoptInconsistency{Code: "lock-write-failed", Message: rollbackErr.Error()})
	}
	if readErr != nil {
		inconsistencies = append(inconsistencies, adoptInconsistency{Code: "lock-read-failed", Message: readErr.Error()})
	}
	if len(inconsistencies) == 0 {
		inconsistencies = append(inconsistencies, adoptInconsistency{Code: "ownership-verification-failed", Message: "rollback did not restore the prior unpx record"})
	}
	details["inconsistencies"] = inconsistencies
	ownership := "dual-tracked"
	if !npxOwned {
		ownership = "transferred"
	}
	failAdopt(result, "ownership-rollback-failed", fmt.Sprintf("ownership rollback failed for %q: %v", candidate.Selector(), inconsistencies[0].Message), ownership, details)
}

func recoverAdoptWriteFailure(item adoptPrepared, result *adoptResult, unpxPath, npxPath string, previous lock.Entry, hadUnpx, wroteUnpx bool, writeErr error) {
	candidate := item.candidate
	observedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
	if npxErr != nil {
		failAdopt(result, "ownership-transfer-failed", fmt.Sprintf("ownership transfer failed for %q during remove npx record: %v", candidate.Selector(), writeErr), "unknown", map[string]any{"operation": "remove npx record", "inconsistencies": []adoptInconsistency{}})
		return
	}
	if _, npxOwned := observedNpx.Skills[candidate.Name]; !npxOwned {
		failAdopt(result, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: npx write returned an error after removal", candidate.Selector()), "transferred", nil)
		return
	}

	inconsistencies := make([]adoptInconsistency, 0)
	if wroteUnpx {
		observedUnpx, err := adoptLockReads.unpx(unpxPath)
		if err != nil {
			inconsistencies = append(inconsistencies, adoptInconsistency{Code: "lock-read-failed", Message: err.Error()})
		} else {
			if hadUnpx {
				observedUnpx.Skills[candidate.Name] = previous
			} else {
				delete(observedUnpx.Skills, candidate.Name)
			}
			if err := adoptLockWrites.unpx(unpxPath, observedUnpx); err != nil {
				inconsistencies = append(inconsistencies, adoptInconsistency{Code: "lock-write-failed", Message: err.Error()})
			}
		}
	}
	details := map[string]any{"operation": "remove npx record", "inconsistencies": inconsistencies}
	if len(inconsistencies) > 0 {
		failAdopt(result, "ownership-rollback-failed", fmt.Sprintf("ownership rollback failed for %q: %v", candidate.Selector(), inconsistencies[0].Message), "dual-tracked", details)
		return
	}
	ownership := "rolled-back"
	if !wroteUnpx {
		ownership = "unchanged"
	}
	failAdopt(result, "lock-write-failed", fmt.Sprintf("failed to write npx lock for %q: %v", candidate.Selector(), writeErr), ownership, details)
}

func adoptTransferDetails(operation string, inconsistencies []adoptInconsistency) map[string]any {
	if inconsistencies == nil {
		inconsistencies = []adoptInconsistency{}
	}
	return map[string]any{"operation": operation, "inconsistencies": inconsistencies}
}

func failAdopt(result *adoptResult, code, message, ownership string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	if code == "ownership-transfer-failed" || code == "ownership-rollback-failed" || code == "content-rollback-failed" || ownership == "rolled-back" {
		if _, ok := details["operation"]; !ok {
			details["operation"] = "ownership transfer"
		}
		if _, ok := details["inconsistencies"]; !ok {
			details["inconsistencies"] = []adoptInconsistency{}
		}
	}
	result.Status = "failed"
	result.OwnershipResult = new(ownership)
	result.Error = &adoptError{Code: code, Message: message, Details: details}
}

func adoptLockCause(err error) string {
	if errors.Is(err, lock.ErrHeld) || errors.Is(err, uplock.ErrMutexHeld) {
		return "another unpx process is running"
	}
	return err.Error()
}

func printAdoptPlan(out io.Writer, plan []adoptPlanEntry) {
	_, _ = fmt.Fprintln(out, "adoption plan")
	_, _ = fmt.Fprintln(out)
	for _, entry := range plan {
		_, _ = fmt.Fprintf(out, "[>] %s\n", entry.Selector)
		if entry.Source != nil {
			_, _ = fmt.Fprintf(out, "    source: %s\n", *entry.Source)
		}
		if entry.Path != nil {
			_, _ = fmt.Fprintf(out, "    path: %s\n", *entry.Path)
		}
		_, _ = fmt.Fprintf(out, "    content: %s\n", adoptContentPhrase(entry.ContentAction))
		_, _ = fmt.Fprintf(out, "    ownership: %s\n", adoptOwnershipActionPhrase(entry.OwnershipAction))
	}
}

func printAdoptResults(out io.Writer, results []adoptResult) {
	for _, result := range results {
		switch result.Status {
		case "adopted":
			_, _ = fmt.Fprintf(out, "[+] adopted %s (content %s; ownership %s)\n",
				result.Selector, adoptContentPhrase(result.ContentAction), adoptOwnershipResultPhrase(result.OwnershipResult))
		case "skipped":
			reason := "already adopted"
			if result.SkipReason != nil && *result.SkipReason == "user-skipped" {
				reason = "skipped by user"
			}
			_, _ = fmt.Fprintf(out, "[i] skipped %s: %s\n", result.Selector, reason)
		case "failed":
			_, _ = fmt.Fprintf(out, "[x] failed %s [%s]: %s\n", result.Selector, result.Error.Code, result.Error.Message)
			_, _ = fmt.Fprintf(out, "    ownership: %s\n", adoptFailedOwnershipPhrase(result.OwnershipResult))
			if inconsistencies, ok := result.Error.Details["inconsistencies"].([]adoptInconsistency); ok {
				for _, inconsistency := range inconsistencies {
					_, _ = fmt.Fprintf(out, "    remaining inconsistency: %s\n", inconsistency.Message)
				}
			}
		}
	}
}

func adoptContentPhrase(action *string) string {
	if action == nil {
		return "unresolved"
	}
	switch *action {
	case "exact":
		return "exact content match"
	case "replace":
		return "replace with remote content"
	case "preserve":
		return "preserve local content"
	default:
		return "unchanged"
	}
}

func adoptOwnershipActionPhrase(action *string) string {
	if action == nil {
		return "unresolved"
	}
	switch *action {
	case "transfer":
		return "npx -> unpx"
	case "record":
		return "untracked -> unpx"
	case "remove-npx":
		return "remove npx record"
	default:
		return "skip"
	}
}

func adoptOwnershipResultPhrase(result *string) string {
	if result == nil {
		return "unknown"
	}
	switch *result {
	case "transferred":
		return "npx -> unpx"
	case "recorded":
		return "untracked -> unpx"
	case "npx-removed":
		return "npx record removed"
	default:
		return *result
	}
}

func adoptFailedOwnershipPhrase(result *string) string {
	if result == nil {
		return "unknown"
	}
	switch *result {
	case "rolled-back":
		return "rolled back"
	case "transferred":
		return "npx -> unpx"
	case "recorded":
		return "untracked -> unpx"
	default:
		return *result
	}
}
