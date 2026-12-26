//go:build linux

package core

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func procInfo(pid int) lockOwnerProc {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return lockOwnerProc{}
	}
	// comm is parenthesised and may contain spaces/parens; fields
	// after the last ')' start at field 3 (state).
	rest := string(stat)
	i := strings.LastIndexByte(rest, ')')
	if i < 0 {
		return lockOwnerProc{}
	}
	fields := strings.Fields(rest[i+1:])
	if len(fields) < 20 {
		return lockOwnerProc{}
	}
	ppid, _ := strconv.Atoi(fields[1])
	ttyNr, _ := strconv.Atoi(fields[4])
	proc := lockOwnerProc{alive: true, ppid: ppid, ttyNr: ttyNr, startTime: fields[19]}
	if cmd, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		for _, arg := range strings.Split(string(cmd), "\x00") {
			if arg != "" {
				proc.cmdline = append(proc.cmdline, arg)
			}
		}
	}
	return proc
}

func procStartTime(pid int) string {
	return procInfo(pid).startTime
}

// reclaimStaleLockOwner terminates an orphaned owner and waits for it
// to exit so the flock frees. Reports the owner pid either way.
func reclaimStaleLockOwner(f *os.File) (bool, int) {
	owner := readLockOwner(f)
	if owner.pid <= 0 {
		return false, 0
	}
	proc := procInfo(owner.pid)
	if !proc.alive {
		// Recorded owner is gone; the flock holder is a newcomer
		// that has not written its record yet. Caller retries.
		return true, owner.pid
	}
	if !shouldReclaimLockOwner(owner, proc, os.Getpid()) {
		return false, owner.pid
	}
	if err := unix.Kill(owner.pid, unix.SIGTERM); err != nil {
		return false, owner.pid
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p := procInfo(owner.pid)
		if !p.alive || (owner.startTime != "" && p.startTime != owner.startTime) {
			return true, owner.pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false, owner.pid
}
