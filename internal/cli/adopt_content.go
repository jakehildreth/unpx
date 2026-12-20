package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unpx/internal/fetch"
	"unpx/internal/lock"
	"unpx/internal/uplock"
)

const adoptBackupDirName = ".unpx-adopt-backups"

type adoptBackupMetadata struct {
	SkillName     string `json:"skillName,omitempty"`
	CanonicalPath string `json:"canonicalPath"`
	LocalHash     string `json:"localHash"`
	RemoteHash    string `json:"remoteHash"`
	Source        string `json:"source,omitempty"`
	SkillPath     string `json:"skillPath,omitempty"`
}

type adoptReplacement struct {
	metadata     adoptBackupMetadata
	backupPath   string
	metadataPath string
	stagedPath   string
}

type adoptRecoveryOutcome struct {
	state     string
	ownership string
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
		backupPath: backupPath, metadataPath: backupPath + ".json",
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
	metadata.SkillName = name
	metadata.CanonicalPath = canonical
	return adoptReplacement{metadata: metadata, backupPath: backupPath, metadataPath: expectedMetadata}, nil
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
	if err := adoptContentOps.writeFile(replacement.metadataPath, metadata, 0o600); err != nil {
		_ = adoptContentOps.removeAll(staged)
		_ = adoptContentOps.removeAll(replacement.metadataPath)
		return nil, adoptContentApplyError(candidate, err)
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

func ensureAdoptBackupRoot(backupRoot string) error {
	info, err := os.Lstat(backupRoot)
	if err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("replacement backup root is not a real store directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(backupRoot, 0o755)
}

func (r *adoptReplacement) rollback(candidate *adoptCandidate, resolution adoptResolution) *adoptError {
	currentHash, currentExists, err := adoptOptionalContentHash(r.metadata.CanonicalPath)
	if err != nil {
		return adoptContentRollbackError(candidate, resolution, "inspect canonical content", err,
			adoptInconsistency{Code: "canonical-content", Message: "current canonical content could not be verified"})
	}
	_, backupExists, err := adoptOptionalContentHash(r.backupPath)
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
		backupHash, _, err := adoptOptionalContentHash(r.backupPath)
		if err != nil || backupHash != r.metadata.LocalHash {
			return adoptContentRollbackError(candidate, resolution, "restore canonical content", errors.New("replacement backup does not match local content"),
				adoptInconsistency{Code: "replacement-backup", Message: "local canonical backup could not be verified"})
		}
		if currentExists {
			if err := adoptContentOps.removeAll(r.metadata.CanonicalPath); err != nil {
				return adoptContentRollbackError(candidate, resolution, "remove applied canonical content", err,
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
	if err := r.cleanup(); err != nil {
		return adoptContentRollbackError(candidate, resolution, "cleanup replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "recovery metadata or backup cleanup failed"})
	}
	return nil
}

func (r *adoptReplacement) cleanup() error {
	if err := adoptRemoveIfPresent(r.backupPath); err != nil {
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

func recoverAdoptBackup(candidate *adoptCandidate) (adoptRecoveryOutcome, *adoptError) {
	initial, err := readAdoptReplacement(candidate.RecoveryPath, candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, adoptResolution{}, "read replacement metadata", err,
			adoptInconsistency{Code: "replacement-metadata", Message: "recovery metadata is invalid or unavailable"})
	}
	resolution := adoptResolution{Source: initial.metadata.Source, Path: initial.metadata.SkillPath, LocalHash: initial.metadata.LocalHash, Hash: initial.metadata.RemoteHash}
	unpxPath, err := lockPath(candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "acquire ownership locks", err)
	}
	npxPath, err := adoptNpxLockPath(candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "acquire ownership locks", err)
	}
	if err := os.MkdirAll(filepath.Dir(unpxPath), 0o755); err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "acquire ownership locks", err)
	}
	releaseUnpx, err := adoptLockAcquires.unpx(unpxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "acquire ownership locks", err)
	}
	defer releaseUnpx()
	releaseNpx, err := adoptLockAcquires.npx(npxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "acquire ownership locks", err)
	}
	defer releaseNpx()
	unpxLock, err := adoptLockReads.unpx(unpxPath)
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "read ownership locks", err,
			adoptInconsistency{Code: "lock-read-failed", Message: err.Error()})
	}
	npxLock, err := adoptLockReads.npx(npxPath, candidate.Global())
	if err != nil {
		return adoptRecoveryOutcome{ownership: "unknown"}, adoptContentRollbackError(candidate, resolution, "read ownership locks", err,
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
		return fail("verify final ownership", errors.New("npx ownership record remains without unpx ownership"),
			adoptInconsistency{Code: "npx-record", Message: "npx ownership record remains; backup preserved"})
	}
	if unpxRecorded && (entry.RemoteHash != metadata.RemoteHash || entry.ComputedHash != metadata.RemoteHash) {
		return fail("verify final ownership", errors.New("unpx ownership record does not match the interrupted replacement"),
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
					return fail("remove npx record", err,
						adoptInconsistency{Code: "lock-read-failed", Message: "npx lock state could not be verified; backup preserved"})
				}
				if _, remains := observedNpx.Skills[metadata.SkillName]; remains {
					ownership = "dual-tracked"
					return fail("remove npx record", err,
						adoptInconsistency{Code: "npx-record", Message: "npx ownership record remains; backup preserved"})
				}
			}
			verifiedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
			verifiedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
			if unpxErr != nil || npxErr != nil {
				ownership = "unknown"
				return fail("verify final ownership", errors.New("final locks could not be re-read"),
					adoptInconsistency{Code: "lock-read-failed", Message: "final ownership locks could not be verified"})
			}
			verifiedEntry, unpxRemains := verifiedUnpx.Skills[metadata.SkillName]
			_, npxRemains := verifiedNpx.Skills[metadata.SkillName]
			if !unpxRemains || npxRemains || verifiedEntry.RemoteHash != metadata.RemoteHash || verifiedEntry.ComputedHash != metadata.RemoteHash {
				ownership = "unknown"
				return fail("verify final ownership", errors.New("final ownership records are inconsistent"),
					adoptInconsistency{Code: "ownership-record", Message: "final ownership records are inconsistent; backup preserved"})
			}
		}
		finalHash, finalExists, finalErr := adoptOptionalContentHash(metadata.CanonicalPath)
		if finalErr != nil || !finalExists || finalHash != metadata.RemoteHash {
			return fail("verify final canonical content", errors.New("canonical content changed before backup cleanup"),
				adoptInconsistency{Code: "canonical-content-changed", Message: "canonical content changed before backup cleanup; backup preserved"})
		}
		if err := replacement.cleanup(); err != nil {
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
		backupHash, _, err := adoptOptionalContentHash(replacement.backupPath)
		if err != nil || backupHash != metadata.LocalHash {
			return fail("restore canonical content", errors.New("replacement backup does not match local content"),
				adoptInconsistency{Code: "replacement-backup", Message: "local canonical backup could not be verified"})
		}
		if currentExists {
			if err := adoptContentOps.removeAll(metadata.CanonicalPath); err != nil {
				return fail("remove applied canonical content", err,
					adoptInconsistency{Code: "canonical-content", Message: "applied remote content remains"})
			}
		}
		if err := adoptContentOps.rename(replacement.backupPath, metadata.CanonicalPath); err != nil {
			return fail("restore canonical content", err,
				adoptInconsistency{Code: "canonical-content", Message: "local canonical content remains in the recovery backup"})
		}
	}
	restoredHash, restoredExists, err := adoptOptionalContentHash(metadata.CanonicalPath)
	if err != nil || !restoredExists || restoredHash != metadata.LocalHash {
		return fail("verify restored canonical content", errors.New("restored canonical content does not match the local baseline"),
			adoptInconsistency{Code: "canonical-content", Message: "local canonical content could not be verified"})
	}
	if unpxRecorded {
		delete(unpxLock.Skills, metadata.SkillName)
		if err := adoptLockWrites.unpx(unpxPath, unpxLock); err != nil {
			observedUnpx, readErr := adoptLockReads.unpx(unpxPath)
			if readErr != nil {
				ownership = "unknown"
				return fail("rollback unpx lock", err,
					adoptInconsistency{Code: "lock-read-failed", Message: "unpx lock state could not be verified after rollback"})
			}
			if _, remains := observedUnpx.Skills[metadata.SkillName]; remains {
				return fail("rollback unpx lock", err,
					adoptInconsistency{Code: "unpx-record", Message: "unpx ownership record remains after local content restoration"})
			}
			ownership = "unchanged"
		}
	}
	verifiedUnpx, unpxErr := adoptLockReads.unpx(unpxPath)
	verifiedNpx, npxErr := adoptLockReads.npx(npxPath, candidate.Global())
	if unpxErr != nil || npxErr != nil {
		return fail("verify final ownership", errors.New("final locks could not be re-read"),
			adoptInconsistency{Code: "lock-read-failed", Message: "final ownership locks could not be verified"})
	}
	_, unpxRemains := verifiedUnpx.Skills[metadata.SkillName]
	_, npxRemains := verifiedNpx.Skills[metadata.SkillName]
	if unpxRemains || npxRemains {
		return fail("verify final ownership", errors.New("ownership records remain after local content restoration"),
			adoptInconsistency{Code: "ownership-record", Message: "ownership records remain after local content restoration"})
	}
	ownership = "unchanged"
	finalHash, finalExists, finalErr := adoptOptionalContentHash(metadata.CanonicalPath)
	if finalErr != nil || !finalExists || finalHash != metadata.LocalHash {
		return fail("verify final canonical content", errors.New("restored canonical content changed before backup cleanup"),
			adoptInconsistency{Code: "canonical-content-changed", Message: "restored canonical content changed before backup cleanup; backup preserved"})
	}
	if err := replacement.cleanup(); err != nil {
		return fail("cleanup replacement backup", err,
			adoptInconsistency{Code: "replacement-backup", Message: "local content is restored but backup cleanup failed"})
	}
	return adoptRecoveryOutcome{state: "restored", ownership: "unchanged"}, nil
}
