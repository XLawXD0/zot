package bot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
	"github.com/patriceckhart/zot/packages/provider/auth"
)

// stderr is a tiny hook so tests can redirect bot logging.
var stderr = func() io.Writer { return os.Stderr }

// Config holds runner-level settings that are protocol-independent.
type Config struct {
	ZotHome      string
	Provider     string
	Model        string
	AuthMethod   string
	CWD          string
	RefreshCreds func() error

	SwitchModel        func(provider, model string) error
	SwitchSession      func(path string) error
	NewSession         func() error
	CurrentSessionPath func() string
	Logout             func(target string) (string, error)
	ChangeCWD          func(path string) error
	ListSkills         func() []string
	SetJail            func(locked bool) error
	JailState          func() (locked bool, root string)
}

// queuedTurn is an inbound message waiting to become a prompt.
type queuedTurn struct {
	channelID string
	messageID string
	prompt    string
	images    []provider.ImageBlock
	btw       bool
}

type modelChoice struct {
	Provider string
	ID       string
	Tier     string
}

// pendingAddProvider tracks an /addprovider step-up flow: the bot asked for
// a link and key (custom provider) or just a key (builtin provider) and the
// next plain message in the channel is consumed as the answer instead of
// becoming a prompt. name is empty for a brand-new provider.
type pendingAddProvider struct {
	name    string
	builtin bool
	baseURL string
}

// Runner is the protocol-agnostic bot engine.  It owns the turn queue,
// dispatches prompts to the agent, and streams replies back through
// the BotAdapter.
type Runner struct {
	agent   *core.Agent
	adapter BotAdapter
	cfg     Config

	mu           sync.Mutex
	busy         bool
	activeCtx    context.CancelFunc
	queue        []queuedTurn
	lastCtxInput int
	runCtx       context.Context // set at Run entry; used by goroutines

	btwActive bool

	lastModels    map[string][]modelChoice
	lastSessions  map[string][]string
	lastTurns     map[string][]string
	lastReasoning map[string][]string
	lastTiers     map[string][]string

	modelPages      map[string]int
	pendingProvider map[string]pendingAddProvider
}

// NewRunner creates a Runner wired to the given adapter and agent.
func NewRunner(adapter BotAdapter, agent *core.Agent, cfg Config) *Runner {
	return &Runner{
		agent:           agent,
		adapter:         adapter,
		cfg:             cfg,
		lastModels:      map[string][]modelChoice{},
		lastSessions:    map[string][]string{},
		lastTurns:       map[string][]string{},
		lastReasoning:   map[string][]string{},
		lastTiers:       map[string][]string{},
		modelPages:      map[string]int{},
		pendingProvider: map[string]pendingAddProvider{},
	}
}

// UpdateRuntimeConfig updates provider/model/auth/cwd at runtime (e.g. after
// credential refresh).  This is thread-safe.
func (r *Runner) UpdateRuntimeConfig(provider, model, authMethod, cwd string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg.Provider = provider
	r.cfg.Model = model
	r.cfg.AuthMethod = authMethod
	r.cfg.CWD = cwd
}

func (r *Runner) CurrentAgent() *core.Agent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agent
}

func (r *Runner) SwapAgent(ag *core.Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agent = ag
}

func (r *Runner) RuntimeConfig() (provider, model, authMethod, cwd string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Provider, r.cfg.Model, r.cfg.AuthMethod, r.cfg.CWD
}

func (r *Runner) BtwActive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.btwActive
}

func (r *Runner) setBtw(active bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.btwActive = active
}

func (r *Runner) isBusy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.busy
}

func (r *Runner) requireIdle(msg InboundMessage) bool {
	if r.isBusy() {
		r.reply(msg.ChannelID, msg.MessageID, "tunggu turn yang sedang jalan selesai dulu.")
		return false
	}
	return true
}

func (r *Runner) reply(channelID, messageID, text string) {
	_ = r.adapter.Send(context.Background(), channelID, text, SendOptions{ReplyToMessageID: messageID})
}

// Run starts the adapter's polling loop and blocks until ctx cancels.
func (r *Runner) Run(ctx context.Context) error {
	r.mu.Lock()
	r.runCtx = ctx
	r.mu.Unlock()

	return r.adapter.Run(ctx, r.handleMessage, r.handleCommand)
}

// handleMessage is called by the adapter for every normal inbound message.
func (r *Runner) handleMessage(msg InboundMessage) {
	if r.consumePendingAddProvider(msg) {
		return
	}
	r.queuePrompt(msg.ChannelID, msg.MessageID, msg.Text, msg.Images, false)
}

func (r *Runner) queuePrompt(channelID, messageID, prompt string, images []provider.ImageBlock, btw bool) {
	if prompt == "" && len(images) == 0 {
		return
	}
	r.mu.Lock()
	r.queue = append(r.queue, queuedTurn{
		channelID: channelID,
		messageID: messageID,
		prompt:    prompt,
		images:    images,
		btw:       btw,
	})
	idle := !r.busy
	if idle {
		r.busy = true
	}
	position := len(r.queue)
	r.mu.Unlock()
	if idle {
		go r.drainQueue()
	} else if !btw {
		r.reply(channelID, messageID, fmt.Sprintf("⏳ masuk antrean (#%d) — /queue untuk lihat, naikkan, atau hapus.", position))
	}
}

// handleCommand is called by the adapter for built-in commands.
func (r *Runner) handleCommand(cmd Command, msg InboundMessage) {
	r.clearPendingAddProvider(msg.ChannelID)
	_, args, _ := ParseCommandArgs(msg.Text)
	r.dispatchCommand(cmd, args, msg)
}

func (r *Runner) dispatchCommand(cmd Command, args []string, msg InboundMessage) {
	switch cmd {
	case CmdStart:
		r.sendStartPanel(msg.ChannelID)
	case CmdHelp:
		r.sendHelp(msg.ChannelID, msg.MessageID)
	case CmdQueue:
		r.sendQueue(msg.ChannelID)
	case CmdMenu:
		r.sendMenu(msg.ChannelID)
	case CmdStatus:
		r.sendStatus(msg.ChannelID, msg.MessageID)
	case CmdStop:
		r.cancelActiveTurn(msg.ChannelID, msg.MessageID)
	case CmdModel:
		r.cmdModel(args, msg)
	case CmdSessions:
		r.cmdSessions(args, msg)
	case CmdRename:
		r.cmdRename(args, msg)
	case CmdAddProvider:
		r.cmdAddProvider(args, msg)
	case CmdAddModel:
		r.cmdAddModel(args, msg)
	case CmdNew:
		r.cmdNew(msg)
	case CmdSession:
		r.cmdSession(args, msg)
	case CmdClear:
		r.cmdClear(msg)
	case CmdCompact:
		r.cmdCompact(msg)
	case CmdStudy:
		r.cmdStudy(args, msg)
	case CmdReasoning:
		r.cmdReasoning(args, msg)
	case CmdFast:
		r.cmdFast(args, msg)
	case CmdJail:
		r.cmdJail(true, msg)
	case CmdUnjail:
		r.cmdJail(false, msg)
	case CmdJump:
		r.cmdJump(args, msg)
	case CmdBtw:
		r.cmdBtw(args, msg)
	case CmdSettings:
		r.cmdSettings(msg)
	case CmdLogout:
		r.cmdLogout(args, msg)
	case CmdReloadExt:
		r.reply(msg.ChannelID, msg.MessageID, "reload-ext tidak tersedia di mode bot — extension dimuat saat daemon start. Restart daemon dari VPS untuk memuat ulang extension.")
	case CmdSkills:
		r.cmdSkills(msg)
	case CmdTelegram:
		r.reply(msg.ChannelID, msg.MessageID, "telegram bridge hanya bisa diatur dari VPS (/telegram di TUI). Bot ini sudah terhubung.")
	case CmdExit:
		r.reply(msg.ChannelID, msg.MessageID, "/exit tidak tersedia di mode bot — watchdog akan menyalakan lagi daemonnya. Matikan bot dengan `zot telegram-bot stop` di VPS.")
	case CmdLogin:
		r.reply(msg.ChannelID, msg.MessageID, "login tidak bisa lewat chat — API key akan nyangkut di riwayat. Login tetap dari VPS (`zot` lalu /login).")
	case CmdLlama:
		r.reply(msg.ChannelID, msg.MessageID, "llama.cpp tidak terkonfigurasi di server ini, jadi /llama tidak tersedia.")
	case CmdSwarm:
		r.reply(msg.ChannelID, msg.MessageID, "swarm butuh supervisor TUI untuk agen latar — daemon tidak punya itu.")
	case CmdCallback:
		r.handleCallback(msg)
	}
}

func (r *Runner) handleCallback(msg InboundMessage) {
	data := msg.Text
	if strings.HasPrefix(data, "c:") {
		r.clearPendingAddProvider(msg.ChannelID)
		cmd, _, ok := ParseCommandArgs(strings.TrimPrefix(data, "c:"))
		if !ok {
			return
		}
		r.dispatchCommand(cmd, nil, msg)
		return
	}
	if strings.HasPrefix(data, "q:") {
		r.callbackQueue(msg, strings.TrimPrefix(data, "q:"))
		return
	}
	if strings.HasPrefix(data, "a:") {
		r.callbackAddProvider(msg, strings.TrimPrefix(data, "a:"))
		return
	}
	r.clearPendingAddProvider(msg.ChannelID)
	kind, idx, ok := parseCallbackIndex(data)
	if !ok {
		return
	}
	switch kind {
	case "m":
		r.callbackModel(msg, idx)
	case "p":
		r.callbackModelPage(msg, idx)
	case "s":
		r.callbackSession(msg, idx)
	case "j":
		r.callbackJump(msg, idx)
	case "r":
		r.callbackReasoning(msg, idx)
	case "f":
		r.callbackFast(msg, idx)
	}
}

func parseCallbackIndex(data string) (string, int, bool) {
	if len(data) < 3 || data[1] != ':' {
		return "", 0, false
	}
	n, err := strconv.Atoi(data[2:])
	if err != nil || n < 1 {
		return "", 0, false
	}
	return data[:1], n, true
}

const stalePickerText = "daftar sudah kedaluwarsa, kirim command-nya lagi."

func (r *Runner) editPicker(msg InboundMessage, text string) {
	id, err := strconv.Atoi(msg.MessageID)
	if err == nil && id != 0 {
		if ms, ok := r.adapter.(menuSender); ok {
			if err := ms.EditMenu(context.Background(), msg.ChannelID, id, text, nil, 1); err == nil {
				return
			}
		}
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

// drainQueue runs queued turns one at a time until the queue is empty.
func (r *Runner) drainQueue() {
	r.mu.Lock()
	parent := r.runCtx
	r.mu.Unlock()

	for {
		r.mu.Lock()
		if len(r.queue) == 0 {
			r.busy = false
			r.activeCtx = nil
			r.mu.Unlock()
			return
		}
		t := r.queue[0]
		r.queue = r.queue[1:]
		turnCtx, cancel := context.WithCancel(parent)
		r.activeCtx = cancel
		r.mu.Unlock()

		if r.cfg.RefreshCreds != nil {
			if err := r.cfg.RefreshCreds(); err != nil {
				fmt.Fprintln(stderr(), "bot: refresh creds:", err)
			}
		}

		r.runTurn(turnCtx, t)
		cancel()
	}
}

type progressEditor interface {
	SendWithID(ctx context.Context, channelID, text string, opts SendOptions) (int, error)
	Edit(ctx context.Context, channelID string, messageID int, text string) error
}

// runTurn sends the queued prompt to the agent and streams the reply.
func (r *Runner) runTurn(ctx context.Context, t queuedTurn) {
	ag := r.CurrentAgent()
	stopWorking := r.adapter.IndicateWorking(ctx, t.channelID)
	defer stopWorking()

	if t.btw {
		saved := ag.Messages()
		r.setBtw(true)
		defer func() {
			ag.SetMessages(saved)
			r.setBtw(false)
		}()
	}

	var replyBuilder strings.Builder
	var lastAssistantText string
	var turnErr error

	var editor progressEditor
	var progressMsgID int
	// The progress message is only a status line (working/done)
	// plus the streaming text preview. Tool activity is NOT listed
	// here: every tool gets its own card/message, one by one,
	// like the terminal transcript.
	progressStatus := "⏳ working…"
	var lastProgressSent string
	var lastProgressEdit time.Time
	if ed, ok := r.adapter.(progressEditor); ok {
		if id, err := ed.SendWithID(context.Background(), t.channelID, progressStatus, SendOptions{}); err == nil && id != 0 {
			editor = ed
			progressMsgID = id
			lastProgressSent = progressStatus
		}
	}
	progressText := func() string {
		text := progressStatus
		if preview := strings.TrimSpace(replyBuilder.String()); preview != "" {
			if runes := []rune(preview); len(runes) > 600 {
				preview = "…" + string(runes[len(runes)-600:])
			}
			text += "\n\n" + preview
		}
		return text
	}
	updateProgress := func() {
		if editor == nil || progressMsgID == 0 {
			return
		}
		if time.Since(lastProgressEdit) < time.Second {
			return
		}
		text := progressText()
		if text == lastProgressSent {
			return
		}
		if err := editor.Edit(context.Background(), t.channelID, progressMsgID, text); err != nil {
			fmt.Fprintln(stderr(), "bot: edit progress:", err)
			return
		}
		lastProgressEdit = time.Now()
		lastProgressSent = text
	}

	sink := func(ev core.AgentEvent) {
		switch e := ev.(type) {
		case core.EvTextDelta:
			replyBuilder.WriteString(e.Delta)
			updateProgress()
		case core.EvUsage:
			r.mu.Lock()
			if !e.Auxiliary && e.Usage.InputTokens > 0 {
				r.lastCtxInput = e.Usage.InputTokens + e.Usage.CacheReadTokens + e.Usage.CacheWriteTokens
			}
			r.mu.Unlock()
		case core.EvAssistantMessage:
			var sb strings.Builder
			for _, c := range e.Message.Content {
				if tb, ok := c.(provider.TextBlock); ok {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(tb.Text)
				}
			}
			if sb.Len() > 0 {
				lastAssistantText = sb.String()
			}
			replyBuilder.Reset()
		case core.EvToolCall:
			// No activity list: every tool gets its own card
			// message when it finishes (EvToolResult below),
			// one by one like the terminal.
		case core.EvToolResult:
			// Every finished tool call gets its own rich
			// markdown card (name, argument, preview, ✓/❌),
			// one message per tool like the terminal.
			if card := toolCardMarkdown(e); card != "" {
				_ = r.adapter.Send(context.Background(), t.channelID, card, SendOptions{Markdown: true, ToolCard: true})
			}
			switch e.Status {
			case "failed", "timed_out", "blocked", "cancelled":
				if toolCardMarkdown(e) == "" {
					_ = r.adapter.Send(context.Background(), t.channelID, "❌ "+e.Name+": "+e.Status, SendOptions{})
				}
			}
		case core.EvTurnEnd:
			if e.Err != nil {
				turnErr = e.Err
			}
		}
	}

	if err := ag.Prompt(ctx, t.prompt, t.images, sink); err != nil {
		turnErr = err
	}

	if editor != nil && progressMsgID != 0 {
		if turnErr != nil {
			progressStatus = "❌ error: " + turnErr.Error()
		} else {
			progressStatus = "✅ done"
		}
		_ = editor.Edit(context.Background(), t.channelID, progressMsgID, progressStatus)
	}

	reply := strings.TrimSpace(lastAssistantText)
	if reply == "" {
		reply = strings.TrimSpace(replyBuilder.String())
	}
	if turnErr != nil && ctx.Err() == nil {
		reply = "error: " + turnErr.Error()
	}
	if reply == "" {
		reply = "(no reply)"
	}

	// Adapter.Send is responsible for chunking to protocol limits.
	if err := r.adapter.Send(context.Background(), t.channelID, reply, SendOptions{Markdown: true}); err != nil {
		fmt.Fprintln(stderr(), "bot: send reply:", err)
	}
}

// cancelActiveTurn aborts the currently running turn, if any.
func (r *Runner) cancelActiveTurn(channelID, messageID string) {
	r.mu.Lock()
	cancel := r.activeCtx
	r.mu.Unlock()

	opts := SendOptions{ReplyToMessageID: messageID}
	if cancel != nil {
		cancel()
		_ = r.adapter.Send(context.Background(), channelID, "cancelled the current turn.", opts)
	} else {
		_ = r.adapter.Send(context.Background(), channelID, "nothing running.", opts)
	}
}

// sendStatus describes agent state to the user.
func (r *Runner) sendStatus(channelID, messageID string) {
	r.mu.Lock()
	busy := r.busy
	queued := len(r.queue)
	ctxUsed := r.lastCtxInput
	providerName := r.cfg.Provider
	model := r.cfg.Model
	authMethod := r.cfg.AuthMethod
	cwd := r.cfg.CWD
	r.mu.Unlock()

	ctxMax := 0
	if m, err := provider.FindModel(providerName, model); err == nil {
		ctxMax = m.ContextWindow
	}

	status := FormatStatus(StatusSnapshot{
		Provider:     providerName,
		Model:        model,
		CWD:          cwd,
		Usage:        r.CurrentAgent().Cost(),
		Subscription: authMethod == "oauth",
		ContextUsed:  ctxUsed,
		ContextMax:   ctxMax,
		Busy:         busy,
		Queued:       queued,
	})

	if extra := r.adapter.StatusText(); extra != "" {
		status += "\n" + extra
	}

	_ = r.adapter.Send(context.Background(), channelID, status, SendOptions{ReplyToMessageID: messageID})
}

type MenuButton struct {
	Text string
	Data string
}

type menuSender interface {
	SendMenu(ctx context.Context, channelID, text string, buttons []MenuButton, columns int) (int, error)
	EditMenu(ctx context.Context, channelID string, messageID int, text string, buttons []MenuButton, columns int) error
}

func menuButtons() []MenuButton {
	return []MenuButton{
		{Text: "🤖 Model", Data: "c:/model"},
		{Text: "🗂 Sessions", Data: "c:/sessions"},
		{Text: "✨ New", Data: "c:/new"},
		{Text: "🗜 Compact", Data: "c:/compact"},
		{Text: "🧹 Clear", Data: "c:/clear"},
		{Text: "📖 Study", Data: "c:/study"},
		{Text: "🧩 Skills", Data: "c:/skills"},
		{Text: "⚙️ Settings", Data: "c:/settings"},
		{Text: "🧠 Reasoning", Data: "c:/reasoning"},
		{Text: "📥 Queue", Data: "c:/queue"},
		{Text: "📊 Status", Data: "c:/status"},
		{Text: "⏹ Stop", Data: "c:/stop"},
	}
}

func (r *Runner) statusSnapshot() StatusSnapshot {
	r.mu.Lock()
	snap := StatusSnapshot{
		Provider: r.cfg.Provider, Model: r.cfg.Model, CWD: r.cfg.CWD,
		Busy: r.busy, Queued: len(r.queue), ContextUsed: r.lastCtxInput,
		Subscription: r.cfg.AuthMethod == "oauth",
	}
	r.mu.Unlock()
	if m, err := provider.FindModel(snap.Provider, snap.Model); err == nil {
		snap.ContextMax = m.ContextWindow
	}
	if ag := r.CurrentAgent(); ag != nil {
		snap.Usage = ag.Cost()
	}
	return snap
}

// sendStartPanel is the operator panel: live status plus inline
// controls, instead of a wall of help text.
func (r *Runner) sendStartPanel(channelID string) {
	text := "🎛 zot operator\n" + FormatStatus(r.statusSnapshot()) +
		"\n\nkirim pesan apa saja untuk mulai, atau pilih kontrol:"
	if ms, ok := r.adapter.(menuSender); ok {
		_, _ = ms.SendMenu(context.Background(), channelID, text, menuButtons(), 2)
		return
	}
	r.reply(channelID, "", text+"\n/model, /sessions, /reasoning, /queue, /settings, /status, /stop")
}

func (r *Runner) sendQueue(channelID string) {
	r.mu.Lock()
	items := append([]queuedTurn(nil), r.queue...)
	busy := r.busy
	r.mu.Unlock()
	if len(items) == 0 {
		state := "idle"
		if busy {
			state = "working"
		}
		r.reply(channelID, "", "📥 antrean kosong — agent "+state+".")
		return
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("📥 antrean (%d):", len(items)))
	var buttons []MenuButton
	for i, t := range items {
		prompt := strings.Join(strings.Fields(t.prompt), " ")
		if runes := []rune(prompt); len(runes) > 60 {
			prompt = string(runes[:60]) + "…"
		}
		b.WriteString(fmt.Sprintf("\n%d. %s", i+1, prompt))
		buttons = append(buttons,
			MenuButton{Text: fmt.Sprintf("⬆️ %d", i+1), Data: fmt.Sprintf("q:up:%d", i+1)},
			MenuButton{Text: fmt.Sprintf("🗑 %d", i+1), Data: fmt.Sprintf("q:del:%d", i+1)})
	}
	if ms, ok := r.adapter.(menuSender); ok {
		_, _ = ms.SendMenu(context.Background(), channelID, b.String(), buttons, 2)
		return
	}
	r.reply(channelID, "", b.String())
}

func (r *Runner) callbackQueue(msg InboundMessage, data string) {
	action, num, ok := strings.Cut(data, ":")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n < 1 {
		return
	}
	r.mu.Lock()
	idx := n - 1
	changed := false
	if idx < len(r.queue) {
		switch action {
		case "del":
			r.queue = append(r.queue[:idx], r.queue[idx+1:]...)
			changed = true
		case "up":
			if idx > 0 {
				item := r.queue[idx]
				r.queue = append(r.queue[:idx], r.queue[idx+1:]...)
				r.queue = append([]queuedTurn{item}, r.queue...)
				changed = true
			}
		}
	}
	r.mu.Unlock()
	if changed {
		r.sendQueue(msg.ChannelID)
	} else {
		r.reply(msg.ChannelID, msg.MessageID, stalePickerText)
	}
}

func (r *Runner) sendMenu(channelID string) {
	if ms, ok := r.adapter.(menuSender); ok {
		_, _ = ms.SendMenu(context.Background(), channelID, "🎛 "+FormatStatus(r.statusSnapshot())+"\n\nPilih command:", menuButtons(), 2)
		return
	}
	r.reply(channelID, "", "menu (tombol tidak didukung adapter ini):\n/model, /sessions, /new, /compact, /clear, /study, /skills, /settings, /status, /stop")
}

func (r *Runner) sendHelp(channelID, messageID string) {
	text := `kirim pesan apa saja dan saya teruskan ke zot. lampirkan gambar dan saya teruskan ke model.

/menu — menu tombol
/model [id] — semua model (semua provider), tombol next/prev
/sessions [n] — daftar / pindah sesi
/rename <nomor> <nama baru> — ganti nama sesi
/addprovider — tambah provider; yang sudah tersimpan cukup ketuk untuk lihat status
/addmodel <provider> <id...> — tambah ID model yang endpoint tidak daftarkan
/new — sesi baru
/session — info sesi aktif
/clear — bersihkan transkrip
/compact — ringkas transkrip
/study [path] — baca semua file di direktori
/reasoning [level] — atur level reasoning
/fast [on|off|ultrafast] — mode cepat
/jail — kunci tool ke direktori ini
/unjail — buka kunci tool
/jump [n|teks] — kirim ulang turn lama
/btw <teks> — tanya sampingan (tidak masuk sesi)
/settings — lihat pengaturan
/skills — daftar skill
/logout [provider|all] — hapus kredensial
/status — status agent
/stop — hentikan turn yang sedang jalan`
	if ms, ok := r.adapter.(menuSender); ok {
		_, _ = ms.SendMenu(context.Background(), channelID, text, []MenuButton{{Text: "📋 Buka menu", Data: "c:/menu"}}, 1)
		return
	}
	_ = r.adapter.Send(context.Background(), channelID, text, SendOptions{ReplyToMessageID: messageID})
}

func (r *Runner) setLastModels(channelID string, list []modelChoice) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastModels[channelID] = list
}

func (r *Runner) takeLastModels(channelID string) []modelChoice {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lastModels[channelID]
	delete(r.lastModels, channelID)
	return list
}

func (r *Runner) peekLastModels(channelID string) []modelChoice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastModels[channelID]
}

func (r *Runner) clearModelPicker(channelID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.lastModels, channelID)
	delete(r.modelPages, channelID)
}

func (r *Runner) setModelPage(channelID string, page int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelPages[channelID] = page
}

func (r *Runner) setLastSessions(channelID string, list []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSessions[channelID] = list
}

func (r *Runner) takeLastSessions(channelID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lastSessions[channelID]
	delete(r.lastSessions, channelID)
	return list
}

func (r *Runner) setLastTurns(channelID string, list []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastTurns[channelID] = list
}

func (r *Runner) takeLastTurns(channelID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lastTurns[channelID]
	delete(r.lastTurns, channelID)
	return list
}

func (r *Runner) setLastReasoning(channelID string, list []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastReasoning[channelID] = list
}

func (r *Runner) takeLastReasoning(channelID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lastReasoning[channelID]
	delete(r.lastReasoning, channelID)
	return list
}

func (r *Runner) setLastTiers(channelID string, list []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastTiers[channelID] = list
}

func (r *Runner) takeLastTiers(channelID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lastTiers[channelID]
	delete(r.lastTiers, channelID)
	return list
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (r *Runner) cmdModel(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendModelPicker(msg)
		return
	}
	if !r.requireIdle(msg) {
		return
	}
	text, err := r.switchModelByID(args[0])
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal ganti model: "+err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

func (r *Runner) switchModelByID(arg string) (string, error) {
	if r.cfg.SwitchModel == nil {
		return "", fmt.Errorf("ganti model tidak tersedia di mode ini")
	}
	m, err := provider.FindModel("", arg)
	if err != nil && strings.Contains(arg, "/") {
		if i := strings.Index(arg, "/"); i > 0 {
			m, err = provider.FindModel(arg[:i], arg[i+1:])
		}
	}
	if err != nil {
		return "", err
	}
	if err := r.cfg.SwitchModel(m.Provider, m.ID); err != nil {
		return "", err
	}
	return "model: " + m.ID + " (" + m.Provider + ")", nil
}

func (r *Runner) sendModelPicker(msg InboundMessage) {
	list := r.allAvailableModels()
	if len(list) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "tidak ada model dari provider yang terpasang. Tambah dulu dengan /addprovider.")
		return
	}
	r.setLastModels(msg.ChannelID, list)
	r.setModelPage(msg.ChannelID, 0)
	if ms, ok := r.adapter.(menuSender); ok {
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, r.modelPickerText(list, 0), r.modelPageButtons(list, 0), 1); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim daftar model: "+err.Error())
		}
		return
	}
	prov, current, _, _ := r.RuntimeConfig()
	var sb strings.Builder
	sb.WriteString("model (semua provider, saat ini: " + prov + "/" + current + "):\n")
	const maxShow = 30
	for i, m := range list {
		if i >= maxShow {
			sb.WriteString("...dan " + strconv.Itoa(len(list)-maxShow) + " lagi — pakai /model <provider>/<id> untuk yang lain.\n")
			break
		}
		label := m.Provider + "/" + m.ID
		if m.Tier != "" {
			label += " [" + m.Tier + "]"
		}
		mark := ""
		if m.Provider == prov && m.ID == current {
			mark = " ★"
		}
		sb.WriteString("- " + label + mark + "\n")
	}
	sb.WriteString("ganti dengan /model <provider>/<id>")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

// allAvailableModels returns every model from every configured provider,
// sorted by provider then id so paging rebuilds the same order. A provider
// counts as configured when it is a user provider in models.json, the
// current provider, has a key in auth.json, or has an API key env var.
func (r *Runner) allAvailableModels() []modelChoice {
	configured := map[string]bool{}
	for name := range provider.CustomProviders() {
		configured[name] = true
	}
	if prov, _, _, _ := r.RuntimeConfig(); prov != "" {
		configured[prov] = true
	}
	if r.cfg.ZotHome != "" {
		if creds, err := auth.NewStore(filepath.Join(r.cfg.ZotHome, "auth.json")).Load(); err == nil {
			for name := range creds.AdditionalAPIKeyCreds {
				if creds.AdditionalAPIKeyCreds[name].APIKey != "" {
					configured[name] = true
				}
			}
			if creds.Anthropic.APIKey != "" || creds.Anthropic.OAuth != nil {
				configured["anthropic"] = true
			}
			if creds.OpenAI.APIKey != "" || creds.OpenAI.OAuth != nil {
				configured["openai"] = true
			}
			if creds.Kimi.APIKey != "" {
				configured["kimi"] = true
			}
			if creds.Google.APIKey != "" || creds.Google.OAuth != nil {
				configured["google"] = true
			}
			if creds.DeepSeek.APIKey != "" {
				configured["deepseek"] = true
			}
			if creds.GithubCopilot.APIKey != "" || creds.GithubCopilot.OAuth != nil {
				configured["github-copilot"] = true
			}
		}
	}
	all := provider.Active()
	for _, m := range all {
		if !configured[m.Provider] && os.Getenv(apiKeyEnvVar(m.Provider)) != "" {
			configured[m.Provider] = true
		}
	}
	var out []modelChoice
	for _, m := range all {
		if !configured[m.Provider] {
			continue
		}
		out = append(out, modelChoice{Provider: m.Provider, ID: m.ID, Tier: knownModelTier(m.Provider, m.ID)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func apiKeyEnvVar(name string) string {
	if name == "google" {
		if os.Getenv("GEMINI_API_KEY") != "" {
			return "GEMINI_API_KEY"
		}
		return "GOOGLE_API_KEY"
	}
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_API_KEY"
}

const modelPageSize = 10

func (r *Runner) modelPickerText(list []modelChoice, page int) string {
	prov, current, _, _ := r.RuntimeConfig()
	pages := (len(list) + modelPageSize - 1) / modelPageSize
	if pages < 1 {
		pages = 1
	}
	text := "Pilih model (semua provider, hal. " + strconv.Itoa(page+1) + "/" + strconv.Itoa(pages) + ", saat ini: " + prov + "/" + current + "):"
	for _, m := range list {
		if m.Tier != "" {
			text += "\n[S/A/B/C] = tier."
			break
		}
	}
	return text
}

func (r *Runner) modelPageButtons(list []modelChoice, page int) []MenuButton {
	prov, current, _, _ := r.RuntimeConfig()
	start := page * modelPageSize
	if start > len(list) {
		start = 0
	}
	end := start + modelPageSize
	if end > len(list) {
		end = len(list)
	}
	buttons := []MenuButton{}
	for i := start; i < end; i++ {
		label := list[i].Provider + "/" + list[i].ID
		if list[i].Tier != "" {
			label += " [" + list[i].Tier + "]"
		}
		label = truncateRunes(label, 40)
		if list[i].Provider == prov && list[i].ID == current {
			label += " ★"
		}
		buttons = append(buttons, MenuButton{Text: label, Data: "m:" + strconv.Itoa(i+1)})
	}
	pages := (len(list) + modelPageSize - 1) / modelPageSize
	if page > 0 {
		buttons = append(buttons, MenuButton{Text: "◀ Sebelumnya", Data: "p:" + strconv.Itoa(page)})
	}
	if page+1 < pages {
		buttons = append(buttons, MenuButton{Text: "Berikutnya ▶", Data: "p:" + strconv.Itoa(page+2)})
	}
	return buttons
}

func (r *Runner) callbackModelPage(msg InboundMessage, n int) {
	list := r.peekLastModels(msg.ChannelID)
	if len(list) == 0 {
		r.editPicker(msg, stalePickerText)
		return
	}
	pages := (len(list) + modelPageSize - 1) / modelPageSize
	page := n - 1
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	r.setModelPage(msg.ChannelID, page)
	ms, ok := r.adapter.(menuSender)
	if !ok {
		r.reply(msg.ChannelID, msg.MessageID, r.modelPickerText(list, page)+"\n/model untuk buka lagi.")
		return
	}
	id, err := strconv.Atoi(msg.MessageID)
	if err != nil || id == 0 {
		r.reply(msg.ChannelID, msg.MessageID, r.modelPickerText(list, page)+"\n/model untuk buka lagi.")
		return
	}
	if err := ms.EditMenu(context.Background(), msg.ChannelID, id, r.modelPickerText(list, page), r.modelPageButtons(list, page), 1); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, r.modelPickerText(list, page)+"\n/model untuk buka lagi.")
	}
}

func (r *Runner) callbackModel(msg InboundMessage, idx int) {
	choices := r.takeLastModels(msg.ChannelID)
	r.clearModelPicker(msg.ChannelID)
	if idx > len(choices) {
		r.editPicker(msg, stalePickerText)
		return
	}
	if r.isBusy() {
		r.editPicker(msg, "tunggu turn yang sedang jalan selesai dulu.")
		return
	}
	ch := choices[idx-1]
	if r.cfg.SwitchModel == nil {
		r.editPicker(msg, "ganti model tidak tersedia di mode ini.")
		return
	}
	if err := r.cfg.SwitchModel(ch.Provider, ch.ID); err != nil {
		r.editPicker(msg, "gagal ganti model: "+err.Error())
		return
	}
	r.editPicker(msg, "model: "+ch.ID+" ("+ch.Provider+")")
}

func sessionDisplayName(path string) string {
	if name, err := core.SessionName(path); err == nil && name != "" {
		alias := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(path), ".jsonl"), "named-")
		if name != alias {
			return name
		}
	}
	if first := sessionFirstText(path); first != "" {
		return first
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

func sessionFirstText(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(scanner.Bytes(), &head) != nil || head.Type != "message" {
			continue
		}
		var row struct {
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil || row.Message.Role != "user" {
			continue
		}
		text := ""
		for _, c := range row.Message.Content {
			if c.Text != "" {
				text = c.Text
				break
			}
		}
		text = strings.TrimSpace(text)
		if text == "" || strings.HasPrefix(text, "/") {
			continue
		}
		if i := strings.Index(text, "\n"); i >= 0 {
			text = strings.TrimSpace(text[:i])
		}
		return text
	}
	return ""
}

func (r *Runner) listSessions() []string {
	if r.cfg.ZotHome == "" {
		return nil
	}
	root := filepath.Join(r.cfg.ZotHome, "sessions")
	buckets, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	type rec struct {
		path string
		mod  time.Time
	}
	var files []rec
	for _, b := range buckets {
		if !b.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, b.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			files = append(files, rec{path: filepath.Join(root, b.Name(), e.Name()), mod: info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.After(files[j].mod)
		}
		return files[i].path > files[j].path
	})
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.path)
	}
	return out
}

func (r *Runner) cmdSessions(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendSessionsPicker(msg)
		return
	}
	if !r.requireIdle(msg) {
		return
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 {
		r.reply(msg.ChannelID, msg.MessageID, "pakai nomor dari /sessions, misal /sessions 2.")
		return
	}
	text, err := r.switchSessionByIndex(n)
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

func (r *Runner) switchSessionByIndex(n int) (string, error) {
	paths := r.listSessions()
	if n > len(paths) {
		return "", fmt.Errorf("tidak ada sesi nomor %d.", n)
	}
	return r.switchSessionByPath(paths[n-1])
}

func (r *Runner) switchSessionByPath(path string) (string, error) {
	if r.cfg.SwitchSession == nil {
		return "", fmt.Errorf("pindah sesi tidak tersedia di mode ini")
	}
	if err := r.cfg.SwitchSession(path); err != nil {
		return "", err
	}
	return "pindah ke sesi " + sessionDisplayName(path), nil
}

func (r *Runner) cmdRename(args []string, msg InboundMessage) {
	if len(args) < 2 {
		r.reply(msg.ChannelID, msg.MessageID, "pakai: /rename <nomor> <nama baru> — nomornya dari /sessions.")
		return
	}
	if !r.requireIdle(msg) {
		return
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 {
		r.reply(msg.ChannelID, msg.MessageID, "nomor sesi tidak valid, pakai nomor dari /sessions.")
		return
	}
	title := strings.TrimSpace(strings.Join(args[1:], " "))
	if title == "" {
		r.reply(msg.ChannelID, msg.MessageID, "nama baru tidak boleh kosong.")
		return
	}
	paths := r.listSessions()
	if n > len(paths) {
		r.reply(msg.ChannelID, msg.MessageID, fmt.Sprintf("tidak ada sesi nomor %d.", n))
		return
	}
	if err := core.RenameSession(paths[n-1], title); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal ganti nama: "+err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "sesi "+strconv.Itoa(n)+" diganti jadi \""+title+"\".")
}

func validProviderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

var builtinProviderNames = map[string]bool{
	"anthropic": true, "openai": true, "kimi": true,
	"google": true, "deepseek": true, "github-copilot": true,
}

type knownModel struct {
	id   string
	tier string
}

// knownProviderModels lists model IDs a gateway accepts even though its
// /v1/models endpoint does not advertise them. They are filled in
// automatically when the provider is added, so /addmodel is not needed for
// these. The tier marks which account tier the model belongs to (DotAi:
// S/A/B/C, from the gateway's own status board, 7 Des 2026). Add other
// gateways here as they are found.
var knownProviderModels = map[string][]knownModel{
	"dotai": {
		{id: "gpt-6.2-astra", tier: "S"},
		{id: "claude-fable-5-2", tier: "S"},
		{id: "gpt-6-astra", tier: "S"},
		{id: "deepseek-v4.1-flash-1017-fast", tier: "A"},
		{id: "claude-opus-5-5", tier: "A"},
		{id: "claude-opus-5", tier: "A"},
		{id: "claude-sonnet-5-5", tier: "A"},
		{id: "gemini-4-argon", tier: "B"},
		{id: "gemini-4-carbon", tier: "B"},
		{id: "gemini-4-hydrogen", tier: "B"},
		{id: "gpt-6-luna", tier: "B"},
		{id: "gpt-6.1-sol", tier: "B"},
		{id: "gpt-6.2-sol", tier: "B"},
		{id: "kimi-k3.1-pro", tier: "B"},
		{id: "claude-haiku-5-5", tier: "B"},
		{id: "qwen3.8-omni-flash", tier: "C"},
		{id: "minimax-m3.1-flash", tier: "C"},
		{id: "deepseek-v4-pro", tier: "C"},
		{id: "deepseek-v4.1-flash", tier: "C"},
		{id: "glm-5.3", tier: "C"},
		{id: "glm-5.3-flash", tier: "C"},
		{id: "kimi-k3", tier: "C"},
		{id: "deepseek-v4.1-flash-1017", tier: "C"},
	},
}

func knownModelIDs(name string) []string {
	ids := []string{}
	for _, m := range knownProviderModels[name] {
		ids = append(ids, m.id)
	}
	return ids
}

func knownModelTier(providerName, id string) string {
	for _, m := range knownProviderModels[providerName] {
		if m.id == id {
			return m.tier
		}
	}
	return ""
}

var (
	errNoZotHome       = errors.New("no zot home")
	errModelsMissing   = errors.New("models.json missing")
	errProviderMissing = errors.New("provider missing")
)

func upsertUserProvider(zotHome, name, baseURL string) error {
	path := filepath.Join(zotHome, "models.json")
	var file provider.UserModelsFile
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &file); err != nil {
			return fmt.Errorf("models.json rusak: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if file.Providers == nil {
		file.Providers = map[string]provider.UserProvider{}
	}
	models := []provider.UserModel{}
	if old, ok := file.Providers[name]; ok {
		models = old.Models
	}
	file.Providers[name] = provider.UserProvider{
		BaseURL:  baseURL,
		API:      "openai",
		Discover: true,
		Models:   models,
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (r *Runner) cmdAddProvider(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendAddProviderPicker(msg)
		return
	}
	if len(args) != 3 {
		r.reply(msg.ChannelID, msg.MessageID, "pakai: /addprovider <nama> <link> <key>\ncontoh: /addprovider rusher https://api.rusherai.com/v1 sk-...\natau kirim /addprovider saja untuk pilih dari daftar.\nkey disimpan di auth.json — hapus pesan ini sesudahnya.")
		return
	}
	r.addProviderCustom(args[0], args[1], args[2], msg)
}

// builtinAddProviderNames are the builtin providers that can be given a key
// from Telegram (key only — the link is fixed by Zot).
var builtinAddProviderNames = []string{"anthropic", "deepseek", "google", "kimi", "openai"}

type userProviderInfo struct {
	name    string
	baseURL string
}

func (r *Runner) listUserProviders() []userProviderInfo {
	if r.cfg.ZotHome == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(r.cfg.ZotHome, "models.json"))
	if err != nil {
		return nil
	}
	var file provider.UserModelsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil
	}
	var out []userProviderInfo
	for name, p := range file.Providers {
		out = append(out, userProviderInfo{name: name, baseURL: p.BaseURL})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (r *Runner) sendAddProviderPicker(msg InboundMessage) {
	users := r.listUserProviders()
	have := map[string]bool{}
	buttons := []MenuButton{}
	for _, p := range users {
		have[p.name] = true
		buttons = append(buttons, MenuButton{Text: p.name, Data: "a:" + p.name})
	}
	for _, name := range builtinAddProviderNames {
		if have[name] {
			continue
		}
		buttons = append(buttons, MenuButton{Text: name + " (bawaan)", Data: "a:" + name})
	}
	buttons = append(buttons, MenuButton{Text: "＋ Provider baru", Data: "a:new"})
	if ms, ok := r.adapter.(menuSender); ok {
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, "Pilih provider untuk tambah/ubah key — atau provider baru:", buttons, 1); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim daftar provider: "+err.Error())
		}
		return
	}
	var sb strings.Builder
	sb.WriteString("provider yang sudah ada:\n")
	for _, p := range users {
		sb.WriteString("- " + p.name + "\n")
	}
	sb.WriteString("tambah dengan /addprovider <nama> <link> <key>")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

func (r *Runner) callbackAddProvider(msg InboundMessage, name string) {
	if name == "new" {
		r.setPendingAddProvider(msg.ChannelID, pendingAddProvider{})
		r.reply(msg.ChannelID, msg.MessageID, "kirim nama, link, dan key provider baru dalam satu pesan (dipisah spasi).\ncontoh: rusher https://api.rusherai.com/v1 sk-...\nkey disimpan di auth.json — hapus pesan itu sesudahnya.")
		return
	}
	if strings.HasPrefix(name, "chg:") {
		target := strings.TrimPrefix(name, "chg:")
		if builtinProviderNames[target] {
			r.setPendingAddProvider(msg.ChannelID, pendingAddProvider{name: target, builtin: true})
			r.reply(msg.ChannelID, msg.MessageID, "kirim key baru untuk "+target+" dalam satu pesan.\nkey disimpan di auth.json — hapus pesan itu sesudahnya.")
			return
		}
		baseURL := ""
		for _, p := range r.listUserProviders() {
			if p.name == target {
				baseURL = p.baseURL
				break
			}
		}
		if baseURL == "" {
			r.reply(msg.ChannelID, msg.MessageID, "provider "+target+" tidak dikenal — kirim /addprovider lagi.")
			return
		}
		r.setPendingAddProvider(msg.ChannelID, pendingAddProvider{name: target, baseURL: baseURL})
		r.reply(msg.ChannelID, msg.MessageID, "kirim key baru untuk "+target+" dalam satu pesan.\nlink tetap "+baseURL+" — kirim 'link key' kalau mau ganti link juga.\nkey disimpan di auth.json — hapus pesan itu sesudahnya.")
		return
	}
	if name == "cancel" {
		r.clearPendingAddProvider(msg.ChannelID)
		r.editPicker(msg, "dibatalkan.")
		return
	}
	if builtinProviderNames[name] {
		if src, ok := r.providerKeySource(name); ok {
			r.sendProviderStatus(msg, name, "", src)
			return
		}
		r.setPendingAddProvider(msg.ChannelID, pendingAddProvider{name: name, builtin: true})
		r.reply(msg.ChannelID, msg.MessageID, "kirim key untuk "+name+" dalam satu pesan.\nkey disimpan di auth.json — hapus pesan itu sesudahnya.")
		return
	}
	baseURL := ""
	for _, p := range r.listUserProviders() {
		if p.name == name {
			baseURL = p.baseURL
			break
		}
	}
	if baseURL == "" {
		r.reply(msg.ChannelID, msg.MessageID, "provider "+name+" tidak dikenal — kirim /addprovider lagi.")
		return
	}
	if src, ok := r.providerKeySource(name); ok {
		r.sendProviderStatus(msg, name, baseURL, src)
		return
	}
	r.setPendingAddProvider(msg.ChannelID, pendingAddProvider{name: name, baseURL: baseURL})
	r.reply(msg.ChannelID, msg.MessageID, "kirim key untuk "+name+" dalam satu pesan.\nlink sudah ada: "+baseURL+" — tidak perlu kirim link lagi.\nkey disimpan di auth.json — hapus pesan itu sesudahnya.")
}

// providerKeySource reports where a provider's key lives. Env vars win over
// auth.json when resolving credentials, so env is checked first.
func (r *Runner) providerKeySource(name string) (string, bool) {
	if os.Getenv(apiKeyEnvVar(name)) != "" {
		return "env", true
	}
	if r.cfg.ZotHome == "" {
		return "", false
	}
	creds, err := auth.NewStore(filepath.Join(r.cfg.ZotHome, "auth.json")).Load()
	if err != nil {
		return "", false
	}
	if c, ok := creds.AdditionalAPIKeyCreds[name]; ok && c.APIKey != "" {
		return "auth.json", true
	}
	switch name {
	case "anthropic":
		if creds.Anthropic.APIKey != "" || creds.Anthropic.OAuth != nil {
			return "auth.json", true
		}
	case "openai":
		if creds.OpenAI.APIKey != "" || creds.OpenAI.OAuth != nil {
			return "auth.json", true
		}
	case "kimi":
		if creds.Kimi.APIKey != "" {
			return "auth.json", true
		}
	case "google":
		if creds.Google.APIKey != "" || creds.Google.OAuth != nil {
			return "auth.json", true
		}
	case "deepseek":
		if creds.DeepSeek.APIKey != "" {
			return "auth.json", true
		}
	case "github-copilot":
		if creds.GithubCopilot.APIKey != "" || creds.GithubCopilot.OAuth != nil {
			return "auth.json", true
		}
	}
	return "", false
}

func (r *Runner) sendProviderStatus(msg InboundMessage, name, baseURL, keySource string) {
	count := len(provider.ModelsForProvider(name))
	var sb strings.Builder
	sb.WriteString(name + " sudah tersimpan.\n")
	if baseURL != "" {
		sb.WriteString("link: " + baseURL + "\n")
	}
	sb.WriteString("model: " + strconv.Itoa(count) + "\n")
	sb.WriteString("key: tersimpan (" + keySource + ")")
	if keySource == "env" {
		sb.WriteString(" — ganti key lewat Telegram hanya mengubah auth.json; key env tetap dipakai selama ada")
	}
	text := sb.String()
	if ms, ok := r.adapter.(menuSender); ok {
		buttons := []MenuButton{
			{Text: "🔑 Ganti key", Data: "a:chg:" + name},
			{Text: "❌ Batal", Data: "a:cancel"},
		}
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, text+"\n\nMau ganti key?", buttons, 1); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, text)
		}
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text+"\n\nGanti key dengan /addprovider "+name+" <link> <key>.")
}

func (r *Runner) setPendingAddProvider(channelID string, p pendingAddProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pendingProvider[channelID] = p
}

func (r *Runner) clearPendingAddProvider(channelID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pendingProvider, channelID)
}

// consumePendingAddProvider handles the next plain message after an
// /addprovider picker tap. It returns true when the message was consumed as
// provider input (so it never becomes a prompt — the key must not reach the
// agent or the session transcript).
func (r *Runner) consumePendingAddProvider(msg InboundMessage) bool {
	r.mu.Lock()
	p, ok := r.pendingProvider[msg.ChannelID]
	r.mu.Unlock()
	if !ok {
		return false
	}
	if len(msg.Images) > 0 {
		r.clearPendingAddProvider(msg.ChannelID)
		return false
	}
	if r.isBusy() {
		r.reply(msg.ChannelID, msg.MessageID, "tunggu turn yang sedang jalan selesai dulu, lalu kirim lagi.")
		return true
	}
	r.clearPendingAddProvider(msg.ChannelID)
	fields := strings.Fields(msg.Text)
	switch {
	case p.builtin:
		if len(fields) != 1 {
			r.reply(msg.ChannelID, msg.MessageID, "kirim key-nya saja (satu baris, tanpa spasi). Kirim /addprovider lagi untuk ulang dari awal.")
			return true
		}
		r.addProviderKey(p.name, fields[0], msg)
	case p.name == "":
		if len(fields) != 3 {
			r.reply(msg.ChannelID, msg.MessageID, "formatnya: <nama> <link> <key> — kirim /addprovider lagi untuk ulang dari awal.")
			return true
		}
		r.addProviderCustom(fields[0], fields[1], fields[2], msg)
	default:
		if len(fields) == 1 {
			r.addProviderCustom(p.name, p.baseURL, fields[0], msg)
		} else if len(fields) == 2 {
			link := fields[0]
			if link == "-" {
				link = p.baseURL
			}
			r.addProviderCustom(p.name, link, fields[1], msg)
		} else {
			r.reply(msg.ChannelID, msg.MessageID, "formatnya: <link> <key> — atau key saja untuk pakai link lama. Kirim /addprovider lagi untuk ulang dari awal.")
		}
	}
	return true
}

func (r *Runner) addProviderKey(name, key string, msg InboundMessage) {
	if !r.requireIdle(msg) {
		return
	}
	if r.cfg.ZotHome == "" {
		r.reply(msg.ChannelID, msg.MessageID, "ZotHome tidak diketahui — tambah provider dari VPS dulu.")
		return
	}
	if key == "" {
		r.reply(msg.ChannelID, msg.MessageID, "key tidak boleh kosong.")
		return
	}
	if err := auth.NewStore(filepath.Join(r.cfg.ZotHome, "auth.json")).SetAPIKey(name, key); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal simpan key: "+err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "key untuk "+name+" tersimpan. Buka /model untuk pilih modelnya.\n\nkey sudah tersimpan di auth.json — hapus pesan berisi key di atas dari chat.")
}

func (r *Runner) addProviderCustom(name, baseURL, key string, msg InboundMessage) {
	if !r.requireIdle(msg) {
		return
	}
	name = strings.ToLower(strings.TrimSpace(name))
	baseURL = strings.TrimSpace(baseURL)
	key = strings.TrimSpace(key)
	if !validProviderName(name) {
		r.reply(msg.ChannelID, msg.MessageID, "nama provider harus huruf kecil, angka, dan strip saja, misal: rusher.")
		return
	}
	if builtinProviderNames[name] {
		r.reply(msg.ChannelID, msg.MessageID, "nama "+name+" sudah dipakai provider bawaan — pakai nama lain.")
		return
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		r.reply(msg.ChannelID, msg.MessageID, "link tidak valid — harus http(s)://..., misal https://api.rusherai.com/v1.")
		return
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	if key == "" {
		r.reply(msg.ChannelID, msg.MessageID, "key tidak boleh kosong.")
		return
	}
	if r.cfg.ZotHome == "" {
		r.reply(msg.ChannelID, msg.MessageID, "ZotHome tidak diketahui — tambah provider dari VPS dulu.")
		return
	}
	if err := auth.NewStore(filepath.Join(r.cfg.ZotHome, "auth.json")).SetEndpointCredential(name, baseURL, key); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal simpan key: "+err.Error())
		return
	}
	if err := upsertUserProvider(r.cfg.ZotHome, name, baseURL); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal simpan provider: "+err.Error())
		return
	}
	models, _ := provider.LoadUserModelsWithWarnings(filepath.Join(r.cfg.ZotHome, "models.json"))
	provider.SetUserModels(models)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	discovered, err := provider.DiscoverCustomProvider(ctx, name, baseURL, key)
	if err == nil {
		provider.SetManagedModelsForProvider(name, discovered)
	}
	knownAdded := []string{}
	if ids := knownModelIDs(name); len(ids) > 0 {
		knownAdded, _, _ = r.appendUserModelIDs(name, ids)
	}
	listed := provider.ModelsForProvider(name)
	if len(listed) == 0 {
		if err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "provider "+name+" tersimpan, tapi daftar model belum kebuka ("+err.Error()+"). Coba /model lagi sebentar lagi atau restart daemon — dan hapus pesan berisi key di atas.")
			return
		}
		r.reply(msg.ChannelID, msg.MessageID, "provider "+name+" tersimpan, tapi endpoint tidak mengembalikan model apa pun. Cek link/key-nya, atau tambah model manual di models.json — dan hapus pesan berisi key di atas.")
		return
	}
	var sb strings.Builder
	sb.WriteString("provider " + name + " ditambahkan, " + strconv.Itoa(len(listed)) + " model kebuka:\n")
	const maxShow = 15
	for i, m := range listed {
		if i >= maxShow {
			sb.WriteString("...dan " + strconv.Itoa(len(listed)-maxShow) + " lagi.\n")
			break
		}
		sb.WriteString("- " + m.ID + "\n")
	}
	if len(knownAdded) > 0 {
		sb.WriteString(strconv.Itoa(len(knownAdded)) + " di antaranya dari daftar model dikenal " + name + " (tidak muncul di /models endpoint).\n")
	}
	if err != nil {
		sb.WriteString("catatan: endpoint /models belum kebuka (" + err.Error() + ") — model di atas dari daftar dikenal; coba /model lagi sebentar lagi.\n")
	}
	sb.WriteString("pakai dengan /model " + name + "/" + listed[0].ID)
	sb.WriteString("\n\nkey sudah tersimpan di auth.json — hapus pesan berisi key di atas dari chat.")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

// cmdAddModel appends model ids to a user provider so they show in /model
// even when the provider's /models endpoint does not list them (for example
// DotAi, whose endpoint only returns 3 of its 23 models).
func (r *Runner) cmdAddModel(args []string, msg InboundMessage) {
	if len(args) < 2 {
		r.reply(msg.ChannelID, msg.MessageID, "pakai: /addmodel <provider> <id1> [id2] ...\ncontoh: /addmodel dotai glm-5.3 deepseek-v4.1-flash kimi-k3\nmodel yang ditambahkan muncul di /model walau endpoint tidak mendaftarkannya.")
		return
	}
	if !r.requireIdle(msg) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(args[0]))
	added, total, err := r.appendUserModelIDs(name, args[1:])
	if err != nil {
		switch err {
		case errNoZotHome:
			r.reply(msg.ChannelID, msg.MessageID, "ZotHome tidak diketahui — tambah model dari VPS dulu.")
		case errModelsMissing:
			r.reply(msg.ChannelID, msg.MessageID, "models.json tidak ditemukan — tambah provider dulu dengan /addprovider.")
		case errProviderMissing:
			r.reply(msg.ChannelID, msg.MessageID, "provider "+name+" belum ada — tambah dulu dengan /addprovider.")
		default:
			r.reply(msg.ChannelID, msg.MessageID, err.Error())
		}
		return
	}
	if len(added) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "tidak ada model baru — semua ID itu sudah ada di "+name+" (atau tidak valid).")
		return
	}
	var sb strings.Builder
	sb.WriteString("ditambahkan ke " + name + ": " + strings.Join(added, ", ") + "\n")
	sb.WriteString(name + " sekarang punya " + strconv.Itoa(total) + " model — buka /model untuk lihat semuanya.")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

// appendUserModelIDs appends model ids to a user provider's entry in
// models.json (dedup, atomic write, catalog reload) and returns the ids
// actually added plus the provider's total model count afterwards.
func (r *Runner) appendUserModelIDs(name string, ids []string) (added []string, total int, err error) {
	if r.cfg.ZotHome == "" {
		return nil, 0, errNoZotHome
	}
	path := filepath.Join(r.cfg.ZotHome, "models.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, errModelsMissing
	}
	var file provider.UserModelsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, 0, fmt.Errorf("models.json rusak: %w", err)
	}
	entry, ok := file.Providers[name]
	if !ok {
		return nil, 0, errProviderMissing
	}
	have := map[string]bool{}
	for _, m := range entry.Models {
		have[m.ID] = true
	}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || strings.Contains(id, "/") || have[id] {
			continue
		}
		have[id] = true
		entry.Models = append(entry.Models, provider.UserModel{ID: id, Name: id})
		added = append(added, id)
	}
	if len(added) == 0 {
		return nil, len(provider.ModelsForProvider(name)), nil
	}
	file.Providers[name] = entry
	out, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return nil, 0, fmt.Errorf("gagal simpan models.json: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0644); err != nil {
		return nil, 0, fmt.Errorf("gagal simpan models.json: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, 0, fmt.Errorf("gagal simpan models.json: %w", err)
	}
	models, _ := provider.LoadUserModelsWithWarnings(path)
	provider.SetUserModels(models)
	return added, len(provider.ModelsForProvider(name)), nil
}

func (r *Runner) sendSessionsPicker(msg InboundMessage) {
	paths := r.listSessions()
	if len(paths) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "belum ada sesi tersimpan.")
		return
	}
	const maxSessions = 15
	shown := paths
	truncated := false
	if len(shown) > maxSessions {
		shown = shown[:maxSessions]
		truncated = true
	}
	active := ""
	if r.cfg.CurrentSessionPath != nil {
		active = r.cfg.CurrentSessionPath()
	}
	if ms, ok := r.adapter.(menuSender); ok {
		buttons := make([]MenuButton, len(shown))
		for i, p := range shown {
			label := truncateRunes(strconv.Itoa(i+1)+". "+sessionDisplayName(p), 40)
			if p == active {
				label += " ★"
			}
			buttons[i] = MenuButton{Text: label, Data: "s:" + strconv.Itoa(i+1)}
		}
		r.setLastSessions(msg.ChannelID, shown)
		text := "Pilih sesi (terbaru dulu):\nganti nama: /rename <nomor> <nama baru>"
		if truncated {
			text += "\nmenampilkan " + strconv.Itoa(maxSessions) + " dari " + strconv.Itoa(len(paths)) + "."
		}
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, text, buttons, 1); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim daftar sesi: "+err.Error())
		}
		return
	}
	var sb strings.Builder
	sb.WriteString("sesi (terbaru dulu):\n")
	for i, p := range shown {
		mark := ""
		if p == active {
			mark = " ★ aktif"
		}
		when := ""
		if fi, err := os.Stat(p); err == nil {
			when = " — " + fi.ModTime().Format("02 Jan 15:04")
		}
		sb.WriteString(strconv.Itoa(i+1) + ". " + sessionDisplayName(p) + mark + when + "\n")
	}
	if truncated {
		sb.WriteString("(menampilkan " + strconv.Itoa(maxSessions) + " dari " + strconv.Itoa(len(paths)) + ")\n")
	}
	sb.WriteString("pindah dengan /sessions <nomor>\nganti nama: /rename <nomor> <nama baru>")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

func (r *Runner) callbackSession(msg InboundMessage, idx int) {
	paths := r.takeLastSessions(msg.ChannelID)
	if idx > len(paths) {
		r.editPicker(msg, stalePickerText)
		return
	}
	if r.isBusy() {
		r.editPicker(msg, "tunggu turn yang sedang jalan selesai dulu.")
		return
	}
	text, err := r.switchSessionByPath(paths[idx-1])
	if err != nil {
		r.editPicker(msg, err.Error())
		return
	}
	r.editPicker(msg, text)
}

func (r *Runner) cmdNew(msg InboundMessage) {
	if !r.requireIdle(msg) {
		return
	}
	if r.cfg.NewSession == nil {
		r.reply(msg.ChannelID, msg.MessageID, "sesi baru tidak tersedia di mode ini.")
		return
	}
	if err := r.cfg.NewSession(); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal mulai sesi baru: "+err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "sesi baru dimulai.")
}

func (r *Runner) cmdSession(args []string, msg InboundMessage) {
	if len(args) > 0 {
		r.reply(msg.ChannelID, msg.MessageID, "sub-perintah /session (timeline, export, import, fork, tree, copy-id) butuh dialog TUI dan tidak tersedia di bot.\nKetik /session tanpa argumen untuk info sesi aktif.")
		return
	}
	ag := r.CurrentAgent()
	prov, model, _, cwd := r.RuntimeConfig()
	var sb strings.Builder
	sb.WriteString("sesi aktif:\n")
	if r.cfg.CurrentSessionPath != nil {
		if p := r.cfg.CurrentSessionPath(); p != "" {
			sb.WriteString("file: " + p + "\n")
		}
	}
	if ag.SessionID != "" {
		sb.WriteString("id: " + ag.SessionID + "\n")
	}
	if ag.SessionAlias != "" {
		sb.WriteString("alias: " + ag.SessionAlias + "\n")
	}
	sb.WriteString("provider: " + prov + "\nmodel: " + model + "\n")
	sb.WriteString("pesan: " + strconv.Itoa(len(ag.Messages())) + "\n")
	sb.WriteString("cwd: " + cwd)
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

func (r *Runner) cmdClear(msg InboundMessage) {
	if !r.requireIdle(msg) {
		return
	}
	r.CurrentAgent().SetMessages(nil)
	r.reply(msg.ChannelID, msg.MessageID, "transkrip di memori dibersihkan. File sesi tidak diubah.")
}

func (r *Runner) cmdCompact(msg InboundMessage) {
	if !r.requireIdle(msg) {
		return
	}
	ag := r.CurrentAgent()
	before := len(ag.Messages())
	if before <= 1 {
		r.reply(msg.ChannelID, msg.MessageID, "tidak ada yang bisa diringkas (transkrip hampir kosong).")
		return
	}
	keepTail := 4
	if keepTail >= before {
		keepTail = before - 1
	}
	_, stats, err := ag.CompactWithStats(context.Background(), keepTail, func(string) {})
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal compact: "+err.Error())
		return
	}
	after := len(ag.Messages())
	note := ""
	if stats.SideFallback {
		note = " (fallback side request)"
	}
	r.reply(msg.ChannelID, msg.MessageID, "compact selesai: "+strconv.Itoa(before)+" pesan → "+strconv.Itoa(after)+" pesan."+note)
}

func (r *Runner) cmdStudy(args []string, msg InboundMessage) {
	arg := strings.Join(args, " ")
	_, _, _, cwd := r.RuntimeConfig()
	r.queuePrompt(msg.ChannelID, msg.MessageID, buildStudyPrompt(arg, cwd), nil, false)
}

func buildStudyPrompt(arg, cwd string) string {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "Read and understand everything in the current directory."
	}
	abs := arg
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	display := arg
	if rel, err := filepath.Rel(cwd, abs); err == nil && !strings.HasPrefix(rel, "..") {
		display = rel
	}
	if info, err := os.Stat(abs); err == nil && !info.IsDir() {
		return "Read and understand the file " + display + "."
	}
	return "Read and understand everything in the directory " + display + "."
}

func (r *Runner) cmdReasoning(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendReasoningPicker(msg)
		return
	}
	text, err := r.applyReasoningLevel(args[0])
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

func (r *Runner) applyReasoningLevel(level string) (string, error) {
	if level == "off" {
		level = ""
	}
	prov, model, _, _ := r.RuntimeConfig()
	m, err := provider.FindModel(prov, model)
	if err != nil {
		return "", fmt.Errorf("model saat ini tidak dikenal: %w", err)
	}
	levels := provider.AvailableReasoningLevels(m)
	ok := false
	for _, l := range levels {
		if l == level {
			ok = true
			break
		}
	}
	if !ok {
		return "", fmt.Errorf("level reasoning tidak didukung model ini. Pilihan: %s.", strings.Join(displayLevels(levels), ", "))
	}
	r.CurrentAgent().Reasoning = level
	if level == "" {
		return "reasoning: off.", nil
	}
	return "reasoning: " + level + ".", nil
}

func displayLevel(level string) string {
	if level == "" {
		return "off"
	}
	return level
}

func displayLevels(levels []string) []string {
	out := make([]string, len(levels))
	for i, l := range levels {
		out[i] = displayLevel(l)
	}
	return out
}

func (r *Runner) sendReasoningPicker(msg InboundMessage) {
	prov, model, _, _ := r.RuntimeConfig()
	m, err := provider.FindModel(prov, model)
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "model saat ini tidak dikenal: "+err.Error())
		return
	}
	levels := provider.AvailableReasoningLevels(m)
	current := r.CurrentAgent().Reasoning
	if ms, ok := r.adapter.(menuSender); ok {
		buttons := make([]MenuButton, len(levels))
		for i, l := range levels {
			label := displayLevel(l)
			if l == current {
				label += " ★"
			}
			buttons[i] = MenuButton{Text: label, Data: "r:" + strconv.Itoa(i+1)}
		}
		r.setLastReasoning(msg.ChannelID, levels)
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, "Pilih level reasoning (saat ini: "+displayLevel(current)+"):", buttons, 3); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim pilihan reasoning: "+err.Error())
		}
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "level reasoning untuk "+model+" (saat ini: "+displayLevel(current)+"): "+strings.Join(displayLevels(levels), ", ")+".\nGanti dengan /reasoning <level> (off untuk mematikan).")
}

func (r *Runner) callbackReasoning(msg InboundMessage, idx int) {
	levels := r.takeLastReasoning(msg.ChannelID)
	if idx > len(levels) {
		r.editPicker(msg, stalePickerText)
		return
	}
	text, err := r.applyReasoningLevel(levels[idx-1])
	if err != nil {
		r.editPicker(msg, err.Error())
		return
	}
	r.editPicker(msg, text)
}

var fastTierOptions = []struct {
	label string
	value string
}{
	{"Off", "off"},
	{"Fast", "on"},
	{"Ultrafast", "ultrafast"},
}

func fastTierName(t provider.ServiceTier) string {
	switch t {
	case provider.ServiceTierPriority:
		return "fast (priority)"
	case provider.ServiceTierUltrafast:
		return "ultrafast"
	default:
		return "off"
	}
}

func (r *Runner) cmdFast(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendFastPicker(msg)
		return
	}
	text, err := r.applyFastTier(args[0])
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

func (r *Runner) applyFastTier(arg string) (string, error) {
	prov, model, _, _ := r.RuntimeConfig()
	if !provider.SupportsFastMode(prov, model) {
		return "", fmt.Errorf("fast mode tidak tersedia untuk provider/model ini.")
	}
	var tier provider.ServiceTier
	switch strings.ToLower(arg) {
	case "on", "fast":
		tier = provider.ServiceTierPriority
	case "ultrafast":
		tier = provider.ServiceTierUltrafast
	case "off":
		tier = provider.ServiceTierAuto
	default:
		return "", fmt.Errorf("pakai: /fast [on|off|ultrafast]")
	}
	r.CurrentAgent().SetServiceTier(tier)
	switch tier {
	case provider.ServiceTierPriority:
		return "fast mode on (priority).", nil
	case provider.ServiceTierUltrafast:
		return "ultrafast requested.", nil
	default:
		return "fast mode off.", nil
	}
}

func (r *Runner) sendFastPicker(msg InboundMessage) {
	prov, model, _, _ := r.RuntimeConfig()
	if !provider.SupportsFastMode(prov, model) {
		r.reply(msg.ChannelID, msg.MessageID, "fast mode tidak tersedia untuk provider/model ini.")
		return
	}
	current := fastTierName(r.CurrentAgent().ServiceTier())
	if ms, ok := r.adapter.(menuSender); ok {
		buttons := make([]MenuButton, len(fastTierOptions))
		values := make([]string, len(fastTierOptions))
		for i, opt := range fastTierOptions {
			label := opt.label
			if fastTierName(tierForFastValue(opt.value)) == current {
				label += " ★"
			}
			buttons[i] = MenuButton{Text: label, Data: "f:" + strconv.Itoa(i+1)}
			values[i] = opt.value
		}
		r.setLastTiers(msg.ChannelID, values)
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, "Pilih tier (saat ini: "+current+"):", buttons, 3); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim pilihan tier: "+err.Error())
		}
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "tier saat ini: "+current+".\nGanti dengan /fast [on|off|ultrafast].")
}

func tierForFastValue(value string) provider.ServiceTier {
	switch value {
	case "on":
		return provider.ServiceTierPriority
	case "ultrafast":
		return provider.ServiceTierUltrafast
	default:
		return provider.ServiceTierAuto
	}
}

func (r *Runner) callbackFast(msg InboundMessage, idx int) {
	values := r.takeLastTiers(msg.ChannelID)
	if idx > len(values) {
		r.editPicker(msg, stalePickerText)
		return
	}
	text, err := r.applyFastTier(values[idx-1])
	if err != nil {
		r.editPicker(msg, err.Error())
		return
	}
	r.editPicker(msg, text)
}

func (r *Runner) cmdJail(locked bool, msg InboundMessage) {
	if r.cfg.SetJail == nil {
		r.reply(msg.ChannelID, msg.MessageID, "sandbox tidak tersedia di mode ini.")
		return
	}
	if err := r.cfg.SetJail(locked); err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal: "+err.Error())
		return
	}
	if locked {
		_, _, _, cwd := r.RuntimeConfig()
		r.reply(msg.ChannelID, msg.MessageID, "jailed ke "+cwd+" (tool tidak bisa menyentuh path di luar direktori ini).")
	} else {
		r.reply(msg.ChannelID, msg.MessageID, "unjailed.")
	}
}

func (r *Runner) userTurns() []string {
	var turns []string
	for _, m := range r.CurrentAgent().Messages() {
		if m.Role != provider.RoleUser {
			continue
		}
		if text := messageText(m); text != "" {
			turns = append(turns, text)
		}
	}
	if len(turns) > 10 {
		turns = turns[len(turns)-10:]
	}
	return turns
}

func messageText(m provider.Message) string {
	var sb strings.Builder
	for _, c := range m.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(tb.Text)
		}
	}
	return strings.TrimSpace(sb.String())
}

func (r *Runner) cmdJump(args []string, msg InboundMessage) {
	if len(args) == 0 {
		r.sendJumpPicker(msg)
		return
	}
	turns := r.userTurns()
	if len(turns) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "belum ada turn sebelumnya.")
		return
	}
	var text string
	if n, err := strconv.Atoi(args[0]); err == nil {
		if n < 1 || n > len(turns) {
			r.reply(msg.ChannelID, msg.MessageID, "nomor turn tidak ada (1–"+strconv.Itoa(len(turns))+").")
			return
		}
		text = turns[n-1]
	} else {
		q := strings.ToLower(strings.Join(args, " "))
		for i := len(turns) - 1; i >= 0; i-- {
			if strings.Contains(strings.ToLower(turns[i]), q) {
				text = turns[i]
				break
			}
		}
		if text == "" {
			r.reply(msg.ChannelID, msg.MessageID, "tidak ada turn yang mengandung \""+strings.Join(args, " ")+"\".")
			return
		}
	}
	r.queuePrompt(msg.ChannelID, msg.MessageID, text, nil, false)
}

func (r *Runner) sendJumpPicker(msg InboundMessage) {
	turns := r.userTurns()
	if len(turns) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "belum ada turn sebelumnya.")
		return
	}
	if ms, ok := r.adapter.(menuSender); ok {
		buttons := make([]MenuButton, len(turns))
		for i, t := range turns {
			buttons[i] = MenuButton{Text: strconv.Itoa(i+1) + ". " + truncateRunes(strings.ReplaceAll(t, "\n", " "), 45), Data: "j:" + strconv.Itoa(i+1)}
		}
		r.setLastTurns(msg.ChannelID, turns)
		if _, err := ms.SendMenu(context.Background(), msg.ChannelID, "Pilih turn untuk dikirim ulang:", buttons, 1); err != nil {
			r.reply(msg.ChannelID, msg.MessageID, "gagal kirim daftar turn: "+err.Error())
		}
		return
	}
	var sb strings.Builder
	sb.WriteString("10 turn terakhir:\n")
	for i, t := range turns {
		sb.WriteString(strconv.Itoa(i+1) + ". " + truncateRunes(strings.ReplaceAll(t, "\n", " "), 100) + "\n")
	}
	sb.WriteString("kirim ulang dengan /jump <nomor> atau /jump <teks>")
	r.reply(msg.ChannelID, msg.MessageID, sb.String())
}

func (r *Runner) callbackJump(msg InboundMessage, idx int) {
	turns := r.takeLastTurns(msg.ChannelID)
	if idx > len(turns) {
		r.editPicker(msg, stalePickerText)
		return
	}
	text := turns[idx-1]
	r.editPicker(msg, "▶ mengirim ulang turn "+strconv.Itoa(idx)+".")
	r.queuePrompt(msg.ChannelID, "", text, nil, false)
}

func (r *Runner) cmdBtw(args []string, msg InboundMessage) {
	prompt := strings.Join(args, " ")
	if strings.TrimSpace(prompt) == "" {
		r.reply(msg.ChannelID, msg.MessageID, "pakai: /btw <teks> — tanya sampingan yang tidak masuk sesi.")
		return
	}
	r.queuePrompt(msg.ChannelID, msg.MessageID, prompt, nil, true)
}

func (r *Runner) cmdSettings(msg InboundMessage) {
	ag := r.CurrentAgent()
	prov, model, _, cwd := r.RuntimeConfig()
	var sb strings.Builder
	sb.WriteString("pengaturan (read-only):\n")
	sb.WriteString("provider: " + prov + "\n")
	sb.WriteString("model: " + model + "\n")
	sb.WriteString("cwd: " + cwd + "\n")
	sb.WriteString("reasoning: " + displayLevel(ag.Reasoning) + "\n")
	sb.WriteString("tier: " + fastTierName(ag.ServiceTier()) + "\n")
	if r.cfg.CurrentSessionPath != nil {
		if p := r.cfg.CurrentSessionPath(); p != "" {
			sb.WriteString("sesi: " + p + "\n")
		}
	}
	if r.cfg.JailState != nil {
		locked, root := r.cfg.JailState()
		if locked {
			sb.WriteString("sandbox: jailed (" + root + ")")
		} else {
			sb.WriteString("sandbox: unjailed")
		}
	}
	r.reply(msg.ChannelID, msg.MessageID, strings.TrimSpace(sb.String()))
}

func (r *Runner) cmdLogout(args []string, msg InboundMessage) {
	if r.cfg.Logout == nil {
		r.reply(msg.ChannelID, msg.MessageID, "logout tidak tersedia di mode ini.")
		return
	}
	target := ""
	if len(args) > 0 {
		target = args[0]
	}
	text, err := r.cfg.Logout(target)
	if err != nil {
		r.reply(msg.ChannelID, msg.MessageID, "gagal logout: "+err.Error())
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, text)
}

func (r *Runner) cmdSkills(msg InboundMessage) {
	if r.cfg.ListSkills == nil {
		r.reply(msg.ChannelID, msg.MessageID, "daftar skill tidak tersedia di mode ini.")
		return
	}
	lines := r.cfg.ListSkills()
	if len(lines) == 0 {
		r.reply(msg.ChannelID, msg.MessageID, "tidak ada skill yang ditemukan.")
		return
	}
	r.reply(msg.ChannelID, msg.MessageID, "skill:\n"+strings.Join(lines, "\n"))
}
