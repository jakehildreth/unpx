// Package lock reads and writes unpx's own lock files: the project lock
// (unpx-lock.json, committed) and the global lock ($XDG_STATE_HOME/unpx or
// ~/.agents). Writes are atomic (temp + rename), keys are sorted, unknown
// JSON fields are ignored on read, and unknown schema versions are a hard
// error — never a silent wipe (SPEC.md, Migration policy).
package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// CurrentVersion is the unpx lock schema version this binary writes.
const CurrentVersion = 1

// Mode records what was done on disk for a skill.
type Mode string

// Mode values record the on-disk install layout per skill.
const (
	ModeSymlink  Mode = "symlink"
	ModeJunction Mode = "junction"
	ModeCopy     Mode = "copy"
	ModeLink     Mode = "link"
)

// Entry is one skill in the lock. Field set per SPEC.md Lock Schema.
type Entry struct {
	Source       string   `json:"source"`
	SourceURL    string   `json:"sourceUrl,omitempty"`
	SourceType   string   `json:"sourceType"`
	Ref          string   `json:"ref,omitempty"`
	Commit       string   `json:"commit,omitempty"`
	SkillPath    string   `json:"skillPath,omitempty"`
	SkillName    string   `json:"skillName,omitempty"`
	ComputedHash string   `json:"computedHash"`
	InstallMode  string   `json:"installMode,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	Mode         Mode     `json:"mode,omitempty"`
}

// File is a lock file: a version and a name→entry map.
type File struct {
	Version int              `json:"version"`
	Skills  map[string]Entry `json:"skills"`
	// LastSelectedAgents remembers the add picker's selection for the next
	// run (upstream lastSelectedAgents). Global lock only; harmless in the
	// project lock.
	LastSelectedAgents []string `json:"lastSelectedAgents,omitempty"`
}

// GlobalLockPath resolves the global lock path per the spec: under
// XDG_STATE_HOME/unpx when set, else ~/.agents.
func GlobalLockPath() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "unpx", ".unpx-lock.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".agents", ".unpx-lock.json"), nil
}

// Read parses the lock at path. Unknown fields are ignored; an unknown schema
// version is an error. A missing file returns an empty lock at CurrentVersion.
func Read(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{Version: CurrentVersion, Skills: map[string]Entry{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lock: %w", err)
	}

	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("parse lock %s: %w", path, err)
	}
	if probe.Version > CurrentVersion {
		return nil, fmt.Errorf(
			"lock %s has version %d, but this unpx understands version %d; upgrade unpx or restore the file",
			path, probe.Version, CurrentVersion)
	}

	var f File
	// DisallowUnknownFields is deliberately NOT set: forward compatibility.
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse lock %s: %w", path, err)
	}
	if f.Skills == nil {
		f.Skills = map[string]Entry{}
	}
	return &f, nil
}

// Write serializes f atomically: marshal with sorted keys, write to a temp
// file in the same directory, then rename over the target.
func Write(path string, f *File) error {
	data, err := marshalSorted(f)
	if err != nil {
		return fmt.Errorf("marshal lock: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create lock dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp lock: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // best-effort cleanup; primary error already in hand
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp lock: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp lock: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename lock into place: %w", err)
	}
	return nil
}

// marshalSorted marshals f with skill keys in sorted order.
func marshalSorted(f *File) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("{\n  \"version\": ")
	fmt.Fprintf(&buf, "%d", f.Version)
	buf.WriteString(",\n  \"skills\": {")

	names := make([]string, 0, len(f.Skills))
	for name := range f.Skills {
		names = append(names, name)
	}
	sort.Strings(names)

	for i, name := range names {
		entryJSON, err := json.Marshal(f.Skills[name])
		if err != nil {
			return nil, err
		}
		if i > 0 {
			buf.WriteString(",")
		}
		fmt.Fprintf(&buf, "\n    %s: %s", goJSONString(name), entryJSON)
	}
	buf.WriteString("\n  }")
	if len(f.LastSelectedAgents) > 0 {
		agentsJSON, err := json.Marshal(f.LastSelectedAgents)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&buf, ",\n  \"lastSelectedAgents\": %s", agentsJSON)
	}
	buf.WriteString("\n}\n")
	return buf.Bytes(), nil
}

func goJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
