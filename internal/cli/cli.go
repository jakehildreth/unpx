// Package cli wires the unpx command tree: flag parsing at parity with
// upstream cli-args.ts @ 57217cf, command dispatch, and the add flow
// (parse → fetch → stage → rename → link → lock last). The skills
// subcommand group is enforced in cmd/unpx before dispatch reaches here.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"golang.org/x/term"
)

// Exit codes per SPEC.md.
const (
	ExitOK    = 0
	ExitError = 1 // runtime failure
	ExitUsage = 2 // usage error: bad flags, unknown command, unsupported flags
)

// aliases map command aliases to canonical commands (upstream cli.ts).
var aliases = map[string]string{
	"a":       "add",
	"install": "add",
	"i":       "add",
	"rm":      "remove",
	"r":       "remove",
	"ls":      "list",
	"upgrade": "update",
	"search":  "find",
	"f":       "find",
	"s":       "find",
}

// errMetadata is the ruling for --metadata (SPEC.md Flag Parity Rulings).
var errMetadata = errors.New("unpx has no telemetry; --metadata is not supported")

// errSubagent is the ruling for --subagent (deferred; parity.md).
var errSubagent = errors.New("--subagent is not supported (excluded; see docs/parity.md)")

// Main dispatches argv (the arguments after the literal "skills" group) and
// returns the process exit code. out/errOut receive user-facing output.
func Main(argv []string, out, errOut io.Writer) int {
	if len(argv) == 0 {
		_, _ = fmt.Fprintln(errOut, "missing command: usage is unpx skills <command>")
		return ExitUsage
	}

	cmd := argv[0]
	if canonical, ok := aliases[cmd]; ok {
		cmd = canonical
	}

	// Logo on interactive runs except adoption, whose plan and JSON envelopes
	// must not gain incidental stdout.
	if cmd != "adopt" && cmd != "import" {
		if f, ok := out.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			printLogo(out)
		}
	}

	// Subcommand --help / -h short-circuits before dispatch so that e.g.
	// `unpx skills update --help` prints help instead of running the update
	// flow (upstream cli.ts @ 57217cf pre-dispatch check).
	if cmd != "--help" && cmd != "-h" && cmd != "--version" && cmd != "-v" &&
		containsHelpFlag(argv[1:]) {
		if (cmd == "adopt" || cmd == "import") && slices.Contains(argv[1:], "--json") {
			return finishAdoptEmpty(true, out)
		}
		if cmd == "remove" {
			_, _ = fmt.Fprint(out, removeHelp)
		} else {
			_, _ = fmt.Fprint(out, skillsHelp)
		}
		return ExitOK
	}

	switch cmd {
	case "--help", "-h", "help":
		_, _ = fmt.Fprint(out, skillsHelp)
		return ExitOK
	case "--version", "-v", "version":
		// cmd/unpx prints the version for the top-level form; here the
		// subcommand form mirrors it.
		_, _ = fmt.Fprintln(out, versionString())
		return ExitOK
	case "add":
		return runAdd(argv[1:], out, errOut)
	case "remove":
		return runRemove(argv[1:], out, errOut)
	case "update":
		return runUpdate(argv[1:], out, errOut)
	case "check":
		return runCheck(argv[1:], out, errOut)
	case "list":
		return runList(argv[1:], out, errOut)
	case "find":
		return runFind(argv[1:], out, errOut)
	case "use":
		return runUse(argv[1:], out, errOut)
	case "init":
		return runInit(argv[1:], out, errOut)
	case "adopt", "import":
		return runAdopt(argv[1:], out, errOut)
	default:
		_, _ = fmt.Fprintf(errOut, "unknown command %q: usage is unpx skills <command>\n", cmd)
		return ExitUsage
	}
}

// versionString is set by cmd/unpx before dispatch.
var versionString = func() string { return "dev" }

// SetVersion wires the injected build version into the subcommand form.
func SetVersion(v string) { versionString = func() string { return v } }

const skillsHelp = `      agent skills without Node.js

Usage: unpx skills <command> [flags]

Commands:
  add       Install skills from a source (aliases: a, install, i)
  remove    Remove installed skills (aliases: rm, r)
  list      List installed skills (alias: ls)
  update    Update installed skills (alias: upgrade)
  check     Check and repair installed skills
  find      Search skills.sh (aliases: search, f, s)
  use       Run a skill with an agent
  init      Scaffold a SKILL.md
  adopt     Adopt npx and canonical untracked skills (alias: import)
  help      Show this help
  version   Show the version
`

// removeHelp mirrors upstream showRemoveHelp (cli.ts @ 57217cf).
const removeHelp = `Usage: unpx skills remove [skills...] [options]

Description:
  Remove installed skills from agents. If no skill names are provided,
  an interactive selection menu will be shown.

Arguments:
  skills            Optional skill names to remove (space-separated)

Options:
  -g, --global       Remove from global scope (~/) instead of project scope
  -a, --agent        Remove from specific agents (omit to clean all agent links)
  -s, --skill        Specify skills to remove (use '*' for all skills)
  -y, --yes          Skip confirmation prompts
  --all              Remove every installed skill (-y implied). Do not combine with named skills.

Discover more skills at https://skills.sh/
`

// containsHelpFlag reports whether argv includes --help or -h.
func containsHelpFlag(argv []string) bool {
	for _, a := range argv {
		if a == "--help" || a == "-h" {
			return true
		}
	}
	return false
}

// getenv reads an environment variable (seam for tests).
var getenv = os.Getenv
