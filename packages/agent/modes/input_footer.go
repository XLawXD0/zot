package modes

import (
	"os"
	"path/filepath"
	"strings"
)

func shortenHomePath(p string) string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

// gitBranchName reads .git/HEAD directly (no subprocess on the render
// path). Handles a worktree .git file pointing at the real git dir.
func gitBranchName(cwd string) string {
	dir := cwd
	for dir != "" && dir != filepath.Dir(dir) {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if !info.IsDir() {
				b, err := os.ReadFile(gitPath)
				if err != nil {
					return ""
				}
				target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(b)), "gitdir:"))
				if !filepath.IsAbs(target) {
					target = filepath.Join(dir, target)
				}
				gitPath = target
			}
			head, err := os.ReadFile(filepath.Join(gitPath, "HEAD"))
			if err != nil {
				return ""
			}
			ref := strings.TrimSpace(string(head))
			if branch, ok := strings.CutPrefix(ref, "ref: refs/heads/"); ok {
				return branch
			}
			if len(ref) > 7 {
				return ref[:7] // detached HEAD
			}
			return ref
		}
		dir = filepath.Dir(dir)
	}
	return ""
}
