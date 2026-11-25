package source

import (
	"path/filepath"
	"testing"
)

// TestParse_UpstreamCases ports every case from vendored
// gen/upstream/source-parser.test.ts @ 57217cf.
func TestParse_UpstreamCases(t *testing.T) {
	tests := []struct {
		name  string
		input string
		env   map[string]string // GH_HOST etc.
		want  Source
	}{
		// GitLab custom domains & subgroups
		{
			name:  "custom gitlab domain with deep subgroups",
			input: "https://git.corp.com/group/subgroup/project/-/tree/main/src",
			want:  Source{Type: TypeGitLab, URL: "https://git.corp.com/group/subgroup/project.git", Ref: "main", Subpath: "src"},
		},
		{
			name:  "gitlab tree with branch but no path",
			input: "https://gitlab.example.com/org/repo/-/tree/v1.0",
			want:  Source{Type: TypeGitLab, URL: "https://gitlab.example.com/org/repo.git", Ref: "v1.0"},
		},
		{
			name:  "custom gitlab domain with port",
			input: "https://git.corp.com:8443/group/repo/-/tree/main",
			want:  Source{Type: TypeGitLab, URL: "https://git.corp.com:8443/group/repo.git", Ref: "main"},
		},
		{
			name:  "http non-ssl",
			input: "http://git.local/group/repo/-/tree/dev",
			want:  Source{Type: TypeGitLab, URL: "http://git.local/group/repo.git", Ref: "dev"},
		},
		{
			name:  "personal project path tilde user",
			input: "https://gitlab.com/~user/project/-/tree/main",
			want:  Source{Type: TypeGitLab, URL: "https://gitlab.com/~user/project.git", Ref: "main"},
		},
		// Azure Repos
		{
			name:  "azure repos https is git not well-known",
			input: "https://dev.azure.com/fabrikam/Fiber/_git/skills",
			want:  Source{Type: TypeGit, URL: "https://dev.azure.com/fabrikam/Fiber/_git/skills"},
		},
		{
			name:  "azure devops server with port and /tfs/",
			input: "http://ado.example.com:8080/tfs/DefaultCollection/MyProject/_git/skills",
			want:  Source{Type: TypeGit, URL: "http://ado.example.com:8080/tfs/DefaultCollection/MyProject/_git/skills"},
		},
		// Simplified git strategy
		{
			name:  "custom domain with .git is generic git",
			input: "https://git.mycompany.com/my-group/my-repo.git",
			want:  Source{Type: TypeGit, URL: "https://git.mycompany.com/my-group/my-repo.git"},
		},
		{
			name:  "generic URL falls to well-known",
			input: "https://google.com/search/result",
			want:  Source{Type: TypeWellKnown, URL: "https://google.com/search/result"},
		},
		{
			name:  "raw github file is a direct download",
			input: "https://raw.githubusercontent.com/owner/repo/main/SKILL.md",
			want:  Source{Type: TypeDownload, URL: "https://raw.githubusercontent.com/owner/repo/main/SKILL.md"},
		},
		{
			name:  "official gitlab.com repo",
			input: "https://gitlab.com/owner/repo",
			want:  Source{Type: TypeGitLab, URL: "https://gitlab.com/owner/repo.git"},
		},
		// GitHub
		{
			name:  "github shorthand",
			input: "vercel-labs/agent-skills",
			want:  Source{Type: TypeGitHub, URL: "https://github.com/vercel-labs/agent-skills.git"},
		},
		{
			name:  "github full URL with tree path",
			input: "https://github.com/owner/repo/tree/main/path",
			want:  Source{Type: TypeGitHub, URL: "https://github.com/owner/repo.git", Ref: "main", Subpath: "path"},
		},
		{
			name:  "blob anchor is not a ref",
			input: "https://github.com/owner/repo/blob/main/README.md#L10",
			want:  Source{Type: TypeGitHub, URL: "https://github.com/owner/repo.git"},
		},
		{
			name:  "github shorthand with branch fragment",
			input: "vercel-labs/agent-skills#feature/install",
			want:  Source{Type: TypeGitHub, URL: "https://github.com/vercel-labs/agent-skills.git", Ref: "feature/install"},
		},
		{
			name:  "github shorthand trailing slash",
			input: "vercel-labs/agent-skills/",
			want:  Source{Type: TypeGitHub, URL: "https://github.com/vercel-labs/agent-skills.git"},
		},
		{
			name:  "ssh git url with branch fragment",
			input: "git@github.com:owner/repo.git#feature/install",
			want:  Source{Type: TypeGit, URL: "git@github.com:owner/repo.git", Ref: "feature/install"},
		},
		{
			name:  "GH_HOST shorthand uses enterprise host",
			input: "acme/agent-skills",
			env:   map[string]string{"GH_HOST": "github.example.com"},
			want:  Source{Type: TypeGit, URL: "https://github.example.com/acme/agent-skills.git"},
		},
		{
			name:  "GH_HOST github: prefix uses enterprise host",
			input: "github:acme/agent-skills@review",
			env:   map[string]string{"GH_HOST": "github.example.com"},
			want:  Source{Type: TypeGit, URL: "https://github.example.com/acme/agent-skills.git", SkillFilter: "review"},
		},
		{
			name:  "GH_HOST explicit enterprise tree URL",
			input: "https://github.example.com/acme/agent-skills/tree/main/skills/review",
			env:   map[string]string{"GH_HOST": "github.example.com"},
			want:  Source{Type: TypeGit, URL: "https://github.example.com/acme/agent-skills.git", Ref: "main", Subpath: "skills/review"},
		},
		{
			name:  "GH_HOST does not override explicit github.com",
			input: "https://github.com/owner/repo",
			env:   map[string]string{"GH_HOST": "github.example.com"},
			want:  Source{Type: TypeGitHub, URL: "https://github.com/owner/repo.git"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			got, err := Parse(tt.input, Options{})
			if err != nil {
				t.Fatalf("Parse(%q): %v", tt.input, err)
			}
			if *got != tt.want {
				t.Errorf("Parse(%q)\n got %+v\nwant %+v", tt.input, *got, tt.want)
			}
		})
	}
}

// TestParse_PrefixFragmentEquivalence ports the it.each fragment-equivalence
// cases: github:/gitlab: prefixes must not change the parsed ref/selector.
func TestParse_PrefixFragmentEquivalence(t *testing.T) {
	githubFragments := []string{
		"#release%40v1@review",
		"#release%2540v1@review",
		"#main@code%40review",
		"#main@code%2520review",
		"#@review",
		"#feature/install@review",
	}
	for _, frag := range githubFragments {
		t.Run("github:"+frag, func(t *testing.T) {
			a, err1 := Parse("github:owner/repo"+frag, Options{})
			b, err2 := Parse("owner/repo"+frag, Options{})
			if err1 != nil || err2 != nil {
				t.Fatalf("errors: %v / %v", err1, err2)
			}
			if *a != *b {
				t.Errorf("github: prefix changed parse\n got %+v\nwant %+v", *a, *b)
			}
		})
	}

	gitlabFragments := []string{"#release%40v1", "#release%2540v1", "#feature/install"}
	for _, frag := range gitlabFragments {
		t.Run("gitlab:"+frag, func(t *testing.T) {
			a, err1 := Parse("gitlab:owner/repo"+frag, Options{})
			b, err2 := Parse("https://gitlab.com/owner/repo"+frag, Options{})
			if err1 != nil || err2 != nil {
				t.Fatalf("errors: %v / %v", err1, err2)
			}
			if *a != *b {
				t.Errorf("gitlab: prefix changed parse\n got %+v\nwant %+v", *a, *b)
			}
		})
	}
}

// TestParse_LocalPaths verifies local path detection and resolution. Uses
// t.TempDir for genuinely absolute bases on every OS (POSIX and Windows).
func TestParse_LocalPaths(t *testing.T) {
	cwd := t.TempDir() // absolute on every OS
	sub := filepath.Join(cwd, "skill")
	abs := t.TempDir()

	tests := []struct {
		input string
		want  string
	}{
		{"./skill", sub},
		{sub, sub}, // already absolute
		{abs, abs},
	}
	for _, tt := range tests {
		got, err := Parse(tt.input, Options{Cwd: cwd})
		if err != nil {
			t.Fatalf("Parse(%q): %v", tt.input, err)
		}
		if got.Type != TypeLocal {
			t.Errorf("Parse(%q).Type = %q, want local", tt.input, got.Type)
		}
		if got.LocalPath != tt.want {
			t.Errorf("Parse(%q).LocalPath = %q, want %q", tt.input, got.LocalPath, tt.want)
		}
	}

	// "." resolves to cwd itself.
	got, err := Parse(".", Options{Cwd: cwd})
	if err != nil {
		t.Fatalf("Parse(.): %v", err)
	}
	if got.LocalPath != cwd {
		t.Errorf("Parse(.).LocalPath = %q, want %q", got.LocalPath, cwd)
	}
}

// TestSanitizeSubpath verifies traversal rejection.
func TestSanitizeSubpath(t *testing.T) {
	if _, err := sanitizeSubpath("../escape"); err == nil {
		t.Error("expected error for ../escape")
	}
	if _, err := sanitizeSubpath("a/../../b"); err == nil {
		t.Error("expected error for a/../../b")
	}
	if got, err := sanitizeSubpath("skills/pdf"); err != nil || got != "skills/pdf" {
		t.Errorf("sanitizeSubpath(skills/pdf) = %q, %v", got, err)
	}
	// Backslashes normalize to forward slashes before the check.
	if _, err := sanitizeSubpath(`..\escape`); err == nil {
		t.Error("expected error for backslash traversal")
	}
}
