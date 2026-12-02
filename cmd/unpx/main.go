// Command unpx is a standalone, cross-platform replacement for
// "npx skills" (vercel-labs/skills). Every command runs under the
// literal "skills" subcommand group: unpx skills <command>.
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unpx/internal/cli"

	versioncheck "unpx/internal/version"
)

// version is injected at release time via -ldflags "-X main.version=<tag>".
// Local builds report "dev".
var version = "dev"

// validateInvocation enforces the spec's CLI shape: the first argument must
// be the literal subcommand group "skills", or a bare --help/--version.
func validateInvocation(args []string) error {
	if len(args) == 0 {
		return errors.New("missing command: usage is unpx skills <command>")
	}
	switch args[0] {
	case "skills", "skills@latest", "--help", "-h", "--version", "-v":
		return nil
	}
	if strings.HasPrefix(args[0], "skills@") {
		return fmt.Errorf("unpx does not support version pinning %q: instead, use \"skills\" or \"skills@latest\"", args[0])
	}
	return fmt.Errorf("unknown invocation %q: usage is unpx skills <command>", args[0])
}

func main() {
	if err := validateInvocation(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	args := os.Args[1:]
	if args[0] == "--version" || args[0] == "-v" {
		fmt.Println(version)
		return
	}
	if args[0] == "--help" || args[0] == "-h" {
		os.Exit(cli.Main([]string{"--help"}, os.Stdout, os.Stderr))
	}

	// Version check (SPEC.md Version Check): runs on every invocation except
	// the help/version short-circuits above and any subcommand --help/-h.
	if !containsHelpFlag(args[1:]) {
		versioncheck.Check(version, os.Stderr)
	}

	cli.SetVersion(version)
	os.Exit(cli.Main(args[1:], os.Stdout, os.Stderr))
}

// containsHelpFlag reports whether args include --help or -h (subcommand
// help short-circuits skip the version check, matching upstream).
func containsHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			return true
		}
	}
	return false
}
