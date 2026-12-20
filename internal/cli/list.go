// Package cli — list.go implements `unpx skills list` (alias ls). It discovers
// valid skills on disk, correlates them with the unpx and upstream locks, and
// renders tracking relationships as text or JSON.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unpx/internal/agents"
	"unpx/internal/lock"
	"unpx/internal/uplock"
)

// listOptions carries the parsed `list` flags.
type listOptions struct {
	global bool
	json   bool
	agent  []string
}

// parseListArgs parses argv for `list`.
func parseListArgs(argv []string) (*listOptions, error) {
	o := &listOptions{}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "-g" || arg == "--global":
			o.global = true
		case arg == "--json":
			o.json = true
		case arg == "-a" || arg == "--agent":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", arg)
			}
			o.agent = append(o.agent, splitCSV(argv[i])...)
		case strings.HasPrefix(arg, "--agent="):
			o.agent = append(o.agent, splitCSV(strings.TrimPrefix(arg, "--agent="))...)
		case strings.HasPrefix(arg, "-"):
			return nil, fmt.Errorf("unknown flag %q", arg)
		default:
			return nil, fmt.Errorf("unexpected argument %q", arg)
		}
	}
	for _, a := range o.agent {
		if _, ok := agents.Table[a]; !ok {
			return nil, fmt.Errorf("unknown agent %q", a)
		}
	}
	return o, nil
}

// listEntry is the JSON output shape (upstream list.ts).
type listEntry struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Scope       string   `json:"scope"`
	Agents      []string `json:"agents"`
	Source      string   `json:"source"`
	SourceURL   string   `json:"sourceUrl,omitempty"`
	SourceType  string   `json:"sourceType"`
	RenamedFrom string   `json:"renamedFrom,omitempty"`
	// Status is "installed" or "missing" (in the lock, not on disk), matching
	// upstream list.ts. Omitted when installed for backward compatibility.
	Status string `json:"status,omitempty"`
	// ManagedBy is "unpx" (our lock) or "npx skills" (upstream lock). Upstream
	// has no equivalent; unpx adds it to tell the two apart (SPEC.md M3).
	ManagedBy string `json:"managedBy"`
}

// MarshalJSON retains the existing fields while representing absent paths and
// lock metadata as null rather than empty strings.
func (e listEntry) MarshalJSON() ([]byte, error) {
	optional := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	optionalMetadata := func(value string) any {
		if value != "" {
			return value
		}
		if e.ManagedBy == "" {
			return json.RawMessage("null")
		}
		return nil
	}
	var path *string
	if e.Status != "missing" {
		path = &e.Path
	}
	return json.Marshal(struct {
		Name        string   `json:"name"`
		Path        *string  `json:"path"`
		Scope       string   `json:"scope"`
		Agents      []string `json:"agents"`
		Source      *string  `json:"source"`
		SourceURL   any      `json:"sourceUrl,omitempty"`
		SourceType  *string  `json:"sourceType"`
		RenamedFrom any      `json:"renamedFrom,omitempty"`
		Status      string   `json:"status,omitempty"`
		ManagedBy   *string  `json:"managedBy"`
	}{
		Name: e.Name, Path: path, Scope: e.Scope, Agents: e.Agents,
		Source: optional(e.Source), SourceURL: optionalMetadata(e.SourceURL),
		SourceType: optional(e.SourceType), RenamedFrom: optionalMetadata(e.RenamedFrom),
		Status: e.Status, ManagedBy: optional(e.ManagedBy),
	})
}

// runList is the `list` entry point.
func runList(argv []string, out, errOut io.Writer) int {
	opts, err := parseListArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	if err := runListFlow(opts, out); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return ExitOK
}

// runListFlow executes list end to end.
func runListFlow(opts *listOptions, out io.Writer) error {
	lp, err := lockPath(opts.global)
	if err != nil {
		return err
	}
	lk, err := lock.Read(lp)
	if err != nil {
		return err
	}
	storeDir, err := canonicalSkillsDir(opts.global)
	if err != nil {
		return err
	}
	scope := "project"
	if opts.global {
		scope = "global"
	}

	unpxLocks := make(map[string]listEntry, len(lk.Skills))
	for name, e := range lk.Skills {
		unpxLocks[name] = listEntry{
			Name: name, Scope: scope, Agents: e.Agents, Source: e.Source,
			SourceURL: e.SourceURL, SourceType: e.SourceType, RenamedFrom: e.SkillName,
			ManagedBy: "unpx",
		}
	}
	npxLocks, err := upstreamListLocks(opts.global)
	if err != nil {
		return err
	}

	discovered, err := discoverCanonicalSkills(storeDir, scope)
	if err != nil {
		return err
	}
	var tracked, missing, untracked []listEntry
	matchedUnpx := make(map[string]bool)
	matchedNpx := make(map[string]bool)
	for _, skill := range discovered {
		relationships := 0
		if key, e, ok := findListLock(unpxLocks, skill.Name); ok {
			matchedUnpx[key] = true
			if len(opts.agent) == 0 || len(intersect(e.Agents, opts.agent)) > 0 {
				e.Name, e.Path = skill.Name, skill.Path
				tracked = append(tracked, e)
				relationships++
			}
		}
		if key, e, ok := findListLock(npxLocks, skill.Name); ok {
			matchedNpx[key] = true
			e.Name, e.Path = skill.Name, skill.Path
			tracked = append(tracked, e)
			relationships++
		}
		if relationships == 0 && len(opts.agent) == 0 {
			untracked = append(untracked, skill)
		}
	}

	for key, e := range unpxLocks {
		if matchedUnpx[key] || (len(opts.agent) > 0 && len(intersect(e.Agents, opts.agent)) == 0) {
			continue
		}
		e.Status = "missing"
		missing = append(missing, e)
	}
	for key, e := range npxLocks {
		if matchedNpx[key] {
			continue
		}
		e.Status = "missing"
		missing = append(missing, e)
	}

	sortListEntries(tracked)
	sortListEntries(missing)
	sortListEntries(untracked)
	if opts.json {
		all := append(tracked, missing...)
		all = append(all, untracked...)
		if all == nil {
			all = []listEntry{}
		}
		data, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}

	if len(tracked)+len(missing)+len(untracked) == 0 {
		_, _ = fmt.Fprintf(out, "No %s skills found.\n", scope)
		return nil
	}
	printListText(out, tracked, missing, untracked)
	return nil
}

// discoverCanonicalSkills returns valid skills in the canonical store. A
// directory without readable string name and description frontmatter is not a skill.
func discoverCanonicalSkills(storeDir, scope string) ([]listEntry, error) {
	dirs, err := os.ReadDir(storeDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read skills directory: %w", err)
	}
	seen := make(map[string]bool)
	var skills []listEntry
	for _, dir := range dirs {
		path := filepath.Join(storeDir, dir.Name())
		skillFile, ok := findListSkillFile(path)
		if !ok {
			continue
		}
		data, err := os.ReadFile(skillFile)
		if err != nil {
			continue
		}
		name, ok := parseListSkillDefinition(string(data))
		if !ok {
			continue
		}
		identity := sanitizeName(name)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		skills = append(skills, listEntry{Name: name, Path: path, Scope: scope, Agents: []string{}})
	}
	sortListEntries(skills)
	return skills, nil
}

// findListSkillFile matches SKILL.md case-insensitively, preferring the exact
// upstream filename and then the first case variant in lexical order.
func findListSkillFile(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	fallback := ""
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), "SKILL.md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if entry.Name() == "SKILL.md" {
			return path, true
		}
		if fallback == "" {
			fallback = path
		}
	}
	return fallback, fallback != ""
}

// parseListSkillDefinition applies upstream's frontmatter prefix tolerance and
// requires string name and description fields. It is intentionally list-owned;
// add discovery keeps its existing parser and semantics.
func parseListSkillDefinition(raw string) (string, bool) {
	body, ok := listFrontmatterBody(raw)
	if !ok {
		return "", false
	}
	fields := make(map[string]string)
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found || (key != "name" && key != "description") {
			continue
		}
		value = strings.TrimSpace(value)
		if value == ">" || value == "|" || value == ">-" || value == ">+" || value == "|-" || value == "|+" {
			block := false
			for i+1 < len(lines) {
				next := lines[i+1]
				if next == "" || strings.HasPrefix(next, " ") || strings.HasPrefix(next, "\t") {
					if strings.TrimSpace(next) != "" {
						block = true
					}
					i++
					continue
				}
				break
			}
			if block {
				fields[key] = "block"
			}
			continue
		}
		if parsed, ok := parseListYAMLString(value); ok {
			fields[key] = parsed
		}
	}
	name, nameOK := fields["name"]
	description, descriptionOK := fields["description"]
	if !nameOK || !descriptionOK || name == "" || description == "" {
		return "", false
	}
	return name, true
}

// listFrontmatterBody ports upstream frontmatterOffset and delimiter matching
// for BOMs, blank lines, and HTML comments before the opening delimiter.
func listFrontmatterBody(raw string) (string, bool) {
	raw = strings.TrimPrefix(raw, "\ufeff")
	offset := 0
	for offset < len(raw) {
		switch {
		case strings.ContainsRune(" \t\r\n", rune(raw[offset])):
			offset++
		case strings.HasPrefix(raw[offset:], "<!--"):
			end := strings.Index(raw[offset+4:], "-->")
			if end < 0 {
				return "", false
			}
			offset += 4 + end + 3
		default:
			goto delimiter
		}
	}

delimiter:
	if offset > 0 && raw[offset-1] != '\n' {
		return "", false
	}
	text := raw[offset:]
	var body string
	switch {
	case strings.HasPrefix(text, "---\n"):
		body = text[4:]
	case strings.HasPrefix(text, "---\r\n"):
		body = text[5:]
	default:
		return "", false
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if strings.TrimSuffix(line, "\r") == "---" {
			return strings.Join(lines[:i], "\n"), true
		}
	}
	return "", false
}

// parseListYAMLString accepts scalar YAML strings and rejects values that the
// upstream YAML parser would produce as booleans, numbers, nulls, or collections.
func parseListYAMLString(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	if value[0] == '"' {
		parsed, err := strconv.Unquote(value)
		return parsed, err == nil
	}
	if value[0] == '\'' {
		if len(value) < 2 || value[len(value)-1] != '\'' {
			return "", false
		}
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'"), true
	}
	if comment := strings.Index(value, " #"); comment >= 0 {
		value = strings.TrimSpace(value[:comment])
	}
	lower := strings.ToLower(value)
	if value == "" || lower == "true" || lower == "false" || lower == "null" || value == "~" ||
		lower == ".inf" || lower == "+.inf" || lower == "-.inf" || lower == ".nan" {
		return "", false
	}
	if _, err := strconv.ParseFloat(value, 64); err == nil {
		return "", false
	}
	if _, err := strconv.ParseInt(value, 0, 64); err == nil {
		return "", false
	}
	if strings.Contains(value, ": ") || strings.HasSuffix(value, ":") || strings.ContainsRune("[{}],&*!%@`", rune(value[0])) ||
		strings.HasPrefix(value, "- ") || strings.HasPrefix(value, "? ") || strings.HasPrefix(value, ": ") {
		return "", false
	}
	return value, true
}

// findListLock correlates by exact name, normalized lock key, or the original
// frontmatter identity recorded for a renamed installation.
func findListLock(locks map[string]listEntry, name string) (string, listEntry, bool) {
	if e, ok := locks[name]; ok {
		return name, e, true
	}
	identity := sanitizeName(name)
	for _, key := range sortedListLockKeys(locks) {
		e := locks[key]
		if sanitizeName(key) == identity || (e.RenamedFrom != "" && sanitizeName(e.RenamedFrom) == identity) {
			return key, e, true
		}
	}
	return "", listEntry{}, false
}

func sortedListLockKeys(locks map[string]listEntry) []string {
	keys := make([]string, 0, len(locks))
	for key := range locks {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortListEntries(entries []listEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].ManagedBy != entries[j].ManagedBy {
			return entries[i].ManagedBy == "unpx"
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

// printListText renders the approved tracked, missing, and untracked groups.
func printListText(out io.Writer, tracked, missing, untracked []listEntry) {
	printTrackerGroup := func(title string, entries []listEntry, missingEntries bool) {
		if len(entries) == 0 {
			return
		}
		_, _ = fmt.Fprintln(out, title)
		for _, manager := range []string{"unpx", "npx skills"} {
			var group []listEntry
			for _, e := range entries {
				if e.ManagedBy == manager {
					group = append(group, e)
				}
			}
			if len(group) == 0 {
				continue
			}
			label := manager
			if manager == "npx skills" {
				label = "npx"
			}
			_, _ = fmt.Fprintf(out, "  %s\n", label)
			width := 0
			for _, e := range group {
				if len(e.Name) > width {
					width = len(e.Name)
				}
			}
			for _, e := range group {
				if missingEntries {
					_, _ = fmt.Fprintf(out, "    %-*s  Source: %s\n", width, e.Name, e.Source)
				} else {
					_, _ = fmt.Fprintf(out, "    %-*s  %s\n", width, e.Name, shortenListPath(e.Path))
				}
			}
		}
	}

	printTrackerGroup("Tracked: in the lock file, on disk", tracked, false)
	if len(tracked) > 0 && len(missing) > 0 {
		_, _ = fmt.Fprintln(out)
	}
	printTrackerGroup("Missing: in the lock file, not on disk", missing, true)
	if len(untracked) > 0 {
		if len(tracked)+len(missing) > 0 {
			_, _ = fmt.Fprintln(out)
		}
		_, _ = fmt.Fprintln(out, "Untracked: not in a lock file, on disk")
		width := 0
		for _, e := range untracked {
			if len(e.Name) > width {
				width = len(e.Name)
			}
		}
		for _, e := range untracked {
			_, _ = fmt.Fprintf(out, "  %-*s  %s\n", width, e.Name, shortenListPath(e.Path))
		}
	}
}

// shortenListPath replaces home with ~ and the working directory with . on
// whole path-segment boundaries, matching upstream's text output.
func shortenListPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if path == home || strings.HasPrefix(path, home+string(os.PathSeparator)) {
			return "~" + strings.TrimPrefix(path, home)
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		if path == cwd || strings.HasPrefix(path, cwd+string(os.PathSeparator)) {
			return "." + strings.TrimPrefix(path, cwd)
		}
	}
	return path
}

// upstreamListLocks reads the upstream lock for the scope. Read-only; a
// missing upstream lock is not an error.
func upstreamListLocks(global bool) (map[string]listEntry, error) {
	scope := "project"
	if global {
		scope = "global"
	}
	locks := make(map[string]listEntry)
	if global {
		gp, err := uplock.GlobalLockPath()
		if err != nil {
			return nil, err
		}
		gf, err := uplock.ReadGlobal(gp)
		if err != nil {
			if os.IsNotExist(err) {
				return locks, nil
			}
			return nil, fmt.Errorf("read upstream global lock: %w", err)
		}
		for name, e := range gf.Skills {
			locks[name] = listEntry{
				Name: name, Scope: scope, Agents: []string{}, Source: e.Source,
				SourceURL: e.SourceURL, SourceType: e.SourceType, RenamedFrom: e.SkillName,
				ManagedBy: "npx skills",
			}
		}
		return locks, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	pf, err := uplock.ReadProject(filepath.Join(cwd, "skills-lock.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return locks, nil
		}
		return nil, fmt.Errorf("read upstream project lock: %w", err)
	}
	for name, e := range pf.Skills {
		locks[name] = listEntry{
			Name: name, Scope: scope, Agents: []string{}, Source: e.Source,
			SourceURL: e.SourceURL, SourceType: e.SourceType, RenamedFrom: e.SkillName,
			ManagedBy: "npx skills",
		}
	}
	return locks, nil
}
