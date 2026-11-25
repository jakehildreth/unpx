// Command unpx is a standalone, cross-platform replacement for
// "npx skills" (vercel-labs/skills). Every command runs under the
// literal "skills" subcommand group: unpx skills <command>.
package main

import (
	"errors"
	"fmt"
	"os"

	"unpx/internal/cli"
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
	case "skills", "--help", "-h", "--version", "-v":
		return nil
	default:
		return fmt.Errorf("unknown invocation %q: usage is unpx skills <command>", args[0])
	}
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

	cli.SetVersion(version)
	os.Exit(cli.Main(args[1:], os.Stdout, os.Stderr))
}
