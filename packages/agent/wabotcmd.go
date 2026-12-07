package agent

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	"github.com/patriceckhart/zot/packages/agent/modes/whatsapp"
	"go.mau.fi/whatsmeow"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// whatsappSpec wires the WhatsApp setup/status/reset flows into the
// generic dispatcher. The subcommand plumbing (run/start/stop/logs) is
// shared with telegram-bot in botcmd.go.
func whatsappSpec() *botSpec {
	return &botSpec{
		name:       "whatsapp",
		subcommand: "whatsapp-bot",
		aliases:    []string{"wa"},
		memoryMiB:  32,
		pidPath:    whatsapp.PIDPath,
		logPath:    whatsapp.LogPath,
		configured: func(zotHome string) (bool, error) {
			cfg, err := whatsapp.LoadConfig(zotHome)
			if err != nil {
				return false, err
			}
			return cfg.PhoneNumber != "", nil
		},
		printHelp: printWhatsAppBotHelp,
		setup:     whatsappBotSetup,
		status:    whatsappBotStatus,
		reset:     whatsappBotReset,
		newAdapter: func(zotHome, provider, model string) (bot.BotAdapter, error) {
			cfg, err := whatsapp.LoadConfig(zotHome)
			if err != nil {
				return nil, err
			}
			ctx := context.Background()
			log := waLog.Stdout("WA", "INFO", false)
			db, container, err := whatsapp.OpenStore(ctx, zotHome, log)
			if err != nil {
				return nil, err
			}
			device, err := container.GetFirstDevice(ctx)
			if err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("load whatsapp device: %w", err)
			}
			client := whatsmeow.NewClient(device, log)
			adapter := whatsapp.NewAdapter(client, &cfg,
				func(c whatsapp.Config) error { return whatsapp.SaveConfig(zotHome, c) },
				db,
			)
			adapter.Provider = provider
			adapter.Model = model
			return adapter, nil
		},
	}
}

// printWhatsAppBotHelp prints usage for `zot whatsapp-bot`.
func printWhatsAppBotHelp() {
	fmt.Fprint(os.Stderr, `zot whatsapp-bot — whatsapp bridge (linked device)

usage:
  zot whatsapp-bot setup [--code <number>]    pair this machine as a linked device (QR code by default, 8-digit code with --code)
  zot whatsapp-bot status                      show linked number, paired user, and whether it's running
  zot whatsapp-bot run [flags]                 run in the foreground (ctrl+c to stop)
  zot whatsapp-bot start [flags]               launch in background, detach, return immediately
  zot whatsapp-bot stop                        sigterm the running background bot, sigkill if needed
  zot whatsapp-bot logs [--follow]             tail the background bot's log file
  zot whatsapp-bot reset                       forget the linked number, paired user, and session

setup flow:
  1. run "zot whatsapp-bot setup" and scan the QR code from your phone
     (WhatsApp > Linked devices > Link a device), or pass --code with
     your number to get an 8-digit code instead
  2. run "zot whatsapp-bot start" (background) or "zot whatsapp-bot run" (foreground)
  3. send any message to this number from WhatsApp; the first sender claims it

while the bot is running, DM it anything and the message is forwarded
to the agent the same way it would be from the tui. image attachments
(photos or image/* documents) are passed to vision-capable models.
video captions come through as text; the video itself is not downloaded.
whatsapp commands the bot handles directly: /help, /status, /stop.

unlike telegram, whatsapp has no Bot API: this connects as a linked
device of your own number, so the session can expire (401) like any
linked device. if the daemon stops with "logged out", run
"zot whatsapp-bot reset" and set it up again. messages sent while the
daemon is stopped are not always recoverable — whatsapp does not replay
missed messages the way telegram does.

the bot remembers the last provider/model (saved to config.json on start
and on /model switches), so "zot whatsapp-bot start" needs no flags after
the first run. sessions default to $HOME unless --cwd is given.

config & state:
  $ZOT_HOME/whatsapp.json      # linked number + paired user (mode 0600)
  $ZOT_HOME/whatsapp/store.db  # session keys (mode 0600, private)
  $ZOT_HOME/wa.pid             # pid of the running bot (written by run/start)
  $ZOT_HOME/logs/wa.log        # stdout+stderr from "zot whatsapp-bot start"
`)
}

// whatsappBotSetup runs the interactive pairing flow. --code <number>
// requests an 8-digit pairing code instead of a QR code.
func whatsappBotSetup(tail []string) error {
	phone := ""
	for i, a := range tail {
		if a == "--code" && i+1 < len(tail) {
			phone = tail[i+1]
		} else if strings.HasPrefix(a, "--code=") {
			phone = strings.TrimPrefix(a, "--code=")
		}
	}
	return whatsapp.Setup(ZotHome(), phone)
}

// whatsappBotStatus prints the current bot config, plus whether the
// background process is alive.
func whatsappBotStatus() error {
	cfg, err := whatsapp.LoadConfig(ZotHome())
	if err != nil {
		return err
	}
	if cfg.PhoneNumber == "" {
		fmt.Println("whatsapp: not configured (run `zot whatsapp-bot setup`)")
		return nil
	}
	fmt.Printf("whatsapp bot: +%s\n", cfg.PhoneNumber)
	if linked := whatsapp.LinkedNumber(ZotHome()); linked == "" {
		fmt.Println("session:      missing — run `zot whatsapp-bot setup` again")
	} else if linked != cfg.PhoneNumber {
		fmt.Printf("session:      linked as +%s (differs from config)\n", linked)
	} else {
		fmt.Println("session:      linked")
	}
	if cfg.AllowedJID == "" {
		fmt.Println("paired with:  (unpaired — send any message to this number to claim)")
	} else {
		fmt.Printf("paired with:  %s\n", cfg.AllowedJID)
	}
	fmt.Printf("config file:  %s\n", whatsapp.ConfigPath(ZotHome()))
	fmt.Printf("store file:   %s\n", whatsapp.StorePath(ZotHome()))

	pid, alive, _ := whatsapp.IsRunning(ZotHome())
	switch {
	case alive:
		fmt.Printf("process:      running (pid %d)\n", pid)
	case pid > 0:
		fmt.Printf("process:      stopped (stale pid %d in %s)\n", pid, whatsapp.PIDPath(ZotHome()))
	default:
		fmt.Println("process:      stopped")
	}
	logPath := whatsapp.LogPath(ZotHome())
	if fi, err := os.Stat(logPath); err == nil {
		fmt.Printf("log file:     %s (%d bytes)\n", logPath, fi.Size())
	}
	return nil
}

// whatsappBotReset wipes the config and the session store so the
// number can be paired fresh.
func whatsappBotReset() error {
	p := whatsapp.ConfigPath(ZotHome())
	removed := false
	if _, err := os.Stat(p); err == nil {
		if err := os.Remove(p); err != nil {
			return err
		}
		fmt.Println("removed", p)
		removed = true
	}
	dir := whatsapp.StoreDir(ZotHome())
	if _, err := os.Stat(dir); err == nil {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		fmt.Println("removed", dir)
		removed = true
	}
	if !removed {
		fmt.Println("no whatsapp config to reset")
	}
	return nil
}
