//go:build !windows

package link

// createJunction is never called on non-Windows builds (createLink branches
// on runtime.GOOS first); it exists so the package compiles everywhere.
func createJunction(target, linkPath string) error {
	return errJunctionUnsupported
}
