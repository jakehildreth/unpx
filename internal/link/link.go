// Package link installs skill folders into agent directories at parity with
// upstream gen/upstream/installer.ts @ 57217cf.
//
// Modes (upstream InstallMode):
//   - ModeSymlink: copy into the canonical store dir (.agents/skills/<name>),
//     then link each agent dir to it — junction on Windows (absolute target,
//     no admin or Developer Mode), relative symlink elsewhere.
//   - ModeCopy: copy straight into the agent dir; no canonical copy.
//   - ModeLink: for local sources — the canonical store entry links back to
//     the original folder, agent dirs link to the canonical entry.
//
// Copy skips excluded directories (.git, node_modules) and dereferences
// symlinks inside the skill, refusing links that escape the skill root.
// Installing a source onto itself (pathsOverlap) is a no-op.
package link

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Mode is what happens on disk for an installed skill (upstream InstallMode,
// recorded as `mode` in the unpx lock).
type Mode string

// Link modes.
const (
	ModeSymlink Mode = "symlink"
	ModeCopy    Mode = "copy"
	ModeLink    Mode = "link"
)

// ModeJunction is recorded in the lock on Windows where ModeSymlink produces
// a junction; check uses it to repair absolute junction targets after a move.
const ModeJunction Mode = "junction"

// Result reports what Install did (subset of upstream InstallResult).
type Result struct {
	Path       string // agent dir (or canonical dir when the agent link was skipped)
	Mode       Mode   // mode actually used on disk
	Skipped    bool   // source == destination; nothing done
	LinkFailed bool   // symlink/junction failed and copy fallback was used
}

// excludedDirs are directory names never copied into agent dirs (upstream
// isExcluded, skill-hash.ts).
var excludedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
}

// pathsOverlap reports whether either path is the other or inside it
// (upstream pathsOverlap).
func pathsOverlap(a, b string) bool {
	return isWithin(a, b) || isWithin(b, a)
}

// isWithin reports whether target is base or inside base (upstream
// isPathSafe).
func isWithin(base, target string) bool {
	absBase, err1 := filepath.Abs(base)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	return absTarget == absBase ||
		strings.HasPrefix(absTarget, absBase+string(filepath.Separator))
}

// resolveParentSymlinks returns the real path of the parent directory plus
// the original basename (upstream resolveParentSymlinks). A symlinked parent
// (e.g. ~/.claude/skills → ~/.agents/skills) must not produce broken
// relative links.
func resolveParentSymlinks(path string) string {
	resolved, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	dir := filepath.Dir(resolved)
	base := filepath.Base(resolved)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return resolved
	}
	return filepath.Join(realDir, base)
}

// Install places the skill at src into canonicalDir (the store) and links
// agentDir to it, per mode. It creates parent directories as needed and
// replaces existing agent-dir entries. See package docs for mode semantics.
func Install(src, canonicalDir, agentDir string, mode Mode) (*Result, error) {
	// Never install onto (or inside) the source directory.
	if pathsOverlap(src, agentDir) {
		return &Result{Path: agentDir, Mode: effectiveMode(mode), Skipped: true}, nil
	}

	if mode == ModeCopy {
		if err := cleanAndCreate(agentDir); err != nil {
			return nil, err
		}
		if err := copyDir(src, agentDir); err != nil {
			return nil, fmt.Errorf("copy to agent dir: %w", err)
		}
		return &Result{Path: agentDir, Mode: ModeCopy}, nil
	}

	sourceIsCanonical := samePath(src, canonicalDir)
	if !sourceIsCanonical {
		if pathsOverlap(src, canonicalDir) {
			return &Result{Path: canonicalDir, Mode: effectiveMode(mode), Skipped: true}, nil
		}
		if mode == ModeLink {
			// Link mode: the canonical dir itself points at the source.
			ok, err := createLink(src, canonicalDir)
			if err != nil {
				return nil, err
			}
			if !ok {
				if err := cleanAndCreate(canonicalDir); err != nil {
					return nil, err
				}
				if err := copyDir(src, canonicalDir); err != nil {
					return nil, fmt.Errorf("copy to canonical dir: %w", err)
				}
			}
		} else {
			if err := cleanAndCreate(canonicalDir); err != nil {
				return nil, err
			}
			if err := copyDir(src, canonicalDir); err != nil {
				return nil, fmt.Errorf("copy to canonical dir: %w", err)
			}
		}
	}

	ok, err := createLink(canonicalDir, agentDir)
	if err != nil {
		return nil, err
	}
	if !ok {
		// Symlink/junction failed: fall back to copy (upstream behavior).
		if err := cleanAndCreate(agentDir); err != nil {
			return nil, err
		}
		if err := copyDir(canonicalDir, agentDir); err != nil {
			return nil, fmt.Errorf("copy fallback to agent dir: %w", err)
		}
		return &Result{Path: agentDir, Mode: effectiveMode(mode), LinkFailed: true}, nil
	}
	return &Result{Path: agentDir, Mode: effectiveMode(mode)}, nil
}

// effectiveMode reports the on-disk mode for the lock: ModeSymlink on
// Windows is a junction.
func effectiveMode(m Mode) Mode {
	if m == ModeSymlink && runtime.GOOS == "windows" {
		return ModeJunction
	}
	return m
}

// samePath reports whether two paths resolve to the same location.
func samePath(a, b string) bool {
	absA, err1 := filepath.Abs(a)
	absB, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	if absA == absB {
		return true
	}
	realA, err1 := filepath.EvalSymlinks(absA)
	realB, err2 := filepath.EvalSymlinks(absB)
	return err1 == nil && err2 == nil && realA == realB
}

// cleanAndCreate removes path (file, dir, or link) and recreates it as an
// empty directory (upstream cleanAndCreateDirectory).
func cleanAndCreate(path string) error {
	fi, err := os.Lstat(path)
	if err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove existing %s: %w", path, err)
			}
		} else if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove existing %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}

// createLink creates a link at linkPath pointing at target: a junction with
// an absolute target on Windows, a relative symlink elsewhere. Returns
// (false, nil) when the link cannot be created and the caller should fall
// back to copy (upstream createSymlink).
func createLink(target, linkPath string) (bool, error) {
	resolvedTarget, err := filepath.Abs(target)
	if err != nil {
		return false, nil
	}

	// Already the same physical location: nothing to do.
	if samePath(target, linkPath) ||
		resolveParentSymlinks(target) == resolveParentSymlinks(linkPath) {
		return true, nil
	}

	// Replace any existing entry.
	if fi, err := os.Lstat(linkPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			if err := os.Remove(linkPath); err != nil {
				return false, nil
			}
		} else if err := os.RemoveAll(linkPath); err != nil {
			return false, nil
		}
	}

	linkDir := filepath.Dir(linkPath)
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		return false, fmt.Errorf("create link dir: %w", err)
	}

	// Compute the target from the directory the link physically lives in:
	// linkDir can itself be a symlink (upstream comment at createSymlink).
	realLinkDir, err := filepath.EvalSymlinks(linkDir)
	if err != nil {
		realLinkDir = linkDir
	}

	if runtime.GOOS == "windows" {
		// Junction: absolute target, no admin or Developer Mode required.
		if err := createJunction(resolvedTarget, linkPath); err != nil {
			return false, nil
		}
		return true, nil
	}

	rel, err := filepath.Rel(realLinkDir, resolvedTarget)
	if err != nil {
		return false, nil
	}
	if err := os.Symlink(rel, linkPath); err != nil {
		return false, nil
	}
	return true, nil
}

// copyDir recursively copies src into dest, skipping excluded directories,
// dereferencing symlinks that stay inside the skill root, and refusing
// cycles (upstream copyDirectory).
func copyDir(src, dest string) error {
	realSrc, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", src, err)
	}
	return copyTree(src, dest, realSrc, map[string]bool{})
}

func copyTree(src, dest, root string, ancestors map[string]bool) error {
	realSrc, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", src, err)
	}
	if ancestors[realSrc] {
		return fmt.Errorf("symlink cycle at %s", src)
	}
	next := make(map[string]bool, len(ancestors)+1)
	for k, v := range ancestors {
		next[k] = v
	}
	next[realSrc] = true

	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		srcPath := filepath.Join(src, name)
		destPath := filepath.Join(dest, name)
		isDir := entry.IsDir()

		if entry.Type()&os.ModeSymlink != 0 {
			realTarget, err := filepath.EvalSymlinks(srcPath)
			if err != nil {
				continue // broken symlink: skip (upstream warns)
			}
			if !isWithin(root, realTarget) {
				continue // link escapes the skill root: skip (upstream warns)
			}
			fi, err := os.Stat(realTarget)
			if err != nil {
				continue
			}
			isDir = fi.IsDir()
		}

		if isDir {
			if excludedDirs[name] {
				continue
			}
			if err := copyTree(srcPath, destPath, root, next); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(srcPath, destPath); err != nil {
			return err
		}
	}
	return nil
}

// copyFile copies one file, dereferencing symlinks, preserving permission
// bits (upstream cp + chmod).
func copyFile(src, dest string) error {
	in, err := os.Open(src) // os.Open follows symlinks
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// errJunctionUnsupported is returned by createJunction on non-Windows
// builds; the caller never reaches it because createLink branches on GOOS.
var errJunctionUnsupported = errors.New("junctions are only supported on windows")
