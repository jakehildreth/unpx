// Package fetch downloads skill sources over HTTPS: GitHub archives,
// well-known endpoint discovery, and direct downloads (raw SKILL.md, zip,
// tar). Parity with upstream download-source.ts and the archive path from
// commit eb33656. Generic git URLs are rejected until the go-git fallback
// lands (SPEC.md, Source Coverage). Extraction validates that every path
// stays inside the extract dir (zip-slip / traversal protection).
package fetch

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kind is the downloaded source form (upstream DownloadedSource.kind).
type Kind string

// Kind values (upstream DownloadedSource.kind).
const (
	KindSkillMD Kind = "skill-md"
	KindArchive Kind = "archive"
)

var regexpDrive = regexp.MustCompile(`^[a-zA-Z]:/`)

// Result is a downloaded and (for archives) extracted source.
type Result struct {
	RootDir string // where the skill files live
	TempDir string // parent; caller removes it
	Kind    Kind
}

// Options tunes limits (upstream DownloadSourceOptions). Zero values use the
// defaults; the SKILLS_* env vars override both.
type Options struct {
	DownloadMaxBytes int64
	ExtractMaxBytes  int64
	ExtractMaxFiles  int
	// ConfirmExtraction approves an archive that exceeds configured limits.
	// A nil function rejects an over-limit archive for noninteractive execution.
	ConfirmExtraction func(message string, initial bool) (bool, error)
}

const (
	// 100 MB covers real skill repos (ponytail is ~13 MB) while still
	// bounding hostile archives. SKILLS_DOWNLOAD_MAX_BYTES overrides.
	defaultDownloadMaxBytes = 100 * 1024 * 1024
	defaultExtractMaxBytes  = 250 * 1024 * 1024
	defaultExtractMaxFiles  = 1000
	fetchTimeout            = 30 * time.Second
)

// ErrGitNotSupported reports a generic git URL until the go-git fallback lands.
var ErrGitNotSupported = errors.New("generic git URLs are not yet supported (go-git fallback pending)")

// httpClient is a seam for tests to control redirects/transport.
var httpClient = &http.Client{Timeout: fetchTimeout}

// SetHTTPClientForTest swaps the package HTTP client; the returned function
// restores it. Tests only (fetch and downstream packages like cli).
func SetHTTPClientForTest(c *http.Client) func() {
	orig := httpClient
	httpClient = c
	return func() { httpClient = orig }
}

// Download fetches url into a fresh temp dir and returns the source root.
// The caller removes Result.TempDir. A generic git URL (.git suffix on a
// non-hosted path) is rejected.
func Download(url string, opts Options) (*Result, error) {
	return download(url, opts, "")
}

// download is Download with an optional Authorization header value.
func download(url string, opts Options, authHeader string) (*Result, error) {
	limits := resolveLimits(opts)

	if strings.HasSuffix(url, ".git") && !isHostedArtifact(url) {
		return nil, ErrGitNotSupported
	}

	tempDir, err := os.MkdirTemp("", "skills-download-")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	downloadedFile := filepath.Join(tempDir, "source.download")

	if err := downloadToFile(url, downloadedFile, limits, authHeader); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}

	if st, err := os.Stat(downloadedFile); err != nil || st.Size() == 0 {
		_ = os.RemoveAll(tempDir)
		return nil, errors.New("download is empty")
	}

	if isSkillMarkdown(downloadedFile) {
		skillDir := filepath.Join(tempDir, "skill")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		data, _ := os.ReadFile(downloadedFile)
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), data, 0o644); err != nil {
			_ = os.RemoveAll(tempDir)
			return nil, err
		}
		return &Result{RootDir: skillDir, TempDir: tempDir, Kind: KindSkillMD}, nil
	}

	extractLimits, ok, err := archiveExtractionLimits(downloadedFile, opts, limits)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("measure downloaded archive: %w", err)
	}
	if !ok {
		_ = os.RemoveAll(tempDir)
		return nil, errors.New("download is neither a SKILL.md nor a supported archive")
	}

	extractDir := filepath.Join(tempDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	if _, err := tryExtractArchive(downloadedFile, extractDir, extractLimits); err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}
	rootDir := singleTopLevelDir(extractDir)
	if rootDir == "" {
		rootDir = extractDir
	}
	return &Result{RootDir: rootDir, TempDir: tempDir, Kind: KindArchive}, nil
}

type limits struct {
	downloadMaxBytes int64
	extractMaxBytes  int64
	extractMaxFiles  int
}

func resolveLimits(o Options) limits {
	return limits{
		downloadMaxBytes: envInt64("SKILLS_DOWNLOAD_MAX_BYTES", posOr(o.DownloadMaxBytes, defaultDownloadMaxBytes)),
		extractMaxBytes:  envInt64("SKILLS_EXTRACT_MAX_BYTES", posOr(o.ExtractMaxBytes, defaultExtractMaxBytes)),
		extractMaxFiles:  envInt("SKILLS_EXTRACT_MAX_FILES", posOrInt(o.ExtractMaxFiles, defaultExtractMaxFiles)),
	}
}

func posOr(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

func posOrInt(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func envInt64(name string, def int64) int64 {
	var v int64
	if _, err := fmt.Sscanf(os.Getenv(name), "%d", &v); err == nil && v > 0 {
		return v
	}
	return def
}

func envInt(name string, def int) int {
	var v int
	if _, err := fmt.Sscanf(os.Getenv(name), "%d", &v); err == nil && v > 0 {
		return v
	}
	return def
}

func downloadToFile(url, target string, lim limits, authHeader string) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	if resp.ContentLength > lim.downloadMaxBytes {
		return fmt.Errorf("download exceeds %d bytes", lim.downloadMaxBytes)
	}

	out, err := os.Create(target)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	// Limit the body read to downloadMaxBytes+1 so an oversize body errors.
	limited := io.LimitReader(resp.Body, lim.downloadMaxBytes+1)
	n, err := io.Copy(out, limited)
	if err != nil {
		return err
	}
	if n > lim.downloadMaxBytes {
		return fmt.Errorf("download exceeds %d bytes", lim.downloadMaxBytes)
	}
	return nil
}

// isSkillMarkdown reports whether the file has frontmatter with name and
// description strings (upstream isValidSkillMarkdown).
func isSkillMarkdown(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	name, desc := parseFrontmatterNameDesc(string(data))
	return name != "" && desc != ""
}

// parseFrontmatterNameDesc extracts name and description from YAML-style
// frontmatter delimited by --- lines. Minimal: these two keys only.
func parseFrontmatterNameDesc(content string) (name, description string) {
	if !strings.HasPrefix(content, "---") {
		return "", ""
	}
	end := strings.Index(content[3:], "\n---")
	if end < 0 {
		return "", ""
	}
	fm := content[3 : 3+end]
	for _, line := range strings.Split(fm, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "name":
			name = strings.Trim(strings.TrimSpace(v), `"'`)
		case "description":
			description = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return name, description
}

// validateArchivePath rejects absolute paths, drive letters, and ".."
// segments; returns the cleaned relative path or "".
func validateArchivePath(p string) string {
	normalized := strings.ReplaceAll(p, `\`, "/")
	normalized = strings.TrimPrefix(normalized, "./")
	if normalized == "" || strings.HasSuffix(normalized, "/") {
		return normalized
	}
	if strings.HasPrefix(normalized, "/") || regexpDrive.MatchString(normalized) {
		return ""
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return ""
		}
	}
	return normalized
}

// isPathSafe reports whether target stays inside base.
func isPathSafe(base, target string) bool {
	b, err1 := filepath.Abs(base)
	tg, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	return tg == b || strings.HasPrefix(tg, b+string(filepath.Separator))
}

type archiveMeasurement struct {
	entries int64
	bytes   int64
}

func (m archiveMeasurement) checkLimits(lim limits) error {
	entryWord := "entries"
	if m.entries == 1 {
		entryWord = "entry"
	}
	if m.entries > int64(lim.extractMaxFiles) {
		return fmt.Errorf("archive measurement: %d %s, %d uncompressed bytes; exceeds configured entry limit %d; interactive confirmation required", m.entries, entryWord, m.bytes, lim.extractMaxFiles)
	}
	if m.bytes > lim.extractMaxBytes {
		return fmt.Errorf("archive measurement: %d %s, %d uncompressed bytes; exceeds configured uncompressed size limit %d bytes; interactive confirmation required", m.entries, entryWord, m.bytes, lim.extractMaxBytes)
	}
	return nil
}

type archiveForm int

const (
	archiveUnknown archiveForm = iota
	archiveZip
	archiveTar
	archiveTarGzip
)

func detectArchive(filePath string) (archiveForm, error) {
	header := make([]byte, 512)
	f, err := os.Open(filePath)
	if err != nil {
		return archiveUnknown, err
	}
	n, _ := f.Read(header)
	_ = f.Close()
	header = header[:n]

	if n >= 2 && header[0] == 0x50 && header[1] == 0x4b {
		return archiveZip, nil
	}
	if n >= 2 && header[0] == 0x1f && header[1] == 0x8b {
		return archiveTarGzip, nil
	}
	if n >= 262 && string(header[257:262]) == "ustar" {
		return archiveTar, nil
	}
	if n == 512 && (validV7TarHeader(header) || zeroTarHeader(header)) {
		return archiveTar, nil
	}
	return archiveUnknown, nil
}

func validV7TarHeader(header []byte) bool {
	text := strings.Trim(string(header[148:156]), " \x00")
	stored, err := strconv.ParseInt(text, 8, 64)
	if err != nil {
		return false
	}
	var unsigned, signed int64
	for i, b := range header {
		if i >= 148 && i < 156 {
			b = ' '
		}
		unsigned += int64(b)
		signed += int64(int8(b))
	}
	return stored == unsigned || stored == signed
}

func zeroTarHeader(header []byte) bool {
	for _, b := range header {
		if b != 0 {
			return false
		}
	}
	return true
}

func archiveExtractionLimits(filePath string, opts Options, lim limits) (limits, bool, error) {
	measurement, ok, err := measureArchive(filePath)
	if err != nil || !ok {
		return lim, ok, err
	}
	limitErr := measurement.checkLimits(lim)
	if limitErr == nil {
		return lim, true, nil
	}
	if opts.ConfirmExtraction == nil {
		return lim, true, limitErr
	}
	message := fmt.Sprintf("Archive contains %d entries and %d uncompressed bytes. Extract within these measured limits?", measurement.entries, measurement.bytes)
	approved, err := opts.ConfirmExtraction(message, false)
	if err != nil {
		return lim, true, fmt.Errorf("confirm archive extraction: %w", err)
	}
	if !approved {
		return lim, true, errors.New("archive extraction cancelled")
	}
	lim.extractMaxFiles = int(measurement.entries)
	lim.extractMaxBytes = measurement.bytes
	return lim, true, nil
}

func measureArchive(filePath string) (archiveMeasurement, bool, error) {
	form, err := detectArchive(filePath)
	if err != nil {
		return archiveMeasurement{}, false, err
	}
	switch form {
	case archiveZip:
		measurement, err := measureZip(filePath)
		return measurement, true, err
	case archiveTar, archiveTarGzip:
		measurement, err := measureTar(filePath, form)
		return measurement, true, err
	default:
		return archiveMeasurement{}, false, nil
	}
}

func measureZip(filePath string) (archiveMeasurement, error) {
	r, err := zip.OpenReader(filePath)
	if err != nil {
		return archiveMeasurement{}, err
	}
	defer func() { _ = r.Close() }()
	var measurement archiveMeasurement
	for _, f := range r.File {
		safe := validateArchivePath(f.Name)
		if safe == "" && !strings.HasSuffix(f.Name, "/") {
			return archiveMeasurement{}, fmt.Errorf("archive entry %q is an unsafe path", f.Name)
		}
		measurement.entries++
		measurement.bytes += int64(f.UncompressedSize64)
	}
	return measurement, nil
}

func openTarReader(filePath string, form archiveForm) (*tar.Reader, func(), error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}
	if form != archiveTarGzip {
		return tar.NewReader(f), func() { _ = f.Close() }, nil
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return tar.NewReader(gz), func() {
		_ = gz.Close()
		_ = f.Close()
	}, nil
}

func measureTar(filePath string, form archiveForm) (archiveMeasurement, error) {
	tr, closeReader, err := openTarReader(filePath, form)
	if err != nil {
		return archiveMeasurement{}, err
	}
	defer closeReader()
	var measurement archiveMeasurement
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return measurement, nil
		}
		if err != nil {
			return archiveMeasurement{}, err
		}
		safe := validateArchivePath(hdr.Name)
		if safe == "" && hdr.Typeflag != tar.TypeDir {
			return archiveMeasurement{}, fmt.Errorf("archive entry %q is an unsafe path", hdr.Name)
		}
		measurement.entries++
		measurement.bytes += hdr.Size
	}
}

type extractState struct {
	bytes, entries int64
}

func (s *extractState) increment(size int64, lim limits) error {
	s.entries++
	if s.entries > int64(lim.extractMaxFiles) {
		return fmt.Errorf("archive has too many files (max %d)", lim.extractMaxFiles)
	}
	s.bytes += size
	if s.bytes > lim.extractMaxBytes {
		return fmt.Errorf("archive too large (max %d bytes)", lim.extractMaxBytes)
	}
	return nil
}

func extractZip(filePath, extractDir string, lim limits) error {
	r, err := zip.OpenReader(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	var st extractState
	for _, f := range r.File {
		safe := validateArchivePath(f.Name)
		if safe == "" && !strings.HasSuffix(f.Name, "/") {
			return fmt.Errorf("archive entry %q is an unsafe path", f.Name)
		}
		target := filepath.Join(extractDir, safe)
		if !isPathSafe(extractDir, target) {
			return fmt.Errorf("archive entry %q escapes the extract dir", f.Name)
		}
		if err := st.increment(int64(f.UncompressedSize64), lim); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.Create(target)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(w, rc)
		_ = rc.Close()
		_ = w.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

func extractTar(filePath, extractDir string, lim limits, form archiveForm) error {
	tr, closeReader, err := openTarReader(filePath, form)
	if err != nil {
		return err
	}
	defer closeReader()
	var st extractState
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		safe := validateArchivePath(hdr.Name)
		if safe == "" && hdr.Typeflag != tar.TypeDir {
			return fmt.Errorf("archive entry %q is an unsafe path", hdr.Name)
		}
		target := filepath.Join(extractDir, safe)
		if !isPathSafe(extractDir, target) {
			return fmt.Errorf("archive entry %q escapes the extract dir", hdr.Name)
		}
		if err := st.increment(hdr.Size, lim); err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeGNUSparse:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			w, err := os.Create(target)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(w, tr)
			_ = w.Close()
			if copyErr != nil {
				return copyErr
			}
		}
	}
	return nil
}

// tryExtractArchive detects zip/gzip/tar by magic and extracts. Returns
// (false, nil) when the file is not a recognizable archive.
func tryExtractArchive(filePath, extractDir string, lim limits) (bool, error) {
	form, err := detectArchive(filePath)
	if err != nil {
		return false, err
	}

	var extractErr error
	switch form {
	case archiveZip:
		extractErr = extractZip(filePath, extractDir, lim)
	case archiveTar, archiveTarGzip:
		extractErr = extractTar(filePath, extractDir, lim, form)
	default:
		return false, nil
	}
	if extractErr == nil {
		return true, nil
	}
	return false, extractErr
}

// singleTopLevelDir returns the single visible top-level directory in dir, or
// "" when there isn't exactly one (upstream getSingleTopLevelDirectory).
func singleTopLevelDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var visible []os.DirEntry
	for _, e := range entries {
		if e.Name() != "__MACOSX" {
			visible = append(visible, e)
		}
	}
	if len(visible) != 1 || !visible[0].IsDir() {
		return ""
	}
	return filepath.Join(dir, visible[0].Name())
}

// isHostedArtifact reports whether url is a hosted raw/archive/release asset
// (same hosts as upstream isHostedArtifactUrl), which are downloadable even
// with a .git-looking suffix.
func isHostedArtifact(url string) bool {
	return strings.Contains(url, "raw.githubusercontent.com") ||
		strings.Contains(url, "codeload.github.com") ||
		strings.Contains(url, "objects.githubusercontent.com")
}
