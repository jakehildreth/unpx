// Package cli — use.go implements `unpx skills use` at parity with upstream
// use.ts @ 57217cf within the v1 fetch scope: fetch the source to a temp dir
// via the shared HTTP fetchers (upstream clones; the on-disk result is
// identical — Decision 6), select one skill, build the byte-compatible
// prompt, and either print it or launch the agent CLI interactively.
// Supported agents: claude-code (claude), codex (codex), sarvam-code
// (sarvam-code) — upstream USE_AGENT_CONFIGS.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// useOptions carries the parsed `use` flags (upstream parseUseOptions).
type useOptions struct {
	help      bool
	fullDepth bool
	skill     string
	agent     string
	source    string
}

// useAgentCommands maps supported agents to their CLI binaries (upstream
// USE_AGENT_CONFIGS @ 57217cf).
var useAgentCommands = map[string]string{
	"claude-code": "claude",
	"codex":       "codex",
	"sarvam-code": "sarvam-code",
}

// parseUseArgs parses argv for use.
func parseUseArgs(argv []string) (*useOptions, error) {
	o := &useOptions{}
	var positionals []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "-h":
			o.help = true
		case a == "--full-depth":
			o.fullDepth = true
		case a == "-s" || a == "--skill":
			if i+1 >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", a)
			}
			i++
			if o.skill != "" {
				return nil, errors.New("--skill given more than once")
			}
			o.skill = argv[i]
		case a == "-a" || a == "--agent":
			if i+1 >= len(argv) {
				return nil, fmt.Errorf("%s requires a value", a)
			}
			i++
			o.agent = argv[i]
		case strings.HasPrefix(a, "-"):
			return nil, fmt.Errorf("unknown flag %q", a)
		default:
			positionals = append(positionals, a)
		}
	}
	switch len(positionals) {
	case 0:
		if !o.help {
			return nil, errors.New("use requires a source")
		}
	case 1:
		o.source = positionals[0]
	default:
		return nil, fmt.Errorf("use takes one source, got %d", len(positionals))
	}
	if o.agent != "" {
		if _, ok := useAgentCommands[o.agent]; !ok {
			return nil, fmt.Errorf("unsupported agent %q: use supports claude-code, codex, sarvam-code", o.agent)
		}
	}
	return o, nil
}

// runUse is the `use` entry point.
func runUse(argv []string, out, errOut io.Writer) int {
	opts, err := parseUseArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}
	if opts.help {
		_, _ = fmt.Fprint(out, useHelp)
		return ExitOK
	}
	code, err := runUseFlow(opts, out)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		if code != 0 {
			return code
		}
		return ExitError
	}
	return code
}

// useHelp mirrors upstream getUseHelp.
const useHelp = `Generate a prompt for using one skill without installing it.

Usage: unpx skills use <source> [options]

Options:
  -h                Show this help
  --full-depth      Search the source recursively for skills
  -s, --skill       Select a skill by name
  -a, --agent       Launch the agent CLI with the prompt

Examples:
  unpx skills use vercel-labs/agent-skills@web-design-guidelines | claude
  unpx skills use vercel-labs/agent-skills --skill web-design-guidelines --agent claude-code
  unpx skills use vercel-labs/agent-skills --skill web-design-guidelines --agent codex
`

// runUseFlow fetches, selects, materializes, and launches (or prints).
func runUseFlow(opts *useOptions, out io.Writer) (int, error) {
	// Fetch to a temp dir. Local sources are read in place (no copy), like
	// upstream's local path branch.
	var root string
	var cleanup func()
	fs, err := fetchSource(opts.source)
	if err != nil {
		return 0, err
	}
	if fs.result != nil {
		root = fs.result.RootDir
		cleanup = func() { _ = os.RemoveAll(fs.result.TempDir) }
	} else {
		root = fs.src.LocalPath
		cleanup = func() {}
	}
	defer cleanup()
	if fs.src.Subpath != "" {
		root = filepath.Join(root, filepath.FromSlash(fs.src.Subpath))
	}

	// Select the skill: -s/--skill, or #ref@skill fragment (upstream
	// resolveSelector), else the single skill in the source.
	selector := opts.skill
	if selector == "" {
		selector = fs.src.SkillFilter
	}
	skillDir, err := selectUseSkill(root, selector)
	if err != nil {
		return 0, err
	}

	skillMD, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		return 0, fmt.Errorf("read SKILL.md: %w", err)
	}

	// Materialize into an isolated temp dir (upstream materializeUseSkill):
	// the prompt's support-files note must point at a stable path for the
	// agent process after the fetch temp dir is cleaned.
	tmpRoot, err := os.MkdirTemp("", "skills-use-*")
	if err != nil {
		return 0, fmt.Errorf("create temp dir: %w", err)
	}
	matDir := filepath.Join(tmpRoot, filepath.Base(skillDir))
	if err := copyTreeForAdd(skillDir, matDir); err != nil {
		_ = os.RemoveAll(tmpRoot)
		return 0, fmt.Errorf("materialize skill: %w", err)
	}

	hasSupport, err := dirHasExtraFiles(matDir)
	if err != nil {
		_ = os.RemoveAll(tmpRoot)
		return 0, err
	}
	prompt := buildUsePrompt(string(skillMD), matDir, hasSupport)

	if opts.agent == "" {
		_ = os.RemoveAll(tmpRoot)
		_, _ = io.WriteString(out, prompt)
		return ExitOK, nil
	}

	// Launch the agent; clean up on exit including Ctrl-C (upstream
	// best-effort cleanup with a signal handler).
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		_ = os.RemoveAll(tmpRoot)
		os.Exit(130)
	}()
	defer func() {
		signal.Stop(sig)
		_ = os.RemoveAll(tmpRoot)
	}()

	code, err := launchAgent(opts.agent, prompt)
	if err != nil {
		return 0, err
	}
	return code, nil
}

// selectUseSkill picks one skill directory under root. With a selector it
// matches the directory or frontmatter name; without one, a single-skill
// source resolves to that skill.
func selectUseSkill(root, selector string) (string, error) {
	// Root itself holds a SKILL.md: the source is the skill.
	if _, err := os.Stat(filepath.Join(root, "SKILL.md")); err == nil {
		name, _ := parseFrontmatterName(mustRead(filepath.Join(root, "SKILL.md")))
		if selector == "" || selector == name || selector == filepath.Base(root) {
			return root, nil
		}
		return "", fmt.Errorf("skill %q not found in source", selector)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("read source: %w", err)
	}
	var matches []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		mdPath := filepath.Join(dir, "SKILL.md")
		if _, err := os.Stat(mdPath); err != nil {
			continue
		}
		if selector == "" {
			matches = append(matches, dir)
			continue
		}
		name, _ := parseFrontmatterName(mustRead(mdPath))
		if selector == e.Name() || selector == name {
			return dir, nil
		}
	}
	if selector != "" {
		return "", fmt.Errorf("skill %q not found in source", selector)
	}
	switch len(matches) {
	case 0:
		return "", errors.New("no SKILL.md found in source")
	case 1:
		return matches[0], nil
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = filepath.Base(m)
		}
		return "", fmt.Errorf("multiple skills in source; pick one with -s/--skill: %s", strings.Join(names, ", "))
	}
}

// mustRead reads a file, returning "" on error (best-effort name matching).
func mustRead(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// dirHasExtraFiles reports whether the skill dir has files beyond SKILL.md
// (upstream containsSupportingFiles).
func dirHasExtraFiles(dir string) (bool, error) {
	extra := false
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && filepath.Base(path) != "SKILL.md" {
			extra = true
			return filepath.SkipAll
		}
		return nil
	})
	return extra, err
}

// buildUsePrompt builds the agent prompt byte-compatible with upstream
// buildUsePrompt (use.ts @ 57217cf).
func buildUsePrompt(skillMd, supportDir string, hasSupportingFiles bool) string {
	sections := []string{
		"You are being given a Skill to execute for the user's next request.",
		"Use the following SKILL.md as your instructions:",
		"<SKILL.md>\n" + skillMd + "\n</SKILL.md>",
	}
	if hasSupportingFiles && supportDir != "" {
		sections = append(sections,
			"Supporting files for this skill were downloaded to:\n"+supportDir+"\n\n"+
				"When the SKILL.md references relative paths, read them from that directory.")
	}
	return strings.Join(sections, "\n\n") + "\n"
}

// launchAgent runs the agent CLI interactively with the prompt as an
// argument (upstream launchAgentInteractively). A missing binary is a clear
// command-not-found error. The agent's exit code propagates.
func launchAgent(agent, prompt string) (int, error) {
	binary := useAgentCommands[agent]
	path, err := exec.LookPath(binary)
	if err != nil {
		return 0, fmt.Errorf("%s CLI not found: install %q and ensure it is on PATH", agent, binary)
	}
	cmd := exec.Command(path, prompt)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 0, fmt.Errorf("launch %s: %w", binary, err)
	}
	return ExitOK, nil
}
