package bot

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Widget is one Telegram HTML widget (Bot API 10.4 sendWidget)
// rendered from markdown: a self-contained HTML document plus a
// plain-text caption for clients without widget support and chat
// search. Height is the estimated rendered height in logical
// pixels; it is an estimate for chunking, not sent to Telegram
// (omitting height lets the app size the widget itself).
type Widget struct {
	HTML    string
	Caption string
	Height  int
}

const (
	widgetMaxHTMLBytes  = 32768
	widgetMaxZlibBytes  = 4096
	widgetMaxHeight     = 560
	widgetCopyMaxRunes  = 256
	widgetCaptionMaxRun = 200
)

// widgetCSS is deliberately compact: every byte counts against the
// 4096-byte zlib budget. Theme variables keep it native in light
// and dark mode.
const widgetCSS = `*{box-sizing:border-box}body{margin:0;padding:10px 12px;font:15px/1.45 -apple-system,Roboto,sans-serif;color:var(--tg-theme-text-color,#fff);background:var(--tg-theme-bg-color,#17212b);word-wrap:break-word}h1{font-size:28px;line-height:1.2;margin:4px 0 10px}h2{font-size:22px;line-height:1.25;margin:14px 0 8px}h3{font-size:18px;margin:12px 0 6px}h4,h5,h6{font-size:16px;margin:10px 0 6px}p{margin:0 0 8px}ul,ol{margin:0 0 8px;padding-left:22px}li{margin:2px 0}code{font-family:ui-monospace,Menlo,monospace;font-size:13px;background:var(--tg-theme-secondary-bg-color,#232e3c);padding:1px 5px;border-radius:5px}a{color:var(--tg-theme-link-color,#6ab3f3)}blockquote{margin:0 0 8px;padding:2px 0 2px 10px;border-left:3px solid var(--tg-theme-link-color,#6ab3f3);color:var(--tg-theme-hint-color,#7f91a4)}hr{border:0;border-top:1px solid var(--tg-theme-section-separator-color,#232e3c);margin:12px 0}table{border-collapse:collapse;margin:0 0 8px;font-size:13px}th,td{border:1px solid var(--tg-theme-section-separator-color,#2b3a4a);padding:4px 7px;text-align:left}th{background:var(--tg-theme-secondary-bg-color,#232e3c)}.cb{margin:0 0 10px;border-radius:10px;overflow:hidden;background:var(--tg-theme-secondary-bg-color,#1c2733)}.cbh{padding:7px 12px 2px;font-size:12px;color:var(--tg-theme-hint-color,#8a9bab)}.cb pre{margin:0;padding:6px 12px 10px;font:12.5px/1.45 ui-monospace,Menlo,monospace;white-space:pre-wrap;word-break:break-word;user-select:text;-webkit-user-select:text}.cp{display:block;width:100%;padding:8px;border:0;background:transparent;color:var(--tg-theme-text-color,#fff);font:600 12px sans-serif;letter-spacing:.4px;cursor:pointer}.k{color:#c792ea}.s{color:#c3e88d}.c{color:#697098;font-style:italic}.n{color:#f78c6c}.del{color:#ff7b72}.add{color:#7ee787}`

const widgetJS = `<script>document.querySelectorAll('.cp').forEach(function(b){b.onclick=function(){if(window.TelegramWidget&&TelegramWidget.copyText)TelegramWidget.copyText(b.dataset.copy);b.textContent='COPIED';setTimeout(function(){b.textContent='COPY CODE'},1200)}})</script>`

// MarkdownToWidgets renders markdown as a sequence of HTML widgets
// in the reference style: large headings, code blocks with a
// language header bar and a COPY CODE button, diff lines red/green.
// Blocks are packed so every widget fits the sendWidget limits
// (<=32768 HTML bytes, <=4096 zlib-9 bytes, estimated height
// <=560px, since taller content is clipped, not scrolled).
func MarkdownToWidgets(s string, firstHeadingBig bool) []Widget {
	blocks := MarkdownToRichBlocks(s, firstHeadingBig)
	var units []RichBlock
	for _, b := range blocks {
		units = append(units, splitWidgetBlock(b)...)
	}
	if len(units) == 0 {
		units = []RichBlock{{Type: "paragraph", Text: strings.TrimSpace(s)}}
	}
	var widgets []Widget
	var cur []RichBlock
	flush := func() {
		if len(cur) == 0 {
			return
		}
		widgets = append(widgets, renderWidget(cur))
		cur = nil
	}
	for _, u := range units {
		if len(cur) > 0 && !widgetFits(append(append([]RichBlock{}, cur...), u)) {
			flush()
		}
		if len(cur) == 0 && !widgetFits([]RichBlock{u}) {
			// A single unit can still bust the height or zlib
			// budget (one very long line, incompressible
			// content); split it recursively until it fits.
			widgets = append(widgets, widgetsForBlock(u)...)
			continue
		}
		cur = append(cur, u)
	}
	flush()
	return widgets
}

// widgetsForBlock renders one block as one or more widgets, each
// inside the sendWidget limits.
func widgetsForBlock(b RichBlock) []Widget {
	if widgetFits([]RichBlock{b}) {
		return []Widget{renderWidget([]RichBlock{b})}
	}
	parts := splitWidgetBlockHard(b)
	if len(parts) <= 1 {
		return []Widget{renderWidget([]RichBlock{b})}
	}
	var out []Widget
	for _, p := range parts {
		out = append(out, widgetsForBlock(p)...)
	}
	return out
}

// widgetFits reports whether the rendered widget stays inside the
// sendWidget size and height limits.
func widgetFits(blocks []RichBlock) bool {
	w := renderWidget(blocks)
	if len(w.HTML) > widgetMaxHTMLBytes || w.Height > widgetMaxHeight {
		return false
	}
	return zlibLen(w.HTML) <= widgetMaxZlibBytes
}

func zlibLen(s string) int {
	var buf bytes.Buffer
	zw, err := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	if err != nil {
		return len(s)
	}
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return buf.Len()
}

// splitWidgetBlock breaks a block into units small enough to pack:
// pre by lines, lists by items, tables by rows, blockquotes by
// inner blocks, long paragraphs by lines.
func splitWidgetBlock(b RichBlock) []RichBlock {
	switch b.Type {
	case "pre":
		text, _ := b.Text.(string)
		lines := strings.Split(text, "\n")
		if len(lines) <= 22 {
			return []RichBlock{b}
		}
		var out []RichBlock
		for i := 0; i < len(lines); i += 22 {
			end := min(i+22, len(lines))
			out = append(out, RichBlock{Type: "pre", Text: strings.Join(lines[i:end], "\n"), Language: b.Language})
		}
		return out
	case "list":
		if len(b.Items) <= 14 {
			return []RichBlock{b}
		}
		var out []RichBlock
		for i := 0; i < len(b.Items); i += 14 {
			end := min(i+14, len(b.Items))
			out = append(out, RichBlock{Type: "list", Items: b.Items[i:end]})
		}
		return out
	case "table":
		if len(b.Cells) <= 16 {
			return []RichBlock{b}
		}
		var out []RichBlock
		for i := 0; i < len(b.Cells); i += 16 {
			end := min(i+16, len(b.Cells))
			out = append(out, RichBlock{Type: "table", Cells: b.Cells[i:end], IsBordered: b.IsBordered, IsStriped: b.IsStriped, IsCompact: b.IsCompact})
		}
		return out
	case "blockquote":
		var inner []RichBlock
		for _, ib := range b.Blocks {
			inner = append(inner, splitWidgetBlock(ib)...)
		}
		if len(inner) <= 1 {
			return []RichBlock{{Type: "blockquote", Blocks: inner}}
		}
		var out []RichBlock
		for _, ib := range inner {
			out = append(out, RichBlock{Type: "blockquote", Blocks: []RichBlock{ib}})
		}
		return out
	case "paragraph":
		if richTextRunes(b.Text) <= 900 {
			return []RichBlock{b}
		}
		// Long paragraph: split the plain text at line/space
		// boundaries; inline formatting is re-parsed per piece.
		plain := richTextPlain(b.Text)
		var out []RichBlock
		for _, piece := range splitPlain(plain, 700) {
			out = append(out, RichBlock{Type: "paragraph", Text: parseInline(piece)})
		}
		return out
	}
	return []RichBlock{b}
}

// splitWidgetBlockHard halves a block that alone busts the zlib
// budget (incompressible content).
func splitWidgetBlockHard(b RichBlock) []RichBlock {
	switch b.Type {
	case "pre":
		text, _ := b.Text.(string)
		lines := strings.Split(text, "\n")
		if len(lines) > 1 {
			mid := len(lines) / 2
			return []RichBlock{
				{Type: "pre", Text: strings.Join(lines[:mid], "\n"), Language: b.Language},
				{Type: "pre", Text: strings.Join(lines[mid:], "\n"), Language: b.Language},
			}
		}
		if r := []rune(text); len(r) > 1 {
			mid := len(r) / 2
			return []RichBlock{
				{Type: "pre", Text: string(r[:mid]), Language: b.Language},
				{Type: "pre", Text: string(r[mid:]), Language: b.Language},
			}
		}
	case "paragraph", "heading":
		plain := richTextPlain(b.Text)
		if r := []rune(plain); len(r) > 1 {
			mid := len(r) / 2
			return []RichBlock{
				{Type: b.Type, Text: parseInline(string(r[:mid])), Size: b.Size},
				{Type: b.Type, Text: parseInline(string(r[mid:])), Size: b.Size},
			}
		}
	case "list":
		if len(b.Items) > 1 {
			mid := len(b.Items) / 2
			return []RichBlock{{Type: "list", Items: b.Items[:mid]}, {Type: "list", Items: b.Items[mid:]}}
		}
	case "table":
		if len(b.Cells) > 1 {
			mid := len(b.Cells) / 2
			return []RichBlock{
				{Type: "table", Cells: b.Cells[:mid], IsBordered: b.IsBordered, IsStriped: b.IsStriped},
				{Type: "table", Cells: b.Cells[mid:], IsBordered: b.IsBordered, IsStriped: b.IsStriped},
			}
		}
	case "blockquote":
		if len(b.Blocks) > 1 {
			mid := len(b.Blocks) / 2
			return []RichBlock{
				{Type: "blockquote", Blocks: b.Blocks[:mid]},
				{Type: "blockquote", Blocks: b.Blocks[mid:]},
			}
		}
		if len(b.Blocks) == 1 {
			parts := splitWidgetBlockHard(b.Blocks[0])
			var out []RichBlock
			for _, p := range parts {
				out = append(out, RichBlock{Type: "blockquote", Blocks: []RichBlock{p}})
			}
			return out
		}
	}
	return []RichBlock{b}
}

func splitPlain(s string, maxRunes int) []string {
	var out []string
	for utf8.RuneCountInString(s) > maxRunes {
		i := byteIndexAfterRunes(s, maxRunes)
		// Prefer a space or newline break in the last third.
		if j := strings.LastIndexAny(s[:i], " \n"); j > i*2/3 {
			i = j
		}
		out = append(out, strings.TrimSpace(s[:i]))
		s = strings.TrimSpace(s[i:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

func renderWidget(blocks []RichBlock) Widget {
	var body strings.Builder
	height := 20 // body padding
	for _, b := range blocks {
		body.WriteString(renderWidgetBlock(b))
		height += widgetBlockHeight(b)
	}
	doc := "<!DOCTYPE html><html><head><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1'><style>" +
		widgetCSS + "</style></head><body>" + body.String() + widgetJS + "</body></html>"
	return Widget{HTML: doc, Caption: widgetCaption(blocks), Height: height}
}

// widgetCaption is a short plain-text summary: the first heading or
// paragraph, for clients without widget support and chat search.
func widgetCaption(blocks []RichBlock) string {
	for _, b := range blocks {
		plain := strings.Join(strings.Fields(richTextPlain(b.Text)), " ")
		if plain == "" && len(b.Blocks) > 0 {
			plain = strings.Join(strings.Fields(richTextPlain(b.Blocks[0].Text)), " ")
		}
		if plain == "" {
			continue
		}
		if r := []rune(plain); len(r) > widgetCaptionMaxRun {
			return string(r[:widgetCaptionMaxRun]) + "…"
		}
		return plain
	}
	return ""
}

func richTextPlain(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case richTextObj:
		return richTextPlain(t.Text)
	case []any:
		var b strings.Builder
		for _, p := range t {
			b.WriteString(richTextPlain(p))
		}
		return b.String()
	}
	return ""
}

func renderWidgetBlock(b RichBlock) string {
	switch b.Type {
	case "heading":
		tag := fmt.Sprintf("h%d", min(max(b.Size, 1), 6))
		return "<" + tag + ">" + renderInlineHTML(b.Text) + "</" + tag + ">"
	case "paragraph":
		return "<p>" + renderInlineHTML(b.Text) + "</p>"
	case "pre":
		text, _ := b.Text.(string)
		return renderCodeBlock(b.Language, text)
	case "divider":
		return "<hr>"
	case "blockquote":
		var inner strings.Builder
		for _, ib := range b.Blocks {
			inner.WriteString(renderWidgetBlock(ib))
		}
		return "<blockquote>" + inner.String() + "</blockquote>"
	case "list":
		ordered := len(b.Items) > 0 && b.Items[0].Type != ""
		tag := "ul"
		if ordered {
			tag = "ol"
		}
		var sb strings.Builder
		sb.WriteString("<" + tag + ">")
		for _, item := range b.Items {
			sb.WriteString("<li>")
			if item.HasCheckbox {
				if item.IsChecked {
					sb.WriteString("☑ ")
				} else {
					sb.WriteString("☐ ")
				}
			}
			for _, ib := range item.Blocks {
				if ib.Type == "paragraph" {
					sb.WriteString(renderInlineHTML(ib.Text))
				} else {
					sb.WriteString(renderWidgetBlock(ib))
				}
			}
			sb.WriteString("</li>")
		}
		sb.WriteString("</" + tag + ">")
		return sb.String()
	case "table":
		var sb strings.Builder
		sb.WriteString("<table>")
		for _, row := range b.Cells {
			sb.WriteString("<tr>")
			for _, cell := range row {
				tag := "td"
				if cell.IsHeader {
					tag = "th"
				}
				sb.WriteString("<" + tag + ">" + renderInlineHTML(cell.Text) + "</" + tag + ">")
			}
			sb.WriteString("</tr>")
		}
		sb.WriteString("</table>")
		return sb.String()
	}
	return ""
}

// langLabel capitalises a fence language the way the reference UI
// shows it (Bash, Mjs, Javascript...).
func langLabel(lang string) string {
	if lang == "" {
		lang = "text"
	}
	switch strings.ToLower(lang) {
	case "js":
		return "Javascript"
	case "ts":
		return "Typescript"
	case "py":
		return "Python"
	case "sh", "shell", "console":
		return "Bash"
	case "yml":
		return "Yaml"
	case "md":
		return "Markdown"
	}
	return strings.ToUpper(lang[:1]) + lang[1:]
}

func renderCodeBlock(lang, text string) string {
	var sb strings.Builder
	sb.WriteString(`<div class=cb><div class=cbh>`)
	sb.WriteString(html.EscapeString(langLabel(lang)))
	sb.WriteString(`</div><pre>`)
	if strings.EqualFold(lang, "diff") {
		for i, line := range strings.Split(text, "\n") {
			if i > 0 {
				sb.WriteString("\n")
			}
			switch {
			case strings.HasPrefix(line, "-"):
				sb.WriteString(`<span class=del>` + html.EscapeString(line) + `</span>`)
			case strings.HasPrefix(line, "+"):
				sb.WriteString(`<span class=add>` + html.EscapeString(line) + `</span>`)
			default:
				sb.WriteString(html.EscapeString(line))
			}
		}
	} else {
		sb.WriteString(highlightCode(text))
	}
	sb.WriteString(`</pre>`)
	// TelegramWidget.copyText accepts 1-256 characters; longer
	// blocks hide the button (manual selection still works).
	if n := utf8.RuneCountInString(text); n >= 1 && n <= widgetCopyMaxRunes {
		sb.WriteString(`<button class=cp data-copy="`)
		sb.WriteString(html.EscapeString(text))
		sb.WriteString(`">COPY CODE</button>`)
	}
	sb.WriteString(`</div>`)
	return sb.String()
}

var codeTokenRe = regexp.MustCompile("(?m)(//[^\\n]*|#[^\\n]*|--[^\\n]*)|(\"(?:[^\"\\\\\\n]|\\\\.)*\"|'(?:[^'\\\\\\n]|\\\\.)*'|`(?:[^`\\\\]|\\\\.)*`)|\\b(\\d+(?:\\.\\d+)?)\\b|\\b(func|function|return|if|else|elif|for|while|var|let|const|import|from|export|package|type|struct|interface|class|extends|new|await|async|def|print|echo|then|fi|do|done|case|esac|switch|break|continue|in|of|public|private|static|void|int|string|bool|true|false|nil|null|None|True|False)\\b")

// highlightCode applies a small, safe syntax highlight: comments,
// strings, numbers and keywords. Everything is escaped; unmatched
// text passes through escaped but otherwise untouched.
func highlightCode(text string) string {
	var sb strings.Builder
	last := 0
	for _, m := range codeTokenRe.FindAllStringSubmatchIndex(text, -1) {
		sb.WriteString(html.EscapeString(text[last:m[0]]))
		class := "k"
		switch {
		case m[2] >= 0:
			class = "c"
		case m[4] >= 0:
			class = "s"
		case m[6] >= 0:
			class = "n"
		}
		sb.WriteString(`<span class=` + class + `>`)
		sb.WriteString(html.EscapeString(text[m[0]:m[1]]))
		sb.WriteString(`</span>`)
		last = m[1]
	}
	sb.WriteString(html.EscapeString(text[last:]))
	return sb.String()
}

// renderInlineHTML renders RichText (string / []any / richTextObj)
// as escaped HTML. Links are limited to http, https and tg schemes.
func renderInlineHTML(v any) string {
	switch t := v.(type) {
	case string:
		return strings.ReplaceAll(html.EscapeString(t), "\n", "<br>")
	case []any:
		var sb strings.Builder
		for _, p := range t {
			sb.WriteString(renderInlineHTML(p))
		}
		return sb.String()
	case richTextObj:
		inner := renderInlineHTML(t.Text)
		switch t.Type {
		case "bold":
			return "<b>" + inner + "</b>"
		case "italic":
			return "<i>" + inner + "</i>"
		case "code":
			return "<code>" + inner + "</code>"
		case "strikethrough":
			return "<s>" + inner + "</s>"
		case "underline":
			return "<u>" + inner + "</u>"
		case "url":
			if safeLinkURL(t.URL) {
				return `<a href="` + html.EscapeString(t.URL) + `">` + inner + `</a>`
			}
			return inner
		}
		return inner
	}
	return ""
}

func safeLinkURL(u string) bool {
	lower := strings.ToLower(u)
	return strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "tg://")
}

// widgetBlockHeight estimates rendered height in logical pixels at
// a typical phone bubble width.
func widgetBlockHeight(b RichBlock) int {
	switch b.Type {
	case "heading":
		per := []int{0, 34, 28, 23, 20, 20, 20}[min(max(b.Size, 1), 6)]
		chars := []int{0, 22, 27, 32, 36, 36, 36}[min(max(b.Size, 1), 6)]
		return wrappedLines(richTextRunes(b.Text), chars)*per + 12
	case "paragraph":
		return wrappedLines(richTextRunes(b.Text), 44)*22 + 8
	case "pre":
		text, _ := b.Text.(string)
		lines := 0
		for _, line := range strings.Split(text, "\n") {
			lines += wrappedLines(utf8.RuneCountInString(line), 46)
		}
		h := lines*18 + 40 // header bar + padding
		if n := utf8.RuneCountInString(text); n >= 1 && n <= widgetCopyMaxRunes {
			h += 34 // COPY CODE button
		}
		return h + 10
	case "divider":
		return 25
	case "blockquote":
		h := 8
		for _, ib := range b.Blocks {
			h += widgetBlockHeight(ib)
		}
		return h
	case "list":
		h := 8
		for _, item := range b.Items {
			for _, ib := range item.Blocks {
				h += wrappedLines(richTextRunes(ib.Text), 42)*22 + 4
			}
		}
		return h
	case "table":
		return len(b.Cells)*28 + 8
	}
	return 24
}

func wrappedLines(runes, perLine int) int {
	if runes <= 0 {
		return 1
	}
	return (runes + perLine - 1) / perLine
}
