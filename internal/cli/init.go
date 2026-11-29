// Package cli — init.go implements `unpx skills init [name]` at parity with
// upstream runInit (cli.ts @ 57217cf): scaffolds <name>/SKILL.md, or
// ./SKILL.md when no name is given (named after the current directory).
package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// skillTemplate is upstream's SKILL.md scaffold, byte-compatible.
const skillTemplate = `---
name: %s
description: A brief description of what this skill does
---

# %s

Instructions for the agent to follow when this skill is activated.

## When to use

Describe when this skill should be used.

## Instructions

1. First step
2. Second step
3. Additional steps as needed
`

// runInit is the `init` entry point.
func runInit(argv []string, out, errOut io.Writer) int {
	if len(argv) > 1 {
		_, _ = fmt.Fprintln(errOut, "init accepts at most one argument: the skill name")
		return ExitUsage
	}
	for _, a := range argv {
		if strings.HasPrefix(a, "-") {
			_, _ = fmt.Fprintf(errOut, "unknown flag %q\n", a)
			return ExitUsage
		}
	}
	if err := runInitFlow(argv, out); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	return ExitOK
}

// runInitFlow scaffolds the SKILL.md.
func runInitFlow(argv []string, out io.Writer) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	skillName := filepath.Base(cwd)
	hasName := len(argv) > 0
	if hasName {
		skillName = argv[0]
	}

	skillDir := cwd
	displayPath := "SKILL.md"
	if hasName {
		skillDir = filepath.Join(cwd, skillName)
		displayPath = skillName + string(filepath.Separator) + "SKILL.md"
	}
	skillFile := filepath.Join(skillDir, "SKILL.md")

	if _, err := os.Stat(skillFile); err == nil {
		_, _ = fmt.Fprintf(out, "Skill already exists at %s\n", displayPath)
		return nil
	}

	if hasName {
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			return fmt.Errorf("create skill dir: %w", err)
		}
	}

	content := fmt.Sprintf(skillTemplate, yamlQuoteString(skillName), skillName)
	if err := os.WriteFile(skillFile, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write SKILL.md: %w", err)
	}

	_, _ = fmt.Fprintf(out, "Initialized skill: %s\n\nCreated:\n  %s\n\nNext steps:\n  1. Edit %s to define your skill instructions\n  2. Update the name and description in the frontmatter\n", skillName, displayPath, displayPath)
	return nil
}

// yamlQuoteString quotes the value when YAML would read it as a non-string
// (upstream stringifyYaml): bare unless it needs quoting.
func yamlQuoteString(s string) string {
	if s == "" || strings.ContainsAny(s, ":#{}[]&,*?<>=!%@`\"' \t") ||
		s != strings.TrimSpace(s) {
		return fmt.Sprintf("%q", s)
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return fmt.Sprintf("%q", s)
	}
	return s
}
