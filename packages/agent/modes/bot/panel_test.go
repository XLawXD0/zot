package bot

import (
	"context"
	"strings"
	"testing"
)

type menuCaptureAdapter struct {
	testAdapter
	texts   []string
	buttons []MenuButton
}

func (a *menuCaptureAdapter) SendMenu(_ context.Context, _, text string, buttons []MenuButton, _ int) (int, error) {
	a.texts = append(a.texts, text)
	a.buttons = buttons
	return 1, nil
}
func (a *menuCaptureAdapter) EditMenu(context.Context, string, int, string, []MenuButton, int) error {
	return nil
}

func TestStartPanelAndQueueControls(t *testing.T) {
	adapter := &menuCaptureAdapter{}
	r := NewRunner(adapter, nil, Config{Provider: "dotai", Model: "glm-5.3-flash", CWD: "/tmp"})
	r.sendStartPanel("1")
	if len(adapter.texts) == 0 || !strings.Contains(adapter.texts[0], "operator") ||
		!strings.Contains(adapter.texts[0], "glm-5.3-flash") {
		t.Fatalf("start panel text = %v", adapter.texts)
	}
	foundQueue := false
	for _, b := range adapter.buttons {
		if b.Data == "c:/queue" {
			foundQueue = true
		}
	}
	if !foundQueue {
		t.Fatal("start panel missing queue button")
	}

	r.queue = []queuedTurn{{prompt: "first"}, {prompt: "second"}, {prompt: "third"}}
	r.callbackQueue(InboundMessage{ChannelID: "1"}, "up:3")
	if r.queue[0].prompt != "third" {
		t.Fatalf("promote failed: %+v", r.queue)
	}
	r.callbackQueue(InboundMessage{ChannelID: "1"}, "del:2")
	if len(r.queue) != 2 || r.queue[1].prompt != "second" {
		t.Fatalf("delete failed: %+v", r.queue)
	}
	if cmd, ok := ParseCommand("/queue"); !ok || cmd != CmdQueue {
		t.Fatal("/queue not parsed")
	}
}

func TestMarkdownToTelegramHTML(t *testing.T) {
	got := MarkdownToTelegramHTML("# Judul\n**tebal** `kode` <script>\n```go\nx < y\n```\n[link](https://example.com)")
	for _, want := range []string{"<b>Judul</b>", "<b>tebal</b>", "<code>kode</code>", "&lt;script&gt;", "<pre>x &lt; y</pre>", `<a href="https://example.com">link</a>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}
