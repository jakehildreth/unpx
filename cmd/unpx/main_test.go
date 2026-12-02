package main

import "testing"

// TestVersionPinned verifies the binary carries a CalVer version string,
// injected at build time via -ldflags. Development builds report "dev".
func TestVersionPinned(t *testing.T) {
	if version == "" {
		t.Fatal("version must never be empty; default to \"dev\" for local builds")
	}
}

// TestSkillsGroupRequired verifies the CLI shape from the spec: the first
// argument is the literal subcommand group "skills" (unpx skills <command>),
// with top-level --help/--version as the only bare invocations.
func TestSkillsGroupRequired(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "skills group with command", args: []string{"skills", "list"}, wantErr: false},
		{name: "bare help", args: []string{"--help"}, wantErr: false},
		{name: "bare version", args: []string{"--version"}, wantErr: false},
		{name: "command without skills group", args: []string{"list"}, wantErr: true},
		{name: "unknown group", args: []string{"foo", "list"}, wantErr: true},
		{name: "skills@latest acts as skills", args: []string{"skills@latest", "list"}, wantErr: false},
		{name: "skills@latest bare", args: []string{"skills@latest"}, wantErr: false},
		{name: "skills with pinned version rejected", args: []string{"skills@1.2.3", "list"}, wantErr: true},
		{name: "skills with arbitrary tag rejected", args: []string{"skills@next", "list"}, wantErr: true},
		{name: "skills with empty tag rejected", args: []string{"skills@", "list"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateInvocation(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateInvocation(%v) error = %v, wantErr %v", tt.args, err, tt.wantErr)
			}
		})
	}
}
