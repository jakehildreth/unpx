package uplock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRawWritePreservesUnknownFields(t *testing.T) {
	for _, tt := range []struct {
		name    string
		global  bool
		version int
	}{
		{name: "project v1", version: 1},
		{name: "project v2", version: 2},
		{name: "global", global: true, version: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "skills-lock.json")
			input := `{
				"version": ` + strconv.Itoa(tt.version) + `,
				"skills": {
					"keep": {"source":"owner/repo","sourceType":"github","unknown":{"nested":true}},
					"remove": {"source":"owner/repo","sourceType":"github","computedHash":"abc"}
				},
				"unknownTopLevel": {"retained":true}
			}`
			if err := os.WriteFile(path, []byte(input), 0o644); err != nil {
				t.Fatal(err)
			}

			f, err := ReadRaw(path, tt.global)
			if err != nil {
				t.Fatal(err)
			}
			delete(f.Skills, "remove")
			if err := WriteRaw(path, f); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Version int `json:"version"`
				Skills  map[string]struct {
					Unknown map[string]bool `json:"unknown"`
				} `json:"skills"`
				UnknownTopLevel map[string]bool `json:"unknownTopLevel"`
			}
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Version != tt.version || len(decoded.Skills) != 1 {
				t.Fatalf("unexpected lock: %s", data)
			}
			if !decoded.Skills["keep"].Unknown["nested"] || !decoded.UnknownTopLevel["retained"] {
				t.Errorf("unknown fields lost: %s", data)
			}
		})
	}
}

func TestAcquireUsesUpstreamMutexFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills-lock.json")
	release, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatalf("mutex file: %v", err)
	}
	release()
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("mutex file remains after release: %v", err)
	}
	release, err = Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
