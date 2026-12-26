package core

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// The lock sidecar records "pid starttime" of the writer holding the
// flock. After an SSH disconnect the TUI can survive as an orphan
// (reparented to init, no controlling tty) still holding the lock, and
// every later attempt to open the session was refused forever. The
// record lets a contender tell that orphan apart from a live writer.
type lockOwner struct {
	pid       int
	startTime string
}

type lockOwnerProc struct {
	alive     bool
	ppid      int
	ttyNr     int
	startTime string
	cmdline   []string
}

func writeLockOwner(f *os.File) {
	owner := lockOwner{pid: os.Getpid(), startTime: procStartTime(os.Getpid())}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d %s\n", owner.pid, owner.startTime)
}

func readLockOwner(f *os.File) lockOwner {
	if _, err := f.Seek(0, 0); err != nil {
		return lockOwner{}
	}
	buf := make([]byte, 128)
	n, _ := f.Read(buf)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) == 0 {
		return lockOwner{}
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return lockOwner{}
	}
	owner := lockOwner{pid: pid}
	if len(fields) > 1 {
		owner.startTime = fields[1]
	}
	return owner
}

// shouldReclaimLockOwner decides whether the recorded owner is an
// orphaned interactive zot that may be terminated so the session can
// be reopened. A live writer with a terminal, the telegram bot
// daemon (detached by design), a recycled PID, and anything that is
// not recognisably zot are all left alone.
func shouldReclaimLockOwner(owner lockOwner, proc lockOwnerProc, selfPID int) bool {
	if owner.pid <= 0 || owner.pid == selfPID || !proc.alive {
		return false
	}
	if owner.startTime != "" && proc.startTime != "" && owner.startTime != proc.startTime {
		return false // PID recycled; the flock holder is someone else
	}
	if proc.ppid != 1 && proc.ttyNr != 0 {
		return false // still attached to a live terminal/session
	}
	for _, arg := range proc.cmdline {
		if arg == "telegram-bot" || arg == "tg" {
			return false // detached bot daemon holds sessions legitimately
		}
	}
	if len(proc.cmdline) == 0 {
		return false
	}
	exe := proc.cmdline[0]
	if i := strings.LastIndexByte(exe, '/'); i >= 0 {
		exe = exe[i+1:]
	}
	return strings.Contains(strings.ToLower(exe), "zot")
}
