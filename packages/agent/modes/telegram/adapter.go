package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	"github.com/patriceckhart/zot/packages/provider"
)

// Adapter implements bot.BotAdapter for Telegram.
type Adapter struct {
	Client *Client

	Cfg *Config

	Save func(Config) error

	// Provider and Model name the backend the daemon started with;
	// they are shown in the one-line connect notice.
	Provider string
	Model    string

	mu       sync.Mutex
	notified bool
}

// NewAdapter creates a Telegram adapter.
func NewAdapter(client *Client, cfg *Config, save func(Config) error) *Adapter {
	return &Adapter{Client: client, Cfg: cfg, Save: save}
}

var defaultBotCommands = []BotCommand{
	{Command: "start", Description: "Mulai & pairing bot"},
	{Command: "menu", Description: "Menu tombol semua command"},
	{Command: "help", Description: "Bantuan & daftar command"},
	{Command: "status", Description: "Status agent & provider"},
	{Command: "model", Description: "Semua model (semua provider)"},
	{Command: "addprovider", Description: "Tambah/ubah provider (pilih dari daftar)"},
	{Command: "addmodel", Description: "Tambah ID model ke provider"},
	{Command: "sessions", Description: "Daftar / pindah sesi"},
	{Command: "rename", Description: "Ganti nama sesi"},
	{Command: "new", Description: "Mulai sesi baru"},
	{Command: "session", Description: "Info sesi aktif"},
	{Command: "clear", Description: "Bersihkan transkrip"},
	{Command: "compact", Description: "Ringkas transkrip"},
	{Command: "study", Description: "Baca semua file di direktori"},
	{Command: "reasoning", Description: "Atur level reasoning"},
	{Command: "fast", Description: "Mode cepat on/off/ultrafast"},
	{Command: "jail", Description: "Kunci tool ke direktori ini"},
	{Command: "unjail", Description: "Buka kunci tool"},
	{Command: "jump", Description: "Kirim ulang turn lama"},
	{Command: "btw", Description: "Tanya sampingan (di luar sesi)"},
	{Command: "settings", Description: "Lihat pengaturan"},
	{Command: "skills", Description: "Daftar skill"},
	{Command: "logout", Description: "Hapus kredensial provider"},
	{Command: "stop", Description: "Hentikan turn yang sedang jalan"},
}

// Run drives the Telegram long-polling loop.  It performs initial
// GetMe, handles pairing, and dispatches inbound messages to the
// generic handler / commandHandler callbacks.
func (a *Adapter) Run(ctx context.Context,
	handler func(bot.InboundMessage),
	commandHandler func(bot.Command, bot.InboundMessage),
) error {
	if a.Cfg.BotToken == "" {
		return fmt.Errorf("no bot token configured; run `zot bot setup` first")
	}

	me, err := a.Client.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("getMe: %w", err)
	}

	if err := a.Client.DeleteWebhook(ctx, false); err != nil {
		return fmt.Errorf("remove telegram webhook before polling: %w", err)
	}

	// Keep the stored username/id in sync with the actual bot.
	if a.Cfg.BotID != me.ID || a.Cfg.BotUsername != me.Username {
		a.Cfg.BotID = me.ID
		a.Cfg.BotUsername = me.Username
		_ = a.Save(*a.Cfg)
	}

	fmt.Printf("telegram bridge online as @%s (id=%d)\n", me.Username, me.ID)

	if a.Cfg.AllowedUserID == 0 {
		fmt.Println("no user paired yet — send /start to the bot from Telegram to claim it")
	} else {
		fmt.Printf("paired with telegram user id %d\n", a.Cfg.AllowedUserID)
	}

	if err := a.Client.SetMyCommands(ctx, defaultBotCommands); err != nil {
		fmt.Fprintln(stderr(), "telegram: setMyCommands:", logLine(err, a.Cfg.BotToken))
	}

	// Tell the owner the daemon is up, once per start. This sits
	// outside the poll loop below, so a transient long-poll reconnect
	// never re-sends it.
	a.notifyConnect(ctx)

	return a.pollLoop(ctx, handler, commandHandler)
}

// notifyConnect sends the one-line "connected" notice to the paired
// owner, once per daemon start. No owner paired yet means nobody to
// tell; a failed send is logged and never fatal.
func (a *Adapter) notifyConnect(ctx context.Context) {
	a.mu.Lock()
	if a.notified {
		a.mu.Unlock()
		return
	}
	a.notified = true
	a.mu.Unlock()

	if a.Cfg.AllowedUserID == 0 {
		return
	}
	if err := a.Client.SendMessage(ctx, a.Cfg.AllowedUserID, bot.ConnectNotice(a.Provider, a.Model), 0); err != nil {
		fmt.Fprintln(stderr(), "telegram: connect notice:", logLine(err, a.Cfg.BotToken))
	}
}

// pollLoop long-polls Telegram for updates and dispatches them.
func (a *Adapter) pollLoop(ctx context.Context,
	handler func(bot.InboundMessage),
	commandHandler func(bot.Command, bot.InboundMessage),
) error {
	backoff := time.Second

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		updates, err := a.Client.GetUpdates(ctx, a.Cfg.LastUpdateID+1, 30)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			fmt.Fprintln(stderr(), "telegram: getUpdates error:", logLine(err, a.Cfg.BotToken))

			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}

			if backoff < 30*time.Second {
				backoff *= 2
			}

			continue
		}

		backoff = time.Second

		for _, u := range updates {
			a.handleUpdate(ctx, u, handler, commandHandler)
			a.Cfg.LastUpdateID = u.UpdateID
			_ = a.Save(*a.Cfg)
		}
	}
}

// handleUpdate processes a single Telegram update.  Telegram-specific
// concerns (pairing, user filtering, image download) live here; the
// generic callbacks are called for normal messages and commands.
func (a *Adapter) handleUpdate(ctx context.Context, u Update,
	handler func(bot.InboundMessage),
	commandHandler func(bot.Command, bot.InboundMessage),
) {
	if u.CallbackQuery != nil {
		a.handleCallbackQuery(ctx, u.CallbackQuery, commandHandler)
		return
	}

	msg := u.Message

	if msg == nil {
		msg = u.Edited
	}

	if msg == nil || msg.From == nil || msg.From.IsBot {
		return
	}

	if msg.Chat.Type != "private" {
		return
	}

	chanID := fmt.Sprintf("%d", msg.Chat.ID)

	msgID := fmt.Sprintf("%d", msg.MessageID)

	// Pairing: first user who sends /start claims the bridge.
	text := strings.TrimSpace(msg.Text)

	command, isCommand := bot.ParseCommand(text)

	if a.Cfg.AllowedUserID == 0 {
		if isCommand && command == bot.CmdStart {
			a.Cfg.AllowedUserID = msg.From.ID

			_ = a.Save(*a.Cfg)

			_ = a.Client.SendMessage(ctx, msg.Chat.ID,
				fmt.Sprintf("paired with @%s. send any message and i'll forward it to zot.", msg.From.Username),
				msg.MessageID)

			return
		}

		_ = a.Client.SendMessage(ctx, msg.Chat.ID,
			"this bot isn't paired yet. send /start to claim it.",
			msg.MessageID)

		return
	}

	// Enforce allowed user.
	if msg.From.ID != a.Cfg.AllowedUserID {
		_ = a.Client.SendMessage(ctx, msg.Chat.ID,
			"this bot is paired with a different user.",
			msg.MessageID)

		return
	}

	inbound := bot.InboundMessage{
		ChannelID: chanID,

		MessageID: msgID,
	}

	// Built-in commands that bypass the agent.
	if isCommand {
		inbound.Text = text
		commandHandler(command, inbound)

		return
	}

	if bot.IsStopCommand(text) {
		commandHandler(bot.CmdStop, inbound)

		return
	}

	// Build the prompt: combine text + caption; download image attachments.
	prompt := strings.TrimSpace(msg.Text)

	if msg.Caption != "" {
		if prompt != "" {
			prompt += "\n"
		}

		prompt += msg.Caption
	}

	var images []provider.ImageBlock

	if len(msg.Photo) > 0 {
		largest := msg.Photo[len(msg.Photo)-1]

		if data, mime, err := a.download(ctx, largest.FileID, ""); err == nil {
			images = append(images, provider.ImageBlock{MimeType: mime, Data: data})
		} else {
			fmt.Fprintln(stderr(), "telegram: download photo:", logLine(err, a.Cfg.BotToken))
		}
	}

	if msg.Document != nil && bot.IsImageMIME(msg.Document.MimeType) {
		if data, mime, err := a.download(ctx, msg.Document.FileID, msg.Document.MimeType); err == nil {
			images = append(images, provider.ImageBlock{MimeType: mime, Data: data})
		}
	}

	inbound.Text = prompt

	inbound.Images = images

	handler(inbound)
}

// Send delivers a reply to a Telegram chat.  channelID is parsed back
// to int64.  Messages are chunked to 4000 runes (Telegram limit 4096).
func (a *Adapter) Send(ctx context.Context, channelID, text string, opts bot.SendOptions) error {
	chatID, err := strconv.ParseInt(channelID, 10, 64)

	if err != nil {
		return fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}

	replyTo := 0

	if opts.ReplyToMessageID != "" {
		if n, err := strconv.Atoi(opts.ReplyToMessageID); err == nil {
			replyTo = n
		}
	}

	if opts.Markdown {
		// HTML widgets first (Bot API 10.4), in case Telegram
		// re-enables them in production; they render the reference
		// style at full size. The primary rich path is
		// rich_message.html: blocks are accepted by the server but
		// render small without code headers on the user's phone.
		// Fallback chain: widget -> rich html -> rich blocks ->
		// rich markdown -> HTML subset -> plain. Chunk fence-safely
		// at 8000 runes so every fallback level covers the same text.
		for ci, chunk := range bot.ChunkRichMarkdown(text, 8000) {
			widgets := bot.MarkdownToWidgets(chunk, ci == 0)
			widgetSent := 0
			var widgetErr error
			for _, w := range widgets {
				if widgetErr = a.Client.SendWidget(ctx, chatID, w.HTML, w.Caption, replyTo); widgetErr != nil {
					break
				}
				widgetSent++
				replyTo = 0
			}
			if widgetErr == nil {
				continue
			}
			if widgetSent > 0 {
				fmt.Fprintln(stderr(), "telegram: widget rejected after partial send:", logLine(widgetErr, a.Cfg.BotToken))
				return widgetErr
			}
			fmt.Fprintln(stderr(), "telegram: widget rejected, falling back to rich html:", logLine(widgetErr, a.Cfg.BotToken))
			htmlSent := 0
			var richHTMLErr error
			// Tool cards render as a collapsible details card on
			// this path only; every other fallback level sends
			// the same markdown unwrapped. Continuation chunks
			// of an oversized card keep the card title.
			var htmlChunks []string
			if opts.ToolCard && ci == 0 {
				htmlChunks = bot.ToolCardToRichHTMLChunks(chunk, 8000)
			} else if opts.ToolCard {
				title := bot.ToolCardTitle(text)
				for _, c := range bot.MarkdownToRichHTMLChunks(chunk, false, 8000) {
					if c != "" {
						htmlChunks = append(htmlChunks, bot.WrapRichHTMLDetails(c, title))
					}
				}
			} else {
				htmlChunks = bot.MarkdownToRichHTMLChunks(chunk, ci == 0, 8000)
			}
			for _, htmlChunk := range htmlChunks {
				if htmlChunk == "" {
					continue
				}
				if richHTMLErr = a.Client.SendRichHTML(ctx, chatID, htmlChunk, replyTo); richHTMLErr != nil {
					break
				}
				htmlSent++
				replyTo = 0
			}
			if richHTMLErr == nil {
				continue
			}
			if htmlSent > 0 {
				fmt.Fprintln(stderr(), "telegram: rich html rejected after partial send:", logLine(richHTMLErr, a.Cfg.BotToken))
				return richHTMLErr
			}
			fmt.Fprintln(stderr(), "telegram: rich html rejected, falling back to rich blocks:", logLine(richHTMLErr, a.Cfg.BotToken))
			blocks := bot.MarkdownToRichBlocks(chunk, ci == 0)
			sent := 0
			var blockErr error
			for _, blockChunk := range bot.ChunkRichBlocks(blocks, 8000) {
				if len(blockChunk) == 0 {
					continue
				}
				if blockErr = a.Client.SendRichBlocks(ctx, chatID, blockChunk, replyTo); blockErr != nil {
					break
				}
				sent++
				replyTo = 0
			}
			if blockErr == nil {
				continue
			}
			if sent > 0 {
				// Part of the chunk already landed as blocks;
				// resending it as markdown would duplicate it.
				fmt.Fprintln(stderr(), "telegram: rich blocks rejected after partial send:", logLine(blockErr, a.Cfg.BotToken))
				return blockErr
			}
			fmt.Fprintln(stderr(), "telegram: rich blocks rejected, falling back to markdown:", logLine(blockErr, a.Cfg.BotToken))
			polished := bot.PolishRichMarkdown(chunk)
			if err := a.Client.SendRichMessage(ctx, chatID, polished, replyTo); err == nil {
				replyTo = 0
				continue
			} else {
				fmt.Fprintln(stderr(), "telegram: rich markdown rejected, falling back to html:", logLine(err, a.Cfg.BotToken))
			}
			for _, sub := range bot.ChunkMessage(polished, 4000) {
				if err := a.Client.SendMessageHTML(ctx, chatID, bot.MarkdownToTelegramHTML(sub), replyTo); err == nil {
					replyTo = 0
					continue
				} else {
					fmt.Fprintln(stderr(), "telegram: html rejected, falling back to plain:", logLine(err, a.Cfg.BotToken))
				}
				if err := a.Client.SendMessage(ctx, chatID, sub, replyTo); err != nil {
					fmt.Fprintln(stderr(), "telegram: plain send failed:", logLine(err, a.Cfg.BotToken))
					return err
				}
				replyTo = 0
			}
		}
		return nil
	}
	for _, chunk := range bot.ChunkMessage(text, 4000) {
		if err := a.Client.SendMessage(ctx, chatID, chunk, replyTo); err != nil {
			return err
		}

		// Only the first chunk should be threaded under the original message.
		replyTo = 0
	}

	return nil
}

func (a *Adapter) SendWithID(ctx context.Context, channelID, text string, opts bot.SendOptions) (int, error) {
	chatID, err := strconv.ParseInt(channelID, 10, 64)

	if err != nil {
		return 0, fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}

	replyTo := 0

	if opts.ReplyToMessageID != "" {
		if n, err := strconv.Atoi(opts.ReplyToMessageID); err == nil {
			replyTo = n
		}
	}

	chunks := bot.ChunkMessage(text, 4000)
	if len(chunks) == 0 {
		return 0, nil
	}

	msg, err := a.Client.SendMessageWithID(ctx, chatID, chunks[0], replyTo)
	if err != nil {
		return 0, err
	}

	for _, chunk := range chunks[1:] {
		if err := a.Client.SendMessage(ctx, chatID, chunk, 0); err != nil {
			return msg.MessageID, err
		}
	}

	return msg.MessageID, nil
}

func (a *Adapter) Edit(ctx context.Context, channelID string, messageID int, text string) error {
	chatID, err := strconv.ParseInt(channelID, 10, 64)

	if err != nil {
		return fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}

	return a.Client.EditMessageText(ctx, chatID, messageID, text)
}

// IndicateWorking keeps Telegram's "typing..." indicator alive until
// the returned stop function is called.
func (a *Adapter) IndicateWorking(ctx context.Context, channelID string) (stop func()) {
	chatID, err := strconv.ParseInt(channelID, 10, 64)

	if err != nil {
		return func() {}
	}

	tctx, cancel := context.WithCancel(ctx)

	go func() {
		for {
			_ = a.Client.SendChatAction(tctx, chatID, "typing")

			select {
			case <-tctx.Done():
				return
			case <-time.After(4 * time.Second):
			}
		}
	}()

	return cancel
}

// StatusText returns the bot's @username for inclusion in /status.
func (a *Adapter) StatusText() string {
	if a.Cfg.BotUsername != "" {
		return "@" + a.Cfg.BotUsername
	}

	return ""
}

// download fetches a file from Telegram and returns bytes + mime.
func (a *Adapter) download(ctx context.Context, fileID, mime string) ([]byte, string, error) {
	f, err := a.Client.GetFile(ctx, fileID)

	if err != nil {
		return nil, "", err
	}

	data, err := a.Client.DownloadFile(ctx, f.FilePath)

	if err != nil {
		return nil, "", err
	}

	if mime == "" {
		mime = bot.GuessImageMIME(f.FilePath)
	}

	return data, mime, nil
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

func buildMenuKeyboard(buttons []bot.MenuButton, columns int) InlineKeyboardMarkup {
	if columns < 1 {
		columns = 1
	}
	rows := [][]InlineKeyboardButton{}
	for i := 0; i < len(buttons); i += columns {
		end := i + columns
		if end > len(buttons) {
			end = len(buttons)
		}
		row := make([]InlineKeyboardButton, 0, end-i)
		for _, b := range buttons[i:end] {
			row = append(row, InlineKeyboardButton{Text: b.Text, CallbackData: b.Data})
		}
		rows = append(rows, row)
	}
	return InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *Adapter) SendMenu(ctx context.Context, channelID, text string, buttons []bot.MenuButton, columns int) (int, error) {
	chatID, err := strconv.ParseInt(channelID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}
	msg, err := a.Client.SendMessageWithMarkup(ctx, chatID, text, 0, buildMenuKeyboard(buttons, columns))
	if err != nil {
		return 0, err
	}
	return msg.MessageID, nil
}

func (a *Adapter) EditMenu(ctx context.Context, channelID string, messageID int, text string, buttons []bot.MenuButton, columns int) error {
	chatID, err := strconv.ParseInt(channelID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}
	return a.Client.EditMessageTextWithMarkup(ctx, chatID, messageID, text, buildMenuKeyboard(buttons, columns))
}

func (a *Adapter) handleCallbackQuery(ctx context.Context, cq *CallbackQuery, commandHandler func(bot.Command, bot.InboundMessage)) {
	if a.Cfg.AllowedUserID == 0 {
		_ = a.Client.AnswerCallbackQuery(ctx, cq.ID, "bot belum pairing, kirim /start dulu.")
		return
	}
	if cq.From == nil || cq.From.ID != a.Cfg.AllowedUserID {
		_ = a.Client.AnswerCallbackQuery(ctx, cq.ID, "bot ini sudah dipasangkan dengan pengguna lain.")
		return
	}
	if cq.Message == nil {
		_ = a.Client.AnswerCallbackQuery(ctx, cq.ID, "")
		return
	}
	_ = a.Client.AnswerCallbackQuery(ctx, cq.ID, "")
	commandHandler(bot.CmdCallback, bot.InboundMessage{
		ChannelID: fmt.Sprintf("%d", cq.Message.Chat.ID),
		MessageID: fmt.Sprintf("%d", cq.Message.MessageID),
		Text:      cq.Data,
	})
}
