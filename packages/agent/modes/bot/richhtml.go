package bot

import (
	"html"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MarkdownToRichHTMLChunks converts markdown to Telegram rich-message
// HTML (rich_message.html, Bot API 10.1+), packed into chunks of at
// most limit runes. It renders the same block AST as
// MarkdownToRichBlocks, so heading promotion (first heading is h1
// when firstHeadingBig) and fence-language guessing (shell commands
// get language-bash) match the blocks form. Only a safe tag subset
// is emitted: h1-h6, p, pre/code with a language class, ul/ol/li,
// blockquote, hr, table, inline b/i/code/a/s, and a tg-button
// copy_text under code blocks of at most 256 characters (the
// copy_text limit). All content is
// escaped and links keep only http/https/tg schemes. Chunks break
// between blocks, never inside a tag or a pre block; an oversized
// block splits at line/item/row boundaries like ChunkRichBlocks.
func MarkdownToRichHTMLChunks(s string, firstHeadingBig bool, limit int) []string {
	blocks := MarkdownToRichBlocks(s, firstHeadingBig)
	if limit <= 0 {
		limit = 8000
	}
	// Reserve room for the tags around a split block's text.
	inner := limit - 128
	if inner < 64 {
		inner = 64
	}
	var rendered []string
	for _, b := range blocks {
		for _, part := range splitOversizedBlock(b, inner) {
			for _, piece := range splitRenderedBlock(part, limit) {
				if piece != "" {
					rendered = append(rendered, piece)
				}
			}
		}
	}
	var chunks []string
	var cur strings.Builder
	curRunes := 0
	for _, r := range rendered {
		n := utf8.RuneCountInString(r)
		if curRunes > 0 && curRunes+1+n > limit {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curRunes = 0
		}
		if curRunes > 0 {
			cur.WriteByte('\n')
			curRunes++
		}
		cur.WriteString(r)
		curRunes += n
	}
	if curRunes > 0 {
		chunks = append(chunks, cur.String())
	}
	if len(chunks) == 0 {
		chunks = []string{""}
	}
	return chunks
}

// splitRenderedBlock renders one block, splitting it further when
// the rendered HTML alone exceeds limit (long paragraphs, or blocks
// whose tags pushed them over). Pre blocks split per line keeping
// their language class; other blocks split at inner boundaries.
func splitRenderedBlock(b RichBlock, limit int) []string {
	out := renderRichBlockHTML(b)
	if utf8.RuneCountInString(out) <= limit {
		return []string{out}
	}
	inner := limit - 128
	if inner < 64 {
		inner = 64
	}
	switch b.Type {
	case "pre", "list", "table", "blockquote":
		parts := splitOversizedBlock(b, inner/2)
		if b.Type == "pre" && len(parts) == 1 {
			// The block text fits but its rendered form (tags,
			// escaping, copy button) does not; splitting cannot
			// shrink it further. Drop the copy button rather
			// than recurse forever.
			nb := b
			nb.noCopy = true
			return []string{renderRichBlockHTML(nb)}
		}
		var pieces []string
		for _, part := range parts {
			pieces = append(pieces, splitRenderedBlock(part, limit)...)
		}
		if len(pieces) > 0 {
			return pieces
		}
	case "paragraph", "heading":
		// Split the inline text at word boundaries into repeated
		// blocks of the same type; formatting objects stay whole
		// unless one alone exceeds the limit, then its text splits.
		var pieces []string
		for _, text := range splitRichText(b.Text, inner) {
			nb := b
			nb.Text = text
			pieces = append(pieces, renderRichBlockHTML(nb))
		}
		if len(pieces) > 0 {
			return pieces
		}
	}
	return []string{out}
}

// splitRichText packs inline RichText into pieces of at most limit
// runes of visible text, splitting plain strings at spaces where
// possible and hard-splitting only a single over-long word/object.
func splitRichText(v any, limit int) []any {
	parts := richTextParts(v)
	var out []any
	var cur []any
	curRunes := 0
	flush := func() {
		if len(cur) > 0 {
			out = append(out, joinRichParts(cur))
			cur = nil
			curRunes = 0
		}
	}
	for _, p := range parts {
		n := richTextRunes(p)
		if n > limit {
			flush()
			if obj, ok := p.(richTextObj); ok && obj.Type != "url" {
				for _, sub := range splitRichText(obj.Text, limit) {
					out = append(out, richTextObj{Type: obj.Type, Text: sub})
				}
				continue
			}
			text := richTextPlain(p)
			for utf8.RuneCountInString(text) > limit {
				i := byteIndexAfterRunes(text, limit)
				out = append(out, text[:i])
				text = text[i:]
			}
			if text != "" {
				out = append(out, text)
			}
			continue
		}
		if curRunes > 0 && curRunes+n > limit {
			flush()
		}
		cur = append(cur, p)
		curRunes += n
	}
	flush()
	if len(out) == 0 {
		out = []any{""}
	}
	return out
}

func richTextParts(v any) []any {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		return t
	default:
		return []any{t}
	}
}

func joinRichParts(parts []any) any {
	if len(parts) == 1 {
		return parts[0]
	}
	return parts
}

func renderRichBlockHTML(b RichBlock) string {
	switch b.Type {
	case "heading":
		size := b.Size
		if size < 1 {
			size = 1
		}
		if size > 6 {
			size = 6
		}
		tag := "h" + strconv.Itoa(size)
		return "<" + tag + ">" + renderInlineHTML(b.Text) + "</" + tag + ">"
	case "pre":
		text, _ := b.Text.(string)
		lang := sanitizeLanguageClass(b.Language)
		out := `<pre><code class="language-` + lang + `">` + html.EscapeString(text) + "</code></pre>"
		// A copy button under short code blocks, like the
		// reference agent UIs. copy_text accepts at most 256
		// characters; longer blocks (and split pieces of them,
		// marked noCopy) get no button rather than a truncated
		// copy. The attribute value is fully escaped.
		if !b.noCopy && text != "" && utf8.RuneCountInString(text) <= 256 {
			out += "\n" + `<tg-button type="copy_text" text="` + html.EscapeString(text) + `">COPY CODE</tg-button>`
		}
		return out
	case "divider":
		return "<hr>"
	case "blockquote":
		var inner []string
		for _, ib := range b.Blocks {
			inner = append(inner, renderRichBlockHTML(ib))
		}
		return "<blockquote>" + strings.Join(inner, "\n") + "</blockquote>"
	case "list":
		ordered := len(b.Items) > 0 && (b.Items[0].Value > 0 || b.Items[0].Type != "")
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
			for i, ib := range item.Blocks {
				if i > 0 {
					sb.WriteByte('\n')
				}
				if ib.Type == "paragraph" {
					sb.WriteString(renderInlineHTML(ib.Text))
				} else {
					sb.WriteString(renderRichBlockHTML(ib))
				}
			}
			sb.WriteString("</li>")
		}
		sb.WriteString("</" + tag + ">")
		return sb.String()
	case "table":
		var sb strings.Builder
		sb.WriteString("<table>")
		for ri, row := range b.Cells {
			if ri == 0 {
				sb.WriteString("<thead>")
			} else if ri == 1 {
				sb.WriteString("<tbody>")
			}
			sb.WriteString("<tr>")
			for _, cell := range row {
				tag := "td"
				if cell.IsHeader {
					tag = "th"
				}
				sb.WriteString("<" + tag + ">" + renderInlineHTML(cell.Text) + "</" + tag + ">")
			}
			sb.WriteString("</tr>")
			if ri == 0 {
				sb.WriteString("</thead>")
			}
		}
		if len(b.Cells) > 1 {
			sb.WriteString("</tbody>")
		}
		sb.WriteString("</table>")
		return sb.String()
	default: // paragraph and anything unknown renders as a paragraph
		return "<p>" + renderInlineHTML(b.Text) + "</p>"
	}
}

// sanitizeLanguageClass keeps a fence language safe inside a class
// attribute; anything unusual becomes "text".
func sanitizeLanguageClass(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return "text"
	}
	for _, r := range lang {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '-' || r == '_' || r == '+' || r == '#' || r == '.'
		if !ok {
			return "text"
		}
	}
	return lang
}

// ToolCardTitle returns the plain-text title of a tool-card
// markdown message: its first line with bold/code markers removed
// ("**Write** `main.go`" -> "Write main.go").
func ToolCardTitle(md string) string {
	line, _, _ := strings.Cut(md, "\n")
	line = strings.ReplaceAll(line, "**", "")
	line = strings.ReplaceAll(line, "`", "")
	return strings.TrimSpace(line)
}

// WrapRichHTMLDetails wraps one rich-HTML chunk in a collapsible
// details card with the given plain-text summary title. The chunk
// must already fit the caller's limit minus the wrapper; wrapping
// is atomic, so chunking never splits inside details/summary.
func WrapRichHTMLDetails(chunk, title string) string {
	return "<details open><summary>" + html.EscapeString(title) + "</summary>\n" +
		chunk + "\n</details>"
}

// richHTMLDetailsWrapperRunes is the rune cost WrapRichHTMLDetails
// adds around a chunk with this title.
func richHTMLDetailsWrapperRunes(title string) int {
	return utf8.RuneCountInString(WrapRichHTMLDetails("", title))
}

// ToolCardToRichHTMLChunks renders a tool-card markdown message as
// rich HTML: the first line becomes the summary of a details card
// and the rest of the card (code blocks with copy buttons, status
// line) goes inside it, like the reference agent UIs. Chunks break
// between blocks inside the card; every chunk is a complete,
// balanced details element of at most limit runes.
func ToolCardToRichHTMLChunks(md string, limit int) []string {
	if limit <= 0 {
		limit = 8000
	}
	title := ToolCardTitle(md)
	_, body, found := strings.Cut(md, "\n")
	if !found {
		body = ""
	}
	body = strings.TrimSpace(body)
	inner := limit - richHTMLDetailsWrapperRunes(title)
	if inner < 64 {
		inner = 64
	}
	if body == "" {
		return []string{WrapRichHTMLDetails("", title)}
	}
	var chunks []string
	for _, chunk := range MarkdownToRichHTMLChunks(body, false, inner) {
		if chunk == "" {
			continue
		}
		chunks = append(chunks, WrapRichHTMLDetails(chunk, title))
	}
	if len(chunks) == 0 {
		chunks = []string{WrapRichHTMLDetails("", title)}
	}
	return chunks
}
