package bot

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMarkdownToRichHTMLHeadingCodeAndInline(t *testing.T) {
	md := "## Cara Kerja PM2\n\nPM2 adalah **process manager** untuk `Node.js`, lihat [docs](https://example.com) dan ~~lama~~ *baru*.\n\n```\npm2 start app.js --name \"api\"\n```\n\n## Detail\n\n### Sub\n"
	chunks := MarkdownToRichHTMLChunks(md, true, 8000)
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1: %q", len(chunks), chunks)
	}
	out := chunks[0]
	for _, want := range []string{
		"<h1>Cara Kerja PM2</h1>",
		"<p>PM2 adalah <b>process manager</b> untuk <code>Node.js</code>, lihat " +
			`<a href="https://example.com">docs</a> dan <s>lama</s> <i>baru</i>.</p>`,
		`<pre><code class="language-bash">pm2 start app.js --name &#34;api&#34;</code></pre>`,
		"<h3>Detail</h3>",
		"<h4>Sub</h4>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rich html missing %q:\n%s", want, out)
		}
	}
}

func TestMarkdownToRichHTMLEscapesAndLinkSchemes(t *testing.T) {
	md := "teks <script>alert(1)</script> & \"kutip\"\n\n[klik](javascript:alert(1)) [tg](tg://resolve?domain=zot) [web](http://example.com)\n\n```html\n<b>bukan markup</b>\n```\n"
	out := strings.Join(MarkdownToRichHTMLChunks(md, true, 8000), "\n")
	for _, want := range []string{
		"&lt;script&gt;alert(1)&lt;/script&gt; &amp; &#34;kutip&#34;",
		`<a href="tg://resolve?domain=zot">tg</a>`,
		`<a href="http://example.com">web</a>`,
		`<pre><code class="language-html">&lt;b&gt;bukan markup&lt;/b&gt;</code></pre>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rich html missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "<script>") || strings.Contains(out, "javascript:") {
		t.Errorf("rich html leaked markup or scheme:\n%s", out)
	}
	// The javascript: link renders as bare text.
	if !strings.Contains(out, "klik") || strings.Contains(out, `<a href="javascript`) {
		t.Errorf("javascript link not neutralised:\n%s", out)
	}
}

func TestMarkdownToRichHTMLListQuoteTableDivider(t *testing.T) {
	md := "- satu\n- [x] dua **tebal**\n\n1. pertama\n2. kedua\n\n> kutipan\n\n---\n\n| Nama | Nilai |\n| :--- | ---: |\n| a | 1 |\n"
	out := strings.Join(MarkdownToRichHTMLChunks(md, true, 8000), "\n")
	for _, want := range []string{
		"<ul><li>satu</li><li>☑ dua <b>tebal</b></li></ul>",
		"<ol><li>pertama</li><li>kedua</li></ol>",
		"<blockquote><p>kutipan</p></blockquote>",
		"<hr>",
		"<table><thead><tr><th>Nama</th><th>Nilai</th></tr></thead><tbody><tr><td>a</td><td>1</td></tr></tbody></table>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rich html missing %q:\n%s", want, out)
		}
	}
}

func TestMarkdownToRichHTMLChunkingKeepsTagsAndPreWhole(t *testing.T) {
	var b strings.Builder
	b.WriteString("## Judul\n\n```go\n")
	for i := 0; i < 200; i++ {
		b.WriteString("fmt.Println(\"baris kode yang cukup panjang\")\n")
	}
	b.WriteString("```\n\n")
	for i := 0; i < 50; i++ {
		b.WriteString("Paragraf penutup yang lumayan panjang untuk chunking.\n\n")
	}
	chunks := MarkdownToRichHTMLChunks(b.String(), true, 800)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d, want several", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c); n > 800 {
			t.Errorf("chunk %d = %d runes, over limit", i, n)
		}
		if strings.Count(c, "<pre>") != strings.Count(c, "</pre>") ||
			strings.Count(c, "<p>") != strings.Count(c, "</p>") ||
			strings.Count(c, "<h1>") != strings.Count(c, "</h1>") {
			t.Errorf("chunk %d has unbalanced tags:\n%s", i, c)
		}
		if strings.Contains(c, "<pre>") && !strings.Contains(c, `class="language-go"`) {
			t.Errorf("chunk %d pre lost its language class:\n%s", i, c)
		}
	}
	if !strings.HasPrefix(chunks[0], "<h1>Judul</h1>") {
		t.Errorf("first chunk should start with h1:\n%s", chunks[0][:80])
	}
}

func TestRichHTMLCopyButtonShortCode(t *testing.T) {
	md := "```bash\npm2 start app.js --name \"api\" && echo 'ok' <done>\n```\n"
	out := strings.Join(MarkdownToRichHTMLChunks(md, true, 8000), "\n")
	want := `<tg-button type="copy_text" text="pm2 start app.js --name &#34;api&#34; &amp;&amp; echo &#39;ok&#39; &lt;done&gt;">COPY CODE</tg-button>`
	if !strings.Contains(out, want) {
		t.Errorf("copy button missing or unescaped:\nwant %s\ngot  %s", want, out)
	}
	// The button sits directly under its code block.
	if !strings.Contains(out, "</code></pre>\n"+want) {
		t.Errorf("copy button not under code block:\n%s", out)
	}
}

func TestRichHTMLCopyButtonLengthLimit(t *testing.T) {
	exact := strings.Repeat("a", 256)
	out := strings.Join(MarkdownToRichHTMLChunks("```\n"+exact+"\n```\n", true, 8000), "\n")
	if !strings.Contains(out, `<tg-button type="copy_text" text="`+exact+`">COPY CODE</tg-button>`) {
		t.Errorf("256-char code should get a copy button:\n%s", out)
	}
	over := strings.Repeat("a", 257)
	out = strings.Join(MarkdownToRichHTMLChunks("```\n"+over+"\n```\n", true, 8000), "\n")
	if strings.Contains(out, "tg-button") {
		t.Errorf("257-char code must not get a copy button:\n%s", out)
	}
	// Multibyte characters count as characters, not bytes.
	uni := strings.Repeat("é", 256)
	out = strings.Join(MarkdownToRichHTMLChunks("```\n"+uni+"\n```\n", true, 8000), "\n")
	if !strings.Contains(out, "tg-button") {
		t.Errorf("256-rune multibyte code should get a copy button:\n%s", out)
	}
}

func TestRichHTMLCopyButtonNotOnSplitPieces(t *testing.T) {
	// A long code block split by a small chunk limit must not put
	// a copy button on any fragment.
	var b strings.Builder
	b.WriteString("```go\n")
	for i := 0; i < 100; i++ {
		b.WriteString("fmt.Println(\"baris\")\n")
	}
	b.WriteString("```\n")
	chunks := MarkdownToRichHTMLChunks(b.String(), true, 800)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want several", len(chunks))
	}
	for i, c := range chunks {
		if strings.Contains(c, "tg-button") {
			t.Errorf("chunk %d fragment got a copy button:\n%s", i, c)
		}
		if n := utf8.RuneCountInString(c); n > 800 {
			t.Errorf("chunk %d = %d runes, over limit", i, n)
		}
	}
}

func TestToolCardRichHTMLDetails(t *testing.T) {
	card := "**Write** `main.go`\n\n```go\npackage main\n```\n\n✓ Wrote 1 lines"
	chunks := ToolCardToRichHTMLChunks(card, 8000)
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1: %q", len(chunks), chunks)
	}
	out := chunks[0]
	for _, want := range []string{
		"<details open><summary>Write main.go</summary>",
		`<pre><code class="language-go">package main</code></pre>`,
		`<tg-button type="copy_text" text="package main">COPY CODE</tg-button>`,
		"<p>✓ Wrote 1 lines</p>",
		"</details>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("tool card rich html missing %q:\n%s", want, out)
		}
	}
	// The title appears once, in the summary, not again in the body.
	if strings.Count(out, "Write main.go") != 1 {
		t.Errorf("title duplicated:\n%s", out)
	}
	if got := ToolCardTitle(card); got != "Write main.go" {
		t.Errorf("ToolCardTitle = %q", got)
	}
}

func TestToolCardRichHTMLChunkingBalanced(t *testing.T) {
	var b strings.Builder
	b.WriteString("**Bash**\n**Command:** `make test`\n\n```console\n")
	for i := 0; i < 200; i++ {
		b.WriteString("output baris yang cukup panjang untuk chunking\n")
	}
	b.WriteString("```\n\n✓ Done")
	chunks := ToolCardToRichHTMLChunks(b.String(), 800)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d, want several", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c); n > 800 {
			t.Errorf("chunk %d = %d runes, over limit", i, n)
		}
		if strings.Count(c, "<details open>") != 1 || strings.Count(c, "</details>") != 1 ||
			strings.Count(c, "<summary>") != 1 || strings.Count(c, "</summary>") != 1 ||
			strings.Count(c, "<pre>") != strings.Count(c, "</pre>") ||
			strings.Count(c, "<tg-button") != strings.Count(c, "</tg-button>") {
			t.Errorf("chunk %d has unbalanced tags:\n%s", i, c)
		}
		if !strings.HasPrefix(c, "<details open><summary>Bash</summary>") {
			t.Errorf("chunk %d missing details summary:\n%s", i, c)
		}
	}
}
