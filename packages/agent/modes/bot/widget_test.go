package bot

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMarkdownToWidgetsHeadingAndCode(t *testing.T) {
	widgets := MarkdownToWidgets("## Cara Kerja PM2\n\nPM2 adalah **process manager**.\n\n```bash\npm2 start app.js\n```", true)
	if len(widgets) != 1 {
		t.Fatalf("widgets = %d, want 1", len(widgets))
	}
	html := widgets[0].HTML
	for _, want := range []string{
		"<h1>Cara Kerja PM2</h1>",
		"<b>process manager</b>",
		`<div class=cbh>Bash</div>`,
		"pm2 start app.js",
		"COPY CODE",
		`data-copy="pm2 start app.js"`,
		"--tg-theme-bg-color",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("widget html missing %q", want)
		}
	}
	if widgets[0].Caption != "Cara Kerja PM2" {
		t.Errorf("caption = %q, want heading", widgets[0].Caption)
	}
}

func TestMarkdownToWidgetsDiffColors(t *testing.T) {
	widgets := MarkdownToWidgets("**Edit** `main.go`\n\n```diff\n- lama\n+ baru\n  konteks\n```\n\n✓ Done", true)
	html := widgets[0].HTML
	if !strings.Contains(html, `<span class=del>- lama</span>`) {
		t.Errorf("diff deletion not red: %s", html)
	}
	if !strings.Contains(html, `<span class=add>+ baru</span>`) {
		t.Errorf("diff addition not green: %s", html)
	}
	if !strings.Contains(html, `<div class=cbh>Diff</div>`) {
		t.Errorf("diff header missing")
	}
}

func TestMarkdownToWidgetsEscapesAndLinkSchemes(t *testing.T) {
	widgets := MarkdownToWidgets("teks <script>alert(1)</script> [jahat](javascript:alert) [baik](https://example.com) [tg](tg://resolve?domain=x)\n\n```go\ns := \"<b>\"\n```", true)
	html := widgets[0].HTML
	if strings.Contains(html, "<script>alert") {
		t.Errorf("unescaped script in widget")
	}
	if strings.Contains(html, "javascript:") {
		t.Errorf("javascript link kept")
	}
	if !strings.Contains(html, `href="https://example.com"`) || !strings.Contains(html, `href="tg://resolve?domain=x"`) {
		t.Errorf("safe links dropped: %s", html)
	}
	if strings.Contains(html, `"<b>"`) {
		t.Errorf("code content unescaped")
	}
}

func TestMarkdownToWidgetsCopyButtonHiddenWhenLong(t *testing.T) {
	long := strings.Repeat("x", 300)
	widgets := MarkdownToWidgets("```text\n"+long+"\n```", true)
	if strings.Contains(widgets[0].HTML, "class=cp") {
		t.Errorf("copy button shown for >256 rune block")
	}
	if !strings.Contains(widgets[0].HTML, "user-select:text") {
		t.Errorf("manual selection not enabled")
	}
}

func TestMarkdownToWidgetsChunkLimits(t *testing.T) {
	// Long reply: many paragraphs and a big code block.
	var b strings.Builder
	b.WriteString("# Judul\n\n")
	for i := 0; i < 40; i++ {
		b.WriteString("Paragraf panjang tentang sesuatu yang cukup detail untuk memakan tempat di layar ponsel pengguna bot ini.\n\n")
	}
	b.WriteString("```go\n")
	for i := 0; i < 80; i++ {
		b.WriteString("fmt.Println(\"baris kode yang lumayan panjang untuk diuji\")\n")
	}
	b.WriteString("```\n")
	widgets := MarkdownToWidgets(b.String(), true)
	if len(widgets) < 3 {
		t.Fatalf("widgets = %d, want several chunks", len(widgets))
	}
	for i, w := range widgets {
		if len(w.HTML) > widgetMaxHTMLBytes {
			t.Errorf("widget %d html = %d bytes, over limit", i, len(w.HTML))
		}
		if z := zlibLen(w.HTML); z > widgetMaxZlibBytes {
			t.Errorf("widget %d zlib = %d bytes, over limit", i, z)
		}
		if w.Height > widgetMaxHeight {
			t.Errorf("widget %d height = %d, over limit", i, w.Height)
		}
	}
}

func TestMarkdownToWidgetsIncompressibleChunking(t *testing.T) {
	// Random base64 is near-incompressible and busts the zlib
	// budget in one block; it must split until every widget fits.
	raw := make([]byte, 9000)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	blob := base64.StdEncoding.EncodeToString(raw)
	widgets := MarkdownToWidgets("```text\n"+blob+"\n```", true)
	if len(widgets) < 2 {
		t.Fatalf("widgets = %d, want split", len(widgets))
	}
	for i, w := range widgets {
		if z := zlibLen(w.HTML); z > widgetMaxZlibBytes {
			t.Errorf("widget %d zlib = %d bytes, over limit", i, z)
		}
		if w.Height > widgetMaxHeight {
			t.Errorf("widget %d height = %d, over limit", i, w.Height)
		}
	}
	// No content lost: stripping tags from every widget and joining
	// must reproduce the blob exactly (split points and highlight
	// spans make substring checks unreliable).
	var joined strings.Builder
	for _, w := range widgets {
		rest := w.HTML
		for {
			start := strings.Index(rest, "<pre")
			if start < 0 {
				break
			}
			rest = rest[start:]
			end := strings.Index(rest, "</pre>")
			if end < 0 {
				break
			}
			joined.WriteString(stripTags(rest[:end]))
			rest = rest[end:]
		}
	}
	if joined.String() != blob {
		t.Errorf("blob missing after split")
	}
	_ = utf8.RuneCountInString
}

func stripTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	return b.String()
}
