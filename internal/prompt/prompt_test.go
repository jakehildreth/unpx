// Package prompt_test exercises the Huh pickers via teatest. No real TTY.
package prompt

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"
)

// runSelect drives a Select picker to the first option and confirms with
// enter, returning the chosen value.
func runSelect(t *testing.T, p *Picker, message string, opts []Option) string {
	t.Helper()
	var result string
	tm := teatest.NewTestModel(t,
		newSelectModel(p, message, opts, &result),
		teatest.WithInitialTermSize(300, 100),
	)
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return strings.Contains(string(bts), message)
	}, teatest.WithDuration(3*time.Second))
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	_ = tm.Quit()
	return result
}

// TestSelectFirstOption verifies a select picker returns the highlighted
// option on enter.
func TestSelectFirstOption(t *testing.T) {
	p := NewPicker()
	got := runSelect(t, p, "Installation scope", []Option{
		{Value: "project", Label: "Project", Hint: "Install in current directory"},
		{Value: "global", Label: "Global", Hint: "Install in home directory"},
	})
	if got != "project" {
		t.Errorf("selected %q, want project", got)
	}
}

// TestSelectSecondOption verifies arrow-down moves the highlight.
func TestSelectSecondOption(t *testing.T) {
	p := NewPicker()
	var result string
	tm := teatest.NewTestModel(t,
		newSelectModel(p, "Installation method", []Option{
			{Value: "symlink", Label: "Symlink (Recommended)"},
			{Value: "copy", Label: "Copy to all agents"},
		}, &result),
		teatest.WithInitialTermSize(300, 100),
	)
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return strings.Contains(string(bts), "Installation method")
	}, teatest.WithDuration(3*time.Second))
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	_ = tm.Quit()
	if result != "copy" {
		t.Errorf("selected %q, want copy", result)
	}
}

// TestConfirm verifies a confirm picker returns true on enter (default).
func TestConfirm(t *testing.T) {
	p := NewPicker()
	var result bool
	tm := teatest.NewTestModel(t,
		newConfirmModel(p, "Proceed with installation?", true, &result),
		teatest.WithInitialTermSize(300, 100),
	)
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return strings.Contains(string(bts), "Proceed")
	}, teatest.WithDuration(3*time.Second))
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	_ = tm.Quit()
	if !result {
		t.Error("confirm default should be true on enter")
	}
}

// TestMultiSelect verifies a multiselect picker toggles and returns chosen
// items.
func TestMultiSelect(t *testing.T) {
	p := NewPicker()
	var result []string
	tm := teatest.NewTestModel(t,
		newMultiSelectModel(p, "Which agents do you want to install to?", []Option{
			{Value: "claude-code", Label: "Claude Code", Hint: ".claude/skills"},
			{Value: "codex", Label: "Codex", Hint: ".codex/skills"},
		}, &result),
		teatest.WithInitialTermSize(300, 100),
	)
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return strings.Contains(string(bts), "Which agents")
	}, teatest.WithDuration(3*time.Second))
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}}) // toggle first
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})                     // confirm
	_ = tm.Quit()
	if len(result) != 1 || result[0] != "claude-code" {
		t.Errorf("selected %v, want [claude-code]", result)
	}
}

// TestMultiSelectPreselected verifies preselected options start toggled on
// (upstream add.ts: lastSelectedAgents, else the default set) and Enter
// accepts them without any toggling.
func TestMultiSelectPreselected(t *testing.T) {
	p := NewPicker()
	var result []string
	tm := teatest.NewTestModel(t,
		newMultiSelectModelPreselected(p, "Which agents do you want to install to?", []Option{
			{Value: "crush", Label: "Crush", Hint: ".config/crush/skills"},
			{Value: "github-copilot", Label: "GitHub Copilot", Hint: ".copilot/skills"},
			{Value: "claude-code", Label: "Claude Code", Hint: ".claude/skills"},
		}, []string{"crush", "github-copilot"}, &result),
		teatest.WithInitialTermSize(300, 100),
	)
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return strings.Contains(string(bts), "Which agents")
	}, teatest.WithDuration(3*time.Second))
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter}) // accept the preselection
	_ = tm.Quit()
	if len(result) != 2 || result[0] != "crush" || result[1] != "github-copilot" {
		t.Errorf("selected %v, want [crush github-copilot]", result)
	}
}
