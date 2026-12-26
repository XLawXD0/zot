package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/patriceckhart/zot/packages/agent/modes/bot"
)

const fakeToken = "123456789:AAFakeTokenForTestsOnly_1234567890"

func TestRedactTokenFromBotAPIURL(t *testing.T) {
	in := `Get "https://api.telegram.org/bot` + fakeToken + `/getUpdates?offset=1&timeout=30": read: connection timed out`
	got := RedactToken(in, fakeToken)
	if strings.Contains(got, fakeToken) || strings.Contains(got, "AAFakeToken") {
		t.Fatalf("token leaked: %s", got)
	}
	if !strings.Contains(got, "https://api.telegram.org/bot***/getUpdates") {
		t.Fatalf("redacted = %s, want bot*** segment", got)
	}
}

func TestRedactTokenFileURLAndUnknownToken(t *testing.T) {
	in := "https://api.telegram.org/file/bot987654321:AAOtherSecretValue_abcdefghij/photos/x.jpg"
	got := RedactToken(in, fakeToken)
	if strings.Contains(got, "AAOtherSecretValue") {
		t.Fatalf("unknown token leaked: %s", got)
	}
	if !strings.Contains(got, "/file/bot***/photos/x.jpg") {
		t.Fatalf("redacted = %s", got)
	}
}

func TestRedactTokenBareToken(t *testing.T) {
	got := RedactToken("token is "+fakeToken+" ok", fakeToken)
	if strings.Contains(got, fakeToken) {
		t.Fatalf("bare token leaked: %s", got)
	}
}

func TestClientErrorRedactsTokenFromTransportError(t *testing.T) {
	client := &Client{
		token: fakeToken,
		http: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("Get %q: dial tcp: i/o timeout", req.URL.String())
		})},
	}
	_, err := client.GetUpdates(context.Background(), 0, 1)
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), fakeToken) || strings.Contains(err.Error(), "AAFakeToken") {
		t.Fatalf("token leaked in client error: %s", err)
	}
	if !strings.Contains(err.Error(), "bot***/getUpdates") {
		t.Fatalf("error = %s, want bot*** segment", err)
	}
}

func TestSanitizeKeepsUnwrapAndCleanErrors(t *testing.T) {
	c := &Client{token: fakeToken}
	inner := errors.New("boom")
	if got := c.sanitize(inner); got != inner {
		t.Fatalf("clean error should pass through, got %v", got)
	}
	wrapped := fmt.Errorf("Get https://api.telegram.org/bot%s/getMe: %w", fakeToken, inner)
	got := c.sanitize(wrapped)
	if strings.Contains(got.Error(), fakeToken) {
		t.Fatalf("token leaked: %s", got)
	}
	if !errors.Is(got, inner) {
		t.Fatal("sanitized error lost unwrap chain")
	}
}

func TestRichFallbackLogsRejectionReason(t *testing.T) {
	var logBuf bytes.Buffer
	old := stderr
	stderr = func() io.Writer { return &logBuf }
	defer func() { stderr = old }()

	adapter, forms, _ := richSendRecorder(t, map[string]bool{"widget": true, "richhtml": true, "blocks": true, "markdown": true, "html": true})
	err := adapter.Send(context.Background(), "42", "## Judul\n\nteks rahasia pengguna", bot.SendOptions{Markdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*forms, ","); got != "widget,richhtml,blocks,markdown,html,plain" {
		t.Fatalf("forms = %s", got)
	}
	log := logBuf.String()
	for _, want := range []string{
		"widget rejected, falling back to rich html: sendWidget: rejected",
		"rich html rejected, falling back to rich blocks: sendRichMessage: rejected",
		"rich blocks rejected, falling back to markdown: sendRichMessage: rejected",
		"rich markdown rejected, falling back to html: sendRichMessage: rejected",
		"html rejected, falling back to plain: sendMessage: rejected",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log missing %q\ngot:\n%s", want, log)
		}
	}
	if strings.Contains(log, "teks rahasia pengguna") {
		t.Errorf("log leaked message content:\n%s", log)
	}
}
