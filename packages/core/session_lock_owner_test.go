package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestShouldReclaimLockOwner(t *testing.T) {
	owner := lockOwner{pid: 4242, startTime: "100"}
	orphan := lockOwnerProc{alive: true, ppid: 1, ttyNr: 0, startTime: "100", cmdline: []string{"/usr/local/bin/zot", "--session", "shared"}}
	cases := []struct {
		name string
		proc lockOwnerProc
		want bool
	}{
		{"orphan zot", orphan, true},
		{"attached writer", lockOwnerProc{alive: true, ppid: 900, ttyNr: 34816, startTime: "100", cmdline: orphan.cmdline}, false},
		{"bot daemon", lockOwnerProc{alive: true, ppid: 1, ttyNr: 0, startTime: "100", cmdline: []string{"zot", "telegram-bot", "run"}}, false},
		{"recycled pid", lockOwnerProc{alive: true, ppid: 1, ttyNr: 0, startTime: "200", cmdline: orphan.cmdline}, false},
		{"not zot", lockOwnerProc{alive: true, ppid: 1, ttyNr: 0, startTime: "100", cmdline: []string{"/usr/bin/vim"}}, false},
		{"dead", lockOwnerProc{alive: false}, false},
	}
	for _, tc := range cases {
		if got := shouldReclaimLockOwner(owner, tc.proc, 111); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	if shouldReclaimLockOwner(owner, orphan, owner.pid) {
		t.Error("must never reclaim from self")
	}
}

func TestSessionLockContentionNamesOwnerPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "named-shared.jsonl")
	lock, err := acquireSessionLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if owner := readLockOwner(lock); owner.pid != os.Getpid() {
		t.Fatalf("owner record pid = %d, want %d", owner.pid, os.Getpid())
	}
	_, err = acquireSessionLock(path)
	if !errors.Is(err, ErrSessionInUse) {
		t.Fatalf("second acquire err = %v, want ErrSessionInUse", err)
	}
	// Windows byte-range locks block reading the owner record from the
	// locked file, so the pid can only be named on Unix.
	if runtime.GOOS != "windows" && !strings.Contains(err.Error(), "pid") {
		t.Fatalf("contention error should name owner pid: %v", err)
	}
}
