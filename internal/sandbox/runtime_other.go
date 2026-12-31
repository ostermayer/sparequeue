//go:build !linux

package sandbox

// MissingLibraries is a Linux-only ELF runtime library check.
func MissingLibraries(string, []string) []string { return nil }
