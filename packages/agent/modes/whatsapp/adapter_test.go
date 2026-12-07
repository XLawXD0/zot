package whatsapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

func TestConfigRoundTrip(t *testing.T) {
	home := t.TempDir()
	want := Config{PhoneNumber: "6281234567890", PushName: "Test", AllowedJID: "6281234567890@s.whatsapp.net"}
	if err := SaveConfig(home, want); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	fi, err := os.Stat(ConfigPath(home))
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	// Windows has no Unix permission bits: files written 0600 still
	// stat as 0666 there, so only enforce the mode on Unix.
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 0600", fi.Mode().Perm())
	}
	got, err := LoadConfig(home)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Missing file loads as zero Config.
	empty, err := LoadConfig(t.TempDir())
	if err != nil {
		t.Fatalf("LoadConfig missing: %v", err)
	}
	if empty != (Config{}) {
		t.Fatalf("missing file: got %+v, want zero", empty)
	}
}

func TestNormalizePhone(t *testing.T) {
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{"", "", false},
		{"+62 812-3456-7890", "6281234567890", false},
		{"6281234567890", "6281234567890", false},
		{"(021) 123456", "021123456", false},
		{"abc", "", true},
		{"123", "", true},
		{"1234567890123456", "", true},
		{"+62 812 3456 7890 x", "", true},
	}
	for _, c := range cases {
		got, err := normalizePhone(c.in)
		if c.wantErr && err == nil {
			t.Errorf("normalizePhone(%q): want error, got %q", c.in, got)
		}
		if !c.wantErr && (err != nil || got != c.want) {
			t.Errorf("normalizePhone(%q) = %q, %v; want %q, nil", c.in, got, err, c.want)
		}
	}
}

func TestExtractText(t *testing.T) {
	a := &Adapter{recent: map[string]*recentMessage{}}

	plain := &events.Message{Message: &waProto.Message{Conversation: proto.String("  hello  ")}}
	text, images := a.extractText(plain)
	if text != "hello" || len(images) != 0 {
		t.Fatalf("plain: text=%q images=%d", text, len(images))
	}

	ext := &events.Message{Message: &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{Text: proto.String("/status")},
	}}
	text, _ = a.extractText(ext)
	if text != "/status" {
		t.Fatalf("extended: text=%q", text)
	}

	// Video captions come through as text; the video itself is skipped.
	vid := &events.Message{Message: &waProto.Message{
		VideoMessage: &waProto.VideoMessage{Caption: proto.String("watch this")},
	}}
	text, images = a.extractText(vid)
	if text != "watch this" || len(images) != 0 {
		t.Fatalf("video: text=%q images=%d", text, len(images))
	}

	// Non-text, non-image messages are ignored.
	sticker := &events.Message{Message: &waProto.Message{
		StickerMessage: &waProto.StickerMessage{},
	}}
	text, images = a.extractText(sticker)
	if text != "" || len(images) != 0 {
		t.Fatalf("sticker: text=%q images=%d", text, len(images))
	}
}

func TestPairingIdentityPrefersPhoneNumber(t *testing.T) {
	lid := types.NewJID("123456789012345", types.HiddenUserServer)
	pn := types.NewJID("6281234567890", types.DefaultUserServer)
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Sender: lid, SenderAlt: pn},
	}
	if got := pairingIdentity(info); got != pn {
		t.Fatalf("pairingIdentity = %s, want %s", got, pn)
	}
	// Without an alternate address, the sender is used as-is.
	info.SenderAlt = types.JID{}
	if got := pairingIdentity(info); got != lid {
		t.Fatalf("pairingIdentity = %s, want %s", got, lid)
	}
}

func TestStatusText(t *testing.T) {
	a := &Adapter{Cfg: &Config{PhoneNumber: "6281234567890"}}
	if got := a.StatusText(); got != "WA 6281234567890" {
		t.Fatalf("StatusText = %q", got)
	}
	a.selfJID = types.NewJID("6289999999999", types.DefaultUserServer)
	if got := a.StatusText(); got != "WA 6289999999999" {
		t.Fatalf("StatusText with selfJID = %q", got)
	}
	a = &Adapter{Cfg: &Config{}}
	if got := a.StatusText(); got != "" {
		t.Fatalf("StatusText unpaired = %q", got)
	}
}

func TestRecentMessageEviction(t *testing.T) {
	a := &Adapter{recent: map[string]*recentMessage{}}
	for i := 0; i < maxRecentMessages+5; i++ {
		a.recordRecent(string(rune('a'+i%26))+string(rune('0'+i%10)), types.JID{}, &waProto.Message{})
	}
	if len(a.recent) > maxRecentMessages || len(a.recentOrder) > maxRecentMessages {
		t.Fatalf("recent cache grew past cap: %d entries", len(a.recent))
	}
}

func TestOpenStoreUnpaired(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	db, container, err := OpenStore(ctx, home, waLog.Noop)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer db.Close()

	// The store file must be private: it will hold identity keys.
	// (Windows has no Unix permission bits, so skip the check there.)
	fi, err := os.Stat(StorePath(home))
	if err != nil {
		t.Fatalf("stat store: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %o, want 0600", fi.Mode().Perm())
	}
	if got := filepath.Dir(StorePath(home)); got != StoreDir(home) {
		t.Fatalf("StoreDir mismatch: %s", got)
	}

	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("GetFirstDevice: %v", err)
	}
	if device == nil || device.ID != nil {
		t.Fatalf("fresh store should have an unpaired device, got %+v", device)
	}
	if IsPaired(home) {
		t.Fatalf("fresh store reports paired")
	}
}

func TestBotInterfaceCompliance(t *testing.T) {
	// The adapter must satisfy bot.BotAdapter at compile time; this
	// assignment fails the build if the interface drifts.
	var _ bot.BotAdapter = (*Adapter)(nil)
}

func TestNotifyConnectOnce(t *testing.T) {
	var (
		mu    sync.Mutex
		sent  []string
		toJID []types.JID
	)
	a := &Adapter{
		Cfg:      &Config{AllowedJID: "6281234567890@s.whatsapp.net"},
		Provider: "dotai",
		Model:    "glm-5.3-flash",
		noticeSender: func(_ context.Context, to types.JID, text string) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, text)
			toJID = append(toJID, to)
			return nil
		},
	}
	// whatsmeow emits Connected on every reconnect; the owner hears
	// the notice only on the first one.
	a.handleEvent(&events.Connected{})
	a.handleEvent(&events.Connected{})
	a.handleEvent(&events.Connected{})

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("notice sends = %d, want 1", len(sent))
	}
	if sent[0] != "Zot terhubung — dotai/glm-5.3-flash" {
		t.Fatalf("notice text = %q, want %q", sent[0], "Zot terhubung — dotai/glm-5.3-flash")
	}
	if toJID[0].String() != "6281234567890@s.whatsapp.net" {
		t.Fatalf("notice JID = %s, want 6281234567890@s.whatsapp.net", toJID[0])
	}
}

func TestNotifyConnectFailureStillCountsAsNotified(t *testing.T) {
	var (
		mu      sync.Mutex
		attempt int
	)
	a := &Adapter{
		Cfg:      &Config{AllowedJID: "6281234567890@s.whatsapp.net"},
		Provider: "dotai",
		Model:    "glm-5.3-flash",
		noticeSender: func(_ context.Context, _ types.JID, _ string) error {
			mu.Lock()
			defer mu.Unlock()
			attempt++
			return errors.New("send failed")
		},
	}
	a.handleEvent(&events.Connected{})
	a.handleEvent(&events.Connected{})

	mu.Lock()
	defer mu.Unlock()
	if attempt != 1 {
		t.Fatalf("notice attempts = %d, want 1 (a failed send still counts as the one notice)", attempt)
	}
}

func TestNotifyConnectSkipsWhenUnpaired(t *testing.T) {
	a := &Adapter{
		Cfg: &Config{},
		noticeSender: func(_ context.Context, _ types.JID, _ string) error {
			t.Fatal("notice must not be sent when nobody has claimed the bot")
			return nil
		},
	}
	// No client at all: the unpaired path must return before touching it.
	a.handleEvent(&events.Connected{})
}
