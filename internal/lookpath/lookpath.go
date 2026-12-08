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
package lookpath

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// LookPath searches for an executable file named name, mirroring the
// lookup rules of os/exec.LookPath: a name containing a path
// separator is checked directly, otherwise each directory in PATH
// is tried in order (an empty entry means the current directory).
// A candidate counts when os.Stat succeeds, it is not a directory,
// and at least one execute bit is set. Symlinks are followed.
func LookPath(name string) (string, error) {
	notFound := func() (string, error) {
		return "", fmt.Errorf("exec: %q: executable file not found in $PATH: %w", name, exec.ErrNotFound)
	}
	if strings.ContainsRune(name, '/') {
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
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}
