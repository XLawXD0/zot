package modes

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/telegram"
)

// tgbotStartResult is the delayed verification after /tgbot start spawns
// the daemon. The daemon writes its own pid file a moment after spawn,
// so the check polls instead of trusting the spawn alone.
type tgbotStartResult struct {
	ok   bool
	pid  int
	note string
}

// doTgbot routes /tgbot [status|start|stop]. It manages the background
// daemon (zot telegram-bot start), not the in-process bridge that
// /telegram connect runs — the daemon outlives the TUI, the bridge does
// not. Keep the two apart: starting the daemon while the bridge is
// active would put two long-poll consumers on the same bot.
func (i *Interactive) doTgbot(args []string) {
	action := "status"
	if len(args) >= 1 {
		action = args[0]
	}
	switch action {
	case "status":
		i.tgbotStatus()
	case "start":
		i.tgbotStart()
	case "stop":
		i.tgbotStop()
	default:
		i.mu.Lock()
		i.statusErr = "unknown tgbot action: " + action + " (use status, start, or stop)"
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
	}
}

// tgbotStatus reports whether the background daemon is running.
func (i *Interactive) tgbotStatus() {
	var msg string
	if pid, alive, _ := telegram.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		msg = fmt.Sprintf("telegram: background daemon aktif (pid %d) — /tgbot stop untuk mematikan", pid)
	} else {
		cfg, _ := telegram.LoadConfig(i.cfg.ZotHome)
		if cfg.BotToken == "" {
			msg = "telegram: daemon tidak jalan; belum di-setup — jalankan `zot telegram-bot setup`"
		} else {
			msg = "telegram: daemon tidak jalan — /tgbot start untuk menyalakan"
		}
	}
	i.mu.Lock()
	i.statusOK = msg
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
}

// tgbotStop stops the background daemon. Mirror of botStop in the agent
// package, reporting on the TUI status line instead of stdout.
func (i *Interactive) tgbotStop() {
	pid, alive, err := telegram.IsRunning(i.cfg.ZotHome)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "telegram: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if !alive {
		i.mu.Lock()
		if pid > 0 {
			_ = telegram.RemovePID(i.cfg.ZotHome)
			i.statusOK = fmt.Sprintf("telegram: tidak ada proses bot; pid basi %d dibersihkan", pid)
		} else {
			i.statusOK = "telegram: bot daemon tidak jalan"
		}
		i.statusErr = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if err := telegram.StopProcess(pid, 5*time.Second); err != nil {
		i.mu.Lock()
		i.statusErr = fmt.Sprintf("telegram: gagal mematikan pid %d: %v", pid, err)
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	_ = telegram.RemovePID(i.cfg.ZotHome)
	i.mu.Lock()
	i.statusOK = fmt.Sprintf("telegram: bot daemon dimatikan (pid %d)", pid)
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
}

// tgbotStart spawns the background daemon with the TUI's live
// provider/model/cwd, and the TUI's live session, so the bot continues
// the conversation already open here. The daemon writes its own pid
// file; a goroutine verifies it actually came up and reports the
// result on the status line.
func (i *Interactive) tgbotStart() {
	if pid, alive, _ := telegram.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		i.mu.Lock()
		i.statusOK = fmt.Sprintf("telegram: bot daemon sudah aktif (pid %d)", pid)
		i.statusErr = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if i.telegramBridge != nil && i.telegramBridge.Active() {
		i.mu.Lock()
		i.statusErr = "telegram: bridge TUI sedang aktif — /telegram disconnect dulu sebelum menyalakan daemon"
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	cfg, err := telegram.LoadConfig(i.cfg.ZotHome)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "telegram: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	if cfg.BotToken == "" {
		i.mu.Lock()
		i.statusErr = "telegram: no bot token configured. run `zot telegram-bot setup` first."
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	prov, model := i.cfg.Provider, i.cfg.Model
	if prov == "" || model == "" {
		i.mu.Lock()
		i.statusErr = "telegram: belum ada model aktif — pilih model dulu (/model)"
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	cwd := i.cfg.CWD
	args := []string{"telegram-bot", "run", "--provider", prov, "--model", model, "--cwd", cwd}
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
		i.statusErr = "telegram: tidak bisa menemukan binary zot: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	logPath := telegram.LogPath(i.cfg.ZotHome)
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		i.mu.Lock()
		i.statusErr = "telegram: tidak bisa membuat folder log: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		i.mu.Lock()
		i.statusErr = "telegram: tidak bisa membuka log: " + err.Error()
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
		i.statusErr = "telegram: gagal menyalakan daemon: " + err.Error()
		i.statusOK = ""
		i.mu.Unlock()
		i.invalidate()
		return
	}
	_ = logFile.Close()
	i.mu.Lock()
	i.statusOK = "telegram: daemon dimulai — memeriksa..."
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
			if p, ok, _ := telegram.IsRunning(i.cfg.ZotHome); ok {
				alive, pid = true, p
				break
			}
		}
		select {
		case i.tgbotStartDone <- tgbotStartResult{ok: alive, pid: pid, note: note}:
		case <-i.runCtx.Done():
		}
	}()
}

// tgbotStartupNote appends the "daemon active" line under the welcome
// banner on entry, so the user sees the bot is live without typing
// /telegram status first. Silent when the daemon is not running.
func (i *Interactive) tgbotStartupNote() {
	if pid, alive, _ := telegram.IsRunning(i.cfg.ZotHome); alive && pid > 0 {
		i.appendNote("telegram", fmt.Sprintf("bot daemon aktif (pid %d) — /tgbot stop untuk mematikan", pid), "success", true)
	}
}
