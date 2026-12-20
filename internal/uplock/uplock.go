// Package uplock reads upstream (npx skills) lock files and provides the
// adoption-only raw-preserving writer. All other commands remain read-only:
// upstream silently clears its global lock on an invalid or old format, so
// adoption retains unrelated records and unknown fields (SPEC.md, Decision 3).
// Unknown schema versions are a hard error, never silent.
//
// Schemas follow vendored upstream sources: global src/skill-lock.ts (v3),
// project src/local-lock.ts (v1 and v2).
package uplock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// GlobalCurrentVersion is upstream's global lock schema version (skill-lock.ts
// CURRENT_VERSION).
const GlobalCurrentVersion = 3

// ProjectCurrentVersion is upstream's project lock schema version
// (local-lock.ts CURRENT_VERSION). v1 is read and migrated in memory.
const ProjectCurrentVersion = 2

// GlobalEntry is one skill in upstream's global lock (SkillLockEntry).
type GlobalEntry struct {
	Source          string `json:"source"`
	SourceType      string `json:"sourceType"`
	SourceURL       string `json:"sourceUrl,omitempty"`
	Ref             string `json:"ref,omitempty"`
	Commit          string `json:"commit,omitempty"`
	SkillPath       string `json:"skillPath,omitempty"`
	SkillName       string `json:"skillName,omitempty"`
	SkillFolderHash string `json:"skillFolderHash,omitempty"`
	InstalledAt     string `json:"installedAt,omitempty"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
	PluginName      string `json:"pluginName,omitempty"`
	SourceBaseURL   string `json:"sourceBaseUrl,omitempty"`
	WellKnownDigest string `json:"wellKnownDigest,omitempty"`
	InstallMode     string `json:"installMode,omitempty"`
}

// GlobalFile is upstream's global lock (SkillLockFile).
type GlobalFile struct {
	Version            int                    `json:"version"`
	Skills             map[string]GlobalEntry `json:"skills"`
	LastSelectedAgents []string               `json:"lastSelectedAgents,omitempty"`
}

// ProjectEntry is one skill in upstream's project lock (LocalSkillLockEntry).
type ProjectEntry struct {
	Source          string   `json:"source"`
	SourceURL       string   `json:"sourceUrl,omitempty"`
	Ref             string   `json:"ref,omitempty"`
	Commit          string   `json:"commit,omitempty"`
	SourceType      string   `json:"sourceType"`
	SkillPath       string   `json:"skillPath,omitempty"`
	SkillName       string   `json:"skillName,omitempty"`
	Version         string   `json:"version,omitempty"`
	Via             string   `json:"via,omitempty"`
	ComputedHash    string   `json:"computedHash"`
	Subagents       []string `json:"subagents,omitempty"`
	WellKnownDigest string   `json:"wellKnownDigest,omitempty"`
	InstallMode     string   `json:"installMode,omitempty"`
}

// ProjectFile is upstream's project lock (LocalSkillLockFile).
type ProjectFile struct {
	Version int                     `json:"version"`
	Skills  map[string]ProjectEntry `json:"skills"`
}

// GlobalLockPath resolves upstream's global lock path: $XDG_STATE_HOME/skills/
// .skill-lock.json when set, else ~/.agents/.skill-lock.json.
func GlobalLockPath() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "skills", ".skill-lock.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".agents", ".skill-lock.json"), nil
}

func validateGlobalVersion(path string, version int) error {
	if version != GlobalCurrentVersion {
		return fmt.Errorf(
			"upstream global lock %s has version %d; unpx reads version %d (unknown versions are never migrated silently)",
			path, version, GlobalCurrentVersion)
	}
	return nil
}

func validateProjectVersion(path string, version int) error {
	if version != 1 && version != ProjectCurrentVersion {
		return fmt.Errorf(
			"upstream project lock %s has version %d; unpx reads versions 1 and %d (unknown versions are never migrated silently)",
			path, version, ProjectCurrentVersion)
	}
	return nil
}

// ReadGlobal parses an upstream global lock at path. A missing file yields an
// empty structure (upstream behavior). An unknown schema version is an error.
func ReadGlobal(path string) (*GlobalFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &GlobalFile{Version: GlobalCurrentVersion, Skills: map[string]GlobalEntry{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read upstream global lock: %w", err)
	}
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("parse upstream global lock %s: %w", path, err)
	}
	if err := validateGlobalVersion(path, probe.Version); err != nil {
		return nil, err
	}
	var f GlobalFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse upstream global lock %s: %w", path, err)
	}
	if f.Skills == nil {
		f.Skills = map[string]GlobalEntry{}
	}
	return &f, nil
}

// ReadProject parses an upstream project lock at path. A missing file yields
// an empty structure. v1 is accepted at its original version (callers apply
// the in-memory migration view); v2 parses natively; anything else errors.
func ReadProject(path string) (*ProjectFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &ProjectFile{Version: ProjectCurrentVersion, Skills: map[string]ProjectEntry{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read upstream project lock: %w", err)
	}
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("parse upstream project lock %s: %w", path, err)
	}
	if err := validateProjectVersion(path, probe.Version); err != nil {
		return nil, err
	}
	var f ProjectFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse upstream project lock %s: %w", path, err)
	}
	if f.Skills == nil {
		f.Skills = map[string]ProjectEntry{}
	}
	return &f, nil
}
