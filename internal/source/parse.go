// Package source parses skill source strings at parity with upstream
// src/source-parser.ts @ the vendored commit (SPEC.md, Decision 16).
// Supported: GitHub shorthand and URLs, GitLab URLs, Azure Repos URLs,
// local paths, well-known URLs, hosted download URLs, and generic git URLs.
package source

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Type is the parsed source kind, matching upstream's ParsedSource.type.
type Type string

// Source type values, matching upstream ParsedSource.type.
const (
	TypeGitHub    Type = "github"
	TypeGitLab    Type = "gitlab"
	TypeGit       Type = "git"
	TypeLocal     Type = "local"
	TypeWellKnown Type = "well-known"
	TypeDownload  Type = "download"
)

// Source is the parsed form of a source string (upstream ParsedSource).
type Source struct {
	Type        Type
	URL         string
	Subpath     string
	LocalPath   string
	Ref         string
	SkillFilter string
}

// Options mirrors upstream's parseSource options.
type Options struct {
	GitHubHost string // pins owner/repo shorthand to a host regardless of GH_HOST
	Cwd        string // base for resolving local paths; defaults to the process cwd
}

// sourceAliases maps common shorthand to canonical sources (upstream SOURCE_ALIASES).
var sourceAliases = map[string]string{
	"coinbase/agentWallet":      "coinbase/agentic-wallet-skills",
	"vercel-labs/vercel-skills": "vercel-labs/agent-skills",
}

var reCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func isCommitSHA(ref string) bool { return reCommitSHA.MatchString(ref) }

var reVersionPin = regexp.MustCompile(`^v?\d+(?:\.\d+)+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// isVersionPin reports whether value is a release tag or full commit SHA
// (a checkout pin), as opposed to a skill name.
func isVersionPin(value string) bool {
	return reVersionPin.MatchString(value) || isCommitSHA(value)
}

// gitHubHost returns the GH_HOST-selected host, or github.com. Mirrors
// upstream getGitHubHost: GH_HOST is a hostname, not a URL; invalid values
// fall back to github.com.
func gitHubHost() string {
	const def = "github.com"
	h := strings.TrimSpace(os.Getenv("GH_HOST"))
	if h == "" {
		return def
	}
	u, err := url.Parse("https://" + h)
	if err != nil {
		return def
	}
	if u.User != nil || u.Port() != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return def
	}
	return u.Hostname()
}

// isGitHubHost reports whether host is github.com or the configured GH_HOST.
func isGitHubHost(host string) bool {
	h := strings.ToLower(host)
	return h == "github.com" || h == strings.ToLower(gitHubHost())
}

// sanitizeSubpath rejects subpaths with ".." segments (path traversal).
func sanitizeSubpath(subpath string) (string, error) {
	normalized := strings.ReplaceAll(subpath, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("unsafe subpath %q: contains \"..\"", subpath)
		}
	}
	return subpath, nil
}

// azureReposVersionToRef maps Azure's GB/GT version query values to a ref.
func azureReposVersionToRef(version string) string {
	if version == "" {
		return ""
	}
	m := regexp.MustCompile(`^(?:GB|GT)(.+)$`).FindStringSubmatch(version)
	if m == nil {
		// Case-insensitive prefix.
		m = regexp.MustCompile(`(?i)^(?:GB|GT)(.+)$`).FindStringSubmatch(version)
	}
	if m == nil {
		return ""
	}
	return m[1]
}

func parseAzureReposSource(input, fragmentRef, fragmentSkillFilter string) *Source {
	if !strings.HasPrefix(input, "http://") && !strings.HasPrefix(input, "https://") {
		return nil
	}
	u, err := url.Parse(input)
	if err != nil {
		return nil
	}
	var segments []string
	for _, s := range strings.Split(u.Path, "/") {
		if s != "" {
			segments = append(segments, s)
		}
	}
	gitIndex := indexOf(segments, "_git")
	if gitIndex < 0 || gitIndex == len(segments)-1 {
		return nil
	}
	repo := strings.TrimSuffix(segments[gitIndex+1], ".git")
	if repo == "" {
		return nil
	}
	var cloneParts []string
	cloneParts = append(cloneParts, segments[:gitIndex]...)
	cloneParts = append(cloneParts, "_git", repo)
	for i, s := range cloneParts {
		if dec, err := url.PathUnescape(s); err == nil {
			cloneParts[i] = url.QueryEscape(dec)
		} else {
			cloneParts[i] = url.QueryEscape(s)
		}
	}
	cloneURL := u.Scheme + "://" + u.Host + "/" + strings.Join(cloneParts, "/")
	ref := azureReposVersionToRef(u.Query().Get("version"))
	if ref == "" {
		ref = fragmentRef
	}
	pathParam := u.Query().Get("path")
	var subpath string
	if pathParam != "" {
		sp, err := sanitizeSubpath(strings.TrimLeft(pathParam, "/"))
		if err == nil {
			subpath = sp
		}
	}
	return &Source{
		Type:        TypeGit,
		URL:         cloneURL,
		Ref:         ref,
		Subpath:     subpath,
		SkillFilter: fragmentSkillFilter,
	}
}

// pathOnHost returns the path of input when its host is host or www.host,
// with or without a scheme; nil for any other host.
func pathOnHost(input, host string) *string {
	re := regexp.MustCompile(`(?i)^(?:https?://)?([^/?#]*)([^?#]*)`)
	m := re.FindStringSubmatch(input)
	if m == nil {
		return nil
	}
	hostname := m[1]
	hostname = regexp.MustCompile(`^[^@]*@`).ReplaceAllString(hostname, "")
	hostname = regexp.MustCompile(`:\d*$`).ReplaceAllString(hostname, "")
	hostname = strings.ToLower(hostname)
	if hostname == host || hostname == "www."+host {
		return new(m[2])
	}
	return nil
}

type mirroredRepo struct {
	base, ref, subpath string
}

var (
	reMirrorHost       = regexp.MustCompile(`(?i)^(/(?:.*?/)?(?:https?://?)?(?:www\.)?(github|gitlab)\.com)(/.*)$`)
	reMirrorGitHubRepo = regexp.MustCompile(`^(/[^/]+/[^/]+?)(?:\.git)?(?:/tree/([^/]+)(?:/(.+?))?)?/?$`)
	reMirrorGitLabRepo = regexp.MustCompile(`^(/[^/]+(?:/[^/]+)*?/[^/]+?)(?:\.git)?(?:/-/tree/([^/]+)(?:/(.+?))?)?/?$`)
)

func matchMirroredRepoPath(pathname string) *mirroredRepo {
	hostMatch := reMirrorHost.FindStringSubmatch(pathname)
	if hostMatch == nil {
		return nil
	}
	prefix, kind, rest := hostMatch[1], hostMatch[2], hostMatch[3]
	var repoMatch []string
	if strings.EqualFold(kind, "github") {
		repoMatch = reMirrorGitHubRepo.FindStringSubmatch(rest)
	} else {
		repoMatch = reMirrorGitLabRepo.FindStringSubmatch(rest)
	}
	if repoMatch == nil {
		return nil
	}
	return &mirroredRepo{base: prefix + repoMatch[1], ref: repoMatch[2], subpath: repoMatch[3]}
}

func decodePathPart(value string) string {
	if dec, err := url.PathUnescape(value); err == nil {
		return dec
	}
	return value
}

func parseMirroredRepoSource(input, fragmentRef, fragmentSkillFilter string) *Source {
	if !regexp.MustCompile(`(?i)^https?://`).MatchString(input) {
		return nil
	}
	u, err := url.Parse(input)
	if err != nil {
		return nil
	}
	mirrored := matchMirroredRepoPath(u.Path)
	if mirrored == nil {
		return nil
	}
	u.Path = mirrored.base + ".git"
	u.RawQuery = ""
	u.Fragment = ""
	ref := fragmentRef
	if mirrored.ref != "" {
		ref = decodePathPart(mirrored.ref)
	}
	var subpath string
	if mirrored.subpath != "" {
		sp, err := sanitizeSubpath(decodePathPart(mirrored.subpath))
		if err == nil {
			subpath = sp
		}
	}
	return &Source{Type: TypeGit, URL: u.String(), Ref: ref, Subpath: subpath, SkillFilter: fragmentSkillFilter}
}

var reWindowsAbs = regexp.MustCompile(`^[a-zA-Z]:[/\\]`)

func isLocalPath(input string) bool {
	return filepath.IsAbs(input) ||
		strings.HasPrefix(input, "./") ||
		strings.HasPrefix(input, "../") ||
		// Windows root-relative (\foo) — Node's isAbsolute treats these as
		// absolute; Go's filepath.IsAbs requires a drive letter or UNC.
		// Gated to Windows: on POSIX a leading \ is a valid filename char.
		(runtime.GOOS == "windows" && strings.HasPrefix(input, `\`)) ||
		input == "." ||
		input == ".." ||
		reWindowsAbs.MatchString(input)
}

func looksLikeGitSource(input string) bool {
	if strings.HasPrefix(input, "github:") || strings.HasPrefix(input, "gitlab:") || strings.HasPrefix(input, "git@") {
		return true
	}
	if regexp.MustCompile(`(?i)^ssh://.+\.git($|[/?])`).MatchString(input) {
		return true
	}
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		if u, err := url.Parse(input); err == nil {
			pathname := u.Path
			if isGitHubHost(u.Host) {
				return regexp.MustCompile(`^/[^/]+/[^/]+(?:\.git)?(?:/tree/[^/]+(?:/.*)?)?/?$`).MatchString(pathname)
			}
			if u.Hostname() == "gitlab.com" {
				return regexp.MustCompile(`^/.+?/[^/]+(?:\.git)?(?:/-/tree/[^/]+(?:/.*)?)?/?$`).MatchString(pathname)
			}
			if matchMirroredRepoPath(pathname) != nil {
				return true
			}
			segs := splitNonEmpty(pathname, "/")
			gi := indexOf(segs, "_git")
			if gi >= 0 && gi < len(segs)-1 {
				return true
			}
		}
	}
	if regexp.MustCompile(`(?i)^https?://.+\.git($|[/?])`).MatchString(input) {
		return true
	}
	return !strings.Contains(input, ":") &&
		!strings.HasPrefix(input, ".") &&
		!strings.HasPrefix(input, "/") &&
		regexp.MustCompile(`^([^/]+)/([^/]+)(?:/(.+)|@(.+))?$`).MatchString(input)
}

type fragmentRefResult struct {
	withoutFragment string
	ref             string
	skillFilter     string
}

func parseFragmentRef(input string) fragmentRefResult {
	hashIndex := strings.Index(input, "#")
	if hashIndex < 0 {
		return fragmentRefResult{withoutFragment: input}
	}
	withoutFragment := input[:hashIndex]
	fragment := input[hashIndex+1:]
	if fragment == "" || !looksLikeGitSource(withoutFragment) {
		return fragmentRefResult{withoutFragment: input}
	}
	atIndex := strings.Index(fragment, "@")
	if atIndex == -1 {
		return fragmentRefResult{withoutFragment: withoutFragment, ref: decodeFragmentValue(fragment)}
	}
	ref := fragment[:atIndex]
	skillFilter := fragment[atIndex+1:]
	r := fragmentRefResult{withoutFragment: withoutFragment}
	if ref != "" {
		r.ref = decodeFragmentValue(ref)
	}
	if skillFilter != "" {
		r.skillFilter = decodeFragmentValue(skillFilter)
	}
	return r
}

func decodeFragmentValue(value string) string {
	if dec, err := url.QueryUnescape(value); err == nil {
		return dec
	}
	return value
}

func appendFragmentRef(input, ref, skillFilter string) string {
	if ref == "" && skillFilter == "" {
		return input
	}
	s := input + "#"
	if ref != "" {
		s += url.QueryEscape(ref)
	}
	if skillFilter != "" {
		s += "@" + url.QueryEscape(skillFilter)
	}
	return s
}

func isHostedArtifactURL(input string) bool {
	u, err := url.Parse(input)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "raw.githubusercontent.com" || host == "codeload.github.com" || host == "objects.githubusercontent.com" {
		return true
	}
	if host == "github.com" {
		return regexp.MustCompile(`^/[^/]+/[^/]+/(?:archive/|raw/|releases/(?:download/|latest/download/))`).MatchString(u.Path)
	}
	if host == "gitlab.com" {
		return regexp.MustCompile(`/-/(?:archive|raw)/`).MatchString(u.Path)
	}
	return false
}

// Parse parses a source string (parity with upstream parseSource).
func Parse(input string, opts Options) (*Source, error) {
	if isLocalPath(input) {
		cwd := opts.Cwd
		if cwd == "" {
			var err error
			cwd, err = getwd()
			if err != nil {
				return nil, fmt.Errorf("resolve cwd: %w", err)
			}
		}
		resolved := resolvePath(cwd, input)
		return &Source{Type: TypeLocal, URL: resolved, LocalPath: resolved}, nil
	}

	frag := parseFragmentRef(input)
	input = frag.withoutFragment

	if alias, ok := sourceAliases[input]; ok {
		input = alias
	}

	if m := regexp.MustCompile(`^github:(.+)$`).FindStringSubmatch(input); m != nil {
		return Parse(appendFragmentRef(m[1], frag.ref, frag.skillFilter), opts)
	}
	if m := regexp.MustCompile(`^gitlab:(.+)$`).FindStringSubmatch(input); m != nil {
		return Parse(appendFragmentRef("https://gitlab.com/"+m[1], frag.ref, frag.skillFilter), opts)
	}

	if isHostedArtifactURL(input) {
		return &Source{Type: TypeDownload, URL: input}, nil
	}

	// GitHub Enterprise URL.
	if gitHubHost() != "github.com" && regexp.MustCompile(`^https?://`).MatchString(input) {
		if u, err := url.Parse(input); err == nil {
			if isGitHubHost(u.Host) && u.Host != "github.com" {
				segments := splitNonEmpty(u.Path, "/")
				if len(segments) >= 2 {
					owner, rawRepo := segments[0], segments[1]
					repo := strings.TrimSuffix(rawRepo, ".git")
					var marker, ref string
					var subpathSegments []string
					if len(segments) > 2 {
						marker = segments[2]
					}
					if len(segments) > 3 {
						ref = segments[3]
					}
					if len(segments) > 4 {
						subpathSegments = segments[4:]
					}
					isTreeURL := marker == "tree" && ref != ""
					out := &Source{
						Type: TypeGit,
						URL:  u.Scheme + "://" + u.Host + "/" + owner + "/" + repo + ".git",
					}
					if isTreeURL {
						out.Ref = ref
					} else {
						out.Ref = frag.ref
					}
					if isTreeURL && len(subpathSegments) > 0 {
						sp, err := sanitizeSubpath(strings.Join(subpathSegments, "/"))
						if err == nil {
							out.Subpath = sp
						}
					}
					return out, nil
				}
			}
		}
	}

	// GitHub SSH URL with tree.
	if m := regexp.MustCompile(`^git@([^:]+):([^/]+)/([^/]+?)(?:\.git)?/tree/([^/]+)(?:/(.+))?$`).FindStringSubmatch(input); m != nil {
		if isGitHubHost(m[1]) {
			host, owner, repo, ref := m[1], m[2], m[3], m[4]
			subpath := m[5]
			out := &Source{Type: TypeGit, URL: "git@" + host + ":" + owner + "/" + repo + ".git", Ref: ref}
			if subpath != "" {
				if sp, err := sanitizeSubpath(subpath); err == nil {
					out.Subpath = sp
				}
			}
			return out, nil
		}
	}

	// GitHub.com URLs.
	if githubPath := pathOnHost(input, "github.com"); githubPath != nil {
		if m := regexp.MustCompile(`^/([^/]+)/([^/]+)/tree/([^/]+)(?:/(.+?))?/?$`).FindStringSubmatch(*githubPath); m != nil {
			owner, repo, ref, subpath := m[1], m[2], m[3], m[4]
			if ref == "" {
				ref = frag.ref
			}
			out := &Source{Type: TypeGitHub, URL: "https://github.com/" + owner + "/" + repo + ".git", Ref: ref}
			if subpath != "" {
				if sp, err := sanitizeSubpath(subpath); err == nil {
					out.Subpath = sp
				}
			}
			return out, nil
		}
		if m := regexp.MustCompile(`^/([^/]+)/([^/]+)`).FindStringSubmatch(*githubPath); m != nil {
			owner, repo := m[1], strings.TrimSuffix(m[2], ".git")
			return &Source{Type: TypeGitHub, URL: "https://github.com/" + owner + "/" + repo + ".git", Ref: frag.ref}, nil
		}
	}

	// GitLab URL with path.
	if m := regexp.MustCompile(`^(https?)://([^/]+)/(.+?)/-/tree/([^/]+)/(.+)`).FindStringSubmatch(input); m != nil {
		protocol, hostname, repoPath, ref, subpath := m[1], m[2], m[3], m[4], m[5]
		if hostname != "github.com" && repoPath != "" {
			if ref == "" {
				ref = frag.ref
			}
			out := &Source{Type: TypeGitLab, URL: protocol + "://" + hostname + "/" + strings.TrimSuffix(repoPath, ".git") + ".git", Ref: ref}
			if sp, err := sanitizeSubpath(subpath); err == nil {
				out.Subpath = sp
			}
			return out, nil
		}
	}
	// GitLab URL with branch only.
	if m := regexp.MustCompile(`^(https?)://([^/]+)/(.+?)/-/tree/([^/]+)$`).FindStringSubmatch(input); m != nil {
		protocol, hostname, repoPath, ref := m[1], m[2], m[3], m[4]
		if hostname != "github.com" && repoPath != "" {
			if ref == "" {
				ref = frag.ref
			}
			return &Source{Type: TypeGitLab, URL: protocol + "://" + hostname + "/" + strings.TrimSuffix(repoPath, ".git") + ".git", Ref: ref}, nil
		}
	}
	// GitLab.com repo URL.
	if gp := pathOnHost(input, "gitlab.com"); gp != nil {
		if m := regexp.MustCompile(`^/(.+?)(?:\.git)?/?$`).FindStringSubmatch(*gp); m != nil {
			repoPath := m[1]
			if strings.Contains(repoPath, "/") {
				return &Source{Type: TypeGitLab, URL: "https://gitlab.com/" + repoPath + ".git", Ref: frag.ref}, nil
			}
		}
	}

	// Proxy/mirror.
	if mirrored := parseMirroredRepoSource(input, frag.ref, frag.skillFilter); mirrored != nil {
		return mirrored, nil
	}
	// Azure Repos.
	if azure := parseAzureReposSource(input, frag.ref, frag.skillFilter); azure != nil {
		return azure, nil
	}

	// GitHub shorthand.
	ghHost := opts.GitHubHost
	if ghHost == "" {
		ghHost = gitHubHost()
	}
	shorthandType := TypeGitHub
	if ghHost != "github.com" {
		shorthandType = TypeGit
	}
	if m := regexp.MustCompile(`^([^/]+)/([^/@]+)@(.+)$`).FindStringSubmatch(input); m != nil &&
		!strings.Contains(input, ":") && !strings.HasPrefix(input, ".") && !strings.HasPrefix(input, "/") {
		owner, repo, skillFilter := m[1], m[2], m[3]
		if frag.ref == "" && frag.skillFilter == "" && isVersionPin(skillFilter) {
			return &Source{Type: shorthandType, URL: "https://" + ghHost + "/" + owner + "/" + repo + ".git", Ref: skillFilter}, nil
		}
		sf := frag.skillFilter
		if sf == "" {
			sf = skillFilter
		}
		return &Source{Type: shorthandType, URL: "https://" + ghHost + "/" + owner + "/" + repo + ".git", Ref: frag.ref, SkillFilter: sf}, nil
	}
	if m := regexp.MustCompile(`^([^/]+)/([^/]+)(?:/(.+?))?/?$`).FindStringSubmatch(input); m != nil &&
		!strings.Contains(input, ":") && !strings.HasPrefix(input, ".") && !strings.HasPrefix(input, "/") {
		owner, repo, subpath := m[1], m[2], m[3]
		out := &Source{Type: shorthandType, URL: "https://" + ghHost + "/" + owner + "/" + repo + ".git", Ref: frag.ref, SkillFilter: frag.skillFilter}
		if subpath != "" {
			if sp, err := sanitizeSubpath(subpath); err == nil {
				out.Subpath = sp
			}
		}
		return out, nil
	}

	// Well-known.
	if isWellKnownURL(input) {
		return &Source{Type: TypeWellKnown, URL: input}, nil
	}

	// Fallback: generic git URL.
	return &Source{Type: TypeGit, URL: input, Ref: frag.ref}, nil
}

func isWellKnownURL(input string) bool {
	if !strings.HasPrefix(input, "http://") && !strings.HasPrefix(input, "https://") {
		return false
	}
	u, err := url.Parse(input)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "github.com", "gitlab.com", "raw.githubusercontent.com":
		return false
	}
	return !strings.HasSuffix(input, ".git")
}

func splitNonEmpty(s, sep string) []string {
	var out []string
	for _, p := range strings.Split(s, sep) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
