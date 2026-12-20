package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unpx/internal/fetch"
	"unpx/internal/lock"
	"unpx/internal/source"
	"unpx/internal/uplock"
)

const adoptBackupDirName = ".unpx-adopt-backups"

var errAdoptCanonicalChangedBeforeCleanup = errors.New("canonical content changed before backup cleanup")

type adoptBackupMetadata struct {
	SkillName     string      `json:"skillName,omitempty"`
	CanonicalPath string      `json:"canonicalPath"`
	LocalHash     string      `json:"localHash"`
	RemoteHash    string      `json:"remoteHash"`
	Source        string      `json:"source,omitempty"`
	SkillPath     string      `json:"skillPath,omitempty"`
	Entry         *lock.Entry `json:"entry,omitempty"`
}

type adoptReplacement struct {
	metadata       adoptBackupMetadata
	backupPath     string
	quarantinePath string
	metadataPath   string
	stagedPath     string
}

type adoptRecoveryOutcome struct {
	state     string
	ownership string
}

var adoptContentOps = struct {
	stage           func(string, string) (string, error)
	rename          func(string, string) error
	removeAll       func(string) error
	readFile        func(string) ([]byte, error)
	createTemp      func(string, string) (*os.File, error)
	writeDescriptor func(*os.File, []byte) error
}{
	stage: stageSkillForInstall, rename: os.Rename, removeAll: os.RemoveAll,
	readFile: os.ReadFile, createTemp: os.CreateTemp,
	writeDescriptor: func(file *os.File, data []byte) error {
		written, err := file.Write(data)
		if err != nil {
			return err
		}
		if written != len(data) {
			return errors.New("short recovery metadata write")
		}
		return nil
	},
}

var adoptContentHash = computeHash

func adoptReplacementPaths(candidate *adoptCandidate, resolution adoptResolution) (adoptReplacement, error) {
	store, err := canonicalSkillsDir(candidate.Global())
	if err != nil {
		return adoptReplacement{}, err
	}
	canonical := filepath.Join(store, candidate.Name)
	if adoptPathIdentity(candidate.CanonicalPath) != adoptPathIdentity(canonical) {
		return adoptReplacement{}, errors.New("canonical path is outside the selected skill store")
	}
	localHash := resolution.LocalHash
	if localHash == "" {
		localHash = resolution.Hash
	}
	if !adoptWholeFolderHash(localHash) || !adoptWholeFolderHash(resolution.Hash) {
		return adoptReplacement{}, errors.New("replacement hashes are invalid")
	}
	backupPath := filepath.Join(store, adoptBackupDirName, candidate.Name+"-"+localHash[:16])
	return adoptReplacement{
		metadata: adoptBackupMetadata{
			SkillName: candidate.Name, CanonicalPath: canonical,
			LocalHash: localHash, RemoteHash: resolution.Hash,
			Source: resolution.Source, SkillPath: resolution.Path,
		},
		backupPath: backupPath, quarantinePath: backupPath + ".applied", metadataPath: backupPath + ".json",
	}, nil
}

func adoptPathIdentity(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err == nil {
		return filepath.Join(parent, filepath.Base(absolute))
	}
	return filepath.Clean(absolute)
}

func adoptLockEntriesEqual(a, b lock.Entry) bool {
	return a.Source == b.Source && a.SourceURL == b.SourceURL && a.SourceType == b.SourceType &&
		a.Ref == b.Ref && a.Commit == b.Commit && a.SkillPath == b.SkillPath && a.SkillName == b.SkillName &&
		a.ComputedHash == b.ComputedHash && a.RemoteHash == b.RemoteHash && a.InstallMode == b.InstallMode &&
		a.Mode == b.Mode && maps.Equal(a.AgentHashes, b.AgentHashes) && slices.Equal(a.Agents, b.Agents)
}

func adoptWholeFolderHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func validAdoptBackupSkillName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name &&
		!strings.ContainsAny(name, `/\\`)
}

func discoverAdoptRecoveryPaths(global bool) (map[string]string, error) {
	store, err := canonicalSkillsDir(global)
	if err != nil {
		return nil, err
	}
	backupRoot := filepath.Join(store, adoptBackupDirName)
	if err := validateAdoptBackupRoot(backupRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(backupRoot)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	paths := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".json")
		separator := strings.LastIndex(base, "-")
		if separator <= 0 || len(base)-separator-1 != 16 {
			continue
		}
		name := base[:separator]
		if !validAdoptBackupSkillName(name) {
			continue
		}
		paths[name] = filepath.Join(backupRoot, entry.Name())
	}
	return paths, nil
}

func readAdoptReplacement(metadataPath string, global bool) (adoptReplacement, error) {
	store, err := canonicalSkillsDir(global)
	if err != nil {
		return adoptReplacement{}, err
	}
	if err := validateAdoptBackupRoot(filepath.Join(store, adoptBackupDirName)); err != nil {
		return adoptReplacement{}, err
	}
	info, err := os.Lstat(metadataPath)
	if err != nil {
		return adoptReplacement{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return adoptReplacement{}, errors.New("replacement metadata is not a regular file")
	}
	data, err := adoptContentOps.readFile(metadataPath)
	if err != nil {
		return adoptReplacement{}, err
	}
	var metadata adoptBackupMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return adoptReplacement{}, err
	}
	if !adoptWholeFolderHash(metadata.LocalHash) || !adoptWholeFolderHash(metadata.RemoteHash) {
		return adoptReplacement{}, errors.New("replacement metadata hashes are invalid")
	}
	name := metadata.SkillName
	if name == "" {
		base := strings.TrimSuffix(filepath.Base(metadataPath), ".json")
		name = strings.TrimSuffix(base, "-"+metadata.LocalHash[:16])
	}
	if !validAdoptBackupSkillName(name) {
		return adoptReplacement{}, errors.New("replacement metadata skill identity is invalid")
	}
	canonical := filepath.Join(store, name)
	if metadata.CanonicalPath != "" && adoptPathIdentity(metadata.CanonicalPath) != adoptPathIdentity(canonical) {
		return adoptReplacement{}, errors.New("replacement metadata canonical path is outside the selected skill store")
	}
	backupPath := filepath.Join(store, adoptBackupDirName, name+"-"+metadata.LocalHash[:16])
	expectedMetadata := backupPath + ".json"
	if adoptPathIdentity(metadataPath) != adoptPathIdentity(expectedMetadata) {
		return adoptReplacement{}, errors.New("replacement metadata backup relationship is invalid")
	}
	if metadata.Entry != nil {
		entry := *metadata.Entry
		if entry.ComputedHash != metadata.RemoteHash || entry.RemoteHash != metadata.RemoteHash ||
			entry.SourceType != string(source.TypeGitHub) || metadata.Source != "" && entry.Source != metadata.Source ||
			metadata.SkillPath != "" && entry.SkillPath != metadata.SkillPath || entry.SkillName != "" && entry.SkillName != name {
			return adoptReplacement{}, errors.New("replacement metadata ownership entry is inconsistent")
		}
	}
	metadata.SkillName = name
	metadata.CanonicalPath = canonical
	return adoptReplacement{metadata: metadata, backupPath: backupPath, quarantinePath: backupPath + ".applied", metadataPath: expectedMetadata}, nil
}

func applyAdoptReplacement(candidate *adoptCandidate, resolution adoptResolution, fetchOpts fetch.Options, expectedEntry lock.Entry) (*adoptReplacement, *adoptError) {
	replacement, err := adoptReplacementPaths(candidate, resolution)
	if err != nil {
		return nil, adoptContentApplyError(candidate, err)
	}
	replacement.metadata.Entry = &expectedEntry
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
	remoteHash, err := adoptContentHash(remoteDir)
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
	valid, cause, inspectErr := inspectAdoptCanonical(candidate.CanonicalPath)
	if inspectErr != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, inspectErr)
	}
	if !valid {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, errors.New("canonical skill changed during staging: "+cause))
	}
	currentHash, err := adoptContentHashAt(candidate.CanonicalPath)
	if err != nil || currentHash != replacement.metadata.LocalHash {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, errors.New("canonical content changed during staging"))
	}
	if err := ensureAdoptBackupRoot(filepath.Dir(replacement.backupPath)); err != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	if _, err := os.Lstat(replacement.backupPath); err == nil {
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
	temporary, err := adoptContentOps.createTemp(filepath.Dir(replacement.metadataPath), "."+filepath.Base(replacement.metadataPath)+".*.tmp")
	if err != nil {
		_ = adoptContentOps.removeAll(staged)
		return nil, adoptContentApplyError(candidate, err)
	}
	temporaryMetadata := temporary.Name()
	if err := adoptContentOps.writeDescriptor(temporary, metadata); err != nil {
		_ = temporary.Close()
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(temporaryMetadata)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := temporary.Close(); err != nil {
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(temporaryMetadata)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := adoptContentOps.rename(temporaryMetadata, replacement.metadataPath); err != nil {
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(temporaryMetadata)
		return nil, adoptContentApplyError(candidate, err)
	}
	currentHash, err = adoptContentHashAt(candidate.CanonicalPath)
	if err != nil || currentHash != replacement.metadata.LocalHash {
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, errors.New("canonical content changed before replacement"))
	}
	if err := adoptContentOps.rename(replacement.metadata.CanonicalPath, replacement.backupPath); err != nil {
		_ = adoptContentOps.removeAll(staged)
		if _, backupErr := os.Lstat(replacement.backupPath); backupErr == nil {
			return &replacement, adoptContentApplyError(candidate, err)
		}
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, err)
	}
	if err := adoptContentOps.rename(staged, replacement.metadata.CanonicalPath); err != nil {
		rollbackErr := adoptContentOps.rename(replacement.backupPath, replacement.metadata.CanonicalPath)
		_ = adoptContentOps.removeAll(staged)
		if rollbackErr != nil {
			return &replacement, adoptContentRollbackError(candidate, resolution, "restore canonical content", rollbackErr,
				adoptInconsistency{Code: "canonical-content", Message: "local canonical content remains in the recovery backup"})
		}
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, err)
	}
	return &replacement, nil
}

func validateAdoptBackupRoot(backupRoot string) error {
	info, err := os.Lstat(backupRoot)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("replacement backup root is not a real store directory")
	}
	return nil
}

func ensureAdoptBackupRoot(backupRoot string) error {
	if err := validateAdoptBackupRoot(backupRoot); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(backupRoot, 0o755)
}

func (r *adoptReplacement) restoreLocalContent(candidate *adoptCandidate, resolution adoptResolution) *adoptError {
	currentHash, currentExists, err := adoptOptionalContentHash(r.metadata.CanonicalPath)
	if err != nil {
		return adoptContentRollbackError(candidate, resolution, "inspect canonical content", err,
			adoptInconsistency{Code: "canonical-content", Message: "current canonical content could not be verified"})
	}
	backupHash, backupExists, err := adoptOptionalContentHash(r.backupPath)
	if err != nil {
		return adoptContentRollbackError(candidate, resolution, "inspect replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "replacement backup could not be verified"})
	}
	if currentExists && currentHash != r.metadata.RemoteHash && currentHash != r.metadata.LocalHash {
		return adoptContentRollbackError(candidate, resolution, "restore canonical content", errors.New("canonical content changed after replacement"),
			adoptInconsistency{Code: "canonical-content-changed", Message: "unrecognized canonical content and the local backup remain"})
	}
	if currentExists && currentHash == r.metadata.RemoteHash || !currentExists {
		if !backupExists {
			return adoptContentRollbackError(candidate, resolution, "restore canonical content", errors.New("interrupted replacement backup is missing"),
				adoptInconsistency{Code: "replacement-backup", Message: "local canonical backup is unavailable"})
		}
		if backupHash != r.metadata.LocalHash {
			return adoptContentRollbackError(candidate, resolution, "restore canonical content", errors.New("replacement backup does not match local content"),
				adoptInconsistency{Code: "replacement-backup", Message: "local canonical backup could not be verified"})
		}
		if currentExists {
			currentHash, _, err = adoptOptionalContentHash(r.metadata.CanonicalPath)
			if err != nil || currentHash != r.metadata.RemoteHash {
				return adoptContentRollbackError(candidate, resolution, "quarantine applied canonical content", errors.New("canonical content changed before rollback"),
					adoptInconsistency{Code: "canonical-content-changed", Message: "canonical content and the local backup remain"})
			}
			if _, err := os.Lstat(r.quarantinePath); err == nil {
				return adoptContentRollbackError(candidate, resolution, "quarantine applied canonical content", errors.New("applied-content quarantine already exists"),
					adoptInconsistency{Code: "applied-quarantine", Message: "an existing applied-content quarantine requires verification"})
			} else if !errors.Is(err, os.ErrNotExist) {
				return adoptContentRollbackError(candidate, resolution, "quarantine applied canonical content", err)
			}
			if err := adoptContentOps.rename(r.metadata.CanonicalPath, r.quarantinePath); err != nil {
				return adoptContentRollbackError(candidate, resolution, "quarantine applied canonical content", err,
					adoptInconsistency{Code: "canonical-content", Message: "applied remote content remains"})
			}
		}
		if err := adoptContentOps.rename(r.backupPath, r.metadata.CanonicalPath); err != nil {
			return adoptContentRollbackError(candidate, resolution, "restore canonical content", err,
				adoptInconsistency{Code: "canonical-content", Message: "local canonical content remains in the recovery backup"})
		}
	}
	restoredHash, restoredExists, err := adoptOptionalContentHash(r.metadata.CanonicalPath)
	if err != nil || !restoredExists || restoredHash != r.metadata.LocalHash {
		return adoptContentRollbackError(candidate, resolution, "verify restored canonical content", errors.New("restored canonical content does not match the local baseline"),
			adoptInconsistency{Code: "canonical-content", Message: "local canonical content could not be verified"})
	}
	return nil
}

func (r *adoptReplacement) rollback(candidate *adoptCandidate, resolution adoptResolution) *adoptError {
	if err := r.restoreLocalContent(candidate, resolution); err != nil {
		return err
	}
	if err := r.cleanup(r.metadata.LocalHash); err != nil {
		return adoptContentRollbackError(candidate, resolution, "cleanup replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "recovery metadata or backup cleanup failed"})
	}
	return nil
}

func (r *adoptReplacement) cleanup(expectedCanonicalHash string) error {
	if hash, exists, err := adoptOptionalContentHash(r.backupPath); err != nil {
		return err
	} else if exists && hash != r.metadata.LocalHash {
		return errors.New("replacement backup does not match local content")
	}
	if hash, exists, err := adoptOptionalContentHash(r.quarantinePath); err != nil {
		return err
	} else if exists && hash != r.metadata.RemoteHash {
		return errors.New("applied-content quarantine does not match remote content")
	}
	canonicalHash, canonicalExists, err := adoptOptionalContentHash(r.metadata.CanonicalPath)
	if err != nil {
		return err
	}
	if !canonicalExists || canonicalHash != expectedCanonicalHash {
		return errAdoptCanonicalChangedBeforeCleanup
	}
	if err := adoptRemoveIfPresent(r.backupPath); err != nil {
		return err
	}
	if err := adoptRemoveIfPresent(r.quarantinePath); err != nil {
		return err
	}
	return adoptRemoveIfPresent(r.metadataPath)
}

func adoptRemoveIfPresent(path string) error {
	if err := adoptContentOps.removeAll(path); err != nil {
		return err
	}
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("path remains after cleanup")
}

func adoptOptionalContentHash(path string) (string, bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	hash, err := adoptContentHashAt(path)
	return hash, true, err
}

func adoptContentHashAt(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		return adoptContentHash(resolved)
	}
	return adoptContentHash(path)
}

func adoptContentStageError(candidate *adoptCandidate, err error) *adoptError {
	return &adoptError{Code: "content-stage-failed", Message: fmt.Sprintf("failed to stage remote content for %q: %v", candidate.Selector(), err), Details: map[string]any{}}
}

func adoptContentApplyError(candidate *adoptCandidate, err error) *adoptError {
	return &adoptError{Code: "content-apply-failed", Message: fmt.Sprintf("failed to replace canonical content for %q: %v", candidate.Selector(), err), Details: map[string]any{}}
}

func adoptContentRollbackError(candidate *adoptCandidate, resolution adoptResolution, operation string, cause error, inconsistencies ...adoptInconsistency) *adoptError {
	if inconsistencies == nil {
		inconsistencies = []adoptInconsistency{}
	}
	details := adoptSourceDetails(lock.Entry{Source: resolution.Source, SkillPath: resolution.Path})
	details["operation"] = operation
	details["inconsistencies"] = inconsistencies
	return &adoptError{
		Code:    "content-rollback-failed",
		Message: fmt.Sprintf("failed to restore canonical content for %q: %v", candidate.Selector(), cause),
		Details: details,
	}
}

func adoptRecoveryError(candidate *adoptCandidate, resolution adoptResolution, code, message, operation string, cause error, inconsistencies ...adoptInconsistency) *adoptError {
	err := adoptContentRollbackError(candidate, resolution, operation, cause, inconsistencies...)
	err.Code = code
	err.Message = message
	return err
}

func adoptRecoveryLockError(candidate *adoptCandidate, resolution adoptResolution, operation, lockName, action string, cause error, inconsistencies ...adoptInconsistency) *adoptError {
	code := "lock-" + action + "-failed"
	message := fmt.Sprintf("failed to %s %s lock for %q: %v", action, lockName, candidate.Selector(), cause)
	return adoptRecoveryError(candidate, resolution, code, message, operation, cause, inconsistencies...)
}

func recoverAdoptBackup(candidate *adoptCandidate) (adoptRecoveryOutcome, *adoptError) {
	initial, err := readAdoptReplacement(candidate.RecoveryPath, candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, adoptResolution{}, "read replacement metadata", err,
			adoptInconsistency{Code: "replacement-metadata", Message: "recovery metadata is invalid or unavailable"})
	}
	resolution := adoptResolution{Source: initial.metadata.Source, Path: initial.metadata.SkillPath, LocalHash: initial.metadata.LocalHash, Hash: initial.metadata.RemoteHash}
	unpxPath, err := lockPath(candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryError(candidate, resolution, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "acquire ownership locks", err)
	}
	npxPath, err := adoptNpxLockPath(candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryError(candidate, resolution, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "acquire ownership locks", err)
	}
	if err := os.MkdirAll(filepath.Dir(unpxPath), 0o755); err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryError(candidate, resolution, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %v", candidate.Selector(), err), "acquire ownership locks", err)
	}
	releaseUnpx, err := adoptLockAcquires.unpx(unpxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryError(candidate, resolution, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %s", candidate.Selector(), adoptLockCause(err)), "acquire ownership locks", err)
	}
	defer releaseUnpx()
	releaseNpx, err := adoptLockAcquires.npx(npxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryError(candidate, resolution, "lock-acquire-failed", fmt.Sprintf("failed to acquire ownership locks for %q: %s", candidate.Selector(), adoptLockCause(err)), "acquire ownership locks", err)
	}
	defer releaseNpx()
	unpxLock, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryLockError(candidate, resolution, "read unpx lock", "unpx", "read", err,
			adoptInconsistency{Code: "lock-read-failed", Message: err.Error()})
	}
	npxLock, err := adoptLockReads.npx(npxPath, candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptRecoveryLockError(candidate, resolution, "read npx lock", "npx", "read", err,
			adoptInconsistency{Code: "lock-read-failed", Message: err.Error()})
	}
	current, err := readAdoptReplacement(candidate.RecoveryPath, candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "read replacement metadata", err,
			adoptInconsistency{Code: "replacement-metadata", Message: "recovery metadata changed or became unavailable"})
	}
	if !reflect.DeepEqual(initial.metadata, current.metadata) {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "read replacement metadata", errors.New("recovery metadata changed during lock acquisition"),
			adoptInconsistency{Code: "replacement-metadata", Message: "recovery metadata changed during lock acquisition"})
	}
	return recoverAdoptReplacementLocked(candidate, current, unpxPath, npxPath, unpxLock, npxLock)
}

func recoverAdoptReplacementLocked(candidate *adoptCandidate, replacement adoptReplacement, unpxPath, npxPath string, unpxLock *lock.File, npxLock *uplock.RawFile) (adoptRecoveryOutcome, *adoptError) {
	metadata := replacement.metadata
	resolution := adoptResolution{Source: metadata.Source, Path: metadata.SkillPath, LocalHash: metadata.LocalHash, Hash: metadata.RemoteHash}
	entry, unpxRecorded := unpxLock.Skills[metadata.SkillName]
	ownership := "unchanged"
	if unpxRecorded {
		ownership = "recorded"
	}
	fail := func(operation string, cause error, inconsistencies ...adoptInconsistency) (adoptRecoveryOutcome, *adoptError) {
		return adoptRecoveryOutcome{ownership: ownership}, adoptContentRollbackError(candidate, resolution, operation, cause, inconsistencies...)
	}
	_, npxRecorded := npxLock.Skills[metadata.SkillName]
	if npxRecorded && !unpxRecorded {
		return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: npx ownership record remains without unpx ownership", candidate.Selector()), "verify final ownership", errors.New("npx ownership record remains without unpx ownership"),
			adoptInconsistency{Code: "npx-record", Message: "npx ownership record remains; backup preserved"})
	}
	expectedEntry := lock.Entry{
		Source: metadata.Source, SourceType: string(source.TypeGitHub), SkillPath: metadata.SkillPath,
		ComputedHash: metadata.RemoteHash, RemoteHash: metadata.RemoteHash, Mode: lock.ModeSymlink,
	}
	if metadata.Entry != nil {
		expectedEntry = *metadata.Entry
	}
	if unpxRecorded && !adoptLockEntriesEqual(entry, expectedEntry) {
		return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed",
			fmt.Sprintf("failed to verify ownership for %q: unpx ownership record does not match the interrupted replacement", candidate.Selector()),
			"verify final ownership", errors.New("unpx ownership record does not match the interrupted replacement"),
			adoptInconsistency{Code: "unpx-record", Message: "unrecognized unpx ownership record remains"})
	}
	currentHash, currentExists, err := adoptOptionalContentHash(metadata.CanonicalPath)
	if err != nil {
		return fail("inspect canonical content", err,
			adoptInconsistency{Code: "canonical-content", Message: "current canonical content could not be verified"})
	}
	_, backupExists, err := adoptOptionalContentHash(replacement.backupPath)
	if err != nil {
		return fail("inspect replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "replacement backup could not be verified"})
	}
	if currentExists && currentHash != metadata.LocalHash && currentHash != metadata.RemoteHash {
		return fail("restore canonical content", errors.New("canonical content changed while interrupted"),
			adoptInconsistency{Code: "canonical-content-changed", Message: "unrecognized canonical content and the local backup remain"})
	}
	if currentExists && currentHash == metadata.RemoteHash && unpxRecorded {
		if npxRecorded {
			delete(npxLock.Skills, metadata.SkillName)
			if err := adoptLockWrites.npx(npxPath, npxLock); err != nil {
				observedNpx, readErr := adoptLockReads.npx(npxPath, candidate.Global())
				if readErr != nil {
					ownership = "unknown"
					return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryLockError(candidate, resolution, "read npx lock after failed write", "npx", "read", readErr,
						adoptInconsistency{Code: "lock-read-failed", Message: "npx lock state could not be verified; backup preserved"})
				}
				if _, remains := observedNpx.Skills[metadata.SkillName]; remains {
					ownership = "dual-tracked"
					return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryLockError(candidate, resolution, "remove npx record", "npx", "write", err,
						adoptInconsistency{Code: "npx-record", Message: "npx ownership write failed; backup preserved"})
				}
				ownership = "recorded"
			}
			verifiedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
			verifiedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
			if unpxErr != nil || npxErr != nil {
				ownership = "unknown"
				lockName, readErr := "unpx", unpxErr
				if unpxErr == nil {
					lockName, readErr = "npx", npxErr
				}
				return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryLockError(candidate, resolution, "verify final ownership locks", lockName, "read", readErr,
					adoptInconsistency{Code: "lock-read-failed", Message: "final ownership locks could not be verified"})
			}
			verifiedEntry, unpxRemains := verifiedUnpx.Skills[metadata.SkillName]
			_, npxRemains := verifiedNpx.Skills[metadata.SkillName]
			if !unpxRemains || npxRemains || !adoptLockEntriesEqual(verifiedEntry, expectedEntry) {
				if npxRemains {
					ownership = "dual-tracked"
				} else {
					ownership = "recorded"
				}
				return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: final ownership records are inconsistent", candidate.Selector()), "verify final ownership", errors.New("final ownership records are inconsistent"),
					adoptInconsistency{Code: "ownership-record", Message: "final ownership records are inconsistent; backup preserved"})
			}
		}
		finalHash, finalExists, finalErr := adoptOptionalContentHash(metadata.CanonicalPath)
		if finalErr != nil || !finalExists || finalHash != metadata.RemoteHash {
			return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical content changed before backup cleanup", candidate.Selector()), "verify final canonical content", errors.New("canonical content changed before backup cleanup"),
				adoptInconsistency{Code: "canonical-content-changed", Message: "canonical content changed before backup cleanup; backup preserved"})
		}
		if err := replacement.cleanup(metadata.RemoteHash); err != nil {
			if errors.Is(err, errAdoptCanonicalChangedBeforeCleanup) {
				return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: canonical content changed before backup cleanup", candidate.Selector()), "verify final canonical content", err,
					adoptInconsistency{Code: "canonical-content-changed", Message: "canonical content changed before backup cleanup; backup preserved"})
			}
			return fail("cleanup replacement backup", err,
				adoptInconsistency{Code: "replacement-backup", Message: "final state is complete but backup cleanup failed"})
		}
		return adoptRecoveryOutcome{state: "completed", ownership: "recorded"}, nil
	}
	if npxRecorded {
		ownership = "dual-tracked"
		return fail("restore canonical content", errors.New("cannot restore local content while dual tracking remains"),
			adoptInconsistency{Code: "npx-record", Message: "npx ownership record remains; backup preserved"})
	}
	if currentExists && currentHash == metadata.RemoteHash || !currentExists {
		if !backupExists {
			return fail("restore canonical content", errors.New("interrupted replacement backup is missing"),
				adoptInconsistency{Code: "replacement-backup", Message: "local canonical backup is unavailable"})
		}
		if err := replacement.restoreLocalContent(candidate, resolution); err != nil {
			return adoptRecoveryOutcome{ownership: ownership}, err
		}
	}
	if unpxRecorded {
		delete(unpxLock.Skills, metadata.SkillName)
		if err := adoptLockWrites.unpx(unpxPath, unpxLock); err != nil {
			observedUnpx, readErr := adoptLockReads.unpx(unpxPath)
			if readErr != nil {
				ownership = "unknown"
				return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryLockError(candidate, resolution, "read unpx lock after failed rollback", "unpx", "read", readErr,
					adoptInconsistency{Code: "lock-read-failed", Message: "unpx lock state could not be verified after rollback"})
			}
			if _, remains := observedUnpx.Skills[metadata.SkillName]; remains {
				return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-rollback-failed", fmt.Sprintf("ownership rollback failed for %q: %v", candidate.Selector(), err), "rollback unpx lock", err,
					adoptInconsistency{Code: "unpx-record", Message: "unpx ownership record remains after local content restoration"})
			}
			ownership = "unchanged"
		}
	}
	verifiedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
	verifiedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
	if unpxErr != nil || npxErr != nil {
		ownership = "unknown"
		lockName, readErr := "unpx", unpxErr
		if unpxErr == nil {
			lockName, readErr = "npx", npxErr
		}
		return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryLockError(candidate, resolution, "verify final ownership locks", lockName, "read", readErr,
			adoptInconsistency{Code: "lock-read-failed", Message: "final ownership locks could not be verified"})
	}
	_, unpxRemains := verifiedUnpx.Skills[metadata.SkillName]
	_, npxRemains := verifiedNpx.Skills[metadata.SkillName]
	if unpxRemains || npxRemains {
		return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: ownership records remain after local content restoration", candidate.Selector()), "verify final ownership", errors.New("ownership records remain after local content restoration"),
			adoptInconsistency{Code: "ownership-record", Message: "ownership records remain after local content restoration"})
	}
	ownership = "unchanged"
	finalHash, finalExists, finalErr := adoptOptionalContentHash(metadata.CanonicalPath)
	if finalErr != nil || !finalExists || finalHash != metadata.LocalHash {
		return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: restored canonical content changed before backup cleanup", candidate.Selector()), "verify final canonical content", errors.New("restored canonical content changed before backup cleanup"),
			adoptInconsistency{Code: "canonical-content-changed", Message: "restored canonical content changed before backup cleanup; backup preserved"})
	}
	if err := replacement.cleanup(metadata.LocalHash); err != nil {
		if errors.Is(err, errAdoptCanonicalChangedBeforeCleanup) {
			return adoptRecoveryOutcome{ownership: ownership}, adoptRecoveryError(candidate, resolution, "ownership-verification-failed", fmt.Sprintf("failed to verify ownership for %q: restored canonical content changed before backup cleanup", candidate.Selector()), "verify final canonical content", err,
				adoptInconsistency{Code: "canonical-content-changed", Message: "restored canonical content changed before backup cleanup; backup preserved"})
		}
		return fail("cleanup replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "local content is restored but backup cleanup failed"})
	}
	return adoptRecoveryOutcome{state: "restored", ownership: "unchanged"}, nil
}
