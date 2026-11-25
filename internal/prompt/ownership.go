// Package prompt — ownership.go implements the ownership check that gates every write
// (SPEC.md): before writing <store>/<name> or an agent-folder entry, if the
// path exists and the unpx lock does not list it, stop. With prompts on,
// ask — including the interrupted-install stray message from the spec's
// Failure Atomicity section. With -y and no --force, refuse. With --force,
// overwrite.
package prompt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrOwnershipRefused reports an existing path the lock does not own, where
// the user (or -y without --force) declined to overwrite.
var ErrOwnershipRefused = errors.New("path exists and is not owned by unpx")

// Ownership gates writes to the store and agent folders. Wire OwnedByLock
// to the unpx lock and Confirm to a Picker.Confirm (or a test fake).
type Ownership struct {
	// Yes mirrors -y/--yes: skip prompts. Without Force, existing unowned
	// paths refuse with ErrOwnershipRefused.
	Yes bool
	// Force mirrors --force: overwrite existing unowned paths.
	Force bool
	// OwnedByLock reports whether the unpx lock lists path as installed.
	OwnedByLock func(path string) bool
	// Confirm asks the user; nil uses a Picker. Called only when the path
	// exists, is unowned, and Yes is false.
	Confirm func(message string, initial bool) (bool, error)
}

// Check validates that writing target for skill name is allowed. Nil when
// allowed; ErrOwnershipRefused (or a prompt error) otherwise.
func (o *Ownership) Check(target string, _ string) error {
	if _, err := os.Lstat(target); err != nil {
		return nil // does not exist: nothing to own
	}
	if o.OwnedByLock != nil && o.OwnedByLock(target) {
		return nil // unpx owns it: free to rewrite
	}
	if o.Force {
		return nil // --force overwrites
	}
	if o.Yes {
		return fmt.Errorf("%w: %s (use --force to overwrite)", ErrOwnershipRefused, target)
	}

	message := fmt.Sprintf("%s exists and was not installed by unpx. Overwrite it?", target)
	if looksLikeStray(target) {
		message = fmt.Sprintf("%s looks unpx-made but is not in the lock — possibly left by an interrupted unpx install. Delete it?", target)
	}

	confirm := o.Confirm
	if confirm == nil {
		confirm = NewPicker().Confirm
	}
	ok, err := confirm(message, false)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrOwnershipRefused, target)
	}
	return nil
}

// looksLikeStray reports whether target looks unpx-made: a directory whose
// root holds a SKILL.md (the shape of a staged or completed unpx install).
func looksLikeStray(target string) bool {
	fi, err := os.Stat(target)
	if err != nil || !fi.IsDir() {
		return false
	}
	_, err = os.Stat(filepath.Join(target, "SKILL.md"))
	return err == nil
}
