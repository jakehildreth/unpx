package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unpx/internal/fetch"
	"unpx/internal/lock"
)

const adoptBackupDirName = ".unpx-adopt-backups"

type adoptBackupMetadata struct {
	CanonicalPath string `json:"canonicalPath"`
	LocalHash     string `json:"localHash"`
	RemoteHash    string `json:"remoteHash"`
}

type adoptReplacement struct {
	metadata     adoptBackupMetadata
	backupPath   string
	metadataPath string
	stagedPath   string
}

var adoptContentOps = struct {
	stage     func(string, string) (string, error)
	rename    func(string, string) error
	removeAll func(string) error
	readFile  func(string) ([]byte, error)
	writeFile func(string, []byte, os.FileMode) error
}{
	stage: stageSkillForInstall, rename: os.Rename, removeAll: os.RemoveAll,
	readFile: os.ReadFile, writeFile: os.WriteFile,
}

func adoptReplacementPaths(candidate *adoptCandidate, resolution adoptResolution) (adoptReplacement, error) {
	resolved, err := filepath.EvalSymlinks(candidate.CanonicalPath)
	if err != nil {
		return adoptReplacement{}, err
	}
	localHash := resolution.LocalHash
	if localHash == "" {
		localHash = resolution.Hash
	}
	backupRoot := filepath.Join(filepath.Dir(resolved), adoptBackupDirName)
	backupPath := filepath.Join(backupRoot, candidate.Name+"-"+localHash[:16])
	return adoptReplacement{
		metadata:   adoptBackupMetadata{CanonicalPath: resolved, LocalHash: localHash, RemoteHash: resolution.Hash},
		backupPath: backupPath, metadataPath: backupPath + ".json",
	}, nil
}

func applyAdoptReplacement(candidate *adoptCandidate, resolution adoptResolution, fetchOpts fetch.Options) (*adoptReplacement, *adoptError) {
	replacement, err := adoptReplacementPaths(candidate, resolution)
	if err != nil {
		return nil, adoptContentApplyError(candidate, err)
	}
	fetched, err := fetchSourceWithOptions(resolution.Source, fetchOpts)
	if err != nil {
		return nil, adoptContentStageError(candidate, err)
	}
	defer func() { _ = os.RemoveAll(fetched.result.TempDir) }()
	root, err := filepath.EvalSymlinks(fetched.result.RootDir)
	if err != nil {
		return nil, adoptContentStageError(candidate, err)
	}
	remoteDir, ok := realPathWithinRoot(root, filepath.Join(root, filepath.FromSlash(resolution.Path)))
	if !ok {
		return nil, adoptContentStageError(candidate, errors.New("selected repository path is unavailable"))
	}
	remoteHash, err := computeHash(remoteDir)
	if err != nil {
		return nil, adoptContentStageError(candidate, err)
	}
	if remoteHash != resolution.Hash {
		return nil, adoptContentStageError(candidate, errors.New("remote content changed during adoption"))
	}
	staged, err := adoptContentOps.stage(remoteDir, filepath.Dir(replacement.metadata.CanonicalPath))
	if err != nil {
		return nil, adoptContentStageError(candidate, err)
	}
	replacement.stagedPath = staged
	if err := os.MkdirAll(filepath.Dir(replacement.backupPath), 0o755); err != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	if _, err := os.Stat(replacement.backupPath); err == nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, errors.New("an interrupted replacement backup already exists"))
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	metadata, err := json.Marshal(replacement.metadata)
	if err != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := adoptContentOps.writeFile(replacement.metadataPath, metadata, 0o600); err != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := adoptContentOps.rename(replacement.metadata.CanonicalPath, replacement.backupPath); err != nil {
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := adoptContentOps.rename(staged, replacement.metadata.CanonicalPath); err != nil {
		rollbackErr := adoptContentOps.rename(replacement.backupPath, replacement.metadata.CanonicalPath)
		_ = adoptContentOps.removeAll(staged)
		if rollbackErr != nil {
			return &replacement, &adoptError{
				Code:    "content-rollback-failed",
				Message: fmt.Sprintf("failed to restore canonical content for %q: %v", candidate.Selector(), rollbackErr),
				Details: adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path}),
			}
		}
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, err)
	}
	return &replacement, nil
}

func (r *adoptReplacement) rollback(candidate *adoptCandidate, resolution adoptResolution) *adoptError {
	if err := adoptContentOps.removeAll(r.metadata.CanonicalPath); err != nil {
		return &adoptError{Code: "content-rollback-failed", Message: fmt.Sprintf("failed to restore canonical content for %q: %v", candidate.Selector(), err), Details: adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path})}
	}
	if err := adoptContentOps.rename(r.backupPath, r.metadata.CanonicalPath); err != nil {
		return &adoptError{Code: "content-rollback-failed", Message: fmt.Sprintf("failed to restore canonical content for %q: %v", candidate.Selector(), err), Details: adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path})}
	}
	_ = adoptContentOps.removeAll(r.metadataPath)
	return nil
}

func (r *adoptReplacement) cleanup() error {
	if err := adoptContentOps.removeAll(r.backupPath); err != nil {
		return err
	}
	return adoptContentOps.removeAll(r.metadataPath)
}

func adoptContentStageError(candidate *adoptCandidate, err error) *adoptError {
	return &adoptError{Code: "content-stage-failed", Message: fmt.Sprintf("failed to stage remote content for %q: %v", candidate.Selector(), err), Details: map[string]any{}}
}

func adoptContentApplyError(candidate *adoptCandidate, err error) *adoptError {
	return &adoptError{Code: "content-apply-failed", Message: fmt.Sprintf("failed to replace canonical content for %q: %v", candidate.Selector(), err), Details: map[string]any{}}
}

func recoverAdoptContentBackups(global, project bool) error {
	for _, scope := range []struct {
		enabled bool
		global  bool
	}{{global, true}, {project, false}} {
		if !scope.enabled {
			continue
		}
		storeDir, err := canonicalSkillsDir(scope.global)
		if err != nil {
			return err
		}
		backupRoot := filepath.Join(storeDir, adoptBackupDirName)
		entries, err := os.ReadDir(backupRoot)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			if err := recoverAdoptBackup(filepath.Join(backupRoot, entry.Name()), scope.global); err != nil {
				return err
			}
		}
	}
	return nil
}

func recoverAdoptBackup(metadataPath string, global bool) error {
	data, err := adoptContentOps.readFile(metadataPath)
	if err != nil {
		return err
	}
	var metadata adoptBackupMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return err
	}
	backupPath := strings.TrimSuffix(metadataPath, ".json")
	currentHash := ""
	if _, err := os.Stat(metadata.CanonicalPath); err == nil {
		currentHash, err = computeHash(metadata.CanonicalPath)
		if err != nil {
			return err
		}
	}
	unpxPath, err := lockPath(global)
	if err != nil {
		return err
	}
	unpxLock, err := lock.Read(unpxPath)
	if err != nil {
		return err
	}
	entry, recorded := unpxLock.Skills[filepath.Base(metadata.CanonicalPath)]
	if _, err := os.Stat(backupPath); errors.Is(err, os.ErrNotExist) {
		if currentHash == metadata.LocalHash {
			return adoptContentOps.removeAll(metadataPath)
		}
		return errors.New("interrupted replacement backup is missing")
	} else if err != nil {
		return err
	}
	if recorded && currentHash == metadata.RemoteHash && entry.RemoteHash == metadata.RemoteHash {
		if err := adoptContentOps.removeAll(backupPath); err != nil {
			return err
		}
		return adoptContentOps.removeAll(metadataPath)
	}
	if err := adoptContentOps.removeAll(metadata.CanonicalPath); err != nil {
		return err
	}
	if err := adoptContentOps.rename(backupPath, metadata.CanonicalPath); err != nil {
		return err
	}
	if recorded {
		delete(unpxLock.Skills, filepath.Base(metadata.CanonicalPath))
		if err := lock.Write(unpxPath, unpxLock); err != nil {
			return err
		}
	}
	return adoptContentOps.removeAll(metadataPath)
}
