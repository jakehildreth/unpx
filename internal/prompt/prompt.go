// Package prompt wraps charmbracelet/huh pickers behind a small seam so
// every command's -y/flag bypass is one code path (SPEC.md, Architecture
// Decisions: "prompts are a seam, not a scaffold"). Picker shapes mirror
// upstream's clack prompts: scope select, mode select, agent multiselect,
// and confirms.
package prompt

import (
	"errors"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
)

// ErrCancelled is returned when the user cancels a picker (upstream
// p.isCancel → exitInstallationCancelled).
var ErrCancelled = errors.New("cancelled")

// Option is one selectable item (upstream clack option: value/label/hint).
type Option struct {
	Value string
	Label string
	Hint  string
}

// Picker runs interactive pickers. The zero value is ready; NewPicker is
// the normal constructor.
type Picker struct{}

// NewPicker returns a Picker for interactive use.
func NewPicker() *Picker { return &Picker{} }

// huhOptions converts Options to huh options.
func huhOptions(opts []Option) []huh.Option[string] {
	out := make([]huh.Option[string], len(opts))
	for i, o := range opts {
		h := huh.NewOption(o.Label, o.Value)
		out[i] = h
	}
	return out
}

// selectField builds a huh.Select for a message and options.
func selectField(message string, opts []Option, target *string) *huh.Select[string] {
	return huh.NewSelect[string]().
		Title(message).
		Options(huhOptions(opts)...).
		Value(target)
}

// Select runs a single-choice picker (upstream p.select).
func (p *Picker) Select(message string, opts []Option) (string, error) {
	var result string
	err := runForm(selectField(message, opts, &result))
	if err != nil {
		return "", err
	}
	return result, nil
}

// Input runs a single free-form text prompt through the same interaction seam.
func (p *Picker) Input(message string) (string, error) {
	var result string
	field := huh.NewInput().Title(message).Value(&result)
	if err := runForm(field); err != nil {
		return "", err
	}
	return result, nil
}

// SelectScope runs the upstream "Installation scope" picker. Returns true
// for global.
func (p *Picker) SelectScope() (bool, error) {
	got, err := p.Select("Installation scope", []Option{
		{Value: "project", Label: "Project", Hint: "Install in current directory (committed with your project)"},
		{Value: "global", Label: "Global", Hint: "Install in home directory (available across all projects)"},
	})
	if err != nil {
		return false, err
	}
	return got == "global", nil
}

// SelectMode runs the upstream "Installation method" picker. Returns the
// chosen mode value ("symlink" or "copy").
func (p *Picker) SelectMode() (string, error) {
	return p.Select("Installation method", []Option{
		{Value: "symlink", Label: "Symlink (Recommended)", Hint: "Single source of truth, easy updates"},
		{Value: "copy", Label: "Copy to all agents", Hint: "Independent copies for each agent"},
	})
}

// Confirm runs a yes/no picker (upstream p.confirm).
func (p *Picker) Confirm(message string, initial bool) (bool, error) {
	result := initial
	f := huh.NewConfirm().
		Title(message).
		Value(&result)
	if err := runForm(f); err != nil {
		return false, err
	}
	return result, nil
}

// MultiSelect runs a multi-choice picker (upstream searchMultiselect).
func (p *Picker) MultiSelect(message string, opts []Option) ([]string, error) {
	var result []string
	f := huh.NewMultiSelect[string]().
		Title(message).
		Options(huhOptions(opts)...).
		Value(&result)
	if err := runForm(f); err != nil {
		return nil, err
	}
	return result, nil
}

// MultiSelectPreselected runs MultiSelect with initial options already
// toggled (upstream add.ts initialSelected: lastSelectedAgents, else the
// default set). Enter accepts the preselection.
func (p *Picker) MultiSelectPreselected(message string, opts []Option, preselected []string) ([]string, error) {
	result := append([]string(nil), preselected...)
	f := huh.NewMultiSelect[string]().
		Title(message).
		Options(huhOptions(opts)...).
		Value(&result)
	if err := runForm(f); err != nil {
		return nil, err
	}
	return result, nil
}

// runForm runs a one-field form, mapping huh.ErrUserAborted to ErrCancelled.
func runForm(field huh.Field) error {
	err := huh.NewForm(huh.NewGroup(field)).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return ErrCancelled
	}
	return err
}

// --- teatest seams ---
// These wrap one-field forms as tea.Models so tests can drive the real
// pickers (including focus and keymap state) with
// charmbracelet/x/exp/teatest without a TTY.

// formModel adapts a one-field huh.Form to a tea.Model.
type formModel struct{ form *huh.Form }

func (m formModel) Init() tea.Cmd { return m.form.Init() }

func (m formModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	f, cmd := m.form.Update(msg)
	m.form = f.(*huh.Form)
	return m, cmd
}

func (m formModel) View() string { return m.form.View() }

// newSelectModel wraps a Select as a tea.Model writing into result.
func newSelectModel(_ *Picker, message string, opts []Option, result *string) tea.Model {
	return formModel{form: huh.NewForm(huh.NewGroup(selectField(message, opts, result)))}
}

// newConfirmModel wraps a Confirm as a tea.Model writing into result.
func newConfirmModel(_ *Picker, message string, initial bool, result *bool) tea.Model {
	*result = initial
	return formModel{form: huh.NewForm(huh.NewGroup(huh.NewConfirm().Title(message).Value(result)))}
}

// newMultiSelectModel wraps a MultiSelect as a tea.Model writing into result.
func newMultiSelectModel(_ *Picker, message string, opts []Option, result *[]string) tea.Model {
	f := huh.NewMultiSelect[string]().Title(message).Options(huhOptions(opts)...).Value(result)
	return formModel{form: huh.NewForm(huh.NewGroup(f))}
}

// newMultiSelectModelPreselected wraps MultiSelectPreselected as a tea.Model
// writing into result.
func newMultiSelectModelPreselected(_ *Picker, message string, opts []Option, preselected []string, result *[]string) tea.Model {
	*result = append([]string(nil), preselected...)
	f := huh.NewMultiSelect[string]().Title(message).Options(huhOptions(opts)...).Value(result)
	return formModel{form: huh.NewForm(huh.NewGroup(f))}
}
