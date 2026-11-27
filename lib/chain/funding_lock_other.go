//go:build !unix

package chain

// lockFile has no cross-process lock on this platform; the in-process mutex still applies.
func lockFile(string) (func(), error) { return func() {}, nil }
