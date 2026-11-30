// Package cli — list.go implements `unpx skills list` (alias ls). Shows
// skills from the unpx lock plus skills from the upstream locks marked as
// managed by `npx skills` (SPEC.md M3). --json output shape mirrors upstream
// list.ts: name, path, scope, agents, source, sourceUrl, sourceType,
// renamedFrom, status.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	var entries []listEntry
	for _, name := range sortedKeys(lk) {
		e := lk.Skills[name]
		if len(opts.agent) > 0 && len(intersect(e.Agents, opts.agent)) == 0 {
			continue
		}
		entries = append(entries, listEntry{
			Name:        name,
			Path:        filepath.Join(storeDir, name),
			Scope:       scope,
			Agents:      e.Agents,
			Source:      e.Source,
			SourceURL:   e.SourceURL,
			SourceType:  e.SourceType,
			RenamedFrom: e.SkillName,
			ManagedBy:   "unpx",
		})
	}

	// Upstream-managed skills: read-only, marked distinctly.
	upEntries, err := upstreamListEntries(opts.global, opts.agent)
	if err != nil {
		return err
	}
	entries = append(entries, upEntries...)

	// Disk check (upstream list.ts): lock entries whose path is gone are
	// "missing", listed separately in text output.
	var installed, missing []listEntry
	for _, e := range entries {
		if _, err := os.Stat(e.Path); err != nil {
			e.Status = "missing"
			missing = append(missing, e)
		} else {
			installed = append(installed, e)
		}
	}

	if opts.json {
		all := append(installed, missing...)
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

	if len(entries) == 0 {
		_, _ = fmt.Fprintf(out, "No %s skills found.\n", scope)
		return nil
	}
	printEntry := func(e listEntry) {
		mark := ""
		if e.ManagedBy != "unpx" {
			mark = " (managed by npx skills)"
		}
		renamed := ""
		if e.RenamedFrom != "" {
			renamed = fmt.Sprintf(" (renamed from %s)", e.RenamedFrom)
		}
		_, _ = fmt.Fprintf(out, "%s%s%s\n  %s\n", e.Name, mark, renamed, e.Path)
	}
	for _, e := range installed {
		printEntry(e)
	}
	if len(missing) > 0 {
		_, _ = fmt.Fprintln(out, "\nMissing (in the lock file, not on disk)")
		for _, e := range missing {
			_, _ = fmt.Fprintf(out, "  %s  Source: %s\n", e.Name, e.Source)
		}
	}
	return nil
}

// upstreamListEntries reads the upstream lock for the scope and returns its
// skills marked as managed by npx skills. Read-only; a missing or unreadable
// upstream lock is not an error (SPEC.md: unpx never writes upstream files,
// and listing must not fail when the user never ran npx skills).
func upstreamListEntries(global bool, _ []string) ([]listEntry, error) {
	scope := "project"
	if global {
		scope = "global"
	}

	if global {
		gp, err := uplock.GlobalLockPath()
		if err != nil {
			return nil, err
		}
		gf, err := uplock.ReadGlobal(gp)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("read upstream global lock: %w", err)
		}
		home, _ := os.UserHomeDir()
		var out []listEntry
		for name, e := range gf.Skills {
			out = append(out, listEntry{
				Name:        name,
				Path:        filepath.Join(home, ".agents", "skills", name),
				Scope:       scope,
				Source:      e.Source,
				SourceURL:   e.SourceURL,
				SourceType:  e.SourceType,
				RenamedFrom: e.SkillName,
				ManagedBy:   "npx skills",
			})
		}
		return out, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	pf, err := uplock.ReadProject(filepath.Join(cwd, "skills-lock.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read upstream project lock: %w", err)
	}
	var out []listEntry
	for name, e := range pf.Skills {
		out = append(out, listEntry{
			Name:        name,
			Path:        filepath.Join(cwd, ".agents", "skills", name),
			Scope:       scope,
			Source:      e.Source,
			SourceURL:   e.SourceURL,
			SourceType:  e.SourceType,
			RenamedFrom: e.SkillName,
			ManagedBy:   "npx skills",
		})
	}
	return out, nil
}
