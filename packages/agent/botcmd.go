package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	"github.com/patriceckhart/zot/packages/agent/modes/telegram"
	"github.com/patriceckhart/zot/packages/agent/tools"
	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
	"github.com/patriceckhart/zot/packages/provider/auth"
	"golang.org/x/term"
)

// detachChild configures cmd to run in its own process group so tty
// signals sent to the parent (SIGINT, SIGHUP on logout) don't also
// reach the detached bot. Platform-specific: setsid on unix, a noop
// on windows (Go's spawn path already detaches when no console is
// inherited). See botcmd_unix.go and botcmd_windows.go.
var detachChild func(cmd *exec.Cmd)

// runBotCommand dispatches `zot <protocol>-bot ...` subcommands via
// the botSpec registry. Returns true if rawArgs begins with a
// recognised subcommand, false otherwise. The short alias "tg" (and
// "mx" for matrix) are also accepted.
func runBotCommand(rawArgs []string, version string) (handled bool, err error) {
	if len(rawArgs) == 0 {
		return false, nil
	}
	spec := specFor(rawArgs[0])
	if spec == nil {
		return false, nil
	}
	sub := ""
	var tail []string
	if len(rawArgs) >= 2 {
		sub = rawArgs[1]
		tail = rawArgs[2:]
	}
	switch sub {
	case "", "help", "-h", "--help":
		spec.printHelp()
		return true, nil
	case "setup":
		return true, spec.setup(tail)
	case "status":
		return true, spec.status()
	case "reset":
		return true, spec.reset()
	case "run":
		return true, botRun(spec, tail, version)
	case "start":
		return true, botStart(spec, tail)
	case "stop":
		return true, botStop(spec)
	case "logs":
		return true, botLogs(spec, tail)
	default:
		spec.printHelp()
		return true, fmt.Errorf("unknown %s subcommand %q", spec.subcommand, sub)
	}
}

// botStart launches `zot <spec.subcommand> run` as a detached child
// process, writes its pid to the spec's pid file, and returns
// immediately. Stdout/stderr of the child are redirected to the spec's
// log file.
func botStart(spec *botSpec, rawTail []string) error {
	// Refuse to start if another bot is already running.
	if pid, alive, _ := bot.IsRunningAt(spec.pidPath(ZotHome())); alive {
		return fmt.Errorf("%s is already running (pid %d); use `zot %s stop` first", spec.name, pid, spec.subcommand)
	}
	_ = bot.RemovePIDFile(spec.pidPath(ZotHome())) // clear any stale pid file

	if ok, cerr := spec.configured(ZotHome()); cerr != nil {
		return cerr
	} else if !ok {
		return fmt.Errorf("%s is not configured — run `zot %s setup` first", spec.name, spec.subcommand)
	}

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate zot binary: %w", err)
	}

	logPath := spec.logPath(ZotHome())
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	defer logFile.Close()

	// Refuse to start from a `go run` temp binary: Go deletes the
	// binary when `go run` exits, which breaks the detached child.
	// Users hit cryptic tls / exec errors on that path; fail clearly.
	if strings.Contains(self, string(os.PathSeparator)+"go-build") ||
		strings.Contains(self, string(os.PathSeparator)+"go-tmp") {
		return fmt.Errorf("detected `go run` temp binary at %s — run `make install` (or copy ./bin/zot to your PATH) and use the installed binary for `start`", self)
	}

	// Child argv: same flags the user passed to `zot <sub> start`,
	// mapped to `zot <sub> run`. Preserves --provider, --model, --cwd, etc.
	args := append([]string{spec.subcommand, "run"}, rawTail...)
	cmd := exec.Command(self, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	// Detach: new session / new process group so terminal signals
	// don't reach the child. Impl lives in botcmd_unix.go /
	// botcmd_windows.go because Setsid is posix-only.
	detachChild(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn: %w", err)
	}
	if err := bot.WritePIDFile(spec.pidPath(ZotHome()), cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("write pid: %w", err)
	}
	// Don't wait() — detach. OS will reparent the child to init when we exit.
	go func() { _ = cmd.Process.Release() }()

	fmt.Printf("started zot %s as pid %d (logs: %s)\n", spec.subcommand, cmd.Process.Pid, logPath)
	fmt.Printf("use `zot %s logs -f` to tail, `zot %s stop` to stop.\n", spec.subcommand, spec.subcommand)
	return nil
}

// botStop sends SIGTERM to the running bot (SIGKILL if it doesn't
// exit within 5s) and cleans up the pid file.
func botStop(spec *botSpec) error {
	pid, alive, err := bot.IsRunningAt(spec.pidPath(ZotHome()))
	if err != nil {
		return err
	}
	if !alive {
		if pid > 0 {
			_ = bot.RemovePIDFile(spec.pidPath(ZotHome()))
			fmt.Printf("no live process; cleared stale pid %d\n", pid)
			return nil
		}
		fmt.Printf("%s is not running\n", spec.name)
		return nil
	}
	if err := bot.StopProcess(pid, 5*time.Second); err != nil {
		return fmt.Errorf("stop pid %d: %w", pid, err)
	}
	_ = bot.RemovePIDFile(spec.pidPath(ZotHome()))
	fmt.Printf("stopped pid %d\n", pid)
	return nil
}

// botLogs prints (or tails with --follow) the bot log file.
func botLogs(spec *botSpec, rawTail []string) error {
	follow := false
	for _, a := range rawTail {
		if a == "-f" || a == "--follow" {
			follow = true
		}
	}
	p := spec.logPath(ZotHome())
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("no log file at", p)
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := io.Copy(os.Stdout, f); err != nil {
		return err
	}
	if !follow {
		return nil
	}

	// Naive tail -f: poll for new bytes until ctrl+c.
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigc)
	for {
		select {
		case <-sigc:
			return nil
		case <-time.After(500 * time.Millisecond):
			if _, err := io.Copy(os.Stdout, f); err != nil {
				return err
			}
		}
	}
}

// botRun starts the polling loop in the foreground. Ctrl+C stops it.
func botRun(spec *botSpec, rawTail []string, version string) error {
	// Parse only a small subset of flags relevant to bot run. We reuse
	// the main args parser so --provider/--model/--cwd/--api-key/--reasoning
	// behave the same as in the tui.
	args, err := ParseArgs(rawTail)
	if err != nil {
		return err
	}

	// The bot remembers its own setup: sessions default to $HOME when
	// --cwd is absent, so it no longer has to be started from ~.
	if args.CWD == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			args.CWD = home
		}
	}
	// Cap memory to the spec's target (telegram 20 MiB, whatsapp 32 MiB)
	// — GOMEMLIMIT/GOGC env vars no longer needed to start it.
	memMiB := spec.memoryMiB
	if memMiB <= 0 {
		memMiB = 20
	}
	debug.SetMemoryLimit(int64(memMiB) << 20)
	debug.SetGCPercent(20)

	// Load the runtime catalog (cached discovery + models.json custom
	// providers + API keys from env) before resolving the model. The TUI
	// path does this in Run, but bot mode is dispatched earlier and would
	// otherwise resolve against the built-in catalog only, so a custom
	// provider model is reported missing and Resolve falls back to the
	// default model instead.
	loadRuntimeCatalog()

	// Bot mode always requires credentials (can't pop a /login dialog).
	resolved, err := Resolve(args, true)
	if err != nil {
		return err
	}

	// Remember the provider/model the bot was started with, so the next
	// bare start reuses them instead of falling back to the TUI default
	// (anthropic, which has no credentials here and kills the daemon).
	if args.Provider != "" || args.Model != "" {
		persistBotModel(resolved.Provider, resolved.Model)
	}
	reportSkillDiagnostics(os.Stderr, resolved.SkillDiagnostics)

	if ok, cerr := spec.configured(ZotHome()); cerr != nil {
		return cerr
	} else if !ok {
		return fmt.Errorf("%s is not configured — run `zot %s setup` first", spec.name, spec.subcommand)
	}
	adapter, err := spec.newAdapter(ZotHome(), resolved.Provider, resolved.Model)
	if err != nil {
		return err
	}

	agent := resolved.NewAgent()

	var runner *bot.Runner
	sessState := &botSessionState{}
	sandboxState := &botSandboxState{}
	sandboxState.set(resolved.Sandbox)

	runner = bot.NewRunner(adapter, agent, bot.Config{
		ZotHome:    ZotHome(),
		Provider:   resolved.Provider,
		Model:      resolved.Model,
		AuthMethod: resolved.AuthMethod,
		CWD:        args.CWD,
		RefreshCreds: func() error {
			// Re-run the same resolver the tui uses so we pick up
			// refreshed oauth tokens, re-logins, and model switches.
			// Only the provider client is swapped — tools, sandbox,
			// system prompt, and transcript stay with the existing agent.
			next, err := Resolve(args, true)
			if err != nil {
				return err
			}
			ag := runner.CurrentAgent()
			ag.Client = next.NewClient()
			ag.Model = next.Model
			ag.MaxTokens = next.MaxOutput
			runner.UpdateRuntimeConfig(next.Provider, next.Model, next.AuthMethod, next.CWD)
			return nil
		},
		SwitchModel: func(prov, model string) error {
			return botSwitchModel(runner, &args, prov, model, sessState)
		},
		SwitchSession: func(path string) error {
			return botSwitchSession(runner, path, sessState)
		},
		NewSession: func() error {
			return botNewSession(runner, version, sessState)
		},
		CurrentSessionPath: func() string {
			if s := sessState.get(); s != nil {
				return s.Path
			}
			return ""
		},
		Logout: func(target string) (string, error) {
			return botLogout(runner, target)
		},
		ChangeCWD: func(path string) error {
			return botChangeCWD(runner, &args, path, version, sessState, sandboxState)
		},
		ListSkills: func() []string {
			var lines []string
			for _, sk := range userSkillSnapshot(args) {
				if sk.Description != "" {
					lines = append(lines, sk.Name+" — "+sk.Description)
				} else {
					lines = append(lines, sk.Name)
				}
			}
			return lines
		},
		SetJail: func(locked bool) error {
			sb := sandboxState.get()
			if sb == nil {
				return fmt.Errorf("sandbox not available in this build")
			}
			if locked {
				sb.Lock()
			} else {
				sb.Unlock()
			}
			return nil
		},
		JailState: func() (bool, string) {
			sb := sandboxState.get()
			if sb == nil {
				return false, ""
			}
			return sb.Locked(), sb.Root
		},
	})

	if !args.NoSess {
		s, _, serr := openOrCreateSessionForBot(args, resolved, agent, version)
		if serr == nil {
			sessState.set(s)
			bindBotSessionCallbacks(agent, runner, sessState)
			defer func() {
				if cur := sessState.get(); cur != nil {
					_ = cur.Close()
				}
			}()
		} else {
			fmt.Fprintln(os.Stderr, "session:", serr)
		}
	}

	// Record our pid so `zot <sub> status` / `zot <sub> stop` can find us,
	// regardless of whether we were started directly or via `start`.
	_ = bot.WritePIDFile(spec.pidPath(ZotHome()), os.Getpid())
	defer bot.RemovePIDFile(spec.pidPath(ZotHome()))

	// Translate sigterm/sigint into a context cancel so the bot's goroutines
	// and the currently-running turn wind down cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigc
		cancel()
	}()
	defer cancel()
	return runner.Run(ctx)
}

// openOrCreateSessionForBot reuses the same logic as interactive mode
// but never prompts (no TTY picker); falls back to latest or new.
func openOrCreateSessionForBot(args Args, r Resolved, ag *core.Agent, version string) (*core.Session, []any, error) {
	if args.Session != "" {
		s, msgs, err := core.OpenSession(args.Session)
		if err != nil && errors.Is(err, os.ErrNotExist) {
			s, err = core.NewSessionAtPath(args.Session, args.CWD, r.Provider, r.Model, version)
			msgs = nil
		}
		if err == nil {
			ag.SetMessages(msgs)
			bindAgentSession(ag, s)
			return s, nil, nil
		}
		if errors.Is(err, core.ErrSessionInUse) {
			// The session is held by another live writer (usually
			// the TUI that just started this daemon). Read its
			// history without a writer lease and continue from it
			// in a fresh session file of our own, so the two
			// writers never share one transcript.
			if _, history, rerr := core.ReadSession(args.Session); rerr == nil {
				if ns, nerr := core.NewSession(ZotHome(), args.CWD, r.Provider, r.Model, version); nerr == nil {
					ag.SetMessages(history)
					bindAgentSession(ag, ns)
					return ns, nil, nil
				}
			}
		}
		// Any other error falls through to a fresh session so the
		// daemon still starts.
	}
	if args.Continue {
		if latest := core.LatestSession(ZotHome(), args.CWD); latest != "" {
			s, msgs, err := core.OpenSession(latest)
			if err != nil {
				return nil, nil, err
			}
			ag.SetMessages(msgs)
			bindAgentSession(ag, s)
			return s, nil, nil
		}
	}
	s, err := core.NewSession(ZotHome(), args.CWD, r.Provider, r.Model, version)
	if err == nil {
		bindAgentSession(ag, s)
	}
	return s, nil, err
}

// maskToken returns "123456:ABC...xyz" so copies of zot telegram-bot status can be
// pasted into bug reports without leaking the full token.
func maskToken(tok string) string {
	if len(tok) <= 10 {
		return "<hidden>"
	}
	// telegram tokens look like "123456789:ABCD..." — keep the id, mask the body.
	i := strings.IndexByte(tok, ':')
	if i < 0 {
		return tok[:4] + "..." + tok[len(tok)-4:]
	}
	body := tok[i+1:]
	if len(body) < 8 {
		return tok[:i+1] + "<hidden>"
	}
	return tok[:i+1] + body[:3] + "..." + body[len(body)-3:]
}

// telegramSpec wires the existing Telegram setup/status/reset flows
// into the generic dispatcher. Bodies are the pre-refactor botSetup,
// botStatus, botReset, printBotHelp — unchanged.
func telegramSpec() *botSpec {
	return &botSpec{
		name:       "telegram",
		subcommand: "telegram-bot",
		aliases:    []string{"tg"},
		pidPath:    telegram.PIDPath,
		logPath:    telegram.LogPath,
		configured: func(zotHome string) (bool, error) {
			cfg, err := telegram.LoadConfig(zotHome)
			if err != nil {
				return false, err
			}
			return cfg.BotToken != "", nil
		},
		printHelp: printTelegramBotHelp,
		setup:     telegramBotSetup,
		status:    telegramBotStatus,
		reset:     telegramBotReset,
		newAdapter: func(zotHome, provider, model string) (bot.BotAdapter, error) {
			cfg, err := telegram.LoadConfig(zotHome)
			if err != nil {
				return nil, err
			}
			adapter := telegram.NewAdapter(
				telegram.NewClient(cfg.BotToken),
				&cfg,
				func(c telegram.Config) error { return telegram.SaveConfig(zotHome, c) },
			)
			adapter.Provider = provider
			adapter.Model = model
			return adapter, nil
		},
	}
}

// printTelegramBotHelp prints usage for `zot telegram-bot`.
func printTelegramBotHelp() {
	fmt.Fprint(os.Stderr, `zot telegram-bot — telegram bridge

usage:
  zot telegram-bot setup                       paste a BotFather token, verify, save
  zot telegram-bot status                      show bridge config and whether it's running
  zot telegram-bot run [flags]                 run in the foreground (ctrl+c to stop)
  zot telegram-bot start [flags]               launch in background, detach, return immediately
  zot telegram-bot stop                        sigterm the running background bot, sigkill if needed
  zot telegram-bot logs [--follow]             tail the background bot's log file
  zot telegram-bot reset                       forget token + allowed user

setup flow:
  1. talk to @BotFather on telegram, /newbot, copy the token
  2. run "zot telegram-bot setup" and paste the token
  3. run "zot telegram-bot start" (background) or "zot telegram-bot run" (foreground)
  4. send /start to your bot from telegram; the first sender claims it

while the bot is running, dm it anything and the message is forwarded
to the agent the same way it would be from the tui. image attachments
(photos or image/* documents) are passed to vision-capable models.
telegram commands the bot handles directly: /help, /status, /stop.

the bot remembers the last provider/model (saved to config.json on start
and on /model switches), so "zot telegram-bot start" needs no flags after
the first run. sessions default to $HOME unless --cwd is given.

config & state:
  $ZOT_HOME/bot.json       # bot token + paired user (mode 0600)
  $ZOT_HOME/bot.pid        # pid of the running bot (written by run/start)
  $ZOT_HOME/logs/bot.log   # stdout+stderr from "zot telegram-bot start"
`)
}

var (
	botTokenIsTerminal   = term.IsTerminal
	botTokenReadPassword = term.ReadPassword
)

func readBotToken(in *os.File, out io.Writer) (string, error) {
	if botTokenIsTerminal(int(in.Fd())) {
		value, err := botTokenReadPassword(int(in.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", fmt.Errorf("read telegram bot token: %w", err)
		}
		return string(value), nil
	}

	value, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read telegram bot token: %w", err)
	}
	return value, nil
}

// telegramBotSetup interactively reads a bot token without echoing it on a
// terminal, verifies it via getMe, and saves it.
func telegramBotSetup(_ []string) error {
	cfg, err := telegram.LoadConfig(ZotHome())
	if err != nil {
		return err
	}

	fmt.Print("telegram bot token (from @BotFather): ")
	line, err := readBotToken(os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(line)
	if token == "" {
		return fmt.Errorf("no token provided")
	}

	client := telegram.NewClient(token)
	me, err := client.GetMe(context.Background())
	if err != nil {
		return fmt.Errorf("token rejected by telegram: %w", err)
	}
	cfg.BotToken = token
	cfg.BotUsername = me.Username
	cfg.BotID = me.ID
	// Any stored pairing might be for a different bot; clear it.
	cfg.AllowedUserID = 0
	cfg.LastUpdateID = 0
	if err := telegram.SaveConfig(ZotHome(), cfg); err != nil {
		return err
	}
	fmt.Printf("\nsaved: @%s (id=%d) to %s\n", me.Username, me.ID, telegram.ConfigPath(ZotHome()))
	fmt.Println("next: run `zot telegram-bot run`, then send /start to your bot from telegram.")
	return nil
}

// telegramBotStatus prints the current bot config without the token, plus
// whether the background process is alive.
func telegramBotStatus() error {
	cfg, err := telegram.LoadConfig(ZotHome())
	if err != nil {
		return err
	}
	if cfg.BotToken == "" {
		fmt.Println("telegram: not configured (run `zot telegram-bot setup`)")
		return nil
	}
	maskedTok := maskToken(cfg.BotToken)
	fmt.Printf("telegram bot: @%s (id=%d)\n", cfg.BotUsername, cfg.BotID)
	fmt.Printf("token:        %s\n", maskedTok)
	if cfg.AllowedUserID == 0 {
		fmt.Println("paired with:  (unpaired — send /start from telegram to claim)")
	} else {
		fmt.Printf("paired with:  telegram user id %d\n", cfg.AllowedUserID)
	}
	fmt.Printf("last update:  %d\n", cfg.LastUpdateID)
	fmt.Printf("config file:  %s\n", telegram.ConfigPath(ZotHome()))

	pid, alive, _ := telegram.IsRunning(ZotHome())
	switch {
	case alive:
		fmt.Printf("process:      running (pid %d)\n", pid)
	case pid > 0:
		fmt.Printf("process:      stopped (stale pid %d in %s)\n", pid, telegram.PIDPath(ZotHome()))
	default:
		fmt.Println("process:      stopped")
	}
	logPath := telegram.LogPath(ZotHome())
	if fi, err := os.Stat(logPath); err == nil {
		fmt.Printf("log file:     %s (%d bytes)\n", logPath, fi.Size())
	}
	return nil
}

// telegramBotReset wipes the on-disk bot.json entry.
func telegramBotReset() error {
	p := telegram.ConfigPath(ZotHome())
	if _, err := os.Stat(p); os.IsNotExist(err) {
		fmt.Println("no bot config to reset")
		return nil
	}
	if err := os.Remove(p); err != nil {
		return err
	}
	fmt.Println("removed", p)
	return nil
}

type botSessionState struct {
	mu   sync.Mutex
	sess *core.Session
}

func (s *botSessionState) get() *core.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess
}

func (s *botSessionState) set(sess *core.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sess = sess
}

func (s *botSessionState) closeCurrent() {
	s.mu.Lock()
	cur := s.sess
	s.sess = nil
	s.mu.Unlock()
	if cur != nil {
		_ = cur.Close()
	}
}

type botSandboxState struct {
	mu      sync.Mutex
	sandbox *tools.Sandbox
}

func (s *botSandboxState) get() *tools.Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sandbox
}

func (s *botSandboxState) set(sb *tools.Sandbox) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sandbox = sb
}

func bindBotSessionCallbacks(ag *core.Agent, runner *bot.Runner, sessState *botSessionState) {
	ag.OnMessageAppended = func(msg provider.Message) {
		if runner != nil && runner.BtwActive() {
			return
		}
		if s := sessState.get(); s != nil {
			_ = s.AppendMessage(msg)
		}
	}
	ag.OnUsage = func(u provider.Usage) {
		if runner != nil && runner.BtwActive() {
			return
		}
		if s := sessState.get(); s != nil {
			_ = s.AppendUsage(u, u)
		}
	}
	ag.OnTranscriptCompacted = func(msgs []provider.Message) {
		if runner != nil && runner.BtwActive() {
			return
		}
		if s := sessState.get(); s != nil {
			_ = s.AppendCompaction(msgs)
		}
	}
}

// persistBotModel saves the bot's provider/model to config.json so the
// next bare `zot telegram-bot start` (and the TUI) reuse them. Failures are
// ignored — the bot must not die over a config write.
func persistBotModel(providerName, model string) {
	if providerName == "" || model == "" {
		return
	}
	c, err := LoadConfig()
	if err != nil {
		return
	}
	if c.Provider == providerName && c.Model == model {
		return
	}
	c.Provider = providerName
	c.Model = model
	_ = SaveConfig(c)
}

func botSwitchModel(runner *bot.Runner, args *Args, prov, model string, sessState *botSessionState) error {
	m, err := provider.FindModel(prov, model)
	if err != nil {
		return err
	}
	newArgs := *args
	newArgs.Provider = m.Provider
	newArgs.Model = m.ID
	next, err := Resolve(newArgs, true)
	if err != nil {
		return err
	}
	ag := runner.CurrentAgent()
	ag.Client = next.NewClient()
	ag.Model = next.Model
	ag.MaxTokens = next.MaxOutput
	ag.SetServiceTier(provider.ServiceTierAuto)
	args.Provider = m.Provider
	args.Model = m.ID
	persistBotModel(next.Provider, next.Model)
	runner.UpdateRuntimeConfig(next.Provider, next.Model, next.AuthMethod, next.CWD)
	if s := sessState.get(); s != nil {
		_ = s.UpdateModel(next.Provider, next.Model)
	}
	return nil
}

func botSwitchSession(runner *bot.Runner, path string, sessState *botSessionState) error {
	s, msgs, err := core.OpenSession(path)
	if err != nil {
		return err
	}
	ag := runner.CurrentAgent()
	sessState.closeCurrent()
	ag.SetMessages(msgs)
	bindAgentSession(ag, s)
	sessState.set(s)
	return nil
}

func botNewSession(runner *bot.Runner, version string, sessState *botSessionState) error {
	prov, model, _, cwd := runner.RuntimeConfig()
	ag := runner.CurrentAgent()
	s, err := core.NewSession(ZotHome(), cwd, prov, model, version)
	if err != nil {
		return err
	}
	sessState.closeCurrent()
	ag.SetMessages(nil)
	ag.SetServiceTier(provider.ServiceTierAuto)
	bindAgentSession(ag, s)
	sessState.set(s)
	return nil
}

func botLogout(runner *bot.Runner, target string) (string, error) {
	mgr := auth.NewManager(AuthStoreFor())
	store := mgr.Store()
	if store == nil {
		return "", fmt.Errorf("auth store is not available")
	}
	creds, err := store.Load()
	if err != nil {
		return "", fmt.Errorf("read auth store: %w", err)
	}
	baseProviders := []string{"anthropic", "openai", "openai-codex", "kimi", "google", "github-copilot"}
	if target == "" {
		var have []string
		for _, p := range append(append([]string{}, baseProviders...), auth.APIKeyProviders()...) {
			if creds.Has(p) && !slices.Contains(have, p) {
				have = append(have, p)
			}
		}
		for p := range creds.AdditionalAPIKeyCreds {
			if !slices.Contains(have, p) {
				have = append(have, p)
			}
		}
		slices.Sort(have)
		if len(have) == 0 {
			return "tidak ada provider yang login.", nil
		}
		return "provider yang login: " + strings.Join(have, ", ") + ".\nPakai /logout <provider> atau /logout all.", nil
	}
	var providers []string
	switch target {
	case "all":
		providers = append(append([]string{}, baseProviders...), auth.APIKeyProviders()...)
		for p := range creds.AdditionalAPIKeyCreds {
			if !slices.Contains(providers, p) {
				providers = append(providers, p)
			}
		}
		slices.Sort(providers)
		providers = slices.Compact(providers)
	case "anthropic", "openai", "openai-codex", "kimi", "google", "github-copilot":
		providers = []string{target}
	default:
		if !creds.Has(target) && !slices.Contains(auth.APIKeyProviders(), target) {
			return "", fmt.Errorf("unknown provider: %s", target)
		}
		providers = []string{target}
	}
	var errs []string
	_, currentProvider, _, _ := runner.RuntimeConfig()
	clearedCurrent := false
	for _, p := range providers {
		var err error
		switch p {
		case "openai":
			err = store.ClearAPIKey("openai")
		case "openai-codex":
			err = store.ClearOAuth("openai")
		default:
			err = store.Clear(p)
		}
		if err != nil {
			errs = append(errs, p+": "+err.Error())
			continue
		}
		if p == currentProvider {
			clearedCurrent = true
		}
	}
	if len(errs) > 0 {
		return "", fmt.Errorf("logout errors: %s", strings.Join(errs, "; "))
	}
	if clearedCurrent {
		return "logged out dari " + strings.Join(providers, ", ") + ". Turn berikutnya akan gagal sampai login lagi dari VPS.", nil
	}
	return "logged out dari " + strings.Join(providers, ", ") + ".", nil
}

func botChangeCWD(runner *bot.Runner, args *Args, path string, version string, sessState *botSessionState, sandboxState *botSandboxState) error {
	if path == "" {
		return fmt.Errorf("empty path")
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return fmt.Errorf("cannot expand ~: %v", herr)
		}
		if path == "~" {
			path = home
		} else {
			path = filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) {
		_, _, _, cwd := runner.RuntimeConfig()
		path = filepath.Join(cwd, path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", absPath)
	}

	oldAgent := runner.CurrentAgent()
	if oldAgent == nil {
		return fmt.Errorf("no agent running")
	}

	wasJailed := false
	if sb := sandboxState.get(); sb != nil {
		wasJailed = sb.Locked()
	}

	newArgs := *args
	newArgs.CWD = absPath
	next, err := Resolve(newArgs, true)
	if err != nil {
		return fmt.Errorf("rebuild agent: %v", err)
	}
	if wasJailed && next.Sandbox != nil {
		next.Sandbox.Lock()
	}

	newAgent := next.NewAgent()
	newAgent.Reasoning = oldAgent.Reasoning
	newAgent.SetServiceTier(oldAgent.ServiceTier())
	bindBotSessionCallbacks(newAgent, runner, sessState)

	s, err := core.NewSession(ZotHome(), absPath, next.Provider, next.Model, version)
	if err != nil {
		return fmt.Errorf("open session: %v", err)
	}

	sessState.closeCurrent()
	bindAgentSession(newAgent, s)
	sessState.set(s)
	runner.SwapAgent(newAgent)
	runner.UpdateRuntimeConfig(next.Provider, next.Model, next.AuthMethod, next.CWD)
	sandboxState.set(next.Sandbox)
	args.CWD = absPath
	return nil
}
