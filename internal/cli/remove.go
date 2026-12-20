// Package cli — remove.go implements `unpx skills remove` (aliases rm, r).
// Remove deletes only what unpx owns: disk targets come from the unpx lock
// entry (store dir + listed agent dirs), never from a disk scan. `remove
// --all` removes only entries in the unpx lock — user-authored and
// upstream-managed skills survive (SPEC.md M3; upstream #604 precedent).
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unpx/internal/agents"
	"unpx/internal/lock"
	"unpx/internal/prompt"
)

// removeOptions carries the parsed `remove` flags.
type removeOptions struct {
	names  []string // positional skill names or lock sources
	global bool     // -g/--global
	yes    bool     // -y/--yes
	all    bool     // --all
	agent  []string // -a/--agent: restrict removal to these agent dirs
}

// parseRemoveArgs parses argv for `remove`.
func parseRemoveArgs(argv []string) (*removeOptions, error) {
	o := &removeOptions{}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "-g" || arg == "--global":
			o.global = true
		case arg == "-y" || arg == "--yes":
			o.yes = true
		case arg == "--all":
			o.all = true
		case arg == "-a" || arg == "--agent":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", arg)
			}
			o.agent = append(o.agent, splitCSV(argv[i])...)
		case strings.HasPrefix(arg, "--agent="):
			o.agent = append(o.agent, splitCSV(strings.TrimPrefix(arg, "--agent="))...)
		case arg == "-s" || arg == "--skill":
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", arg)
			}
			o.names = append(o.names, splitCSV(argv[i])...)
		case strings.HasPrefix(arg, "--skill="):
			o.names = append(o.names, splitCSV(strings.TrimPrefix(arg, "--skill="))...)
		case strings.HasPrefix(arg, "-"):
			return nil, fmt.Errorf("unknown flag %q", arg)
		default:
			o.names = append(o.names, arg)
		}
	}
	// `--skill '*'` is the documented synonym for selecting every skill.
	filtered := o.names[:0]
	for _, n := range o.names {
		if n == "*" {
			o.all = true
		} else {
			filtered = append(filtered, n)
		}
	}
	o.names = filtered

	// Footgun guard (upstream): --all with named skills could mass-delete.
	if o.all && len(o.names) > 0 {
		return nil, fmt.Errorf("--all cannot be combined with skill names (got %q)", o.names[0])
	}
	return o, nil
}

// sanitizeName mirrors upstream sanitize.ts: lowercase; any run of
// non-[a-z0-9._] becomes one hyphen; leading/trailing dots and hyphens
// stripped; empty becomes "unnamed-skill".
var (
	reSanitize     = regexp.MustCompile(`[^a-z0-9._]+`)
	reSanitizeTrim = regexp.MustCompile(`^[.\-]+|[.\-]+$`)
)

func sanitizeName(name string) string {
	s := reSanitize.ReplaceAllString(strings.ToLower(name), "-")
	s = reSanitizeTrim.ReplaceAllString(s, "")
	if len(s) > 255 {
		s = s[:255]
	}
	if s == "" {
		return "unnamed-skill"
	}
	return s
}

// runRemove is the `remove` entry point.
func runRemove(argv []string, out, errOut io.Writer) int {
	opts, err := parseRemoveArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	if err := runRemoveFlow(opts, out); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return ExitOK
}

// runRemoveFlow executes remove end to end.
func runRemoveFlow(opts *removeOptions, out io.Writer) error {
	lp, err := lockPath(opts.global)
	if err != nil {
		return err
	}

	release, err := lock.Acquire(lp)
	if err != nil {
		return err
	}
	defer release()

	lk, err := lock.Read(lp)
	if err != nil {
		return err
	}

	// Resolve which lock entries to remove: --all means every entry; else
	// match names by sanitized lock key or by exact lock source (upstream
	// resolveSkillsToRemove).
	var targets []string
	if opts.all {
		for name := range lk.Skills {
			targets = append(targets, name)
		}
	} else {
		if len(opts.names) == 0 {
			// Interactive picker.
			if opts.yes {
				return errors.New("remove requires skill names or --all with -y")
			}
			if len(lk.Skills) == 0 {
				_, _ = fmt.Fprintln(out, "No skills found to remove.")
				return nil
			}
			names := sortedKeys(lk)
			choices := make([]prompt.Option, len(names))
			for i, n := range names {
				choices[i] = prompt.Option{Value: n, Label: n}
			}
			picked, err := prompt.NewPicker().MultiSelect("Which skills do you want to remove?", choices)
			if err != nil {
				return err
			}
			targets = picked
		} else {
			for _, req := range opts.names {
				matched := false
				for key, entry := range lk.Skills {
					if sanitizeName(key) == sanitizeName(req) || entry.Source == req {
						targets = append(targets, key)
						matched = true
					}
				}
				if !matched {
					return fmt.Errorf("no installed skill matches %q", req)
				}
			}
		}
	}

	if len(targets) == 0 {
		_, _ = fmt.Fprintln(out, "No skills found to remove.")
		return nil
	}

	// Validate agent filter names.
	for _, a := range opts.agent {
		if _, ok := agents.Table[a]; !ok {
			return fmt.Errorf("unknown agent %q", a)
		}
	}

	storeDir, err := canonicalSkillsDir(opts.global)
	if err != nil {
		return err
	}

	// Confirm unless -y.
	if !opts.yes {
		ok, err := prompt.NewPicker().Confirm(
			fmt.Sprintf("Remove %d skill(s)?", len(targets)), false)
		if err != nil {
			return err
		}
		if !ok {
			return prompt.ErrCancelled
		}
	}

	for _, name := range targets {
		entry := lk.Skills[name]
		agentsToClean := entry.Agents
		if len(opts.agent) > 0 {
			// Restrict to the requested agents; the store copy goes only when
			// no other agent still links it.
			agentsToClean = intersect(entry.Agents, opts.agent)
		}

		for _, a := range agentsToClean {
			dir, err := agentSkillsDir(a, opts.global)
			if err != nil {
				return err
			}
			removePath(filepath.Join(dir, name))
		}

		fullyRemoved := len(opts.agent) == 0 || len(agentsToClean) == len(entry.Agents)
		if fullyRemoved {
			removePath(filepath.Join(storeDir, name))
			delete(lk.Skills, name)
			_, _ = fmt.Fprintf(out, "removed %s\n", name)
		} else {
			// Partial: keep the store copy and lock entry, minus the agents
			// whose installations and independent-copy baselines were removed.
			entry.Agents = subtract(entry.Agents, agentsToClean)
			for _, agent := range agentsToClean {
				delete(entry.AgentHashes, agent)
			}
			if len(entry.AgentHashes) == 0 {
				entry.AgentHashes = nil
			}
			lk.Skills[name] = entry
			_, _ = fmt.Fprintf(out, "removed %s from %s (kept for %s)\n",
				name, strings.Join(agentsToClean, ", "), strings.Join(entry.Agents, ", "))
		}
	}

	return lock.Write(lp, lk)
}

// removePath deletes a file, symlink/junction, or directory tree. Missing
// paths are fine.
func removePath(path string) {
	fi, err := os.Lstat(path)
	if err != nil {
		return
	}
	if fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
		_ = os.RemoveAll(path)
		return
	}
	_ = os.Remove(path)
}

// sortedKeys returns the lock's skill names sorted.
func sortedKeys(lk *lock.File) []string {
	names := make([]string, 0, len(lk.Skills))
	for n := range lk.Skills {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// intersect returns the elements of a that are also in b.
func intersect(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range b {
		set[x] = true
	}
	var out []string
	for _, x := range a {
		if set[x] {
			out = append(out, x)
		}
	}
	return out
}

// subtract returns the elements of a that are not in b.
func subtract(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range b {
		set[x] = true
	}
	var out []string
	for _, x := range a {
		if !set[x] {
			out = append(out, x)
		}
	}
	return out
}
