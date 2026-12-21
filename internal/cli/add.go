// Package cli — add.go implements `unpx skills add` at parity with upstream add.ts @
// 57217cf within the v1 scope (SPEC.md Source Coverage and Flag Parity
// Rulings). Flow: parse → fetch → stage in a temp dir inside the store →
// rename into place → create links → write the lock entry last. No rollback
// machinery: the lock is the source of truth, anything else is a stray.
package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unpx/internal/agents"
	"unpx/internal/fetch"
	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/source"

	"golang.org/x/term"
)

// addOptions carries the parsed `add` flags (upstream cli-args.ts).
type addOptions struct {
	source    string   // positional source string
	global    bool     // -g/--global
	globalSet bool     // -g/--global was passed (upstream: global === undefined gates the scope prompt)
	yes       bool     // -y/--yes
	list      bool     // -l/--list
	all       bool     // --all
	agents    []string // -a/--agent (repeatable, comma-separated)
	skills    []string // -s/--skill (repeatable, comma-separated)
	json      bool     // --json
	copy      bool     // --copy
	rename    string   // --rename <name>
	fullDepth bool     // --full-depth (accepted, no-op with notice)
}

// parseAddArgs parses argv for `add`. Exit-2 errors carry their message.
// Mirrors upstream cli-args.ts: boolean switches reject `--switch=value`,
// short switches group (`-gy` = -g -y), value flags take `--flag value`,
// `--flag=value`, or `-fvalue`.
func parseAddArgs(argv []string) (*addOptions, error) {
	o := &addOptions{}

	longSwitches := map[string]*bool{
		"--global": &o.global, "--yes": &o.yes, "--list": &o.list,
		"--all": &o.all, "--json": &o.json, "--copy": &o.copy,
		"--full-depth": &o.fullDepth,
	}
	shortSwitches := map[rune]*bool{'g': &o.global, 'y': &o.yes, 'l': &o.list}

	// nextValue returns the value for a space-separated value flag.
	nextValue := func(i *int, name string) (string, error) {
		*i++
		if *i >= len(argv) {
			return "", fmt.Errorf("%s requires a value", name)
		}
		return argv[*i], nil
	}

	for i := 0; i < len(argv); i++ {
		arg := argv[i]

		// Long value flags.
		if v, ok := strings.CutPrefix(arg, "--agent="); ok {
			o.agents = append(o.agents, splitCSV(v)...)
			continue
		}
		if v, ok := strings.CutPrefix(arg, "--skill="); ok {
			o.skills = append(o.skills, splitCSV(v)...)
			continue
		}
		if v, ok := strings.CutPrefix(arg, "--rename="); ok {
			o.rename = v
			continue
		}
		switch arg {
		case "--agent":
			v, err := nextValue(&i, arg)
			if err != nil {
				return nil, err
			}
			o.agents = append(o.agents, splitCSV(v)...)
			continue
		case "--skill":
			v, err := nextValue(&i, arg)
			if err != nil {
				return nil, err
			}
			o.skills = append(o.skills, splitCSV(v)...)
			continue
		case "--rename":
			v, err := nextValue(&i, arg)
			if err != nil {
				return nil, err
			}
			o.rename = v
			continue
		}

		// Long switches: exact match only; --switch=value is an error.
		if strings.HasPrefix(arg, "--") {
			if arg == "--metadata" {
				return nil, errMetadata
			}
			if arg == "--subagent" {
				return nil, errSubagent
			}
			base, _, hasValue := strings.Cut(arg, "=")
			target, isSwitch := longSwitches[base]
			if isSwitch && hasValue {
				return nil, fmt.Errorf("%s is a switch and takes no value", base)
			}
			if !isSwitch {
				return nil, fmt.Errorf("unknown flag %q", arg)
			}
			*target = true
			if base == "--global" {
				o.globalSet = true
			}
			continue
		}

		// Short flags: grouped switches, or a value flag whose value is the
		// rest of the group or the next argument.
		if rest, ok := strings.CutPrefix(arg, "-"); ok && rest != "" {
			runes := []rune(rest)
			for j := 0; j < len(runes); j++ {
				r := runes[j]
				if target, isSwitch := shortSwitches[r]; isSwitch {
					*target = true
					if r == 'g' {
						o.globalSet = true
					}
					continue
				}
				if r == 'a' || r == 's' {
					var v string
					var err error
					if j+1 < len(runes) {
						v = string(runes[j+1:])
					} else {
						v, err = nextValue(&i, "-"+string(r))
					}
					if err != nil {
						return nil, err
					}
					if r == 'a' {
						o.agents = append(o.agents, splitCSV(v)...)
					} else {
						o.skills = append(o.skills, splitCSV(v)...)
					}
					break
				}
				return nil, fmt.Errorf("unknown flag -%c", r)
			}
			continue
		}

		// Positional: the source string.
		if o.source != "" {
			return nil, fmt.Errorf("unexpected extra argument %q", arg)
		}
		o.source = arg
	}
	return o, nil
}

// splitCSV splits comma-separated flag values (upstream agent/skill flags
// accept both repeated flags and comma lists).
func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// runAdd is the `add` entry point.
func runAdd(argv []string, out, errOut io.Writer) int {
	opts, err := parseAddArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	if opts.fullDepth {
		_, _ = fmt.Fprintln(errOut, "note: --full-depth is a no-op under HTTP fetch (unpx never clones)")
	}
	if err := runAddFlow(opts, out, errOut); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return ExitOK
}

// fetchResult pairs a fetch.Result with the parsed source for lock fields.
type fetchedSource struct {
	src    *source.Source
	result *fetch.Result
}

var errSourceUnsupported = errors.New("source is not supported")

// sourceFetchOptions enables archive confirmation only for an interactive
// terminal. Installation flags such as -y do not bypass this safety prompt.
var sourceFetchOptions = func() fetch.Options {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fetch.Options{}
	}
	return fetch.Options{ConfirmExtraction: prompt.NewPicker().Confirm}
}

// fetchSource parses and fetches the source string.
func fetchSource(input string) (*fetchedSource, error) {
	return fetchSourceWithOptions(input, sourceFetchOptions())
}

func fetchSourceWithOptions(input string, opts fetch.Options) (*fetchedSource, error) {
	src, err := source.Parse(input, source.Options{})
	if err != nil {
		return nil, err
	}

	switch src.Type {
	case source.TypeGitHub:
		ownerRepo := githubOwnerRepo(src.URL)
		if ownerRepo == "" {
			return nil, fmt.Errorf("%w: cannot derive owner/repo from %q", errSourceUnsupported, src.URL)
		}
		res, err := fetch.GitHubArchive(ownerRepo, src.Ref, opts)
		if err != nil {
			return nil, err
		}
		return &fetchedSource{src: src, result: res}, nil

	case source.TypeDownload:
		res, err := fetch.Download(src.URL, opts)
		if errors.Is(err, fetch.ErrGitNotSupported) {
			return nil, fmt.Errorf("%w: %w", errSourceUnsupported, err)
		}
		if err != nil {
			return nil, err
		}
		return &fetchedSource{src: src, result: res}, nil

	case source.TypeLocal:
		// Local sources are not fetched; the flow links/copies from the path.
		return &fetchedSource{src: src}, nil

	default:
		if src.Type == source.TypeGit {
			return nil, fmt.Errorf("%w: %w", errSourceUnsupported, fetch.ErrGitNotSupported)
		}
		return nil, fmt.Errorf("%w: source type %q is not yet supported", errSourceUnsupported, src.Type)
	}
}

// githubOwnerRepo derives "owner/repo" from a github.com URL (upstream
// getOwnerRepo).
func githubOwnerRepo(rawurl string) string {
	u := strings.TrimPrefix(rawurl, "https://github.com/")
	if u == rawurl {
		return ""
	}
	u = strings.TrimSuffix(u, ".git")
	parts := strings.SplitN(u, "/", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// canonicalSkillsDir returns the store dir for the scope (upstream
// getCanonicalSkillsDir): <cwd>/.agents/skills or ~/.agents/skills.
func canonicalSkillsDir(global bool) (string, error) {
	if global {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".agents", "skills"), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, ".agents", "skills"), nil
}

// lockPath returns the unpx lock path for the scope.
func lockPath(global bool) (string, error) {
	if global {
		return lock.GlobalLockPath()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, "unpx-lock.json"), nil
}

// skillDirName returns the installed name: --rename wins, else the SKILL.md
// frontmatter name, else the directory base name.
func skillDirName(root, rename string) string {
	if rename != "" {
		return rename
	}
	if data, err := os.ReadFile(filepath.Join(root, "SKILL.md")); err == nil {
		if name, _ := parseFrontmatterName(string(data)); name != "" {
			return name
		}
	}
	return filepath.Base(root)
}

// parseFrontmatterName extracts the frontmatter name (minimal).
func parseFrontmatterName(content string) (string, string) {
	if !strings.HasPrefix(content, "---") {
		return "", ""
	}
	end := strings.Index(content[3:], "\n---")
	if end < 0 {
		return "", ""
	}
	for _, line := range strings.Split(content[3:3+end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) == "name" {
			return strings.Trim(strings.TrimSpace(v), `"'`), ""
		}
	}
	return "", ""
}

// computeHash returns the SHA-256 of the installed files (sorted relative
// paths + contents) per the spec's computedHash.
func computeHash(root string) (string, error) {
	h := sha256.New()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	for _, rel := range files {
		h.Write([]byte(rel))
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "", err
		}
		h.Write(data)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func hashIndependentAgentResult(res *link.Result) (string, bool, error) {
	if res.Skipped || res.Mode != link.ModeCopy && !res.LinkFailed {
		return "", false, nil
	}
	hash, err := computeHash(res.Path)
	if err != nil {
		return "", false, err
	}
	return hash, true, nil
}

// runAddFlow executes add end to end.
func runAddFlow(opts *addOptions, out io.Writer, _ io.Writer) error {
	if opts.source == "" {
		return errors.New("add requires a source (owner/repo, URL, or path)")
	}

	fs, err := fetchSource(opts.source)
	if err != nil {
		return err
	}
	if fs.result != nil {
		defer func() { _ = os.RemoveAll(fs.result.TempDir) }()
	}

	// The skill root: for archives, the subpath inside the extracted repo.
	root := ""
	if fs.result != nil {
		root = fs.result.RootDir
		if fs.src.Subpath != "" {
			root = filepath.Join(root, filepath.FromSlash(fs.src.Subpath))
			if st, err := os.Stat(root); err != nil || !st.IsDir() {
				return fmt.Errorf("subpath %q not found in source", fs.src.Subpath)
			}
		}
	} else {
		root = fs.src.LocalPath
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			return fmt.Errorf("local source %q is not a directory", root)
		}
	}

	// Discover skills in upstream's priority-directory order. Explicit skill
	// selection retries with full-depth discovery when a requested name is absent.
	skillDirs := discoverSkillDirs(root)
	if missingRequestedSkill(skillDirs, opts.skills) {
		skillDirs = discoverSkillDirsWithFullDepth(root, true)
	}
	if len(skillDirs) == 0 {
		return fmt.Errorf("no SKILL.md found in source")
	}

	// Picker order matches upstream: skills first, then agents. Both run
	// before the lockfile so their lock writes (lastSelectedAgents) can't
	// deadlock against our own held flock.
	selected, err := selectSkillsToInstall(skillDirs, opts)
	if err != nil {
		return err
	}
	targetAgents, err := resolveAgents(opts)
	if err != nil {
		return err
	}

	// Installation scope prompt (upstream add.ts): only when -g was not
	// passed, -y was not passed, and some selected agent supports global.
	if !opts.globalSet && !opts.yes {
		supportsGlobal := false
		for _, a := range targetAgents {
			if agents.Table[a].GlobalSkillsDir != "" {
				supportsGlobal = true
				break
			}
		}
		if supportsGlobal {
			global, err := prompt.NewPicker().SelectScope()
			if err != nil {
				return err
			}
			opts.global = global
		}
	}

	storeDir, err := canonicalSkillsDir(opts.global)
	if err != nil {
		return err
	}
	lp, err := lockPath(opts.global)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
		return err
	}

	// Acquire the lockfile for the whole read-modify-write.
	release, err := lock.Acquire(lp)
	if err != nil {
		return err
	}
	defer release()

	lk, err := lock.Read(lp)
	if err != nil {
		return err
	}

	for _, dir := range selected {
		if err := installOne(dir, fs, opts, targetAgents, lk, storeDir, lp, out); err != nil {
			return err
		}
	}
	return nil
}

var standardSkillDirs = []string{"skills", "skills/.curated", "skills/.experimental", "skills/.system"}

var containerSkipDirs = map[string]bool{
	"node_modules": true,
	".git":         true,
	"__pycache__":  true,
}

var fallbackSkipDirs = map[string]bool{
	"node_modules": true,
	".git":         true,
	"__pycache__":  true,
	"dist":         true,
	"build":        true,
}

// discoverSkillDirs searches upstream's priority directories before falling
// back to a recursive walk. Paths and frontmatter names are deduplicated.
func discoverSkillDirs(root string) []string {
	return discoverSkillDirsWithFullDepth(root, false)
}

// discoverSkillDirsWithFullDepth optionally retains priority results and runs
// the recursive fallback, matching upstream's explicit-selection retry.
func discoverSkillDirsWithFullDepth(root string, fullDepth bool) []string {
	return discoverSkillDirsWithNamePolicy(root, fullDepth, true, false)
}

// discoverSkillDirsForAdoption retains every physical same-named skill path.
func discoverSkillDirsForAdoption(root string) []string {
	return discoverSkillDirsWithNamePolicy(root, true, false, true)
}

func discoverSkillDirsWithNamePolicy(root string, fullDepth, deduplicateNames, unrestricted bool) []string {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return nil
	}
	root = realRoot
	definitionExists := hasSkillMDWithinRoot
	if unrestricted {
		definitionExists = hasAdoptSkillMDWithinRoot
	}

	var dirs []string
	seen := make(map[string]bool)
	seenNames := make(map[string]bool)
	appendDirs := func(foundDirs []string) {
		for _, found := range foundDirs {
			if seen[found] {
				continue
			}
			seen[found] = true
			name := skillFrontmatterName(found)
			if deduplicateNames && name != "" {
				if seenNames[name] {
					continue
				}
				seenNames[name] = true
			}
			dirs = append(dirs, found)
		}
	}

	if definitionExists(root, realRoot) {
		appendDirs([]string{root})
		if !fullDepth {
			return dirs
		}
	}

	priorityDirs := []string{root}
	searchDirs := append([]string{}, standardSkillDirs...)
	searchDirs = append(searchDirs, agentProjectSkillDirs()...)
	for _, dir := range searchDirs {
		candidate, ok := resolveRealCase(root, dir, realRoot)
		if ok {
			priorityDirs = append(priorityDirs, candidate)
		}
	}

	searchPathIsContainer := filepath.Base(filepath.Clean(root)) == "skills"
	if info, err := os.Stat(filepath.Join(root, "skills")); err == nil && info.IsDir() {
		searchPathIsContainer = false
	}

	for i, dir := range priorityDirs {
		maxDepth := 1
		if i > 0 || searchPathIsContainer {
			maxDepth = 3
		}
		appendDirs(collectSkillDirs(dir, maxDepth, 1, realRoot, definitionExists))
	}
	if len(dirs) == 0 || fullDepth {
		if unrestricted {
			appendDirs(findFallbackSkillDirsWithLimit(root, 0, realRoot, -1, definitionExists))
		} else {
			appendDirs(findFallbackSkillDirs(root, 0, realRoot))
		}
	}
	return dirs
}

// missingRequestedSkill reports whether explicit selection needs upstream's
// full-depth discovery retry. An empty request never triggers a retry.
func missingRequestedSkill(dirs, requested []string) bool {
	if len(requested) == 0 {
		return false
	}
	found := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		found[skillDisplayName(dir)] = true
	}
	for _, name := range requested {
		if !found[name] {
			return true
		}
	}
	return false
}

// agentProjectSkillDirs returns upstream's sorted, unique agent directory
// list, including legacy directories retained by the generated agent table.
func agentProjectSkillDirs() []string {
	unique := make(map[string]bool)
	for _, agent := range agents.Table {
		unique[agent.SkillsDir] = true
	}
	for _, dir := range agents.LegacyProjectSkillDirs {
		unique[dir] = true
	}
	delete(unique, "skills")

	dirs := make([]string, 0, len(unique))
	for dir := range unique {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

// resolveRealCase resolves each relative path segment to its on-disk casing.
// Every segment is contained before the next directory is read.
func resolveRealCase(root, relPath, realRoot string) (string, bool) {
	current := root
	for _, segment := range strings.Split(filepath.ToSlash(relPath), "/") {
		if segment == "" || segment == "." {
			continue
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			return "", false
		}

		var match os.DirEntry
		for _, entry := range entries {
			if entry.Name() == segment && (entry.IsDir() || entry.Type()&os.ModeSymlink != 0) {
				match = entry
				break
			}
		}
		if match == nil {
			for _, entry := range entries {
				if strings.EqualFold(entry.Name(), segment) && (entry.IsDir() || entry.Type()&os.ModeSymlink != 0) {
					match = entry
					break
				}
			}
		}
		if match == nil {
			return "", false
		}

		next := filepath.Join(current, match.Name())
		realNext, ok := realPathWithinRoot(realRoot, next)
		if !ok {
			return "", false
		}
		if info, err := os.Stat(realNext); err != nil || !info.IsDir() {
			return "", false
		}
		current = next
	}
	return current, true
}

// collectSkillDirs walks a priority container to maxDepth. A directory with
// SKILL.md is a leaf; skipped containers are not descended into.
func collectSkillDirs(dir string, maxDepth, depth int, realRoot string, definitionExists func(string, string) bool) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := filepath.Join(dir, entry.Name())
		if hasSkillMD(child) {
			if definitionExists(child, realRoot) {
				dirs = append(dirs, child)
			}
			continue
		}
		if depth >= maxDepth || containerSkipDirs[entry.Name()] {
			continue
		}
		dirs = append(dirs, collectSkillDirs(child, maxDepth, depth+1, realRoot, definitionExists)...)
	}
	return dirs
}

// findFallbackSkillDirs reproduces upstream's depth-five recursive fallback.
func findFallbackSkillDirs(dir string, depth int, realRoot string) []string {
	return findFallbackSkillDirsWithLimit(dir, depth, realRoot, 5, hasSkillMDWithinRoot)
}

func findFallbackSkillDirsWithLimit(dir string, depth int, realRoot string, maxDepth int, definitionExists func(string, string) bool) []string {
	if maxDepth >= 0 && depth > maxDepth {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var dirs []string
	if definitionExists(dir, realRoot) {
		dirs = append(dirs, dir)
	}
	for _, entry := range entries {
		if !entry.IsDir() || maxDepth >= 0 && fallbackSkipDirs[entry.Name()] {
			continue
		}
		dirs = append(dirs, findFallbackSkillDirsWithLimit(filepath.Join(dir, entry.Name()), depth+1, realRoot, maxDepth, definitionExists)...)
	}
	return dirs
}

// realPathWithinRoot resolves path and rejects targets outside realRoot.
func realPathWithinRoot(realRoot, path string) (string, bool) {
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	realPath, err = filepath.Abs(realPath)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(realRoot, realPath)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return realPath, true
}

// hasSkillMD detects a skill leaf independently of path containment.
func hasSkillMD(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "SKILL.md"))
	return err == nil && !info.IsDir()
}

// hasAdoptSkillMDWithinRoot accepts the same case-insensitive definition names
// as canonical adoption validation without changing add traversal semantics.
func hasAdoptSkillMDWithinRoot(dir, realRoot string) bool {
	skillFile, ok := findListSkillFile(dir)
	if !ok {
		return false
	}
	realSkillMD, ok := realPathWithinRoot(realRoot, skillFile)
	if !ok {
		return false
	}
	info, err := os.Stat(realSkillMD)
	return err == nil && info.Mode().IsRegular()
}

// hasSkillMDWithinRoot checks the resolved SKILL.md before any later parse.
func hasSkillMDWithinRoot(dir, realRoot string) bool {
	realSkillMD, ok := realPathWithinRoot(realRoot, filepath.Join(dir, "SKILL.md"))
	if !ok {
		return false
	}
	info, err := os.Stat(realSkillMD)
	return err == nil && !info.IsDir()
}

// skillFrontmatterName returns the parsed frontmatter name, if present.
func skillFrontmatterName(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	name, _ := parseFrontmatterName(string(data))
	return name
}

// skillDisplayName returns the picker/lock name for a skill dir: the
// frontmatter name, else the directory base name.
func skillDisplayName(dir string) string {
	if name := skillFrontmatterName(dir); name != "" {
		return name
	}
	return filepath.Base(dir)
}

// selectSkillsToInstall picks skills per flags: -s/--skill selects by name
// (repeatable, comma-separated); -y installs everything; otherwise the
// searchable picker (upstream searchMultiselect with selectAll).
func selectSkillsToInstall(dirs []string, opts *addOptions) ([]string, error) {
	byName := map[string]string{}
	names := make([]string, 0, len(dirs))
	for _, d := range dirs {
		n := skillDisplayName(d)
		byName[n] = d
		names = append(names, n)
	}

	if len(opts.skills) > 0 {
		var out []string
		for _, want := range opts.skills {
			d, ok := byName[want]
			if !ok {
				return nil, fmt.Errorf("skill %q not found in source", want)
			}
			out = append(out, d)
		}
		return out, nil
	}
	if len(dirs) == 1 || opts.yes {
		return dirs, nil
	}

	optsList := make([]prompt.Option, 0, len(dirs))
	for _, n := range names {
		optsList = append(optsList, prompt.Option{Value: n, Label: n})
	}
	selected, err := prompt.NewPicker().MultiSelect("Select skills to install", optsList)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, errors.New("no skills selected")
	}
	out := make([]string, 0, len(selected))
	for _, n := range selected {
		out = append(out, byName[n])
	}
	return out, nil
}

// installOne installs one skill dir: ownership check, stage into the store,
// link per agent, lock entry last.
func installOne(root string, fs *fetchedSource, opts *addOptions, targetAgents []string, lk *lock.File, storeDir, lp string, out io.Writer) error {
	name := skillDirName(root, opts.rename)

	if len(targetAgents) == 0 {
		return errors.New("no agents selected")
	}

	// Ownership check gates every write (SPEC.md). The store entry and each
	// agent link are checked before anything is written.
	own := &prompt.Ownership{
		Yes:   opts.yes,
		Force: false, // --force is not an upstream add flag; reserved
		OwnedByLock: func(path string) bool {
			e, ok := lk.Skills[name]
			if !ok {
				return false
			}
			// Store entry is owned when the lock lists the skill.
			if path == filepath.Join(storeDir, name) {
				return true
			}
			// An agent dir is owned when the entry lists the agent and the
			// path is that agent's <skillsDir>/<name>.
			for _, a := range e.Agents {
				dir, err := agentSkillsDir(a, opts.global)
				if err != nil {
					continue
				}
				if path == filepath.Join(dir, name) {
					return true
				}
			}
			return false
		},
	}
	if err := own.Check(filepath.Join(storeDir, name)); err != nil {
		return err
	}

	mode := link.ModeSymlink
	if opts.copy {
		mode = link.ModeCopy
	}
	if fs.src.Type == source.TypeLocal && !opts.copy {
		mode = link.ModeLink
	}

	// Stage: copy the skill into a temp dir inside the store, then rename
	// into place so the store folder never exists half-extracted.
	var staged bool
	if mode != link.ModeLink {
		tmp, err := stageSkillForInstall(root, storeDir)
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(tmp) }() // no-op after a successful rename
		if err := os.RemoveAll(filepath.Join(storeDir, name)); err != nil {
			return err
		}
		if err := os.Rename(tmp, filepath.Join(storeDir, name)); err != nil {
			return fmt.Errorf("rename staged skill into place: %w", err)
		}
		staged = true
	}
	_ = staged

	// Link/copy into each agent dir.
	usedMode := mode
	installedAgents := []string{}
	agentHashes := make(map[string]string)
	for _, agent := range targetAgents {
		agentDir, err := agentSkillsDir(agent, opts.global)
		if err != nil {
			return err
		}
		target := filepath.Join(agentDir, name)
		if err := own.Check(target); err != nil {
			return err
		}
		res, err := link.Install(root, filepath.Join(storeDir, name), target, mode)
		if err != nil {
			return fmt.Errorf("install for %s: %w", agent, err)
		}
		usedMode = res.Mode
		agentHash, independent, err := hashIndependentAgentResult(res)
		if err != nil {
			return fmt.Errorf("hash agent copy for %s: %w", agent, err)
		}
		if independent {
			agentHashes[agent] = agentHash
		}
		if !res.Skipped {
			installedAgents = append(installedAgents, agent)
		}
	}
	// Hash the installed files for drift detection. Link mode's canonical
	// entry is a symlink back to the source; hash the resolved source tree.
	hashRoot := filepath.Join(storeDir, name)
	if mode == link.ModeLink {
		hashRoot = root
	}
	hash, err := computeHash(hashRoot)
	if err != nil {
		return err
	}

	// Write the lock entry last.
	entry := lock.Entry{
		Source:       sourceLockValue(fs.src),
		SourceURL:    sourceURL(fs.src),
		SourceType:   string(fs.src.Type),
		Ref:          fs.src.Ref,
		SkillPath:    fs.src.Subpath,
		ComputedHash: hash,
		Agents:       installedAgents,
		Mode:         lock.Mode(usedMode),
	}
	if fs.src.Type != source.TypeLocal {
		entry.RemoteHash = hash
	}
	if len(agentHashes) > 0 {
		entry.AgentHashes = agentHashes
	}
	if opts.rename != "" {
		entry.SkillName = skillFrontmatterName(root)
	}
	lk.Skills[name] = entry
	if err := lock.Write(lp, lk); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(out, "installed %s (%s) for %s\n", name, usedMode, strings.Join(installedAgents, ", "))
	return nil
}

// sourceLockValue mirrors upstream's lock `source` field: owner/repo for
// GitHub, the URL for downloads, the path for local sources.
func sourceLockValue(src *source.Source) string {
	if src.Type == source.TypeGitHub {
		return githubOwnerRepo(src.URL)
	}
	if src.Type == source.TypeLocal {
		return src.LocalPath
	}
	return src.URL
}

// sourceURL mirrors upstream's lock `sourceUrl` field.
func sourceURL(src *source.Source) string {
	if src.Type == source.TypeGitHub {
		return src.URL
	}
	if src.Type == source.TypeDownload {
		return src.URL
	}
	return ""
}

const (
	stagingMarkerName    = ".unpx-staging"
	stagingMarkerContent = "unpx:incomplete-staging:v1\n"
)

// stageSkillForInstall leaves a sibling ownership marker until the copy is
// complete, outside the skill payload namespace.
func stageSkillForInstall(root, storeDir string) (string, error) {
	return stageSkillWithMarker(storeDir, func(tmp string) error {
		return copyTreeForAdd(root, tmp)
	})
}

// stageSkillWithMarker shares the interrupted-staging ownership contract with
// canonical and filtered agent-copy installation.
func stageSkillWithMarker(storeDir string, stage func(string) error) (string, error) {
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(storeDir, ".staging-*")
	if err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	marker := tmp + stagingMarkerName
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(tmp)
		_ = os.Remove(marker)
		return "", err
	}
	if err := os.WriteFile(marker, []byte(stagingMarkerContent), 0o600); err != nil {
		return fail(fmt.Errorf("mark staging dir: %w", err))
	}
	if err := stage(tmp); err != nil {
		return fail(fmt.Errorf("stage skill: %w", err))
	}
	if err := os.Remove(marker); err != nil {
		return fail(fmt.Errorf("complete staging dir: %w", err))
	}
	return tmp, nil
}

// copyTreeForAdd copies the skill tree for staging (plain recursive copy;
// store copies always dereference).
func copyTreeForAdd(src, dest string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, fi.Mode().Perm())
	})
}
