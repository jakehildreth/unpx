// Package prompt_test exercises the ownership check. Tests never touch real
// agent directories or locks.
package prompt

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ownsFunc returns an OwnedByLock answering from a set of owned paths.
func ownsFunc(owned ...string) func(path string) bool {
	set := map[string]bool{}
	for _, p := range owned {
		set[p] = true
	}
	return func(path string) bool { return set[path] }
}

// TestCheckUnownedInteractive confirms the interactive path asks and, on
// "yes", proceeds. The confirmer seam fakes the user's answer.
func TestCheckUnownedInteractive(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, ".agents", "skills", "pdf")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	var askedMsg string
	o := &Ownership{
		Yes:         false,
		Force:       false,
		OwnedByLock: ownsFunc(), // nothing owned
		Confirm: func(msg string, initial bool) (bool, error) {
			askedMsg = msg
			return true, nil // user says overwrite
		},
	}
	if err := o.Check(target, "pdf"); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if askedMsg == "" {
		t.Error("interactive path must prompt")
	}
}

// TestCheckUnownedYesRefuses verifies -y without --force exits with
// ErrOwnershipRefused.
func TestCheckUnownedYesRefuses(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, ".agents", "skills", "pdf")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	o := &Ownership{
		Yes:         true,
		Force:       false,
		OwnedByLock: ownsFunc(),
	}
	err := o.Check(target, "pdf")
	if !errors.Is(err, ErrOwnershipRefused) {
		t.Errorf("err = %v, want ErrOwnershipRefused", err)
	}
}

// TestCheckForceOverwrites verifies --force proceeds without prompting.
func TestCheckForceOverwrites(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, ".agents", "skills", "pdf")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	o := &Ownership{
		Yes:         true,
		Force:       true,
		OwnedByLock: ownsFunc(),
		Confirm: func(msg string, initial bool) (bool, error) {
			t.Error("force must not prompt")
			return false, nil
		},
	}
	if err := o.Check(target, "pdf"); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

// TestCheckOwnedByLock verifies a path listed in the lock passes with no
// prompt even without -y/--force.
func TestCheckOwnedByLock(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, ".agents", "skills", "pdf")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	o := &Ownership{
		OwnedByLock: ownsFunc(target),
		Confirm: func(msg string, initial bool) (bool, error) {
			t.Error("owned path must not prompt")
			return false, nil
		},
	}
	if err := o.Check(target, "pdf"); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

// TestCheckStrayDetection verifies an unpx-looking stray triggers the
// interrupted-install prompt variant (SPEC.md Failure Atomicity).
func TestCheckStrayDetection(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, ".agents", "skills", "pdf")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stray looks unpx-made: SKILL.md present at the root.
	if err := os.WriteFile(filepath.Join(target, "SKILL.md"), []byte("---\nname: pdf\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var askedMsg string
	o := &Ownership{
		OwnedByLock: ownsFunc(),
		Confirm: func(msg string, initial bool) (bool, error) {
			askedMsg = msg
			return false, nil
		},
	}
	err := o.Check(target, "pdf")
	if !errors.Is(err, ErrOwnershipRefused) {
		t.Errorf("declined stray prompt = %v, want ErrOwnershipRefused", err)
	}
	if !strings.Contains(askedMsg, "interrupted") {
		t.Errorf("stray prompt should mention interrupted install, got: %q", askedMsg)
	}
}

// TestCheckMissingPath verifies a path that does not exist passes.
func TestCheckMissingPath(t *testing.T) {
	o := &Ownership{OwnedByLock: ownsFunc()}
	if err := o.Check(filepath.Join(t.TempDir(), "nope"), "pdf"); err != nil {
		t.Fatalf("Check: %v", err)
	}
}
