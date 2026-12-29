//go:build !unix && !windows

package git

// These targets have no supported native ownership query.
func ownedByCaller(path string) bool { return true }
