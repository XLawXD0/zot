package modes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patriceckhart/zot/packages/tui"
)

func TestWelcomeBannerLogoWideAndPlainNarrow(t *testing.T) {
	wide := strings.Join(welcomeBanner(tui.Dark, "", false, 80), "\n")
	if !strings.Contains(wide, "███████╗") {
		t.Fatal("wide welcome missing block logo")
	}
	narrow := strings.Join(welcomeBanner(tui.Dark, "", false, 30), "\n")
	if strings.Contains(narrow, "███████╗") || !strings.Contains(narrow, "yet another") {
		t.Fatal("narrow welcome should use plain headline")
	}
}

func TestGitBranchName(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := gitBranchName(sub); got != "main" {
		t.Fatalf("branch = %q, want main", got)
	}
}
