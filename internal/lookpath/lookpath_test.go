package lookpath

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLookPath(t *testing.T) {
	bin := t.TempDir()
	other := t.TempDir()

	mustFile := func(dir, name string, perm os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), perm); err != nil {
			t.Fatal(err)
		}
	}
	mustFile(bin, "bash", 0o755)
	mustFile(bin, "plain", 0o644) // not executable: must be skipped
	mustFile(other, "bash", 0o755)
	if err := os.Mkdir(filepath.Join(bin, "dirtool"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(filepath.ListSeparator)+other)

	t.Run("finds first executable on PATH", func(t *testing.T) {
		got, err := LookPath("bash")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(bin, "bash"); got != want {
			t.Fatalf("LookPath(\"bash\") = %q, want %q", got, want)
		}
	})

	t.Run("skips non-executable files and directories", func(t *testing.T) {
		// Windows has no Unix permission bits: os.Stat reports 0666
		// for every regular file, so a 0644 file still looks
		// executable there. Same class of issue as the 0600 file-mode
		// assertions skipped on Windows elsewhere in this repo.
		if runtime.GOOS != "windows" {
			if _, err := LookPath("plain"); !errors.Is(err, exec.ErrNotFound) {
				t.Fatalf("LookPath(\"plain\") err = %v, want ErrNotFound", err)
			}
		}
		if _, err := LookPath("dirtool"); !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("LookPath(\"dirtool\") err = %v, want ErrNotFound", err)
		}
	})

	t.Run("missing name reports ErrNotFound", func(t *testing.T) {
		if _, err := LookPath("no-such-tool"); !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("LookPath(\"no-such-tool\") err = %v, want ErrNotFound", err)
		}
	})

	t.Run("name with slash is checked directly", func(t *testing.T) {
		got, err := LookPath(filepath.Join(other, "bash"))
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(other, "bash"); got != want {
			t.Fatalf("LookPath(path) = %q, want %q", got, want)
		}
		if _, err := LookPath(filepath.Join(bin, "plain")); runtime.GOOS != "windows" && !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("LookPath(non-executable path) err = %v, want ErrNotFound", err)
		}
	})

	t.Run("empty PATH finds nothing", func(t *testing.T) {
		t.Setenv("PATH", "")
		if _, err := LookPath("bash"); !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("LookPath with empty PATH err = %v, want ErrNotFound", err)
		}
	})
}
