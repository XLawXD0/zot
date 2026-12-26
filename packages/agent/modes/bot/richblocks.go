package bot

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// RichBlock is one InputRichBlock for Telegram's sendRichMessage
// blocks form (Bot API 10.2+). Only the subset the markdown
// converter emits is modelled; empty fields are omitted.
type RichBlock struct {
	Type       string            `json:"type"`
	Text       any               `json:"text,omitempty"`
	Size       int               `json:"size,omitempty"`
	Language   string            `json:"language,omitempty"`
	Blocks     []RichBlock       `json:"blocks,omitempty"`
	Items      []RichListItem    `json:"items,omitempty"`
	Cells      [][]RichTableCell `json:"cells,omitempty"`
	IsBordered bool              `json:"is_bordered,omitempty"`
	IsStriped  bool              `json:"is_striped,omitempty"`
	IsCompact  bool              `json:"is_compact,omitempty"`
	Caption    any               `json:"caption,omitempty"`

	// noCopy suppresses the rich-HTML copy button for a pre block
	// that is only a split piece of a longer code block, so the
	// button never copies a fragment. Never serialised.
	noCopy bool
}

// RichListItem is an InputRichBlockListItem.
type RichListItem struct {
	Blocks      []RichBlock `json:"blocks"`
	HasCheckbox bool        `json:"has_checkbox,omitempty"`
	IsChecked   bool        `json:"is_checked,omitempty"`
	Value       int         `json:"value,omitempty"`
	Type        string      `json:"type,omitempty"`
}

// RichTableCell is a RichBlockTableCell. Align and valign are
// required fields in the Bot API, so they are always sent.
type RichTableCell struct {
	Text     any    `json:"text,omitempty"`
	IsHeader bool   `json:"is_header,omitempty"`
	Align    string `json:"align"`
	Valign   string `json:"valign"`
}

// richTextObj is a formatted RichText object: {type, text} plus a
// url for links.
type richTextObj struct {
	Type string `json:"type"`
	Text any    `json:"text"`
	URL  string `json:"url,omitempty"`
}

var (
	listItemRe = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$`)
	tableSepRe = regexp.MustCompile(`^\|?[\s:|-]+\|?$`)
	shellCmds  = map[string]bool{"pm2": true, "npm": true, "npx": true, "yarn": true, "pnpm": true, "bun": true, "git": true, "cd": true, "ls": true, "cat": true, "echo": true, "curl": true, "wget": true, "docker": true, "systemctl": true, "go": true, "node": true, "python": true, "python3": true, "pip": true, "mkdir": true, "rm": true, "cp": true, "mv": true, "chmod": true, "sudo": true, "apt": true, "ssh": true, "export": true, "source": true, "make": true, "cargo": true, "zot": true}
)

// MarkdownToRichBlocks converts the markdown subset agent replies
// and tool cards use into InputRichBlock JSON: ATX headings (the
// first heading is size 1 when firstHeadingBig, later headings are
// level+1 capped at 6), paragraphs, fenced code (language from the
// fence, guessed for shell commands), one-level lists, blockquotes,
// dividers and simple GFM tables. Inline **bold**, *italic*,
// `code`, [text](url) and ~~strike~~ become RichText objects.
// Fence contents are never altered.
func MarkdownToRichBlocks(s string, firstHeadingBig bool) []RichBlock {
	lines := strings.Split(s, "\n")
	var blocks []RichBlock
	seenHeading := false
	i := 0
	for i < len(lines) {
		line := lines[i]
		t := strings.TrimSpace(line)
		if t == "" {
			i++
			continue
		}
		// Fenced code.
		if marker, lang, ok := fenceOpen(t); ok {
			var body []string
			i++
			for i < len(lines) && !fenceClose(strings.TrimSpace(lines[i]), marker) {
				body = append(body, lines[i])
				i++
			}
			i++ // closing fence (or EOF)
			content := strings.Join(body, "\n")
			if lang == "" {
				lang = guessCodeLanguage(content)
			}
			blocks = append(blocks, RichBlock{Type: "pre", Text: content, Language: lang})
			continue
		}
		// ATX heading.
		if lvl := headingLevel(t); lvl > 0 {
			text := strings.TrimSpace(strings.TrimRight(t[lvl:], "# "))
			size := lvl + 1
			if firstHeadingBig && !seenHeading {
				size = 1
			}
			if size > 6 {
				size = 6
			}
			seenHeading = true
			blocks = append(blocks, RichBlock{Type: "heading", Text: parseInline(text), Size: size})
			i++
			continue
		}
		// Divider.
		if isDivider(t) {
			blocks = append(blocks, RichBlock{Type: "divider"})
			i++
			continue
		}
		// Blockquote.
		if strings.HasPrefix(t, ">") {
			var inner []string
			for i < len(lines) {
				lt := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(lt, ">") {
					break
				}
				inner = append(inner, strings.TrimSpace(strings.TrimPrefix(lt, ">")))
				i++
			}
			blocks = append(blocks, RichBlock{Type: "blockquote", Blocks: MarkdownToRichBlocks(strings.Join(inner, "\n"), false)})
			continue
		}
		// GFM table: header row + separator row.
		if strings.Contains(t, "|") && i+1 < len(lines) && isTableSeparator(lines[i+1]) {
			aligns := tableAligns(lines[i+1])
			var rows [][]RichTableCell
			rows = append(rows, tableRow(t, aligns, true))
			i += 2
			for i < len(lines) && strings.Contains(strings.TrimSpace(lines[i]), "|") && strings.TrimSpace(lines[i]) != "" {
				rows = append(rows, tableRow(strings.TrimSpace(lines[i]), aligns, false))
				i++
			}
			blocks = append(blocks, RichBlock{Type: "table", Cells: rows, IsBordered: true, IsStriped: true})
			continue
		}
		// List (one level; indented items flatten into it).
		if listItemRe.MatchString(line) {
			var items []RichListItem
			for i < len(lines) {
				m := listItemRe.FindStringSubmatch(lines[i])
				if m == nil {
					// Indented continuation of the last item.
					if len(items) > 0 && strings.HasPrefix(lines[i], "  ") && strings.TrimSpace(lines[i]) != "" {
						last := &items[len(items)-1]
						if len(last.Blocks) > 0 {
							if txt, ok := last.Blocks[0].Text.(string); ok {
								last.Blocks[0].Text = parseInline(txt + " " + strings.TrimSpace(lines[i]))
							}
						}
						i++
						continue
					}
					break
				}
				item := RichListItem{}
				text := m[3]
				if strings.HasPrefix(text, "[ ] ") || strings.HasPrefix(text, "[x] ") || strings.HasPrefix(text, "[X] ") {
					item.HasCheckbox = true
					item.IsChecked = text[1] != ' '
					text = text[4:]
				}
				if n, err := strconv.Atoi(strings.TrimRight(m[2], ".)")); err == nil {
					item.Value = n
					item.Type = "1"
				}
				item.Blocks = []RichBlock{{Type: "paragraph", Text: parseInline(text)}}
				items = append(items, item)
				i++
			}
			blocks = append(blocks, RichBlock{Type: "list", Items: items})
			continue
		}
		// Paragraph, possibly a setext heading.
		var para []string
		for i < len(lines) {
			lt := strings.TrimSpace(lines[i])
			if lt == "" {
				break
			}
			if len(para) == 1 && (isSetext(lt, '=') || isSetext(lt, '-')) {
				size := 2
				if lt[0] == '-' {
					size = 3
				}
				if firstHeadingBig && !seenHeading {
					size = 1
				}
				seenHeading = true
				blocks = append(blocks, RichBlock{Type: "heading", Text: parseInline(para[0]), Size: size})
				para = nil
				i++
				break
			}
			if len(para) > 0 && startsBlock(lines, i) {
				break
			}
			para = append(para, lt)
			i++
		}
		if len(para) > 0 {
			blocks = append(blocks, RichBlock{Type: "paragraph", Text: parseInline(strings.Join(para, "\n"))})
		}
	}
	return blocks
}

func isSetext(t string, c byte) bool {
	if len(t) < 2 {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != c {
			return false
		}
	}
	return true
}

// startsBlock reports whether lines[i] begins a new block, ending a
// paragraph in progress.
func startsBlock(lines []string, i int) bool {
	t := strings.TrimSpace(lines[i])
	if _, _, ok := fenceOpen(t); ok {
		return true
	}
	if headingLevel(t) > 0 || isDivider(t) || strings.HasPrefix(t, ">") {
		return true
	}
	if listItemRe.MatchString(lines[i]) {
		return true
	}
	return strings.Contains(t, "|") && i+1 < len(lines) && isTableSeparator(lines[i+1])
}

func fenceOpen(t string) (marker, lang string, ok bool) {
	for _, m := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, m) {
			rest := t[len(m):]
			// Longer fences keep their extra ticks in the marker.
			for strings.HasPrefix(rest, m[:1]) {
				m += m[:1]
				rest = rest[1:]
			}
			if fields := strings.Fields(strings.TrimSpace(rest)); len(fields) > 0 {
				return m, fields[0], true
			}
			return m, "", true
		}
	}
	return "", "", false
}

func fenceClose(t, marker string) bool {
	if !strings.HasPrefix(t, marker[:3]) {
		return false
	}
	rest := strings.TrimSpace(t)
	for strings.HasPrefix(rest, marker[:1]) {
		rest = rest[1:]
	}
	return rest == ""
}

// guessCodeLanguage labels an untagged fence: shell commands get
// "bash" (header + copy button + highlighting), the rest "text".
func guessCodeLanguage(content string) string {
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		t = strings.TrimPrefix(t, "$ ")
		word := strings.Fields(t)
		if len(word) > 0 && shellCmds[word[0]] {
			return "bash"
		}
		return "text"
	}
	return "text"
}

func isTableSeparator(line string) bool {
	t := strings.TrimSpace(line)
	return strings.Contains(t, "-") && strings.Contains(t, "|") && tableSepRe.MatchString(t)
}

func tableAligns(sep string) []string {
	var aligns []string
	for _, cell := range splitTableRow(sep) {
		c := strings.TrimSpace(cell)
		switch {
		case strings.HasPrefix(c, ":") && strings.HasSuffix(c, ":"):
			aligns = append(aligns, "center")
		case strings.HasSuffix(c, ":"):
			aligns = append(aligns, "right")
		default:
			aligns = append(aligns, "left")
		}
	}
	return aligns
}

func splitTableRow(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	row = strings.TrimSuffix(row, "|")
	return strings.Split(row, "|")
}

func tableRow(row string, aligns []string, header bool) []RichTableCell {
	parts := splitTableRow(row)
	cells := make([]RichTableCell, len(parts))
	for i, p := range parts {
		align := "left"
		if i < len(aligns) {
			align = aligns[i]
		}
		cells[i] = RichTableCell{Text: parseInline(strings.TrimSpace(p)), IsHeader: header, Align: align, Valign: "middle"}
	}
	return cells
}

// parseInline converts inline markdown to RichText: a plain string
// when nothing is formatted, otherwise an array mixing strings and
// {type, text} objects. Unmatched markers stay literal.
func parseInline(s string) any {
	parts := parseInlineParts(s)
	if len(parts) == 1 {
		if str, ok := parts[0].(string); ok {
			return str
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return parts
}

func parseInlineParts(s string) []any {
	var out []any
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			out = append(out, plain.String())
			plain.Reset()
		}
	}
	i := 0
	for i < len(s) {
		rest := s[i:]
		switch {
		case rest[0] == '\\' && i+1 < len(s) && strings.ContainsRune(`*_`+"`"+`~[]()\`, rune(s[i+1])):
			plain.WriteByte(s[i+1])
			i += 2
		case strings.HasPrefix(rest, "`"):
			// Code span; a run of ticks needs the same run to close.
			n := 0
			for n < len(rest) && rest[n] == '`' {
				n++
			}
			ticks := rest[:n]
			if end := strings.Index(rest[n:], ticks); end >= 0 {
				flush()
				out = append(out, richTextObj{Type: "code", Text: rest[n : n+end]})
				i += n + end + n
			} else {
				plain.WriteString(ticks)
				i += n
			}
		case strings.HasPrefix(rest, "**") || strings.HasPrefix(rest, "__"):
			marker := rest[:2]
			if end := strings.Index(rest[2:], marker); end > 0 {
				flush()
				out = append(out, richTextObj{Type: "bold", Text: parseInline(rest[2 : 2+end])})
				i += 2 + end + 2
			} else {
				plain.WriteString(marker)
				i += 2
			}
		case strings.HasPrefix(rest, "~~"):
			if end := strings.Index(rest[2:], "~~"); end > 0 {
				flush()
				out = append(out, richTextObj{Type: "strikethrough", Text: parseInline(rest[2 : 2+end])})
				i += 2 + end + 2
			} else {
				plain.WriteString("~~")
				i += 2
			}
		case rest[0] == '*' || (rest[0] == '_' && (i == 0 || s[i-1] == ' ')):
			marker := rest[:1]
			if end := strings.Index(rest[1:], marker); end > 0 && !strings.Contains(rest[1:1+end], "\n") {
				flush()
				out = append(out, richTextObj{Type: "italic", Text: parseInline(rest[1 : 1+end])})
				i += 1 + end + 1
			} else {
				plain.WriteString(marker)
				i++
			}
		case rest[0] == '[':
			if close := strings.Index(rest, "]("); close > 0 {
				if end := strings.Index(rest[close+2:], ")"); end > 0 {
					url := strings.Fields(rest[close+2 : close+2+end])
					if len(url) > 0 {
						flush()
						out = append(out, richTextObj{Type: "url", Text: parseInline(rest[1:close]), URL: url[0]})
						i += close + 2 + end + 1
						continue
					}
				}
			}
			plain.WriteByte(rest[0])
			i++
		default:
			plain.WriteByte(rest[0])
			i++
		}
	}
	flush()
	return out
}

// ChunkRichBlocks packs blocks into messages of at most limit runes
// of text. A pre block is never split unless it alone exceeds the
// limit, in which case it is cut per line into pre blocks carrying
// the same language. Oversized lists, tables and blockquotes split
// at item/row/inner-block boundaries.
func ChunkRichBlocks(blocks []RichBlock, limit int) [][]RichBlock {
	if limit <= 0 {
		return [][]RichBlock{blocks}
	}
	var expanded []RichBlock
	for _, b := range blocks {
		expanded = append(expanded, splitOversizedBlock(b, limit)...)
	}
	var out [][]RichBlock
	var cur []RichBlock
	curRunes := 0
	for _, b := range expanded {
		n := richBlockRunes(b)
		if len(cur) > 0 && curRunes+n > limit {
			out = append(out, cur)
			cur = nil
			curRunes = 0
		}
		cur = append(cur, b)
		curRunes += n
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	if len(out) == 0 {
		out = [][]RichBlock{{}}
	}
	return out
}

func splitOversizedBlock(b RichBlock, limit int) []RichBlock {
	if richBlockRunes(b) <= limit {
		return []RichBlock{b}
	}
	switch b.Type {
	case "pre":
		text, _ := b.Text.(string)
		var out []RichBlock
		var cur []string
		curRunes := 0
		flush := func() {
			if len(cur) > 0 {
				out = append(out, RichBlock{Type: "pre", Text: strings.Join(cur, "\n"), Language: b.Language, noCopy: true})
				cur = nil
				curRunes = 0
			}
		}
		for _, line := range strings.Split(text, "\n") {
			for utf8.RuneCountInString(line) > limit {
				flush()
				i := byteIndexAfterRunes(line, limit)
				out = append(out, RichBlock{Type: "pre", Text: line[:i], Language: b.Language, noCopy: true})
				line = line[i:]
			}
			n := utf8.RuneCountInString(line)
			if len(cur) > 0 && curRunes+1+n > limit {
				flush()
			}
			if len(cur) > 0 {
				curRunes++
			}
			cur = append(cur, line)
			curRunes += n
		}
		flush()
		return out
	case "list":
		var out []RichBlock
		var items []RichListItem
		n := 0
		for _, item := range b.Items {
			in := 0
			for _, ib := range item.Blocks {
				in += richBlockRunes(ib)
			}
			if len(items) > 0 && n+in > limit {
				out = append(out, RichBlock{Type: "list", Items: items})
				items = nil
				n = 0
			}
			items = append(items, item)
			n += in
		}
		if len(items) > 0 {
			out = append(out, RichBlock{Type: "list", Items: items})
		}
		return out
	case "table":
		var out []RichBlock
		var rows [][]RichTableCell
		n := 0
		for _, row := range b.Cells {
			rn := 0
			for _, c := range row {
				rn += richTextRunes(c.Text)
			}
			if len(rows) > 0 && n+rn > limit {
				out = append(out, RichBlock{Type: "table", Cells: rows, IsBordered: b.IsBordered, IsStriped: b.IsStriped, IsCompact: b.IsCompact})
				rows = nil
				n = 0
			}
			rows = append(rows, row)
			n += rn
		}
		if len(rows) > 0 {
			out = append(out, RichBlock{Type: "table", Cells: rows, IsBordered: b.IsBordered, IsStriped: b.IsStriped, IsCompact: b.IsCompact})
		}
		return out
	case "blockquote":
		var out []RichBlock
		for _, chunk := range ChunkRichBlocks(b.Blocks, limit) {
			out = append(out, RichBlock{Type: "blockquote", Blocks: chunk})
		}
		return out
	}
	return []RichBlock{b}
}

func richBlockRunes(b RichBlock) int {
	n := richTextRunes(b.Text) + richTextRunes(b.Caption)
	for _, inner := range b.Blocks {
		n += richBlockRunes(inner)
	}
	for _, item := range b.Items {
		for _, inner := range item.Blocks {
			n += richBlockRunes(inner)
		}
	}
	for _, row := range b.Cells {
		for _, c := range row {
			n += richTextRunes(c.Text)
		}
	}
	return n
}

func richTextRunes(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case string:
		return utf8.RuneCountInString(t)
	case richTextObj:
		return richTextRunes(t.Text)
	case []any:
		n := 0
		for _, p := range t {
			n += richTextRunes(p)
		}
		return n
	}
	return 0
}

// isDivider reports whether a trimmed line is a thematic break:
// three or more of the same -, * or _ marker, spaces allowed.
func isDivider(t string) bool {
	if len(t) < 3 || (t[0] != '-' && t[0] != '*' && t[0] != '_') {
		return false
	}
	n := 0
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == t[0]:
			n++
		case t[i] == ' ' || t[i] == '\t':
		default:
			return false
		}
	}
	return n >= 3
}
