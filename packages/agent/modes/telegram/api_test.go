package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
	"github.com/patriceckhart/zot/packages/provider"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func telegramResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func testClient(transport http.RoundTripper) *Client {
	return &Client{
		token: "test",
		http:  &http.Client{Transport: transport},
	}
}

func TestClientDeleteWebhookPreservesPendingUpdates(t *testing.T) {
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", req.Method)
		}
		if req.URL.Path != "/bottest/deleteWebhook" {
			t.Fatalf("path = %q, want deleteWebhook endpoint", req.URL.Path)
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]bool
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if got["drop_pending_updates"] {
			t.Fatal("drop_pending_updates = true, want false")
		}
		return telegramResponse(`{"ok":true,"result":true}`), nil
	}))

	if err := client.DeleteWebhook(context.Background(), false); err != nil {
		t.Fatalf("DeleteWebhook() error = %v", err)
	}
}

func TestClientDeleteWebhookRejectsAPIFailure(t *testing.T) {
	client := testClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return telegramResponse(`{"ok":false,"description":"not allowed","result":false}`), nil
	}))

	err := client.DeleteWebhook(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "deleteWebhook: not allowed") {
		t.Fatalf("DeleteWebhook() error = %v, want Telegram API error", err)
	}
}

func TestAdapterCommandsAreCaseInsensitive(t *testing.T) {
	cfg := Config{AllowedUserID: 42}
	adapter := NewAdapter(nil, &cfg, func(Config) error { return nil })
	var got bot.Command
	var called bool
	adapter.handleUpdate(context.Background(), Update{Message: &Message{
		MessageID: 1,
		From:      &User{ID: 42},
		Chat:      Chat{ID: 7, Type: "private"},
		Text:      "/STOP",
	}}, func(bot.InboundMessage) {
		t.Fatal("uppercase slash command was forwarded as a prompt")
	}, func(command bot.Command, _ bot.InboundMessage) {
		got = command
		called = true
	})
	if !called || got != bot.CmdStop {
		t.Fatalf("command = %v, called = %v, want CmdStop", got, called)
	}
}

func TestAdapterRunDeletesWebhookBeforePolling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu    sync.Mutex
		calls []string
	)
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, endpoint)
		mu.Unlock()
		switch endpoint {
		case "getMe":
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		case "deleteWebhook":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "setMyCommands":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "getUpdates":
			cancel()
			return telegramResponse(`{"ok":true,"result":[]}`), nil
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
			return nil, errors.New("unreachable")
		}
	}))
	cfg := Config{BotToken: "test", BotID: 1, BotUsername: "zot_test"}
	adapter := NewAdapter(client, &cfg, func(Config) error { return nil })

	err := adapter.Run(ctx, func(bot.InboundMessage) {}, func(bot.Command, bot.InboundMessage) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"getMe", "deleteWebhook", "setMyCommands", "getUpdates"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("API calls = %v, want %v", calls, want)
	}
}

func TestBridgeStartDeletesWebhookBeforePolling(t *testing.T) {
	pollStarted := make(chan struct{})
	var pollOnce sync.Once
	var (
		mu    sync.Mutex
		calls []string
	)
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, endpoint)
		mu.Unlock()
		switch endpoint {
		case "getMe":
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		case "deleteWebhook":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "getUpdates":
			pollOnce.Do(func() { close(pollStarted) })
			<-req.Context().Done()
			return nil, req.Context().Err()
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
			return nil, errors.New("unreachable")
		}
	}))
	bridge := &Bridge{
		Client: client,
		Config: Config{BotToken: "test", BotID: 1, BotUsername: "zot_test"},
		Save:   func(Config) error { return nil },
		Host:   testBridgeHost{},
	}

	if err := bridge.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	select {
	case <-pollStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Telegram polling to start")
	}
	bridge.Stop()

	mu.Lock()
	defer mu.Unlock()
	want := []string{"getMe", "deleteWebhook", "getUpdates"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("API calls = %v, want %v", calls, want)
	}
}

type testBridgeHost struct{}

func (testBridgeHost) SubmitOrQueue(string, []provider.ImageBlock) {}
func (testBridgeHost) CancelTurn()                                 {}
func (testBridgeHost) Status() string                              { return "" }
func (testBridgeHost) Notify(string, string)                       {}

func TestAdapterRunFailsBeforePollingWhenWebhookRemovalFails(t *testing.T) {
	var calls bytes.Buffer
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		calls.WriteString(endpoint + "\n")
		if endpoint == "getMe" {
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		}
		return telegramResponse(`{"ok":false,"description":"webhook removal denied","result":false}`), nil
	}))
	cfg := Config{BotToken: "test"}
	adapter := NewAdapter(client, &cfg, func(Config) error { return nil })

	err := adapter.Run(context.Background(), func(bot.InboundMessage) {}, func(bot.Command, bot.InboundMessage) {})
	if err == nil || !strings.Contains(err.Error(), "remove telegram webhook before polling") {
		t.Fatalf("Run() error = %v, want actionable webhook error", err)
	}
	if got, want := calls.String(), "getMe\ndeleteWebhook\n"; got != want {
		t.Fatalf("API calls = %q, want %q", got, want)
	}
}

func TestAdapterRunSendsConnectNoticeOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu    sync.Mutex
		calls []string
		sent  []map[string]any
	)
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, endpoint)
		mu.Unlock()
		switch endpoint {
		case "getMe":
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		case "deleteWebhook", "setMyCommands":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "sendMessage":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			sent = append(sent, got)
			mu.Unlock()
			return telegramResponse(`{"ok":true,"result":{"message_id":1}}`), nil
		case "getUpdates":
			cancel()
			return telegramResponse(`{"ok":true,"result":[]}`), nil
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
			return nil, errors.New("unreachable")
		}
	}))
	cfg := Config{BotToken: "test", BotID: 1, BotUsername: "zot_test", AllowedUserID: 42}
	adapter := NewAdapter(client, &cfg, func(Config) error { return nil })
	adapter.Provider = "dotai"
	adapter.Model = "glm-5.3-flash"

	err := adapter.Run(ctx, func(bot.InboundMessage) {}, func(bot.Command, bot.InboundMessage) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"getMe", "deleteWebhook", "setMyCommands", "sendMessage", "getUpdates"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("API calls = %v, want %v", calls, want)
	}
	if len(sent) != 1 {
		t.Fatalf("sendMessage calls = %d, want 1", len(sent))
	}
	if sent[0]["chat_id"] != float64(42) {
		t.Fatalf("notice chat_id = %v, want 42", sent[0]["chat_id"])
	}
	if sent[0]["text"] != "Zot terhubung — dotai/glm-5.3-flash" {
		t.Fatalf("notice text = %q, want %q", sent[0]["text"], "Zot terhubung — dotai/glm-5.3-flash")
	}
}

func TestAdapterRunSkipsConnectNoticeWhenUnpaired(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu    sync.Mutex
		calls []string
	)
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, endpoint)
		mu.Unlock()
		switch endpoint {
		case "getMe":
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		case "deleteWebhook", "setMyCommands":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "getUpdates":
			cancel()
			return telegramResponse(`{"ok":true,"result":[]}`), nil
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
			return nil, errors.New("unreachable")
		}
	}))
	// No AllowedUserID: nobody to notify.
	cfg := Config{BotToken: "test", BotID: 1, BotUsername: "zot_test"}
	adapter := NewAdapter(client, &cfg, func(Config) error { return nil })

	err := adapter.Run(ctx, func(bot.InboundMessage) {}, func(bot.Command, bot.InboundMessage) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls {
		if c == "sendMessage" {
			t.Fatalf("API calls = %v, want no sendMessage when unpaired", calls)
		}
	}
}

func TestAdapterRunConnectNoticeFailureIsNotFatal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu    sync.Mutex
		calls []string
	)
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, endpoint)
		mu.Unlock()
		switch endpoint {
		case "getMe":
			return telegramResponse(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"zot_test"}}`), nil
		case "deleteWebhook", "setMyCommands":
			return telegramResponse(`{"ok":true,"result":true}`), nil
		case "sendMessage":
			return telegramResponse(`{"ok":false,"description":"blocked","result":false}`), nil
		case "getUpdates":
			cancel()
			return telegramResponse(`{"ok":true,"result":[]}`), nil
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
			return nil, errors.New("unreachable")
		}
	}))
	cfg := Config{BotToken: "test", BotID: 1, BotUsername: "zot_test", AllowedUserID: 42}
	adapter := NewAdapter(client, &cfg, func(Config) error { return nil })

	// The notice fails, but the daemon must still reach polling.
	err := adapter.Run(ctx, func(bot.InboundMessage) {}, func(bot.Command, bot.InboundMessage) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, c := range calls {
		if c == "getUpdates" {
			found = true
		}
	}
	if !found {
		t.Fatalf("API calls = %v, want getUpdates after a failed notice", calls)
	}
}

// richSendRecorder records the form of each send attempt and fails
// the forms named in failForms ("widget", "richhtml", "blocks",
// "markdown", "html").
func richSendRecorder(t *testing.T, failForms map[string]bool) (*Adapter, *[]string, *[]map[string]any) {
	t.Helper()
	var forms []string
	var bodies []map[string]any
	client := testClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, got)
		form := "plain"
		switch endpoint {
		case "sendWidget":
			form = "widget"
		case "sendRichMessage":
			rich, _ := got["rich_message"].(map[string]any)
			if _, ok := rich["html"]; ok {
				form = "richhtml"
			} else if _, ok := rich["blocks"]; ok {
				form = "blocks"
			} else {
				form = "markdown"
			}
		case "sendMessage":
			if got["parse_mode"] == "HTML" {
				form = "html"
			}
		default:
			t.Fatalf("unexpected endpoint %q", endpoint)
		}
		forms = append(forms, form)
		if failForms[form] {
			return telegramResponse(`{"ok":false,"description":"rejected","result":false}`), nil
		}
		return telegramResponse(`{"ok":true,"result":{"message_id":1}}`), nil
	}))
	cfg := Config{BotToken: "test"}
	return NewAdapter(client, &cfg, func(Config) error { return nil }), &forms, &bodies
}

func TestAdapterSendMarkdownPrefersWidget(t *testing.T) {
	adapter, forms, bodies := richSendRecorder(t, nil)
	err := adapter.Send(context.Background(), "42", "## Judul\n\n```\npm2 ls\n```", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(*forms, ",") != "widget" {
		t.Fatalf("forms = %v, want [widget]", *forms)
	}
	htmlDoc, _ := (*bodies)[0]["html"].(string)
	if !strings.Contains(htmlDoc, "<h1>Judul</h1>") {
		t.Errorf("widget html missing h1: %s", htmlDoc)
	}
	if !strings.Contains(htmlDoc, "Bash") || !strings.Contains(htmlDoc, "COPY CODE") {
		t.Errorf("widget html missing code header/copy: %s", htmlDoc)
	}
	if (*bodies)[0]["caption"] != "Judul" {
		t.Errorf("caption = %v, want Judul", (*bodies)[0]["caption"])
	}
}

func TestAdapterSendMarkdownWidgetRejectedFallsToRichHTML(t *testing.T) {
	adapter, forms, bodies := richSendRecorder(t, map[string]bool{"widget": true})
	err := adapter.Send(context.Background(), "42", "## Judul\n\n```\npm2 ls\n```", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(*forms, ",") != "widget,richhtml" {
		t.Fatalf("forms = %v, want [widget richhtml]", *forms)
	}
	rich, _ := (*bodies)[1]["rich_message"].(map[string]any)
	htmlDoc, _ := rich["html"].(string)
	if !strings.Contains(htmlDoc, "<h1>Judul</h1>") {
		t.Errorf("rich html missing h1: %s", htmlDoc)
	}
	if !strings.Contains(htmlDoc, `<pre><code class="language-bash">pm2 ls</code></pre>`) {
		t.Errorf("rich html missing language-bash pre: %s", htmlDoc)
	}
}

func TestAdapterSendMarkdownRichHTMLRejectedFallsToBlocks(t *testing.T) {
	adapter, forms, bodies := richSendRecorder(t, map[string]bool{"widget": true, "richhtml": true})
	err := adapter.Send(context.Background(), "42", "## Judul\n\n```\npm2 ls\n```", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(*forms, ",") != "widget,richhtml,blocks" {
		t.Fatalf("forms = %v, want [widget richhtml blocks]", *forms)
	}
	rich, _ := (*bodies)[2]["rich_message"].(map[string]any)
	blocks, _ := rich["blocks"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("blocks = %v, want heading+pre", blocks)
	}
	head, _ := blocks[0].(map[string]any)
	pre, _ := blocks[1].(map[string]any)
	if head["type"] != "heading" || head["size"] != float64(1) {
		t.Errorf("heading block = %v, want size 1", head)
	}
	if pre["type"] != "pre" || pre["language"] != "bash" {
		t.Errorf("pre block = %v, want pre/bash", pre)
	}
}

func TestAdapterSendMarkdownFallbackOrder(t *testing.T) {
	adapter, forms, _ := richSendRecorder(t, map[string]bool{"widget": true, "richhtml": true, "blocks": true, "markdown": true, "html": true})
	err := adapter.Send(context.Background(), "42", "## Judul\n\nteks", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(*forms, ","), "widget,richhtml,blocks,markdown,html,plain"; got != want {
		t.Fatalf("fallback order = %s, want %s", got, want)
	}
}

func TestAdapterSendMarkdownBlocksRejectedFallsToMarkdown(t *testing.T) {
	adapter, forms, _ := richSendRecorder(t, map[string]bool{"widget": true, "richhtml": true, "blocks": true})
	err := adapter.Send(context.Background(), "42", "halo", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(*forms, ","), "widget,richhtml,blocks,markdown"; got != want {
		t.Fatalf("forms = %s, want %s", got, want)
	}
}
