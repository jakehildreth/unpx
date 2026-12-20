// Package cli — agents.go resolves which agents receive links for an install: explicit
// -a/--agent flags win; --all means every agent in the table; otherwise the
// interactive picker lists detected agents (SPEC.md, Decision 11). Agent
// paths come from the embedded table (internal/agents).
package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unpx/internal/agents"
	"unpx/internal/lock"
	"unpx/internal/prompt"
)

// resolveAgents picks the target agents per the flags. -a/--agent skips the
// picker entirely; --all installs to every agent; -y with neither defaults
// to detected agents (non-interactive never prompts).
func resolveAgents(opts *addOptions) ([]string, error) {
	if len(opts.agents) > 0 {
		for _, a := range opts.agents {
			if _, ok := agents.Table[a]; !ok {
				return nil, fmt.Errorf("unknown agent %q", a)
			}
		}
		return opts.agents, nil
	}
	if opts.all {
		names := make([]string, 0, len(agents.Table))
		for name := range agents.Table {
			names = append(names, name)
		}
		sort.Strings(names)
		return names, nil
	}
	if opts.yes {
		// Non-interactive default: detected agents, or the universal set when
		// nothing is detected (upstream -y behavior installs to universal
		// agents' shared .agents/skills).
		if detected := detectAgents(); len(detected) > 0 {
			return detected, nil
		}
		return universalAgents(opts.global), nil
	}

	// Interactive: offer detected first, then everything else.
	detected := detectAgents()
	var optsList []prompt.Option
	seen := map[string]bool{}
	for _, name := range detected {
		seen[name] = true
		optsList = append(optsList, agentOption(name, opts.global))
	}
	names := make([]string, 0, len(agents.Table))
	for name := range agents.Table {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		optsList = append(optsList, agentOption(name, opts.global))
	}
	selected, err := prompt.NewPicker().MultiSelectPreselected("Which agents do you want to install to?", optsList, initialAgentSelection(optsList))
	if err != nil {
		return nil, err
	}
	saveSelectedAgents(selected) // upstream: remember for the next run
	return selected, nil
}

// defaultAgents is upstream's fallback preselection (add.ts @ 57217cf).
var defaultAgents = []string{"claude-code", "opencode", "codex", "grok"}

// initialAgentSelection mirrors upstream: the last selection from the unpx
// global lock when its agents are still valid, else the default set filtered
// to agents on offer.
func initialAgentSelection(optsList []prompt.Option) []string {
	valid := map[string]bool{}
	for _, o := range optsList {
		valid[o.Value] = true
	}
	filter := func(candidates []string) []string {
		var out []string
		for _, c := range candidates {
			if valid[c] {
				out = append(out, c)
			}
		}
		return out
	}
	if last := filter(lastSelectedAgents()); len(last) > 0 {
		return last
	}
	return filter(defaultAgents)
}

// lastSelectedAgents reads the remembered selection from the unpx global
// lock. Any error (missing file, unreadable) means no memory.
func lastSelectedAgents() []string {
	p, err := lockPath(true)
	if err != nil {
		return nil
	}
	lk, err := lock.Read(p)
	if err != nil {
		return nil
	}
	return lk.LastSelectedAgents
}

// saveSelectedAgents persists the picker's result to the unpx global lock
// (upstream saveSelectedAgents). Best-effort: errors are ignored, matching
// upstream's silent catch.
func saveSelectedAgents(selected []string) {
	p, err := lockPath(true)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	release, err := lock.Acquire(p)
	if err != nil {
		return
	}
	defer release()
	lk, err := lock.Read(p)
	if err != nil {
		return
	}
	lk.LastSelectedAgents = selected
	_ = lock.Write(p, lk)
}

// agentOption builds the picker row for one agent.
func agentOption(name string, global bool) prompt.Option {
	a := agents.Table[name]
	hint := a.SkillsDir
	if global && a.GlobalSkillsDir != "" {
		hint = a.GlobalSkillsDir
	}
	return prompt.Option{Value: name, Label: a.DisplayName, Hint: hint}
}

// detectAgents returns agents whose detection rule matches the environment
// (upstream detectInstalledAgents). Paths with {home}/{configHome} templates
// are expanded.
func detectAgents() []string {
	var out []string
	for name, a := range agents.Table {
		if agentDetected(a.Detect) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// agentDetected evaluates one detection rule.
func agentDetected(d agents.DetectRule) bool {
	switch d.Kind {
	case "never", "":
		return false
	case "anyPathExists":
		for _, p := range d.Paths {
			if _, err := os.Stat(expandPathTemplate(p)); err == nil {
				return true
			}
		}
		return false
	case "allPathsExist":
		for _, p := range d.Paths {
			if _, err := os.Stat(expandPathTemplate(p)); err != nil {
				return false
			}
		}
		return len(d.Paths) > 0
	default:
		// packageJsonHasDependency needs a package.json scan; skipped in v1.
		return false
	}
}

// universalAgents returns agents that read the canonical .agents/skills dir
// directly (upstream universal agents).
func universalAgents(global bool) []string {
	var out []string
	for name, a := range agents.Table {
		if a.SkillsDir == ".agents/skills" {
			if global && a.GlobalSkillsDir == "" {
				continue
			}
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// agentSkillsDir resolves the skills dir for one agent and scope.
func agentSkillsDir(name string, global bool) (string, error) {
	a, ok := agents.Table[name]
	if !ok {
		return "", fmt.Errorf("unknown agent %q", name)
	}
	if global {
		if a.GlobalSkillsDir == "" {
			return "", fmt.Errorf("%s does not support global skill installation", a.DisplayName)
		}
		return expandPathTemplate(a.GlobalSkillsDir), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, filepath.FromSlash(a.SkillsDir)), nil
}

// expandPathTemplate expands {home}, {configHome}, {env:VAR|default}, and
// {pickExisting:...} templates from the embedded agent table.
func expandPathTemplate(t string) string {
	home, _ := os.UserHomeDir()
	configHome := strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	if configHome == "" && home != "" {
		configHome = filepath.Join(home, ".config")
	}

	r := strings.NewReplacer("{home}", home, "{configHome}", configHome)
	t = r.Replace(t)

	// {pickExisting:first|second|fallback}: choose the first path whose parent
	// exists, or the first path when none exists (upstream OpenClaw semantics).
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

	// {env:VAR|default}: an unset variable anchors a relative fallback at HOME,
	// matching upstream envHome. Explicit environment values remain unchanged.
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
