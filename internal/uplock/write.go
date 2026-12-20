package uplock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// RawFile preserves upstream lock records and fields that unpx does not know.
type RawFile struct {
	Version int
	Skills  map[string]json.RawMessage
	extra   map[string]json.RawMessage
}

// ReadRaw reads an upstream lock without discarding unknown fields.
func ReadRaw(path string, global bool) (*RawFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		version := ProjectCurrentVersion
		if global {
			version = GlobalCurrentVersion
		}
		return &RawFile{Version: version, Skills: map[string]json.RawMessage{}, extra: map[string]json.RawMessage{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read upstream lock: %w", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("parse upstream lock %s: %w", path, err)
	}
	var version int
	if raw := fields["version"]; raw != nil {
		if err := json.Unmarshal(raw, &version); err != nil {
			return nil, fmt.Errorf("parse upstream lock %s: %w", path, err)
		}
	}
	if global {
		if err := validateGlobalVersion(path, version); err != nil {
			return nil, err
		}
	} else if err := validateProjectVersion(path, version); err != nil {
		return nil, err
	}

	skills := map[string]json.RawMessage{}
	if raw := fields["skills"]; raw != nil {
		if err := json.Unmarshal(raw, &skills); err != nil {
			return nil, fmt.Errorf("parse upstream lock %s: %w", path, err)
		}
	}
	delete(fields, "version")
	delete(fields, "skills")
	return &RawFile{Version: version, Skills: skills, extra: fields}, nil
}

// WriteRaw atomically writes an upstream lock while retaining unknown data.
func WriteRaw(path string, f *RawFile) error {
	fields := make(map[string]json.RawMessage, len(f.extra)+2)
	for name, value := range f.extra {
		fields[name] = value
	}
	version, _ := json.Marshal(f.Version)
	skills, _ := json.Marshal(f.Skills)
	fields["version"] = version
	fields["skills"] = skills
	data, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal upstream lock: %w", err)
	}
	data = append(data, '\n')

	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create upstream lock dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp upstream lock: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp upstream lock: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp upstream lock: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename upstream lock into place: %w", err)
	}
	return nil
}

const (
	mutexTimeout = 10 * time.Second
	mutexStale   = 5 * time.Second
)

// ErrMutexHeld reports an upstream mutex that remained held until timeout.
var ErrMutexHeld = errors.New("another unpx process is running")

// Acquire takes upstream's exclusive-create <path>.lock mutex.
func Acquire(path string) (func(), error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve upstream mutex: %w", err)
	}
	mutexPath := absolute + ".lock"
	if err := os.MkdirAll(filepath.Dir(mutexPath), 0o755); err != nil {
		return nil, fmt.Errorf("create upstream mutex dir: %w", err)
	}
	deadline := time.Now().Add(mutexTimeout)
	for {
		handle, err := os.OpenFile(mutexPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = handle.Close()
			return func() { _ = os.Remove(mutexPath) }, nil
		}
		pendingDelete := runtime.GOOS == "windows" && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EBUSY))
		if !errors.Is(err, os.ErrExist) && !pendingDelete {
			return nil, fmt.Errorf("create upstream mutex: %w", err)
		}

		if stat, statErr := os.Stat(mutexPath); statErr == nil && time.Since(stat.ModTime()) > mutexStale {
			breakStaleMutex(mutexPath, stat)
			continue
		}
		if time.Now().After(deadline) {
			return nil, ErrMutexHeld
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// breakStaleMutex claims a stale mutex by rename so a live replacement is not removed.
func breakStaleMutex(mutexPath string, stale os.FileInfo) {
	claimed := fmt.Sprintf("%s.%d.%d.stale", mutexPath, os.Getpid(), time.Now().UnixNano())
	if err := os.Rename(mutexPath, claimed); err != nil {
		return
	}
	if stat, err := os.Stat(claimed); err == nil && !stat.ModTime().Equal(stale.ModTime()) {
		_ = os.Link(claimed, mutexPath)
	}
	_ = os.Remove(claimed)
}
