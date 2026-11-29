// m5_test.go covers find and use: the skills.sh search API contract (via a
// fake server — tests never call skills.sh), failure modes, and the use
// prompt format byte-compatible with upstream use.ts @ 57217cf.
package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestParseFindArgs covers find flag parsing (upstream parseFindOptions).
func TestParseFindArgs(t *testing.T) {
	tests := []struct {
		name      string
		argv      []string
		wantQuery string
		wantOwner string
		wantErr   string
	}{
		{name: "query joins positionals", argv: []string{"pdf", "extract"}, wantQuery: "pdf extract"},
		{name: "owner lowercased", argv: []string{"--owner", "Vercel-Labs", "web"}, wantQuery: "web", wantOwner: "vercel-labs"},
		{name: "bad owner", argv: []string{"--owner", "not_an_owner!", "web"}, wantErr: "--owner"},
		{name: "empty query", argv: nil, wantErr: "query"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, o, err := parseFindArgs(tt.argv)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if q != tt.wantQuery {
				t.Errorf("query = %q, want %q", q, tt.wantQuery)
			}
			if o != tt.wantOwner {
				t.Errorf("owner = %q, want %q", o, tt.wantOwner)
			}
		})
	}
}

// findServer returns a fake skills.sh search API.
func findServer(t *testing.T, status int, body string) (*httptest.Server, *string) {
	t.Helper()
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &gotQuery
}

// TestFindResults verifies find prints results from the API.
func TestFindResults(t *testing.T) {
	srv, gotQuery := findServer(t, 200, `{"skills":[{"id":"vercel-labs/skills/web-design","name":"web-design","installs":1234,"source":"vercel-labs/skills"}]}`)
	restore := stubFindAPI(t, srv.URL)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"find", "web", "design"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "web-design") || !strings.Contains(out.String(), "vercel-labs/skills") {
		t.Errorf("output missing result: %q", out.String())
	}
	if !strings.Contains(*gotQuery, "q=web+design") && !strings.Contains(*gotQuery, "q=web%20design") {
		t.Errorf("query param = %q", *gotQuery)
	}
}

// TestFindNoResults verifies HTTP 200 with zero results is not an error
// (SPEC.md: print "no skills found", exit 0).
func TestFindNoResults(t *testing.T) {
	srv, _ := findServer(t, 200, `{"skills":[]}`)
	restore := stubFindAPI(t, srv.URL)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"find", "zzz-nonexistent"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "no skills found") {
		t.Errorf("output = %q", out.String())
	}
}

// TestFindServerDown verifies an unreachable skills.sh is exit 1 with a
// clear message (SPEC.md find Failure Behavior).
func TestFindServerDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close() // immediately unreachable
	restore := stubFindAPI(t, srv.URL)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"find", "pdf"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "skills.sh") {
		t.Errorf("stderr should name skills.sh: %q", errOut.String())
	}
}

// TestFind5xx verifies a 5xx is exit 1, not "no results".
func TestFind5xx(t *testing.T) {
	srv, _ := findServer(t, 500, `{"error":"boom"}`)
	restore := stubFindAPI(t, srv.URL)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"find", "pdf"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "500") {
		t.Errorf("stderr should include status: %q", errOut.String())
	}
}

// TestBuildUsePrompt verifies the prompt is byte-compatible with upstream
// buildUsePrompt (use.ts @ 57217cf).
func TestBuildUsePrompt(t *testing.T) {
	t.Run("without support files", func(t *testing.T) {
		got := buildUsePrompt("# Do the thing\n", "", false)
		want := "You are being given a Skill to execute for the user's next request.\n\n" +
			"Use the following SKILL.md as your instructions:\n\n" +
			"<SKILL.md>\n# Do the thing\n\n</SKILL.md>\n"
		if got != want {
			t.Errorf("prompt mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("with support files", func(t *testing.T) {
		got := buildUsePrompt("# Do the thing\n", "/tmp/skills-use-x/pdf", true)
		want := "You are being given a Skill to execute for the user's next request.\n\n" +
			"Use the following SKILL.md as your instructions:\n\n" +
			"<SKILL.md>\n# Do the thing\n\n</SKILL.md>\n\n" +
			"Supporting files for this skill were downloaded to:\n/tmp/skills-use-x/pdf\n\n" +
			"When the SKILL.md references relative paths, read them from that directory.\n"
		if got != want {
			t.Errorf("prompt mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})
}

// TestUseUnsupportedAgent verifies an unsupported agent errors listing the
// supported ones.
func TestUseUnsupportedAgent(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Main([]string{"use", "--agent", "not-an-agent", "owner/repo"}, &out, &errOut)
	if code != ExitUsage {
		t.Fatalf("exit = %d, want 2", code)
	}
	for _, a := range []string{"claude-code", "codex", "sarvam-code"} {
		if !strings.Contains(errOut.String(), a) {
			t.Errorf("error should list %s: %q", a, errOut.String())
		}
	}
}

// TestUseMissingAgentBinary verifies a missing agent binary is a clear
// command-not-found error (exit 1).
func TestUseMissingAgentBinary(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, "pdf")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// Empty PATH guarantees the claude binary is missing.
	t.Setenv("PATH", t.TempDir())

	var out, errOut bytes.Buffer
	code := Main([]string{"use", "--agent", "claude-code", skill}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "claude") {
		t.Errorf("error should name the missing command: %q", errOut.String())
	}
}

// TestUseStubAgentExitCode verifies the agent's exit code propagates and
// the prompt arrives as an argument. Uses a stub agent binary on PATH.
func TestUseStubAgentExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub agent is a #!/bin/sh script; no shell on Windows")
	}
	dir := t.TempDir()
	skill := filepath.Join(dir, "pdf")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// Stub claude: records its argv, exits 42.
	bin := t.TempDir()
	stub := filepath.Join(bin, "claude")
	capture := filepath.Join(dir, "argv.txt")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$1\" > %s\nexit 42\n", capture)
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errOut bytes.Buffer
	code := Main([]string{"use", "--agent", "claude-code", skill}, &out, &errOut)
	if code != 42 {
		t.Fatalf("exit = %d, want 42 (agent exit code)", code)
	}

	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "<SKILL.md>") {
		t.Errorf("agent argv missing prompt: %q", got)
	}
}

// TestUsePrintsPromptWithoutAgent verifies use with no --agent prints the
// prompt to stdout (upstream process.stdout.write(prompt)).
func TestUsePrintsPromptWithoutAgent(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, "pdf")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"use", skill}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "<SKILL.md>") || !strings.Contains(out.String(), "pdf skill") {
		t.Errorf("stdout missing prompt: %q", out.String())
	}
}

// TestUseSkillSelector verifies -s picks a skill from a multi-skill dir.
func TestUseSkillSelector(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"pdf", "web"} {
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		md := fmt.Sprintf("---\nname: %s\ndescription: d\n---\n\n# %s\n", name, name)
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"use", "-s", "web", dir}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "name: web") {
		t.Errorf("wrong skill selected: %q", out.String())
	}
	if strings.Contains(out.String(), "name: pdf") {
		t.Errorf("unselected skill leaked: %q", out.String())
	}
}
