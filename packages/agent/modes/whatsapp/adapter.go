package whatsapp

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	"github.com/patriceckhart/zot/packages/provider"
	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// maxRecentMessages bounds the reply-quote cache: only messages seen
// since the daemon started can be quoted, and only the newest few are
// kept.
const maxRecentMessages = 100

// recentMessage is an inbound message kept so a later reply can quote
// it (WhatsApp needs the original message proto, not just its id).
type recentMessage struct {
	sender types.JID
	msg    *waProto.Message
}

// Adapter implements bot.BotAdapter for WhatsApp via whatsmeow.
type Adapter struct {
	Client *whatsmeow.Client

	Cfg *Config

	Save func(Config) error

	// db is the session store connection opened for this adapter; Run
	// closes it on exit.
	db *sql.DB

	selfJID types.JID

	// Provider and Model name the backend the daemon started with;
	// they are shown in the one-line connect notice.
	Provider string
	Model    string

	// noticeSender delivers the connect notice; nil means sendText.
	// It exists so tests can observe the notice without a live
	// WhatsApp client, the same way Save is injected.
	noticeSender func(ctx context.Context, to types.JID, text string) error

	// notified guards the connect notice: whatsmeow emits Connected
	// on every reconnect, but the owner hears it once per start.
	notified bool

	mu             sync.Mutex
	recent         map[string]*recentMessage
	recentOrder    []string
	handler        func(bot.InboundMessage)
	commandHandler func(bot.Command, bot.InboundMessage)
	runCancel      context.CancelFunc
}

// NewAdapter creates a WhatsApp adapter. db may be nil (tests); Run
// only closes it when non-nil.
func NewAdapter(client *whatsmeow.Client, cfg *Config, save func(Config) error, db *sql.DB) *Adapter {
	a := &Adapter{
		Client: client,
		Cfg:    cfg,
		Save:   save,
		db:     db,
		recent: map[string]*recentMessage{},
	}
	if client != nil && client.Store != nil && client.Store.ID != nil {
		a.selfJID = *client.Store.ID
	}
	return a
}

// Run connects as the linked device and dispatches inbound direct
// messages to the generic handler / commandHandler callbacks. Blocks
// until ctx is done or the session dies (logout / stream replaced).
func (a *Adapter) Run(ctx context.Context,
	handler func(bot.InboundMessage),
	commandHandler func(bot.Command, bot.InboundMessage),
) error {
	if a.Client == nil || a.Client.Store == nil || a.Client.Store.ID == nil {
		return fmt.Errorf("whatsapp is not paired; run `zot whatsapp-bot setup` first")
	}
	a.selfJID = *a.Client.Store.ID

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.handler = handler
	a.commandHandler = commandHandler
	a.runCancel = cancel

	a.Client.AddEventHandler(a.handleEvent)

	if err := a.Client.Connect(); err != nil {
		return fmt.Errorf("whatsapp connect: %w", err)
	}
	if !a.Client.WaitForConnection(30 * time.Second) {
		fmt.Fprintln(stderr(), "whatsapp: connect timed out — still waiting for the socket")
	}

	fmt.Printf("whatsapp bridge online as %s\n", a.selfJID.User)
	if a.Cfg.AllowedJID == "" {
		fmt.Println("no user paired yet — send any message to this number from WhatsApp to claim it")
	} else {
		fmt.Printf("paired with %s\n", a.Cfg.AllowedJID)
	}

	<-runCtx.Done()
	a.Client.Disconnect()
	if a.db != nil {
		_ = a.db.Close()
	}
	return runCtx.Err()
}

// handleEvent routes whatsmeow events. Session-death events stop the
// run loop so the daemon exits visibly instead of idling on a dead
// session (the same reason a revoked Telegram token kills its daemon).
func (a *Adapter) handleEvent(evt interface{}) {
	switch v := evt.(type) {
	case *events.Message:
		a.handleMessage(v)
	case *events.Connected:
		fmt.Fprintln(stderr(), "whatsapp: connected")
		a.notifyConnect()
	case *events.Disconnected:
		fmt.Fprintln(stderr(), "whatsapp: disconnected (reconnecting)")
	case *events.LoggedOut:
		fmt.Fprintln(stderr(), "whatsapp: logged out — session expired (401). run `zot whatsapp-bot setup` again after `zot whatsapp-bot reset`")
		if a.runCancel != nil {
			a.runCancel()
		}
	case *events.StreamReplaced:
		fmt.Fprintln(stderr(), "whatsapp: connection replaced by another device — stopping")
		if a.runCancel != nil {
			a.runCancel()
		}
	}
}

// notifyConnect sends the one-line "connected" notice to the paired
// user, once per daemon start. Nobody has claimed the bot yet means
// nobody to tell; a failed send is logged and never fatal.
func (a *Adapter) notifyConnect() {
	a.mu.Lock()
	if a.notified {
		a.mu.Unlock()
		return
	}
	a.notified = true
	a.mu.Unlock()

	if a.Cfg.AllowedJID == "" {
		return
	}
	to, err := types.ParseJID(a.Cfg.AllowedJID)
	if err != nil {
		fmt.Fprintln(stderr(), "whatsapp: connect notice: bad allowed_jid:", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	send := a.noticeSender
	if send == nil {
		send = a.sendText
	}
	if err := send(ctx, to, bot.ConnectNotice(a.Provider, a.Model)); err != nil {
		fmt.Fprintln(stderr(), "whatsapp: connect notice:", err)
	}
}

// handleMessage processes one inbound WhatsApp message. Protocol
// concerns (pairing, filtering, image download) live here; the generic
// callbacks are called for normal messages and commands.
func (a *Adapter) handleMessage(m *events.Message) {
	info := m.Info

	// Status broadcasts, groups, and channels are not DMs.
	if info.Chat == types.StatusBroadcastJID || info.IsGroup {
		return
	}
	if m.Message == nil {
		return
	}

	text, images := a.extractText(m)
	if text == "" && len(images) == 0 {
		return
	}

	chanID := info.Chat.String()
	msgID := string(info.ID)

	a.recordRecent(msgID, info.Sender, m.Message)

	// Pairing: the first sender claims the bot. Prefer the phone-number
	// form of the sender over a LID so the pairing survives addressing
	// changes; the chat JID itself is still used for replies.
	sender := pairingIdentity(info)

	if a.Cfg.AllowedJID == "" {
		a.Cfg.AllowedJID = sender.String()
		_ = a.Save(*a.Cfg)
		_ = a.sendText(context.Background(), info.Chat,
			fmt.Sprintf("paired with %s. send any message and i'll forward it to zot.", sender.User))
		return
	}

	if sender.String() != a.Cfg.AllowedJID {
		_ = a.sendText(context.Background(), info.Chat,
			"this bot is paired with a different user.")
		return
	}

	inbound := bot.InboundMessage{
		ChannelID: chanID,
		MessageID: msgID,
		Text:      text,
		Images:    images,
	}

	if command, isCommand := bot.ParseCommand(text); isCommand {
		a.commandHandler(command, inbound)
		return
	}
	if bot.IsStopCommand(text) {
		a.commandHandler(bot.CmdStop, inbound)
		return
	}

	a.handler(inbound)
}

// pairingIdentity returns the stable identity of the sender: the
// phone-number (s.whatsapp.net) address when WhatsApp reports one,
// otherwise the address as reported.
func pairingIdentity(info types.MessageInfo) types.JID {
	if info.SenderAlt.Server == types.DefaultUserServer && info.SenderAlt.User != "" {
		return info.SenderAlt
	}
	return info.Sender
}

// extractText pulls the prompt text and any image attachments out of
// an inbound message. Text messages, captions, and image documents
// are supported; video captions come through as text but the video
// itself is not downloaded (see README).
func (a *Adapter) extractText(m *events.Message) (string, []provider.ImageBlock) {
	msg := m.Message
	var text string
	var images []provider.ImageBlock

	download := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		data, err := a.Client.DownloadAny(ctx, msg)
		if err != nil {
			fmt.Fprintln(stderr(), "whatsapp: download media:", err)
			return
		}
		mime := mediaMIME(msg)
		if !bot.IsImageMIME(mime) {
			return
		}
		images = append(images, provider.ImageBlock{MimeType: mime, Data: data})
	}

	switch {
	case msg.GetConversation() != "":
		text = msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		text = msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage() != nil:
		text = msg.GetImageMessage().GetCaption()
		download()
	case msg.GetDocumentMessage() != nil:
		text = msg.GetDocumentMessage().GetCaption()
		if bot.IsImageMIME(msg.GetDocumentMessage().GetMimetype()) {
			download()
		}
	case msg.GetVideoMessage() != nil:
		text = msg.GetVideoMessage().GetCaption()
	}

	return strings.TrimSpace(text), images
}

// mediaMIME returns the MIME type of the downloadable part of msg.
func mediaMIME(msg *waProto.Message) string {
	switch {
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetMimetype()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetMimetype()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetMimetype()
	}
	return ""
}

// recordRecent remembers an inbound message for later reply quoting.
func (a *Adapter) recordRecent(id string, sender types.JID, msg *waProto.Message) {
	if id == "" || msg == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.recent[id]; !ok {
		a.recentOrder = append(a.recentOrder, id)
	}
	a.recent[id] = &recentMessage{sender: sender, msg: msg}
	for len(a.recentOrder) > maxRecentMessages {
		oldest := a.recentOrder[0]
		a.recentOrder = a.recentOrder[1:]
		delete(a.recent, oldest)
	}
}

func (a *Adapter) recentMessage(id string) (*recentMessage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.recent[id]
	return m, ok
}

// Send delivers a reply to a WhatsApp chat. channelID is a JID string
// (e.g. "6281234567890@s.whatsapp.net"). Messages are chunked to 4000
// runes, like the Telegram adapter.
func (a *Adapter) Send(ctx context.Context, channelID, text string, opts bot.SendOptions) error {
	to, err := types.ParseJID(channelID)
	if err != nil {
		return fmt.Errorf("invalid channelID %q: %w", channelID, err)
	}
	replyTo := opts.ReplyToMessageID
	for _, chunk := range bot.ChunkMessage(text, 4000) {
		if err := a.sendOne(ctx, to, chunk, replyTo); err != nil {
			return err
		}
		// Only the first chunk should quote the original message.
		replyTo = ""
	}
	return nil
}

func (a *Adapter) sendOne(ctx context.Context, to types.JID, text, replyTo string) error {
	var msg *waProto.Message
	if replyTo != "" {
		if orig, ok := a.recentMessage(replyTo); ok {
			msg = &waProto.Message{
				ExtendedTextMessage: &waProto.ExtendedTextMessage{
					Text: proto.String(text),
					ContextInfo: &waProto.ContextInfo{
						StanzaID:      proto.String(replyTo),
						Participant:   proto.String(orig.sender.String()),
						QuotedMessage: orig.msg,
					},
				},
			}
		}
	}
	if msg == nil {
		msg = &waProto.Message{Conversation: proto.String(text)}
	}
	_, err := a.Client.SendMessage(ctx, to, msg)
	return err
}

// sendText is a small helper for pairing notices (no quoting).
func (a *Adapter) sendText(ctx context.Context, to types.JID, text string) error {
	_, err := a.Client.SendMessage(ctx, to, &waProto.Message{Conversation: proto.String(text)})
	return err
}

// IndicateWorking keeps WhatsApp's "typing…" indicator alive until
// the returned stop function is called.
func (a *Adapter) IndicateWorking(ctx context.Context, channelID string) (stop func()) {
	to, err := types.ParseJID(channelID)
	if err != nil {
		return func() {}
	}
	tctx, cancel := context.WithCancel(ctx)
	go func() {
		for {
			_ = a.Client.SendChatPresence(tctx, to, types.ChatPresenceComposing, types.ChatPresenceMediaText)
			select {
			case <-tctx.Done():
				_ = a.Client.SendChatPresence(context.Background(), to, types.ChatPresencePaused, types.ChatPresenceMediaText)
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	return cancel
}

// StatusText returns the linked number for inclusion in /status.
func (a *Adapter) StatusText() string {
	if a.selfJID.User != "" {
		return "WA " + a.selfJID.User
	}
	if a.Cfg != nil && a.Cfg.PhoneNumber != "" {
		return "WA " + a.Cfg.PhoneNumber
	}
	return ""
}
