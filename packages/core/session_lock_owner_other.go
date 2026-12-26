//go:build !linux

package core

import "os"

func procStartTime(int) string { return "" }

// Without /proc there is no safe way to tell an orphaned writer from
// a live one, so contention is reported as before.
func reclaimStaleLockOwner(f *os.File) (bool, int) {
	return false, readLockOwner(f).pid
}
