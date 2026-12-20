// Package cli — find.go implements `unpx skills find` (aliases search, f, s)
// at parity with upstream find.ts @ 57217cf. The search API base comes from
// SKILLS_API_URL, else https://skills.sh (upstream SEARCH_API_BASE). Failure
// behavior per SPEC.md: unreachable/5xx/timeout → clear error, exit 1; 200
// with zero results → "no skills found", exit 0.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// findAPIBase is the search API base URL (upstream SEARCH_API_BASE); a seam
// for tests via stubFindAPI.
var findAPIBase = func() string {
	if v := getenv("SKILLS_API_URL"); v != "" {
		return v
	}
	return "https://skills.sh"
}()

// stubFindAPI pins the search API base for tests. Returns a restore func.
func stubFindAPI(t testT, base string) func() {
	t.Helper()
	orig := findAPIBase
	findAPIBase = base
	return func() { findAPIBase = orig }
}

// testT is the subset of *testing.T the seams need.
type testT interface {
	Helper()
}

// findHTTPClient is the find HTTP client with the 10s interactive-search
// timeout (SPEC.md).
var findHTTPClient = &http.Client{Timeout: 10 * time.Second}

// githubOwnerPattern validates --owner (upstream GITHUB_OWNER_PATTERN).
var githubOwnerPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38})$`)

// parseFindArgs parses argv for find: positionals join into the query;
// --owner takes a GitHub owner (upstream parseFindOptions).
func parseFindArgs(argv []string) (query, owner string, err error) {
	var positionals []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--owner":
			if i+1 >= len(argv) {
				return "", "", errors.New("--owner requires a value")
			}
			i++
			v := strings.ToLower(strings.TrimSpace(argv[i]))
			if m := githubOwnerPattern.MatchString(v); !m {
				return "", "", fmt.Errorf("--owner expects a valid GitHub owner, got %q", argv[i])
			}
			owner = v
		case strings.HasPrefix(a, "-"):
			return "", "", fmt.Errorf("unknown flag %q", a)
		default:
			positionals = append(positionals, a)
		}
	}
	query = strings.Join(positionals, " ")
	if strings.TrimSpace(query) == "" {
		return "", "", errors.New("find requires a query")
	}
	return query, owner, nil
}

// searchSkill is one result (upstream SearchSkill).
type searchSkill struct {
	Name     string `json:"name"`
	Slug     string `json:"id"`
	Source   string `json:"source"`
	Installs int    `json:"installs"`
}

type searchAPIError struct {
	kind   string
	status int
	err    error
}

func (e *searchAPIError) Error() string {
	switch e.kind {
	case "http":
		return fmt.Sprintf("skills.sh search failed: HTTP %d", e.status)
	case "json":
		return fmt.Sprintf("skills.sh search returned invalid JSON: %v", e.err)
	default:
		return fmt.Sprintf("skills.sh search failed: %v", e.err)
	}
}

func (e *searchAPIError) Unwrap() error { return e.err }

func searchErrorCause(err error) string {
	var apiErr *searchAPIError
	if errors.As(err, &apiErr) {
		switch apiErr.kind {
		case "http":
			return fmt.Sprintf("HTTP %d", apiErr.status)
		case "json":
			return "invalid JSON: " + apiErr.err.Error()
		default:
			return apiErr.err.Error()
		}
	}
	return err.Error()
}

// searchSkillsAPI queries the skills.sh search API (upstream
// searchSkillsAPI). Network and non-200 responses are errors — unlike
// upstream (which swallows them into an empty list), SPEC.md requires a
// loud failure so "no results" is never a lie.
func searchSkillsAPI(query, owner string) ([]searchSkill, error) {
	params := url.Values{"q": {query}}
	if owner != "" {
		params.Set("owner", owner)
	}
	endpoint := findAPIBase + "/api/search?" + params.Encode()

	resp, err := findHTTPClient.Get(endpoint)
	if err != nil {
		return nil, &searchAPIError{kind: "request", err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &searchAPIError{kind: "http", status: resp.StatusCode}
	}

	var data struct {
		Skills []searchSkill `json:"skills"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, &searchAPIError{kind: "json", err: err}
	}
	return data.Skills, nil
}

// runFind is the `find` entry point.
func runFind(argv []string, out, errOut io.Writer) int {
	query, owner, err := parseFindArgs(argv)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitUsage
	}

	skills, err := searchSkillsAPI(query, owner)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return ExitError
	}
	if len(skills) == 0 {
		_, _ = fmt.Fprintln(out, "no skills found")
		return ExitOK
	}
	for _, s := range skills {
		_, _ = fmt.Fprintf(out, "%s  %s  (%d installs)\n", s.Name, s.Source, s.Installs)
		_, _ = fmt.Fprintf(out, "  install: unpx skills add %s\n", s.Source)
	}
	return ExitOK
}
