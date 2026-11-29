// Package cli: logo.go holds the generated Pixquare wordmark. Code generated
// from unpx-skills.px (Pixquare, 40x7); output verified byte-identical to
// px2go render.Render truecolor output. DO NOT EDIT.
package cli

import (
	"fmt"
	"io"
	"strings"
)

// Foreground color escapes for the logo pixels.
const (
	c0        = "\x1b[38;2;34;35;35m"
	c1        = "\x1b[38;2;240;246;240m"
	logoReset = "\x1b[0m"
)

// logo is the unpx wordmark: two pixel rows per terminal line via half blocks.
var logo = []string{
	"\x1b[0m" + c0 + strings.Repeat("▄", 40) + logoReset,
	"\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 3) + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 3) + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + logoReset,
	"\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + "▄" + "\x1b[48;2;240;246;240m" + c0 + "▄" + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c1 + strings.Repeat("▄", 2) + "\x1b[48;2;34;35;35m" + c0 + "▄" + logoReset,
	"\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 9) + "\x1b[48;2;34;35;35m" + c0 + "▄" + "\x1b[48;2;240;246;240m" + c0 + strings.Repeat("▄", 28) + "\x1b[48;2;34;35;35m" + c0 + "▄" + logoReset,
}

// printLogo writes the unpx wordmark above all command output.
func printLogo(out io.Writer) {
	for _, line := range logo {
		_, _ = fmt.Fprintln(out, line)
	}
}
