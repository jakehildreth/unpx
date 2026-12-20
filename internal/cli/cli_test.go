// cli_test.go covers command dispatch: the subcommand --help/-h short-circuit
// (upstream cli.ts @ 57217cf prints help instead of running the command), and
// the version/help top-level forms.
package cli

import (
	"bytes"
	"strings"
	"testing"
)

// TestSubcommandHelpShortCircuits verifies `unpx skills <command> --help` and
// `-h` print help and exit 0 without dispatching the command's side effects
// (upstream cli.ts @ 57217cf pre-dispatch check). Before the fix, dispatch
// reached the command's flag parser and exited 2 with "unknown flag".
func TestSubcommandHelpShortCircuits(t *testing.T) {
	for _, helpFlag := range []string{"--help", "-h"} {
		for _, cmd := range []string{"add", "remove", "rm", "list", "init", "update", "check", "find", "use", "adopt", "import"} {
			t.Run(cmd+" "+helpFlag, func(t *testing.T) {
				var out, errOut bytes.Buffer
				code := Main([]string{cmd, helpFlag}, &out, &errOut)
				if code != ExitOK {
					t.Fatalf("exit code = %d, want %d (stderr: %s)", code, ExitOK, errOut.String())
				}
				if !strings.Contains(out.String(), "Usage:") {
					t.Fatalf("help output missing usage line: %q", out.String())
				}
			})
		}
	}
}

func TestAdoptHelpJSONEnvelope(t *testing.T) {
	for _, cmd := range []string{"adopt", "import"} {
		for _, helpFlag := range []string{"--help", "-h"} {
			t.Run(cmd+" "+helpFlag, func(t *testing.T) {
				var out, errOut bytes.Buffer
				if code := Main([]string{cmd, helpFlag, "--json"}, &out, &errOut); code != ExitOK {
					t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
				}
				envelope := decodeAdoptTestEnvelope(t, out.Bytes())
				if envelope.Version != 1 || envelope.Command != "adopt" || len(envelope.Plan) != 0 ||
					len(envelope.Results) != 0 || len(envelope.Errors) != 0 || errOut.Len() != 0 {
					t.Errorf("help envelope = %+v, stderr = %q", envelope, errOut.String())
				}
			})
		}
	}
}

// TestRemoveHelpIsSpecific verifies remove-family help prints the
// remove-specific help (upstream showRemoveHelp), not the general help.
func TestRemoveHelpIsSpecific(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Main([]string{"remove", "--help"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit code = %d, want %d", code, ExitOK)
	}
	if !strings.Contains(out.String(), "skills remove") {
		t.Fatalf("remove help missing remove usage: %q", out.String())
	}
}

// TestTopLevelHelpAndVersion verifies the short-circuit does not swallow
// top-level --help/--version themselves.
func TestTopLevelHelpAndVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Main([]string{"--help"}, &out, &errOut); code != ExitOK {
		t.Fatalf("--help exit code = %d, want %d", code, ExitOK)
	}
	if !strings.Contains(out.String(), "unpx skills") {
		t.Fatalf("--help output missing banner: %q", out.String())
	}

	out.Reset()
	if code := Main([]string{"--version"}, &out, &errOut); code != ExitOK {
		t.Fatalf("--version exit code = %d, want %d", code, ExitOK)
	}
}
