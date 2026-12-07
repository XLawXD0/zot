package modes

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/whatsapp"
)

// wabotStartResult is the delayed verification after /wabot start spawns
// the daemon. The daemon writes its own pid file a moment after spawn,
// so the check polls instead of trusting the spawn alone.
type wabotStartResult struct {
	ok   bool
	pid  int
	note string
}

// doWabot routes /wabot [status|start|stop]. It manages the background
// daemon (zot whatsapp-bot start), the single WhatsApp connection.
func (i *Interactive) doWabot(args []string) {
	action := "status"
	if len(args) >= 1 {
		action = args[0]
	}
	switch action {
	case "status":
		i.wabotStatus()
	case "start":
		i.wabotStart()
	case "stop":
		i.wabotStop()
	default:
		i.mu.Lock()
		i.statusErr = "unknown wabot action: " + action + " (use status, start, or stop)"
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
	}
}

// wabotStatus reports whether the background daemon is running.
func (i *Interactive) wabotStatus() {
	var msg string
	if pid, alive, _ := whatsapp.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		msg = fmt.Sprintf("whatsapp: background daemon aktif (pid %d) — /wabot stop untuk mematikan", pid)
	} else {
		cfg, _ := whatsapp.LoadConfig(i.cfg.ZotHome)
		if cfg.PhoneNumber == "" {
			msg = "whatsapp: daemon tidak jalan; belum di-setup — jalankan `zot whatsapp-bot setup`"
		} else if !whatsapp.IsPaired(i.cfg.ZotHome) {
			msg = "whatsapp: daemon tidak jalan; sesi hilang — jalankan `zot whatsapp-bot setup` lagi"
		} else {
			msg = "whatsapp: daemon tidak jalan — /wabot start untuk menyalakan"
		}
	}
	i.mu.Lock()
	i.statusOK = msg
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
}

// wabotStop stops the background daemon. Mirror of botStop in the agent
// package, reporting on the TUI status line instead of stdout.
func (i *Interactive) wabotStop() {
	pid, alive, err := whatsapp.IsRunning(i.cfg.ZotHome)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "whatsapp: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if !alive {
		i.mu.Lock()
		if pid > 0 {
			_ = whatsapp.RemovePID(i.cfg.ZotHome)
			i.statusOK = fmt.Sprintf("whatsapp: tidak ada proses bot; pid basi %d dibersihkan", pid)
		} else {
			i.statusOK = "whatsapp: bot daemon tidak jalan"
		}
		i.statusErr = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if err := whatsapp.StopProcess(pid, 5*time.Second); err != nil {
		i.mu.Lock()
		i.statusErr = fmt.Sprintf("whatsapp: gagal mematikan pid %d: %v", pid, err)
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	_ = whatsapp.RemovePID(i.cfg.ZotHome)
	i.mu.Lock()
	i.statusOK = fmt.Sprintf("whatsapp: bot daemon dimatikan (pid %d)", pid)
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
}

// wabotStart spawns the background daemon with the TUI's live
// provider/model/cwd, and the TUI's live session, so the bot continues
// the conversation already open here. The daemon writes its own pid
// file; a goroutine verifies it actually came up and reports the
// result on the status line.
func (i *Interactive) wabotStart() {
	if pid, alive, _ := whatsapp.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		i.mu.Lock()
		i.statusOK = fmt.Sprintf("whatsapp: bot daemon sudah aktif (pid %d)", pid)
		i.statusErr = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	cfg, err := whatsapp.LoadConfig(i.cfg.ZotHome)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "whatsapp: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if cfg.PhoneNumber == "" || !whatsapp.IsPaired(i.cfg.ZotHome) {
		i.mu.Lock()
		i.statusErr = "whatsapp: belum di-pairing. run `zot whatsapp-bot setup` first."
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	prov, model := i.cfg.Provider, i.cfg.Model
	if prov == "" || model == "" {
		i.mu.Lock()
		i.statusErr = "whatsapp: belum ada model aktif — pilih model dulu (/model)"
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	cwd := i.cfg.CWD
	args := []string{"whatsapp-bot", "run", "--provider", prov, "--model", model, "--cwd", cwd}
	note := "sesi terakhir dilanjutkan"
	if i.cfg.CurrentSessionPath != nil {
		if sessPath := i.cfg.CurrentSessionPath(); sessPath != "" {
			args = append(args, "--session", sessPath)
			note = "sesi TUI dilanjutkan"
		} else {
			args = append(args, "--continue")
		}
	} else {
		args = append(args, "--continue")
	}
	exe, err := os.Executable()
	if err != nil {
		i.mu.Lock()
		i.statusErr = "whatsapp: tidak bisa menemukan binary zot: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	logPath := whatsapp.LogPath(i.cfg.ZotHome)
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		i.mu.Lock()
		i.statusErr = "whatsapp: tidak bisa membuat folder log: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "whatsapp: tidak bisa membuka log: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	detachTgbotCmd(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		i.mu.Lock()
		i.statusErr = "whatsapp: gagal menyalakan daemon: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	_ = logFile.Close()
	i.mu.Lock()
	i.statusOK = "whatsapp: daemon dimulai — memeriksa..."
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
	go func() {
		note := note
		alive := false
		pid := 0
		for n := 0; n < 10; n++ {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-i.runCtx.Done():
				return
			}
			if p, ok, _ := whatsapp.IsRunning(i.cfg.ZotHome); ok {
				alive, pid = true, p
				break
			}
		}
		select {
		case i.wabotStartDone <- wabotStartResult{ok: alive, pid: pid, note: note}:
		case <-i.runCtx.Done():
		}
	}()
}

// whatsappDaemonJID returns the linked number when the background
// daemon is running, or "" when it is not. It feeds the "wa bot
// (<number>)" tag on the status bar.
func (i *Interactive) whatsappDaemonJID() string {
	if pid, alive, _ := whatsapp.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		if cfg, err := whatsapp.LoadConfig(i.cfg.ZotHome); err == nil {
			return cfg.PhoneNumber
		}
	}
	return ""
}
