// Package lookpath resolves executable names from PATH using only
// os.Stat, never the access(2) family.
//
// os/exec.LookPath resolves through access(2), which Go implements
// via faccessat2 on Linux. Android's seccomp policy blocks
// faccessat2, so a linux-built binary dies with SIGSYS on Termux the
// first time it resolves a name from PATH (in practice: finding bash
// at startup). Stat plus permission-bit checks do the same job
// without that syscall, so use this helper anywhere the binary may
// run on Android.
//
// The lookup rules mirror os/exec.LookPath per platform: on Windows
// a name containing either separator is checked directly, and a
// candidate counts when it exists and is not a directory — Windows
// has no Unix permission bits (os.Stat reports 0666 for every
// writable file), so mode bits cannot tell an executable from a
// plain file there, exactly as os/exec does not check them on
// Windows either.
package lookpath

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// LookPath searches for an executable file named name, mirroring the
// lookup rules of os/exec.LookPath: a name containing a path
// separator (either slash, since Windows paths use backslash) is
// checked directly, otherwise each directory in PATH is tried in
// order (an empty entry means the current directory). A candidate
// counts when os.Stat succeeds and it is not a directory, and —
// outside Windows — at least one execute bit is set. Symlinks are
// followed.
func LookPath(name string) (string, error) {
	notFound := func() (string, error) {
		return "", fmt.Errorf("exec: %q: executable file not found in $PATH: %w", name, exec.ErrNotFound)
	}
	if strings.ContainsAny(name, `/\`) {
		if isExecutableFile(name) {
			return name, nil
		}
		return notFound()
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		if p := filepath.Join(dir, name); isExecutableFile(p) {
			return p, nil
		}
	}
	return notFound()
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		// Windows has no Unix permission bits: os.Stat reports 0666
		// for every writable file, so a mode-bit check can never
		// distinguish an executable from a plain file — and it
		// wrongly rejected real executables in CI (see TestLookPath
		// on windows-latest). os/exec.LookPath on Windows likewise
		// only checks existence, not mode bits.
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}
