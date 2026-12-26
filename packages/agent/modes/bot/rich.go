package bot

import (
	"strings"
	"unicode/utf8"
)

// ChunkRichMarkdown splits markdown into chunks of at most limit
// runes for Telegram rich messages. A chunk never ends inside an
// open code fence: the fence is closed at the end of the chunk and
// reopened (with its language tag) at the start of the next one, so
// every chunk renders as valid markdown on its own. Breaks prefer
// line boundaries; a single line longer than the limit is hard-split
// on rune boundaries, still fence-safe.
func ChunkRichMarkdown(s string, limit int) []string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	curRunes := 0
	fence := "" // opening fence line (```lang) while inside a code block

	flush := func() {
		if curRunes == 0 {
			return
		}
		chunk := cur.String()
		if fence != "" {
			chunk += "\n```"
		}
		out = append(out, chunk)
		cur.Reset()
		curRunes = 0
		if fence != "" {
			cur.WriteString(fence)
			curRunes = utf8.RuneCountInString(fence)
		}
	}
	// room reports whether n more runes fit, reserving space for the
	// closing fence when inside a code block.
	room := func(n int) bool {
		reserve := 0
		if fence != "" {
			reserve = len("\n```")
		}
		return curRunes+n+reserve <= limit
	}

	for _, line := range strings.Split(s, "\n") {
		isFence := strings.HasPrefix(strings.TrimSpace(line), "```")
		sep := 0
		if curRunes > 0 {
			sep = 1
		}
		lineRunes := utf8.RuneCountInString(line)
		if !room(sep + lineRunes) {
			flush()
			sep = 0
			if curRunes > 0 {
				sep = 1
			}
		}
		for !room(sep + utf8.RuneCountInString(line)) {
			// One line longer than a whole chunk: hard-split it.
			avail := limit - curRunes - sep
			if fence != "" {
				avail -= len("\n```")
			}
			if avail <= 0 {
				flush()
				sep = 0
				if curRunes > 0 {
					sep = 1
				}
				continue
			}
			i := byteIndexAfterRunes(line, avail)
			if sep > 0 {
				cur.WriteString("\n")
			}
			cur.WriteString(line[:i])
			curRunes += sep + avail
			line = line[i:]
			flush()
			sep = 0
			if curRunes > 0 {
				sep = 1
			}
		}
		if sep > 0 {
			cur.WriteString("\n")
			curRunes++
		}
		cur.WriteString(line)
		curRunes += utf8.RuneCountInString(line)
		if isFence {
			if fence == "" {
				fence = strings.TrimSpace(line)
			} else {
				fence = ""
			}
		}
	}
	flush()
	return out
}

// PolishRichMarkdown makes model markdown render like the reference
// rich-message UIs: every opening code fence gets a language label
// (so Telegram shows the header bar with the copy button) and the
// first heading is promoted to H1 when the reply has none (so the
// title renders large). Fence contents are never touched, and only
// the first heading is promoted — later headings keep their level.
func PolishRichMarkdown(s string) string {
	lines := strings.Split(s, "\n")
	// First pass: is there an H1 outside fences, and where is the
	// first heading of any level?
	hasH1 := false
	firstHeading := -1
	inFence := false
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if lvl := headingLevel(t); lvl > 0 {
			if lvl == 1 {
				hasH1 = true
			}
			if firstHeading < 0 {
				firstHeading = i
			}
		}
	}
	inFence = false
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			if !inFence {
				// Opening fence: label it when it has no language.
				marker := t[:3]
				rest := strings.TrimSpace(t[3:])
				// A longer fence (````) keeps its extra ticks.
				for strings.HasPrefix(rest, marker[:1]) {
					marker += marker[:1]
					rest = strings.TrimSpace(rest[1:])
				}
				if rest == "" {
					indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
					lines[i] = indent + marker + "text"
				}
			}
			inFence = !inFence
			continue
		}
		if !inFence && !hasH1 && i == firstHeading {
			lines[i] = promoteHeading(line)
		}
	}
	return strings.Join(lines, "\n")
}

// headingLevel returns the ATX heading level of a trimmed line
// (1-6), or 0 when it is not a heading.
func headingLevel(t string) int {
	n := 0
	for n < len(t) && t[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(t) || t[n] != ' ' {
		return 0
	}
	return n
}

// promoteHeading rewrites an ATX heading line as H1, keeping its
// indentation and text.
func promoteHeading(line string) string {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	t := strings.TrimSpace(line)
	lvl := headingLevel(t)
	if lvl <= 1 {
		return line
	}
	return indent + "# " + strings.TrimSpace(t[lvl:])
}
