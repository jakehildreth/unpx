package source

import (
	"os"
	"path/filepath"
)

// getwd is a seam for tests; os.Getenv is called directly so t.Setenv works.
var getwd = os.Getwd

// resolvePath mirrors Node's path.resolve(cwd, input): absolute inputs win,
// relative inputs join to cwd, and the result is cleaned.
func resolvePath(cwd, input string) string {
	if filepath.IsAbs(input) || reWindowsAbs.MatchString(input) {
		return filepath.Clean(input)
	}
	return filepath.Join(cwd, input)
}
