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

	"unpx/internal/fetch"
	"unpx/internal/link"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/source"
)

// addOptions carries the parsed `add` flags (upstream cli-args.ts).
type addOptions struct {
	source    string   // positional source string
	global    bool     // -g/--global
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
func parseAddArgs(argv []string) (*addOptions, error) {
	o := &addOptions{}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "-g" || arg == "--global":
			o.global = true
		case arg == "-y" || arg == "--yes":
			o.yes = true
		case arg == "-l" || arg == "--list":
			o.list = true
		case arg == "--all":
			o.all = true
		case arg == "--json":
			o.json = true
		case arg == "--copy":
			o.copy = true
		case arg == "--full-depth":
			o.fullDepth = true
		case arg == "--metadata":
			return nil, errMetadata
		case arg == "--subagent":
			return nil, errSubagent
		case arg == "-a" || arg == "--agent":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", arg)
			}
			o.agents = append(o.agents, splitCSV(argv[i])...)
		case strings.HasPrefix(arg, "--agent="):
			o.agents = append(o.agents, splitCSV(strings.TrimPrefix(arg, "--agent="))...)
		case arg == "-s" || arg == "--skill":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", arg)
			}
			o.skills = append(o.skills, splitCSV(argv[i])...)
		case strings.HasPrefix(arg, "--skill="):
			o.skills = append(o.skills, splitCSV(strings.TrimPrefix(arg, "--skill="))...)
		case arg == "--rename":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("--rename requires a value")
			}
			o.rename = argv[i]
		case strings.HasPrefix(arg, "--rename="):
			o.rename = strings.TrimPrefix(arg, "--rename=")
		case strings.HasPrefix(arg, "-"):
			return nil, fmt.Errorf("unknown flag %q", arg)
		default:
			if o.source != "" {
				return nil, fmt.Errorf("unexpected extra argument %q", arg)
			}
			o.source = arg
		}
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

// fetchSource parses and fetches the source string.
func fetchSource(input string) (*fetchedSource, error) {
	src, err := source.Parse(input, source.Options{})
	if err != nil {
		return nil, err
	}

	switch src.Type {
	case source.TypeGitHub:
		ownerRepo := githubOwnerRepo(src.URL)
		if ownerRepo == "" {
			return nil, fmt.Errorf("cannot derive owner/repo from %q", src.URL)
		}
		res, err := fetch.GitHubArchive(ownerRepo, src.Ref, fetch.Options{})
		if err != nil {
			return nil, err
		}
		return &fetchedSource{src: src, result: res}, nil

	case source.TypeDownload:
		res, err := fetch.Download(src.URL, fetch.Options{})
		if err != nil {
			return nil, err
		}
		return &fetchedSource{src: src, result: res}, nil

	case source.TypeLocal:
		// Local sources are not fetched; the flow links/copies from the path.
		return &fetchedSource{src: src}, nil

	default:
		return nil, fmt.Errorf("source type %q is not yet supported", src.Type)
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

	storeDir, err := canonicalSkillsDir(opts.global)
	if err != nil {
		return err
	}
	lp, err := lockPath(opts.global)
	if err != nil {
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

	name := skillDirName(root, opts.rename)

	// Resolve target agents.
	targetAgents, err := resolveAgents(opts)
	if err != nil {
		return err
	}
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
		if err := os.MkdirAll(storeDir, 0o755); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(storeDir, ".staging-*")
		if err != nil {
			return fmt.Errorf("create staging dir: %w", err)
		}
		defer func() { _ = os.RemoveAll(tmp) }() // no-op after a successful rename
		if err := copyTreeForAdd(root, tmp); err != nil {
			return fmt.Errorf("stage skill: %w", err)
		}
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
	if opts.rename != "" {
		entry.SkillName = originalSkillName(root)
	}
	lk.Skills[name] = entry
	if err := lock.Write(lp, lk); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(out, "installed %s (%s) for %s\n", name, usedMode, strings.Join(installedAgents, ", "))
	return nil
}

// originalSkillName returns the SKILL.md frontmatter name (the pre-rename
// name) for the lock's skillName field.
func originalSkillName(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil {
		return ""
	}
	name, _ := parseFrontmatterName(string(data))
	return name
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
