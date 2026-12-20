package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unpx/internal/fetch"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/source"
)

func validateAdoptAssignments(opts *adoptOptions, selected []*adoptCandidate) (map[string]string, map[string]string, map[string]string, *adoptError) {
	sources, err := validateAdoptAssignmentMap("--source", opts.sources, selected)
	if err != nil {
		return nil, nil, nil, err
	}
	paths, err := validateAdoptAssignmentMap("--path", opts.paths, selected)
	if err != nil {
		return nil, nil, nil, err
	}
	contents, err := validateAdoptAssignmentMap("--content", opts.contents, selected)
	if err != nil {
		return nil, nil, nil, err
	}
	return sources, paths, contents, nil
}

func validateAdoptAssignmentMap(flag string, values map[string]string, selected []*adoptCandidate) (map[string]string, *adoptError) {
	result := make(map[string]string, len(values))
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := values[key]
		var matches []*adoptCandidate
		for _, candidate := range selected {
			if candidate.Name == key || candidate.Selector() == key {
				matches = append(matches, candidate)
			}
		}
		if len(matches) == 0 {
			return nil, adoptUsage("unknown-input-key", fmt.Sprintf("unknown skill key %q for %s", key, flag), nil)
		}
		if len(matches) > 1 || matches[0].Origin != "untracked" {
			return nil, adoptUsage("inapplicable-input-key", fmt.Sprintf("%s is not applicable to %q", flag, key), nil)
		}
		candidate := matches[0]
		if _, duplicate := result[candidate.Selector()]; duplicate {
			return nil, adoptUsage("duplicate-input-key", fmt.Sprintf("duplicate %s assignment for %q", flag, key), nil)
		}
		switch flag {
		case "--content":
			if value != "replace" && value != "preserve" {
				return nil, adoptUsage("invalid-assignment", fmt.Sprintf("invalid --content assignment %q; use <skill>=<replace|preserve>", key+"="+value), nil)
			}
		case "--source":
			parsed, err := source.Parse(value, source.Options{})
			if err != nil || parsed.Type != source.TypeGitHub || parsed.Ref != "" || parsed.SkillFilter != "" || parsed.Subpath != "" ||
				strings.Contains(value, "://") || strings.Count(value, "/") != 1 || githubOwnerRepo(parsed.URL) == "" {
				return nil, adoptUsage("invalid-assignment", fmt.Sprintf("invalid --source assignment %q; use <skill>=<owner/repo>", key+"="+value), nil)
			}
			value = githubOwnerRepo(parsed.URL)
		default:
			clean := filepath.Clean(filepath.FromSlash(value))
			if filepath.IsAbs(filepath.FromSlash(value)) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
				return nil, adoptUsage("invalid-assignment", fmt.Sprintf("invalid --path assignment %q; use <skill>=<repo/path>", key+"="+value), nil)
			}
			value = filepath.ToSlash(clean)
		}
		result[candidate.Selector()] = value
	}
	return result, nil
}

type adoptRemotePath struct {
	Path string
	Hash string
}

type adoptRemoteSource struct {
	Source     string
	SourceURL  string
	CatalogIDs []string
	Paths      []adoptRemotePath
	Err        *adoptError
}

type adoptResolution struct {
	Source    string
	SourceURL string
	Path      string
	Hash      string
	LocalHash string
	Action    string
	Skip      bool
}

func resolveAdoptUntracked(candidate *adoptCandidate, fetchOpts fetch.Options, sourceAssignments, pathAssignments map[string]string, interactive bool, picker adoptPicker) (adoptResolution, *adoptError) {
	localHash, err := hashAdoptCanonical(candidate)
	if err != nil {
		return adoptResolution{}, &adoptError{
			Code:    "invalid-canonical-skill",
			Message: fmt.Sprintf("canonical skill for %q is missing or invalid: %v", candidate.Selector(), err),
			Details: map[string]any{},
		}
	}

	manualSource, manual := sourceAssignments[candidate.Selector()]
	pathFilter := pathAssignments[candidate.Selector()]
	displayName := adoptSkillDefinitionName(candidate.CanonicalPath, adoptReadFile)
	var sources []*adoptRemoteSource
	if manual {
		sources = append(sources, fetchAdoptRemoteSource(candidate, manualSource, fetchOpts))
	} else {
		results, err := searchSkillsAPI(displayName, "")
		if err != nil {
			return adoptResolution{}, &adoptError{
				Code:    "source-search-failed",
				Message: fmt.Sprintf("skills.sh search failed for %q: %s", candidate.Selector(), searchErrorCause(err)),
				Details: adoptSourceDetails(lock.Entry{SkillPath: pathFilter}),
			}
		}
		bySource := make(map[string]*adoptRemoteSource)
		for _, result := range results {
			if result.Name != displayName {
				continue
			}
			if existing := bySource[result.Source]; existing != nil {
				existing.CatalogIDs = append(existing.CatalogIDs, result.Slug)
				continue
			}
			remote := fetchAdoptRemoteSource(candidate, result.Source, fetchOpts)
			remote.CatalogIDs = append(remote.CatalogIDs, result.Slug)
			bySource[result.Source] = remote
		}
		if len(bySource) == 0 {
			if interactive {
				return resolveAdoptInteractiveManualChoice(candidate, localHash, pathFilter, fetchOpts, picker)
			}
			return adoptResolution{}, &adoptError{
				Code:    "source-not-found",
				Message: fmt.Sprintf("no skills.sh source found for %q; use --source <skill>=<owner/repo>", candidate.Selector()),
				Details: adoptSourceDetails(lock.Entry{SkillPath: pathFilter}),
			}
		}
		for _, remote := range bySource {
			sources = append(sources, remote)
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Source < sources[j].Source })

	var paths []adoptResolution
	var failures []*adoptError
	for _, remote := range sources {
		if remote.Err != nil {
			adoptPreserveErrorPath(remote.Err, pathFilter)
			failures = append(failures, remote.Err)
			continue
		}
		for _, path := range remote.Paths {
			if !adoptPathMatchesFilter(path.Path, pathFilter) {
				continue
			}
			paths = append(paths, adoptResolution{Source: remote.Source, SourceURL: remote.SourceURL, Path: path.Path, Hash: path.Hash})
		}
	}
	representedSources := make(map[string]bool)
	for _, path := range paths {
		representedSources[path.Source] = true
	}
	var matches []adoptResolution
	for _, path := range paths {
		if path.Hash == localHash {
			matches = append(matches, path)
		}
	}
	if len(matches) == 1 && len(failures) == 0 {
		return matches[0], nil
	}
	if manual {
		if interactive && sources[0].Err == nil {
			return resolveAdoptInteractivePaths(candidate, sources[0], localHash, pathFilter, picker)
		}
		if sources[0].Err != nil {
			return adoptResolution{}, sources[0].Err
		}
		if len(paths) == 0 {
			return adoptResolution{}, adoptPathNotFound(candidate, manualSource, pathFilter)
		}
		if len(paths) > 1 {
			if pathFilter != "" {
				return adoptResolution{}, adoptSourceAmbiguous(candidate, manualSource, pathFilter)
			}
			return adoptResolution{}, adoptPathRequired(candidate, manualSource)
		}
		return adoptContentDecision(candidate, paths[0], localHash)
	}
	if interactive {
		return resolveAdoptInteractiveSources(candidate, sources, localHash, pathFilter, fetchOpts, picker)
	}
	if len(paths) == 0 && len(failures) > 0 {
		return adoptResolution{}, failures[0]
	}
	if pathFilter != "" && len(failures) == 0 {
		if len(paths) == 1 {
			return adoptContentDecision(candidate, paths[0], localHash)
		}
		if len(paths) > 1 && len(representedSources) == 1 {
			return adoptResolution{}, adoptSourceAmbiguous(candidate, paths[0].Source, pathFilter)
		}
	}
	if len(sources) > 1 || len(failures) > 0 {
		return adoptResolution{}, adoptSourceRequired(candidate, pathFilter)
	}
	if len(paths) > 1 {
		return adoptResolution{}, adoptPathRequired(candidate, sources[0].Source)
	}
	if len(paths) == 1 {
		return adoptContentDecision(candidate, paths[0], localHash)
	}
	if pathFilter != "" {
		return adoptResolution{}, adoptPathNotFound(candidate, sources[0].Source, pathFilter)
	}
	return adoptResolution{}, &adoptError{
		Code:    "source-discovery-failed",
		Message: fmt.Sprintf("failed to discover skill %q in source %q: installed skill not found", candidate.Name, sources[0].Source),
		Details: adoptSourceDetails(lock.Entry{Source: sources[0].Source}),
	}
}

func resolveAdoptInteractiveSources(candidate *adoptCandidate, sources []*adoptRemoteSource, localHash, pathFilter string, fetchOpts fetch.Options, picker adoptPicker) (adoptResolution, *adoptError) {
	var usable []*adoptRemoteSource
	var failures []*adoptError
	for _, remote := range sources {
		if remote.Err != nil {
			adoptPreserveErrorPath(remote.Err, pathFilter)
			failures = append(failures, remote.Err)
			continue
		}
		if len(adoptPathsForSource(remote, pathFilter)) > 0 {
			usable = append(usable, remote)
		}
	}
	if len(usable) == 0 {
		if len(failures) > 0 {
			return adoptResolution{}, failures[0]
		}
		sourceName := ""
		for _, remote := range sources {
			if remote.Err != nil {
				continue
			}
			if sourceName != "" {
				sourceName = ""
				break
			}
			sourceName = remote.Source
		}
		if pathFilter != "" {
			return adoptResolution{}, adoptPathNotFound(candidate, sourceName, pathFilter)
		}
		return adoptResolution{}, adoptRemoteDiscoveryError(candidate, sourceName, errors.New("installed skill not found"))
	}
	if len(usable) == 1 && len(failures) == 0 {
		return resolveAdoptInteractivePaths(candidate, usable[0], localHash, pathFilter, picker)
	}
	options := make([]prompt.Option, 0, len(usable)+2)
	for _, remote := range usable {
		options = append(options, prompt.Option{Value: remote.Source, Label: remote.Source, Hint: strings.Join(remote.CatalogIDs, ", ")})
	}
	options = append(options,
		prompt.Option{Value: "manual", Label: "enter a GitHub source"},
		prompt.Option{Value: "skip", Label: "skip this skill"},
	)
	choice, err := picker.Select("select source for "+candidate.Selector(), options)
	if errors.Is(err, prompt.ErrCancelled) {
		return adoptResolution{Skip: true}, nil
	}
	if err != nil {
		return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	switch choice {
	case "manual":
		return resolveAdoptInteractiveManual(candidate, localHash, pathFilter, fetchOpts, picker)
	case "skip":
		return adoptResolution{Skip: true}, nil
	}
	for _, remote := range usable {
		if remote.Source == choice {
			return resolveAdoptInteractivePaths(candidate, remote, localHash, pathFilter, picker)
		}
	}
	return adoptResolution{}, adoptSourceRequired(candidate, pathFilter)
}

func resolveAdoptInteractiveManualChoice(candidate *adoptCandidate, localHash, pathFilter string, fetchOpts fetch.Options, picker adoptPicker) (adoptResolution, *adoptError) {
	choice, err := picker.Select("select source for "+candidate.Selector(), []prompt.Option{
		{Value: "manual", Label: "enter a GitHub source"},
		{Value: "skip", Label: "skip this skill"},
	})
	if errors.Is(err, prompt.ErrCancelled) {
		return adoptResolution{Skip: true}, nil
	}
	if err != nil {
		return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	if choice == "skip" {
		return adoptResolution{Skip: true}, nil
	}
	return resolveAdoptInteractiveManual(candidate, localHash, pathFilter, fetchOpts, picker)
}

func resolveAdoptInteractiveManual(candidate *adoptCandidate, localHash, pathFilter string, fetchOpts fetch.Options, picker adoptPicker) (adoptResolution, *adoptError) {
	rawSource, err := picker.Input("GitHub source for " + candidate.Selector())
	if errors.Is(err, prompt.ErrCancelled) {
		return adoptResolution{Skip: true}, nil
	}
	if err != nil {
		return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	rawSource = strings.TrimSpace(rawSource)
	if rawSource == "" {
		return adoptResolution{}, &adoptError{
			Code:    "source-not-found",
			Message: fmt.Sprintf("no skills.sh source found for %q; use --source <skill>=<owner/repo>", candidate.Selector()),
			Details: adoptSourceDetails(lock.Entry{SkillPath: pathFilter}),
		}
	}
	path, err := picker.Input("repository path for " + candidate.Selector() + " (optional)")
	if errors.Is(err, prompt.ErrCancelled) {
		return adoptResolution{Skip: true}, nil
	}
	if err != nil {
		return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	path = strings.TrimSpace(path)
	if path == "" {
		path = pathFilter
	}
	if path != "" {
		clean := filepath.Clean(filepath.FromSlash(path))
		if filepath.IsAbs(filepath.FromSlash(path)) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return adoptResolution{}, adoptPathNotFound(candidate, rawSource, path)
		}
		path = filepath.ToSlash(clean)
	}
	remote := fetchAdoptRemoteSource(candidate, rawSource, fetchOpts)
	return resolveAdoptInteractivePaths(candidate, remote, localHash, path, picker)
}

func resolveAdoptInteractivePaths(candidate *adoptCandidate, remote *adoptRemoteSource, localHash, pathFilter string, picker adoptPicker) (adoptResolution, *adoptError) {
	if remote.Err != nil {
		adoptPreserveErrorPath(remote.Err, pathFilter)
		return adoptResolution{}, remote.Err
	}
	paths := adoptPathsForSource(remote, pathFilter)
	if len(paths) == 0 {
		return adoptResolution{}, adoptPathNotFound(candidate, remote.Source, pathFilter)
	}
	var matches []adoptResolution
	for _, path := range paths {
		if path.Hash == localHash {
			matches = append(matches, path)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(paths) == 1 {
		return adoptContentDecision(candidate, paths[0], localHash)
	}
	if pathFilter != "" {
		return adoptResolution{}, adoptSourceAmbiguous(candidate, remote.Source, pathFilter)
	}
	options := make([]prompt.Option, 0, len(paths))
	for _, path := range paths {
		hint := "content differs"
		if path.Hash == localHash {
			hint = "exact content match"
		}
		options = append(options, prompt.Option{Value: path.Path, Label: path.Path, Hint: hint})
	}
	choice, err := picker.Select("select repository path for "+candidate.Selector(), options)
	if errors.Is(err, prompt.ErrCancelled) {
		return adoptResolution{Skip: true}, nil
	}
	if err != nil {
		return adoptResolution{}, &adoptError{Code: "interaction-failed", Message: err.Error(), Details: map[string]any{}}
	}
	for _, path := range paths {
		if path.Path == choice {
			if path.Hash == localHash {
				return path, nil
			}
			return adoptContentDecision(candidate, path, localHash)
		}
	}
	return adoptResolution{}, adoptPathRequired(candidate, remote.Source)
}

func adoptPreserveErrorPath(err *adoptError, path string) {
	if path == "" || err == nil || err.Details == nil {
		return
	}
	if existing, ok := err.Details["path"].(string); !ok || existing == "" {
		err.Details["path"] = path
	}
}

func adoptSkillDefinitionName(dir string, readFile func(string) ([]byte, error)) string {
	if skillFile, ok := findListSkillFile(dir); ok {
		if data, err := readFile(skillFile); err == nil {
			if name, valid := parseListSkillDefinition(string(data)); valid {
				return name
			}
		}
	}
	return filepath.Base(dir)
}

func adoptPathMatchesFilter(candidatePath, pathFilter string) bool {
	if pathFilter == "" || pathFilter == "." {
		return true
	}
	return candidatePath == pathFilter || strings.HasPrefix(candidatePath, strings.TrimSuffix(pathFilter, "/")+"/")
}

func adoptPathsForSource(remote *adoptRemoteSource, pathFilter string) []adoptResolution {
	paths := make([]adoptResolution, 0, len(remote.Paths))
	for _, path := range remote.Paths {
		if !adoptPathMatchesFilter(path.Path, pathFilter) {
			continue
		}
		paths = append(paths, adoptResolution{Source: remote.Source, SourceURL: remote.SourceURL, Path: path.Path, Hash: path.Hash})
	}
	return paths
}

func adoptPathNotFound(candidate *adoptCandidate, sourceName, path string) *adoptError {
	cause := "installed skill not found"
	if path != "" {
		cause = fmt.Sprintf("repository path %q did not identify skill %q", path, candidate.Name)
	}
	return &adoptError{
		Code:    "source-discovery-failed",
		Message: fmt.Sprintf("failed to discover skill %q in source %q: %s", candidate.Name, sourceName, cause),
		Details: adoptSourceDetails(lock.Entry{Source: sourceName, SkillPath: path}),
	}
}

func adoptSourceAmbiguous(candidate *adoptCandidate, sourceName, path string) *adoptError {
	return &adoptError{
		Code:    "source-ambiguous",
		Message: fmt.Sprintf("source %q has multiple matching skills for %q; use --path <skill>=<repo/path>", sourceName, candidate.Selector()),
		Details: adoptSourceDetails(lock.Entry{Source: sourceName, SkillPath: path}),
	}
}

func fetchAdoptRemoteSource(candidate *adoptCandidate, rawSource string, fetchOpts fetch.Options) *adoptRemoteSource {
	remote := &adoptRemoteSource{Source: rawSource}
	parsed, err := source.Parse(rawSource, source.Options{})
	if err != nil || parsed.Type != source.TypeGitHub || githubOwnerRepo(parsed.URL) == "" {
		cause := "only GitHub sources are supported"
		if err != nil {
			cause = err.Error()
		} else if parsed.Type != source.TypeGitHub {
			cause = fmt.Sprintf("source type %q is not supported for adoption", parsed.Type)
		}
		remote.Err = &adoptError{
			Code:    "source-unsupported",
			Message: fmt.Sprintf("unsupported source %q for %q: %s", rawSource, candidate.Selector(), cause),
			Details: adoptSourceDetails(lock.Entry{Source: rawSource}),
		}
		return remote
	}
	remote.Source = githubOwnerRepo(parsed.URL)
	fetched, err := fetchSourceWithOptions(remote.Source, fetchOpts)
	if err != nil {
		code := "source-fetch-failed"
		message := fmt.Sprintf("failed to fetch source %q for %q: %v", remote.Source, candidate.Selector(), err)
		if errors.Is(err, errSourceUnsupported) || errors.Is(err, fetch.ErrGitNotSupported) {
			code = "source-unsupported"
			message = fmt.Sprintf("unsupported source %q for %q: %v", remote.Source, candidate.Selector(), err)
		}
		remote.Err = &adoptError{Code: code, Message: message, Details: adoptSourceDetails(lock.Entry{Source: remote.Source})}
		return remote
	}
	remote.SourceURL = sourceURL(fetched.src)
	defer func() { _ = os.RemoveAll(fetched.result.TempDir) }()
	root, err := filepath.EvalSymlinks(fetched.result.RootDir)
	if err != nil {
		remote.Err = adoptRemoteDiscoveryError(candidate, remote.Source, err)
		return remote
	}
	root, err = filepath.Abs(root)
	if err != nil {
		remote.Err = adoptRemoteDiscoveryError(candidate, remote.Source, err)
		return remote
	}
	displayName := adoptSkillDefinitionName(candidate.CanonicalPath, adoptReadFile)
	for _, dir := range discoverSkillDirsForAdoption(root) {
		if adoptSkillDefinitionName(dir, os.ReadFile) != displayName {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			remote.Err = adoptRemoteDiscoveryError(candidate, remote.Source, err)
			return remote
		}
		hash, err := computeHash(dir)
		if err != nil {
			remote.Err = &adoptError{
				Code:    "source-fetch-failed",
				Message: fmt.Sprintf("failed to fetch source %q for %q: %v", remote.Source, candidate.Selector(), err),
				Details: adoptSourceDetails(lock.Entry{Source: remote.Source, SkillPath: filepath.ToSlash(rel)}),
			}
			return remote
		}
		remote.Paths = append(remote.Paths, adoptRemotePath{Path: filepath.ToSlash(rel), Hash: hash})
	}
	sort.Slice(remote.Paths, func(i, j int) bool { return remote.Paths[i].Path < remote.Paths[j].Path })
	if len(remote.Paths) == 0 {
		remote.Err = adoptRemoteDiscoveryError(candidate, remote.Source, errors.New("installed skill not found"))
	}
	return remote
}

func adoptRemoteDiscoveryError(candidate *adoptCandidate, sourceName string, err error) *adoptError {
	return &adoptError{
		Code:    "source-discovery-failed",
		Message: fmt.Sprintf("failed to discover skill %q in source %q: %v", candidate.Name, sourceName, err),
		Details: adoptSourceDetails(lock.Entry{Source: sourceName}),
	}
}

func adoptSourceRequired(candidate *adoptCandidate, path string) *adoptError {
	return &adoptError{
		Code:    "source-required",
		Message: fmt.Sprintf("source selection required for %q; use --source <skill>=<owner/repo>", candidate.Selector()),
		Details: adoptSourceDetails(lock.Entry{SkillPath: path}),
	}
}

func adoptPathRequired(candidate *adoptCandidate, sourceName string) *adoptError {
	return &adoptError{
		Code:    "path-required",
		Message: fmt.Sprintf("repository path required for %q; use --path <skill>=<repo/path>", candidate.Selector()),
		Details: adoptSourceDetails(lock.Entry{Source: sourceName}),
	}
}

func adoptContentDecision(candidate *adoptCandidate, resolution adoptResolution, localHash string) (adoptResolution, *adoptError) {
	resolution.LocalHash = localHash
	return resolution, adoptContentRequired(candidate, resolution)
}

func adoptContentRequired(candidate *adoptCandidate, resolution adoptResolution) *adoptError {
	return &adoptError{
		Code:    "content-required",
		Message: fmt.Sprintf("remote content differs for %q; use --content <skill>=<replace|preserve>", candidate.Selector()),
		Details: adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path}),
	}
}
