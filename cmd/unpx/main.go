// Command unpx is a standalone, cross-platform replacement for
// "npx skills" (vercel-labs/skills). Every command runs under the
// literal "skills" subcommand group: unpx skills <command>.
package main

import (
	"errors"
	"fmt"
	"os"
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
	// Command dispatch lands in internal/cli with M2. For M0 the binary
	// accepts the invocation shape and reports its version.
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println(version)
	}
}
