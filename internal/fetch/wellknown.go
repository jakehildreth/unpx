// Package fetch — wellknown.go implements RFC 8615 well-known skills discovery at parity
// with upstream gen/upstream/providers/wellknown.ts @ 57217cf.
//
// Index probing order (upstream fetchIndexCandidates): for each of
// .well-known/agent-skills then .well-known/skills, try path-relative first,
// then root. An absent $schema means legacy v0.1.0; an unknown $schema is
// not processed. Legacy entries validate all-or-nothing; v0.2.0 entries skip
// invalid items individually. Per-skill fetches never send the GitHub token:
// well-known endpoints are third-party hosts.
package fetch

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// discoverySchemaV2 marks the v0.2.0 index format (upstream
// DISCOVERY_SCHEMA_V2).
const discoverySchemaV2 = "https://schemas.agentskills.io/discovery/0.2.0/schema.json"

// discoveryTimeout bounds each index probe (upstream DISCOVERY_TIMEOUT_MS).
const discoveryTimeout = 10 * time.Second

// wellKnownPaths are probed in order (upstream WELL_KNOWN_PATHS).
var wellKnownPaths = []string{".well-known/agent-skills", ".well-known/skills"}

// reSkillName is the upstream isValidSkillName rule.
var reSkillName = regexp.MustCompile(`^[a-z0-9-]+$`)

// reDigest validates the v0.2.0 digest field (upstream isValidSkillEntryV2).
var reDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// ErrDigestMismatch reports a v0.2.0 artifact whose SHA-256 does not match
// the index digest (upstream SKILLS_WELLKNOWN_DIGEST_MISMATCH).
var ErrDigestMismatch = errors.New("well-known artifact digest mismatch")

// ErrNoWellKnownIndex reports that no probe URL returned a valid index.
var ErrNoWellKnownIndex = errors.New("no valid well-known skills index found")

// WellKnownEntry is one skill from a well-known index (upstream
// NormalizedWellKnownEntry).
type WellKnownEntry struct {
	Version     string // "0.1.0" (legacy) or "0.2.0"
	Name        string // install name (directory name)
	Description string
	// v0.1.0 legacy fields.
	Files         []string
	BaseURL       string // scheme://host plus the pre-.well-known path
	WellKnownPath string // ".well-known/agent-skills" or ".well-known/skills"
	// v0.2.0 fields.
	Type        string // "skill-md" or "archive"
	ArtifactURL string // resolved against the index URL
	Digest      string // "sha256:<hex>"
}

// WellKnownIndex is a fetched and validated index (upstream fetchIndex).
type WellKnownIndex struct {
	Entries   []WellKnownEntry
	BaseURL   string // resolved base URL of the winning probe
	IndexURL  string // URL the index came from
	LegacyAll bool   // true when entries are v0.1.0
}

// wkIndexRaw is the wire shape of index.json (both versions).
type wkIndexRaw struct {
	Schema string `json:"$schema"`
	Skills []struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Files       []string `json:"files"`
		Type        string   `json:"type"`
		URL         string   `json:"url"`
		Digest      string   `json:"digest"`
	} `json:"skills"`
}

// DiscoverWellKnown probes baseURL for a well-known skills index and
// returns the first valid one, at upstream parity. ErrNoWellKnownIndex when
// none validates.
func DiscoverWellKnown(baseURL string) (*WellKnownIndex, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse base url: %w", err)
	}
	basePath := strings.TrimSuffix(parsed.Path, "/")
	origin := parsed.Scheme + "://" + parsed.Host

	type probe struct {
		indexURL      string
		baseURL       string
		wellKnownPath string
	}
	var probes []probe
	for _, wkp := range wellKnownPaths {
		probes = append(probes, probe{
			indexURL:      origin + basePath + "/" + wkp + "/index.json",
			baseURL:       origin + basePath,
			wellKnownPath: wkp,
		})
		if basePath != "" {
			probes = append(probes, probe{
				indexURL:      origin + "/" + wkp + "/index.json",
				baseURL:       origin,
				wellKnownPath: wkp,
			})
		}
	}

	client := &http.Client{Timeout: discoveryTimeout}
	for _, p := range probes {
		resp, err := client.Get(p.indexURL)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, defaultDownloadMaxBytes))
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
			continue
		}
		idx, ok := normalizeIndex(body, p.indexURL, p.baseURL, p.wellKnownPath)
		if ok {
			return idx, nil
		}
	}
	return nil, ErrNoWellKnownIndex
}

// normalizeIndex validates a raw index body (upstream normalizeIndex).
// Legacy entries validate all-or-nothing; v0.2.0 entries skip invalid items.
func normalizeIndex(body []byte, indexURL, baseURL, wellKnownPath string) (*WellKnownIndex, bool) {
	var raw wkIndexRaw
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, false
	}
	if raw.Skills == nil {
		return nil, false
	}

	if raw.Schema == discoverySchemaV2 {
		idx := &WellKnownIndex{BaseURL: baseURL, IndexURL: indexURL}
		for _, e := range raw.Skills {
			if !isValidSkillName(e.Name) ||
				e.Description == "" || len(e.Description) > 1024 ||
				(e.Type != "skill-md" && e.Type != "archive") ||
				e.URL == "" || !reDigest.MatchString(e.Digest) {
				continue
			}
			artifact, err := resolveURL(indexURL, e.URL)
			if err != nil {
				continue
			}
			idx.Entries = append(idx.Entries, WellKnownEntry{
				Version:     "0.2.0",
				Name:        e.Name,
				Description: e.Description,
				Type:        e.Type,
				ArtifactURL: artifact,
				Digest:      e.Digest,
			})
		}
		if len(idx.Entries) == 0 {
			return nil, false
		}
		return idx, true
	}

	// Absent $schema means legacy v0.1.0; unknown schemas are not processed.
	if raw.Schema != "" {
		return nil, false
	}

	idx := &WellKnownIndex{BaseURL: baseURL, IndexURL: indexURL, LegacyAll: true}
	for _, e := range raw.Skills {
		if !isValidSkillName(e.Name) || e.Description == "" ||
			len(e.Files) == 0 || !hasSkillMD(e.Files) {
			return nil, false // legacy all-or-nothing
		}
		for _, f := range e.Files {
			if !isSafeLegacyPath(f) {
				return nil, false
			}
		}
		idx.Entries = append(idx.Entries, WellKnownEntry{
			Version:       "0.1.0",
			Name:          e.Name,
			Description:   e.Description,
			Files:         e.Files,
			BaseURL:       legacySkillBaseURL(indexURL, wellKnownPath),
			WellKnownPath: wellKnownPath,
		})
	}
	return idx, true
}

// isValidSkillName matches upstream isValidSkillName.
func isValidSkillName(name string) bool {
	if len(name) < 1 || len(name) > 64 || !reSkillName.MatchString(name) {
		return false
	}
	return !strings.HasPrefix(name, "-") && !strings.HasSuffix(name, "-") &&
		!strings.Contains(name, "--")
}

// isSafeLegacyPath matches upstream isSafeLegacyFilePath: no absolute paths,
// no "..", no NUL.
func isSafeLegacyPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return false
	}
	return !strings.Contains(p, "..") && !strings.ContainsRune(p, 0)
}

// hasSkillMD reports whether files lists SKILL.md (any case), as upstream
// requires for legacy entries.
func hasSkillMD(files []string) bool {
	for _, f := range files {
		if strings.EqualFold(f, "SKILL.md") {
			return true
		}
	}
	return false
}

// legacySkillBaseURL strips /<wellKnownPath>/index.json from indexURL
// (upstream getLegacySkillBaseUrl).
func legacySkillBaseURL(indexURL, wellKnownPath string) string {
	marker := "/" + wellKnownPath + "/index.json"
	return strings.TrimSuffix(indexURL, marker)
}

// resolveURL resolves ref against base (upstream new URL(ref, base)).
func resolveURL(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return b.ResolveReference(r).String(), nil
}

// WellKnownSkill materializes one index entry into a fresh temp dir at
// Result parity: v0.1.0 legacy entries fetch each listed file; v0.2.0
// entries fetch the artifact URL (skill-md or archive) and verify the
// declared digest before use. The caller removes Result.TempDir.
func WellKnownSkill(e WellKnownEntry, opts Options) (*Result, error) {
	if e.Version == "0.1.0" {
		return fetchLegacySkill(e, opts)
	}
	return fetchArtifactSkill(e, opts)
}

// fetchLegacySkill downloads SKILL.md plus every other listed file from
// <baseURL>/<wellKnownPath>/<name>/ (upstream discoverLegacySkillByEntry +
// load). A file fetch failure fails the whole skill (upstream behavior).
func fetchLegacySkill(e WellKnownEntry, opts Options) (*Result, error) {
	lim := resolveLimits(opts)
	skillBase := strings.TrimSuffix(e.BaseURL, "/") + "/" + e.WellKnownPath + "/" + e.Name

	tempDir, err := os.MkdirTemp("", "skills-wellknown-")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}

	skillFile := filepath.Join(tempDir, "skill.md")
	if err := downloadToFile(skillBase+"/SKILL.md", skillFile, lim, ""); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("fetch legacy SKILL.md: %w", err)
	}
	if !isSkillMarkdown(skillFile) {
		_ = os.RemoveAll(tempDir)
		return nil, errors.New("well-known SKILL.md lacks valid frontmatter")
	}

	skillDir := filepath.Join(tempDir, "skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	data, _ := os.ReadFile(skillFile)
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), data, 0o644); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}

	for _, f := range e.Files {
		if strings.EqualFold(f, "SKILL.md") {
			continue
		}
		target := filepath.Join(skillDir, filepath.FromSlash(f))
		if !isPathSafe(skillDir, target) {
			_ = os.RemoveAll(tempDir)
			return nil, fmt.Errorf("legacy file %q escapes the skill dir", f)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		if err := downloadToFile(skillBase+"/"+f, target, lim, ""); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, fmt.Errorf("fetch legacy file %q: %w", f, err)
		}
	}
	return &Result{RootDir: skillDir, TempDir: tempDir, Kind: KindSkillMD}, nil
}

// fetchArtifactSkill downloads the v0.2.0 artifact, verifies its SHA-256
// digest against the index, then handles it as skill-md or archive
// (upstream fetchArtifactSkillByEntry).
func fetchArtifactSkill(e WellKnownEntry, opts Options) (*Result, error) {
	lim := resolveLimits(opts)

	tempDir, err := os.MkdirTemp("", "skills-wellknown-")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}

	artifact := filepath.Join(tempDir, "artifact")
	if err := downloadToFile(e.ArtifactURL, artifact, lim, ""); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("fetch artifact: %w", err)
	}

	sum, err := fileSHA256(artifact)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	if "sha256:"+sum != e.Digest {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("%w: skill %q: expected %s, got sha256:%s",
			ErrDigestMismatch, e.Name, e.Digest, sum)
	}

	if e.Type == "skill-md" {
		data, err := os.ReadFile(artifact)
		if err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		if name, desc := parseFrontmatterNameDesc(string(data)); name == "" || desc == "" {
			_ = os.RemoveAll(tempDir)
			return nil, errors.New("well-known artifact is not valid SKILL.md")
		}
		skillDir := filepath.Join(tempDir, "skill")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), data, 0o644); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		return &Result{RootDir: skillDir, TempDir: tempDir, Kind: KindSkillMD}, nil
	}

	extractLimits, ok, err := archiveExtractionLimits(artifact, opts, lim)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("measure well-known archive: %w", err)
	}
	if !ok {
		_ = os.RemoveAll(tempDir)
		return nil, errors.New("well-known archive artifact is not a supported archive")
	}

	extractDir := filepath.Join(tempDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	if _, err := tryExtractArchive(artifact, extractDir, extractLimits); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	rootDir := singleTopLevelDir(extractDir)
	if rootDir == "" {
		rootDir = extractDir
	}
	// Upstream requires a SKILL.md in the extracted archive.
	if _, err := os.Stat(filepath.Join(rootDir, "SKILL.md")); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, errors.New("well-known archive artifact has no SKILL.md")
	}
	return &Result{RootDir: rootDir, TempDir: tempDir, Kind: KindArchive}, nil
}

// fileSHA256 streams the file through SHA-256.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
