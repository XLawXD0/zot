package bot

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
)

func TestChunkRichMarkdownKeepsFencesValid(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Judul\n\n```go\n")
	for i := 0; i < 200; i++ {
		b.WriteString("fmt.Println(\"baris kode yang cukup panjang\")\n")
	}
	b.WriteString("```\n\npenutup\n")
	chunks := ChunkRichMarkdown(b.String(), 800)
	if len(chunks) < 2 {
		t.Fatalf("want multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c); n > 800 {
			t.Errorf("chunk %d = %d runes, over limit", i, n)
		}
		if fences := strings.Count(c, "```"); fences%2 != 0 {
			t.Errorf("chunk %d has %d fences (unbalanced):\n%s", i, fences, c)
		}
	}
	if !strings.Contains(chunks[1], "```go") {
		t.Errorf("second chunk should reopen the go fence:\n%s", chunks[1][:120])
	}
}

func TestChunkRichMarkdownShortUnchanged(t *testing.T) {
	s := "# Halo\n\nteks"
	if got := ChunkRichMarkdown(s, 8000); len(got) != 1 || got[0] != s {
		t.Fatalf("short markdown changed: %q", got)
	}
}

func TestToolCardWrite(t *testing.T) {
	content := "package main\n\nfunc main() {}\n"
	args, _ := json.Marshal(map[string]string{"path": "/x/main.go", "content": content})
	card := toolCardMarkdown(core.EvToolResult{Name: "write", Args: args, Status: "completed"})
	for _, want := range []string{"**Write** `main.go`", "```go", "✓ Wrote 3 lines"} {
		if !strings.Contains(card, want) {
			t.Errorf("write card missing %q:\n%s", want, card)
		}
	}
}

func TestToolCardReadUsesDetails(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"path": "/x/bg.log"})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "read", Args: args, Status: "completed",
		Result: core.ToolResult{
			Content: []provider.Content{provider.TextBlock{Text: "a\nb\nc\nd\n"}},
			Details: map[string]any{"start_line": 17, "total_lines": 20},
		},
	})
	if !strings.Contains(card, "✓ Read lines 17–20 of 20") {
		t.Errorf("read card = %q", card)
	}
}

func TestToolCardBash(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"command": "go test ./...", "reason": "cek tes"})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "bash", Args: args, Status: "completed",
		Result: core.ToolResult{Details: map[string]any{"exit_code": 0}},
	})
	for _, want := range []string{"**Bash**", "**Reason:** cek tes", "**Command:** `go test ./...`", "✓ Done (exit 0)"} {
		if !strings.Contains(card, want) {
			t.Errorf("bash card missing %q:\n%s", want, card)
		}
	}
}

func TestToolCardGenericTool(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"pattern": "TODO", "path": "/x"})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "grep", Args: args, Status: "completed",
		Result: core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: "a.go:3: TODO\nb.go:7: TODO"}}},
	})
	for _, want := range []string{"**grep** `TODO`", "a.go:3: TODO", "✓ Done"} {
		if !strings.Contains(card, want) {
			t.Errorf("grep card missing %q:\n%s", want, card)
		}
	}
}

func TestToolCardEditDiffFromDetails(t *testing.T) {
	args, _ := json.Marshal(map[string]any{"path": "/x/main.go"})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "edit", Args: args, Status: "completed",
		Result: core.ToolResult{Details: map[string]any{
			"edits": 1,
			"diff":  " ctx\n-lama\n+baru\n ctx2\n",
		}},
	})
	for _, want := range []string{"**Edit** `main.go`", "```diff", "- lama", "+ baru", "✓ Applied 1 edits"} {
		if !strings.Contains(card, want) {
			t.Errorf("edit card missing %q:\n%s", want, card)
		}
	}
}

func TestToolCardEditDiffFromArgs(t *testing.T) {
	args, _ := json.Marshal(map[string]any{
		"path": "/x/a.txt",
		"edits": []map[string]string{
			{"oldText": "satu\ndua\ntiga\n", "newText": "satu\nDUA\ntiga\n"},
		},
	})
	card := toolCardMarkdown(core.EvToolResult{Name: "edit", Args: args, Status: "completed"})
	for _, want := range []string{"```diff", "- dua", "+ DUA"} {
		if !strings.Contains(card, want) {
			t.Errorf("edit card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "- satu") || strings.Contains(card, "+ tiga") {
		t.Errorf("unchanged lines must stay context, not +/-:\n%s", card)
	}
}

func TestHasToolCard(t *testing.T) {
	for _, name := range []string{"write", "read", "edit", "bash", "powershell"} {
		if !hasToolCard(name) {
			t.Errorf("hasToolCard(%q) = false", name)
		}
	}
	if !hasToolCard("grep") {
		t.Error("hasToolCard(grep) = false, every tool gets a card")
	}
}

func TestPolishRichMarkdownLabelsFencesAndPromotesHeading(t *testing.T) {
	in := "## Cara Kerja PM2\n\n```\nTerminal -> daemon\n```\n\n```bash\npm2 ls\n```\n\n### Detail\n"
	out := PolishRichMarkdown(in)
	for _, want := range []string{"# Cara Kerja PM2", "```text\nTerminal -> daemon\n```", "```bash\npm2 ls\n```", "### Detail"} {
		if !strings.Contains(out, want) {
			t.Errorf("polished missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "## Cara") || strings.Contains(out, "\n# Detail") {
		t.Errorf("only the first heading may be promoted:\n%s", out)
	}
}

func TestPolishRichMarkdownKeepsExistingH1AndFenceContents(t *testing.T) {
	in := "# Judul\n\n## Sub\n\n```\n## bukan heading\n```\n"
	out := PolishRichMarkdown(in)
	if !strings.Contains(out, "# Judul\n\n## Sub") {
		t.Errorf("existing H1 must stop promotion:\n%s", out)
	}
	if !strings.Contains(out, "```text\n## bukan heading\n```") {
		t.Errorf("fence contents must stay untouched:\n%s", out)
	}
}

func TestToolCardBashNoDuplicatedCommandOrFooter(t *testing.T) {
	cmd := "which pm2 node npm 2>/dev/null; pm2 --version"
	args, _ := json.Marshal(map[string]string{"command": cmd})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "bash", Args: args, Status: "completed",
		Result: core.ToolResult{
			Content: []provider.Content{provider.TextBlock{Text: "$ " + cmd + "\n\n/usr/bin/pm2\n7.1.4\n\n[exit 0]  Took 0.5s"}},
			Details: map[string]any{"exit_code": 0},
		},
	})
	if n := strings.Count(card, "which pm2"); n != 1 {
		t.Errorf("command appears %d times, want 1:\n%s", n, card)
	}
	for _, want := range []string{"**Bash**\n", "**Command:** `which pm2", "```console\n/usr/bin/pm2\n7.1.4\n```", "✓ Done (exit 0)"} {
		if !strings.Contains(card, want) {
			t.Errorf("bash card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "[exit 0]") || strings.Contains(card, "Took") {
		t.Errorf("bash card repeats the exit footer:\n%s", card)
	}
}

func TestToolCardWriteUnknownExtensionLabelledText(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"path": "/x/catatan.xyz", "content": "halo\n"})
	card := toolCardMarkdown(core.EvToolResult{Name: "write", Args: args, Status: "completed"})
	if !strings.Contains(card, "**Write** `catatan.xyz`") || !strings.Contains(card, "```text") {
		t.Errorf("write card = %q", card)
	}
}

func TestMarkdownToRichBlocksHeadingSizesAndShellFence(t *testing.T) {
	md := "## Cara Kerja PM2\n\nPM2 adalah **process manager** untuk `Node.js`, lihat [docs](https://example.com) dan ~~lama~~ *baru*.\n\n```\npm2 start app.js\n```\n\n## Detail\n\n### Sub\n"
	blocks := MarkdownToRichBlocks(md, true)
	if len(blocks) != 5 {
		t.Fatalf("blocks = %d, want 5: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != "heading" || blocks[0].Size != 1 || blocks[0].Text != "Cara Kerja PM2" {
		t.Errorf("title block = %+v, want heading size 1", blocks[0])
	}
	if blocks[2].Type != "pre" || blocks[2].Language != "bash" || blocks[2].Text != "pm2 start app.js" {
		t.Errorf("fence block = %+v, want pre/bash with untouched body", blocks[2])
	}
	if blocks[3].Type != "heading" || blocks[3].Size != 3 {
		t.Errorf("second heading = %+v, want size 3 (level+1)", blocks[3])
	}
	if blocks[4].Type != "heading" || blocks[4].Size != 4 {
		t.Errorf("third heading = %+v, want size 4 (level+1)", blocks[4])
	}
	raw, _ := json.Marshal(blocks[1])
	for _, want := range []string{`"type":"bold"`, `"type":"code"`, `"type":"url"`, `"url":"https://example.com"`, `"type":"strikethrough"`, `"type":"italic"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("inline JSON missing %s:\n%s", want, raw)
		}
	}
}

func TestMarkdownToRichBlocksListQuoteTableDivider(t *testing.T) {
	md := "- satu\n- [x] dua **tebal**\n\n1. pertama\n2. kedua\n\n> kutipan\n\n---\n\n| Nama | Nilai |\n| :--- | ---: |\n| a | 1 |\n"
	blocks := MarkdownToRichBlocks(md, true)
	if len(blocks) != 5 {
		t.Fatalf("blocks = %d, want 5: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != "list" || len(blocks[0].Items) != 2 || !blocks[0].Items[1].HasCheckbox || !blocks[0].Items[1].IsChecked {
		t.Errorf("bullet list = %+v", blocks[0])
	}
	if blocks[1].Type != "list" || blocks[1].Items[0].Value != 1 || blocks[1].Items[1].Value != 2 || blocks[1].Items[0].Type != "1" {
		t.Errorf("numbered list = %+v", blocks[1])
	}
	if blocks[2].Type != "blockquote" || len(blocks[2].Blocks) != 1 {
		t.Errorf("blockquote = %+v", blocks[2])
	}
	if blocks[3].Type != "divider" {
		t.Errorf("divider = %+v", blocks[3])
	}
	tbl := blocks[4]
	if tbl.Type != "table" || len(tbl.Cells) != 2 || !tbl.Cells[0][0].IsHeader || tbl.Cells[0][1].Align != "right" || tbl.Cells[1][0].Valign != "middle" {
		t.Errorf("table = %+v", tbl)
	}
}

func TestMarkdownToRichBlocksToolCard(t *testing.T) {
	args, _ := json.Marshal(map[string]any{"path": "/x/main.go"})
	card := toolCardMarkdown(core.EvToolResult{
		Name: "edit", Args: args, Status: "completed",
		Result: core.ToolResult{Details: map[string]any{"edits": 1, "diff": "-lama\n+baru\n"}},
	})
	blocks := MarkdownToRichBlocks(card, true)
	if len(blocks) != 3 {
		t.Fatalf("card blocks = %d, want 3: %+v", len(blocks), blocks)
	}
	raw, _ := json.Marshal(blocks[0])
	if blocks[0].Type != "paragraph" || !strings.Contains(string(raw), `"type":"bold"`) {
		t.Errorf("card title = %s, want paragraph with bold tool name", raw)
	}
	if blocks[1].Type != "pre" || blocks[1].Language != "diff" {
		t.Errorf("card diff = %+v, want pre/diff", blocks[1])
	}
}

func TestChunkRichBlocksSplitsOversizedPreByLine(t *testing.T) {
	body := strings.Repeat("baris kode panjang\n", 100)
	blocks := []RichBlock{
		{Type: "heading", Text: "Judul", Size: 1},
		{Type: "pre", Text: strings.TrimRight(body, "\n"), Language: "go"},
		{Type: "paragraph", Text: "penutup"},
	}
	chunks := ChunkRichBlocks(blocks, 400)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d, want several", len(chunks))
	}
	for i, c := range chunks {
		n := 0
		for _, b := range c {
			n += richBlockRunes(b)
			if b.Type == "pre" && b.Language != "go" {
				t.Errorf("chunk %d pre language = %q, want go kept", i, b.Language)
			}
		}
		if n > 400 {
			t.Errorf("chunk %d = %d runes, over limit", i, n)
		}
	}
}
