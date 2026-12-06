//go:build !windows

package modes

import (
	"os/exec"
	"syscall"
)

// detachTgbotCmd runs the bot daemon in a new session so tty signals sent
// to the TUI (SIGINT, SIGHUP on logout) don't propagate to the detached
// bot. Same shape as detachChild in the agent package; the TUI lives in
// package modes and cannot import agent.
func detachTgbotCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
