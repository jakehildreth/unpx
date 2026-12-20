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
	"strings"
	"unicode"
	"unicode/utf8"
	"unpx/internal/agents"
	"unpx/internal/lock"
	"unpx/internal/uplock"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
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
	trackerMetadata := func(value string) *string {
		if e.ManagedBy == "" {
			return nil
		}
		return &value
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
		Source: trackerMetadata(e.Source), SourceURL: optionalMetadata(e.SourceURL),
		SourceType: trackerMetadata(e.SourceType), RenamedFrom: optionalMetadata(e.RenamedFrom),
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

	discovered, err := discoverListSkills(storeDir, scope, opts.global)
	if err != nil {
		return err
	}
	var tracked, missing, untracked []listEntry
	matchedUnpx := make(map[string]bool)
	matchedNpx := make(map[string]bool)
	for _, skill := range discovered {
		matches, err := listSkillMatchesAgents(skill, opts.agent, opts.global, storeDir)
		if err != nil {
			return err
		}
		if !matches {
			continue
		}
		relationships := 0
		if key, e, ok := findListLock(unpxLocks, skill.Name); ok {
			matchedUnpx[key] = true
			e.Name, e.Path = skill.Name, skill.Path
			e.Agents = mergeListAgents(e.Agents, skill.Agents)
			tracked = append(tracked, e)
			relationships++
		}
		if key, e, ok := findListLock(npxLocks, skill.Name); ok {
			matchedNpx[key] = true
			e.Name, e.Path = skill.Name, skill.Path
			e.Agents = mergeListAgents(e.Agents, skill.Agents)
			tracked = append(tracked, e)
			relationships++
		}
		if relationships == 0 {
			untracked = append(untracked, skill)
		}
	}

	if len(opts.agent) == 0 {
		for key, e := range unpxLocks {
			if matchedUnpx[key] {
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

// listAgentSkillsDir keeps list-only upstream path semantics out of the shared
// resolver used by state-changing commands.
func listAgentSkillsDir(name string, global bool) (string, error) {
	if !global {
		return agentSkillsDir(name, false)
	}
	return expandListPathTemplate(agents.Table[name].GlobalSkillsDir), nil
}

// expandListPathTemplate expands list discovery templates with upstream envHome
// and OpenClaw pick-existing behavior.
func expandListPathTemplate(t string) string {
	home, _ := os.UserHomeDir()
	configHome := strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	if configHome == "" && home != "" {
		configHome = filepath.Join(home, ".config")
	}

	r := strings.NewReplacer("{home}", home, "{configHome}", configHome)
	t = r.Replace(t)

	// Choose the first path whose parent exists, or the first path when none exists.
	for {
		start := strings.Index(t, "{pickExisting:")
		if start < 0 {
			break
		}
		end := strings.Index(t[start:], "}")
		if end < 0 {
			break
		}
		end += start
		choices := strings.Split(t[start+len("{pickExisting:"):end], "|")
		selected := choices[0]
		for _, choice := range choices {
			if _, err := os.Stat(filepath.Dir(choice)); err == nil {
				selected = choice
				break
			}
		}
		t = t[:start] + selected + t[end+1:]
	}

	// An unset variable anchors a relative fallback at HOME. Explicit values remain unchanged.
	for {
		start := strings.Index(t, "{env:")
		if start < 0 {
			break
		}
		end := strings.Index(t[start:], "}")
		if end < 0 {
			break
		}
		end += start
		inner := t[start+5 : end]
		name, def, _ := strings.Cut(inner, "|")
		val := strings.TrimSpace(getenv(name))
		if val == "" {
			val = def
			if !filepath.IsAbs(val) {
				val = filepath.Join(home, val)
			}
		}
		t = t[:start] + val + t[end+1:]
	}
	return filepath.FromSlash(t)
}

// listSkillMatchesAgents filters by discovered installations. Canonical skills
// match agents that read the canonical directory; agent copies match their readers.
func listSkillMatchesAgents(skill listEntry, filters []string, global bool, canonicalDir string) (bool, error) {
	if len(filters) == 0 || len(intersect(skill.Agents, filters)) > 0 {
		return true, nil
	}
	if filepath.Clean(filepath.Dir(skill.Path)) != filepath.Clean(canonicalDir) {
		return false, nil
	}
	for _, name := range filters {
		agent := agents.Table[name]
		if global && agent.GlobalSkillsDir == "" {
			continue
		}
		if global && listAgentReadsCanonicalGlobal(agent) {
			return true, nil
		}
		path, err := listAgentSkillsDir(name, global)
		if err != nil {
			return false, err
		}
		if !filepath.IsAbs(path) {
			path, err = filepath.Abs(path)
			if err != nil {
				return false, err
			}
		}
		if filepath.Clean(path) == filepath.Clean(canonicalDir) {
			return true, nil
		}
	}
	return false, nil
}

// listAgentReadsCanonicalGlobal mirrors upstream readsCanonicalGlobally and
// getAgentBaseDir rather than relying on the configured output directory.
func listAgentReadsCanonicalGlobal(agent agents.Agent) bool {
	if agent.GlobalSkillsDir == "" || !agent.GlobalReadsCanonical {
		return false
	}
	return agent.SkillsDir == ".agents/skills" || agent.GlobalSkillsDir == ".agents/skills" ||
		agent.GlobalSkillsDir == "{home}/.agents/skills"
}

// discoverListSkills scans the canonical store first, then every known agent
// directory. Deduplication prefers canonical paths and deterministic agent paths.
func discoverListSkills(storeDir, scope string, global bool) ([]listEntry, error) {
	agentDirs, err := listAgentDirectories(global, storeDir)
	if err != nil {
		return nil, err
	}
	type discoveryScope struct {
		path      string
		agents    []string
		canonical bool
	}
	scopes := []discoveryScope{{path: storeDir, canonical: true}}
	for _, path := range sortedListAgentDirectories(agentDirs) {
		scopes = append(scopes, discoveryScope{path: path, agents: agentDirs[path]})
	}

	seen := make(map[string]int)
	var skills []listEntry
	for _, discovery := range scopes {
		dirs, err := os.ReadDir(discovery.path)
		if err != nil {
			if os.IsNotExist(err) || !discovery.canonical {
				continue
			}
			return nil, fmt.Errorf("read skills directory: %w", err)
		}
		for _, dir := range dirs {
			path := filepath.Join(discovery.path, dir.Name())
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
			identity := normalizeListSkillIdentity(name)
			if index, duplicate := seen[identity]; duplicate {
				skills[index].Agents = mergeListAgents(skills[index].Agents, discovery.agents)
				continue
			}
			seen[identity] = len(skills)
			skills = append(skills, listEntry{
				Name: name, Path: path, Scope: scope, Agents: mergeListAgents(nil, discovery.agents),
			})
		}
	}
	sortListEntries(skills)
	return skills, nil
}

// listAgentDirectories resolves every known agent directory without requiring
// agent detection. Existing directories are scanned later, matching upstream.
func listAgentDirectories(global bool, canonicalDir string) (map[string][]string, error) {
	var cwd string
	if !global {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	dirs := make(map[string][]string)
	for name, agent := range agents.Table {
		var path string
		if global {
			if agent.GlobalSkillsDir == "" {
				continue
			}
			path = expandListPathTemplate(agent.GlobalSkillsDir)
		} else {
			path = filepath.Join(cwd, filepath.FromSlash(agent.SkillsDir))
		}
		if !filepath.IsAbs(path) {
			absolute, err := filepath.Abs(path)
			if err != nil {
				return nil, err
			}
			path = absolute
		}
		path = filepath.Clean(path)
		if path == filepath.Clean(canonicalDir) {
			continue
		}
		dirs[path] = append(dirs[path], name)
	}
	for path := range dirs {
		sort.Strings(dirs[path])
	}
	return dirs, nil
}

func sortedListAgentDirectories(dirs map[string][]string) []string {
	paths := make([]string, 0, len(dirs))
	for path := range dirs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func mergeListAgents(left, right []string) []string {
	unique := make(map[string]bool, len(left)+len(right))
	for _, name := range left {
		unique[name] = true
	}
	for _, name := range right {
		unique[name] = true
	}
	merged := make([]string, 0, len(unique))
	for name := range unique {
		merged = append(merged, name)
	}
	sort.Strings(merged)
	return merged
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
// parses the entire YAML document so errors in unrelated fields invalidate the
// definition. It is intentionally list-owned; add semantics remain unchanged.
func parseListSkillDefinition(raw string) (string, bool) {
	body, ok := listFrontmatterBody(raw)
	if !ok {
		return "", false
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(body), &fields); err != nil {
		return "", false
	}
	name, nameOK := fields["name"].(string)
	description, descriptionOK := fields["description"].(string)
	name = sanitizeListMetadata(name)
	description = sanitizeListMetadata(description)
	if !nameOK || !descriptionOK || name == "" || description == "" {
		return "", false
	}
	return name, true
}

// sanitizeListMetadata ports upstream display sanitization: strip terminal
// escapes and controls, collapse CR/LF runs, then trim surrounding whitespace.
func sanitizeListMetadata(value string) string {
	value = stripListTerminalEscapes(value)
	var cleaned strings.Builder
	lineBreak := false
	for _, r := range value {
		if r == '\r' || r == '\n' {
			if !lineBreak {
				cleaned.WriteByte(' ')
			}
			lineBreak = true
			continue
		}
		cleaned.WriteRune(r)
		lineBreak = false
	}
	return strings.TrimSpace(cleaned.String())
}

// stripListTerminalEscapes removes CSI, OSC, DCS, PM, APC, two-byte escape,
// and C0/DEL/C1 control sequences while preserving tabs and line feeds.
func stripListTerminalEscapes(value string) string {
	input := []rune(value)
	output := make([]rune, 0, len(input))
	for i := 0; i < len(input); {
		current := input[i]
		if current == 0x1b {
			if i+1 >= len(input) {
				i++
				continue
			}
			next := input[i+1]
			switch next {
			case ']':
				start := i + 2
				end := -1
				for j := start; j < len(input); j++ {
					if input[j] == '\a' {
						end = j + 1
						break
					}
					if input[j] == 0x1b && j+1 < len(input) && input[j+1] == '\\' {
						end = j + 2
						break
					}
				}
				if end >= 0 {
					i = end
				} else {
					i = start
				}
				continue
			case 'P', '^', '_':
				start := i + 2
				end := -1
				for j := start; j+1 < len(input); j++ {
					if input[j] == 0x1b && input[j+1] == '\\' {
						end = j + 2
						break
					}
				}
				if end >= 0 {
					i = end
				} else {
					i = start
				}
				continue
			case '[':
				j := i + 2
				for j < len(input) && input[j] >= 0x30 && input[j] <= 0x3f {
					j++
				}
				for j < len(input) && input[j] >= 0x20 && input[j] <= 0x2f {
					j++
				}
				if j < len(input) && input[j] >= 0x40 && input[j] <= 0x7e {
					i = j + 1
				} else {
					i += 2
				}
				continue
			default:
				if next >= 0x20 && next <= 0x7e {
					i += 2
				} else {
					i++
				}
				continue
			}
		}
		if current <= 0x1f && current != '\t' && current != '\n' || current >= 0x7f && current <= 0x9f {
			i++
			continue
		}
		output = append(output, current)
		i++
	}
	return string(output)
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

// findListLock correlates by exact name, normalized lock key, or the original
// frontmatter identity recorded for a renamed installation.
func findListLock(locks map[string]listEntry, name string) (string, listEntry, bool) {
	if e, ok := locks[name]; ok {
		return name, e, true
	}
	identity := normalizeListSkillIdentity(name)
	for _, key := range sortedListLockKeys(locks) {
		e := locks[key]
		if normalizeListSkillIdentity(key) == identity || (e.RenamedFrom != "" && normalizeListSkillIdentity(e.RenamedFrom) == identity) {
			return key, e, true
		}
	}
	return "", listEntry{}, false
}

// normalizeListSkillIdentity ports upstream sanitizeName for list correlation:
// lowercase NFC, retain the ASCII normalization, and keep non-ASCII-only names
// distinct by Unicode letter, mark, and number identity.
func normalizeListSkillIdentity(name string) string {
	normalized := norm.NFC.String(strings.ToLower(name))
	var ascii strings.Builder
	separator := false
	for _, r := range normalized {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' {
			ascii.WriteRune(r)
			separator = false
		} else if !separator {
			ascii.WriteByte('-')
			separator = true
		}
	}
	sanitized := strings.Trim(ascii.String(), ".-")
	if strings.ContainsAny(sanitized, "abcdefghijklmnopqrstuvwxyz0123456789") {
		return truncateListIdentity(sanitized)
	}

	var nonASCII strings.Builder
	separator = false
	for _, r := range normalized {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) {
			nonASCII.WriteRune(r)
			separator = false
		} else if !separator {
			nonASCII.WriteByte('-')
			separator = true
		}
	}
	var cleaned strings.Builder
	afterSeparator := true
	for _, r := range nonASCII.String() {
		if unicode.IsMark(r) && afterSeparator {
			continue
		}
		cleaned.WriteRune(r)
		afterSeparator = r == '-'
	}
	result := strings.Trim(cleaned.String(), "-")
	if result == "" {
		result = sanitized
	}
	if result == "" {
		return "unnamed-skill"
	}
	return truncateListIdentity(result)
}

func truncateListIdentity(value string) string {
	if len(value) <= 255 {
		return value
	}
	end := 255
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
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
		left, right := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if left != right {
			return left < right
		}
		return entries[i].Name < entries[j].Name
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
