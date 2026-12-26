package bot

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
)

// toolCardMarkdown renders one finished tool call as a markdown card
// in the style of rich Telegram agent UIs: a bold verb + file, an
// optional labelled code block, and a ✓ summary line. Numbers come
// only from the tool args / result details; anything unknown is
// omitted rather than invented. Returns "" for tools with nothing
// worth a card (the progress line already covered them).
func toolCardMarkdown(e core.EvToolResult) string {
	args := map[string]json.RawMessage{}
	_ = json.Unmarshal(e.Args, &args)
	str := func(key string) string {
		var s string
		if raw, ok := args[key]; ok {
			_ = json.Unmarshal(raw, &s)
		}
		return s
	}
	path := str("path")
	if path == "" {
		path = str("file_path")
	}
	base := filepath.Base(path)
	failed := e.Status != "" && e.Status != "completed"

	switch e.Name {
	case "write":
		content := str("content")
		lines := countLines(content)
		var b strings.Builder
		fmt.Fprintf(&b, "**Write** `%s`\n\n", base)
		b.WriteString(codeBlock(langForPath(path), previewLines(content, 12)))
		if failed {
			fmt.Fprintf(&b, "\n\n❌ %s", e.Status)
		} else {
			fmt.Fprintf(&b, "\n\n✓ Wrote %d lines", lines)
		}
		return b.String()
	case "read":
		if failed {
			return fmt.Sprintf("**Read** `%s`\n\n❌ %s", base, e.Status)
		}
		start := detailInt(detailsMap(e.Result), "start_line")
		total := detailInt(detailsMap(e.Result), "total_lines")
		got := countLines(resultText(e.Result))
		if start <= 0 {
			start = 1
		}
		end := start + got - 1
		if got == 0 {
			end = start
		}
		if total > 0 {
			return fmt.Sprintf("**Read** `%s`\n\n✓ Read lines %d–%d of %d", base, start, end, total)
		}
		return fmt.Sprintf("**Read** `%s`\n\n✓ Read lines %d–%d", base, start, end)
	case "edit":
		diff := editDiffMarkdown(args, detailsMap(e.Result))
		var b strings.Builder
		fmt.Fprintf(&b, "**Edit** `%s`", base)
		if diff != "" {
			b.WriteString("\n\n" + codeBlock("diff", previewLines(diff, 20)))
		}
		if failed {
			fmt.Fprintf(&b, "\n\n❌ %s", e.Status)
		} else if n := detailInt(detailsMap(e.Result), "edits"); n > 0 {
			fmt.Fprintf(&b, "\n\n✓ Applied %d edits", n)
		} else {
			b.WriteString("\n\n✓ Done")
		}
		return b.String()
	case "bash", "powershell":
		cmd := strings.TrimSpace(str("command"))
		if cmd == "" {
			return ""
		}
		var b strings.Builder
		b.WriteString("**Bash**\n")
		if reason := strings.TrimSpace(str("reason")); reason != "" {
			fmt.Fprintf(&b, "**Reason:** %s\n", oneLine(reason, 160))
		}
		fmt.Fprintf(&b, "**Command:** `%s`", oneLine(cmd, 160))
		if out := bashOutput(e); out != "" {
			b.WriteString("\n\n" + codeBlock("console", previewLines(truncateChars(out, 2000), 12)))
		}
		if failed {
			fmt.Fprintf(&b, "\n\n❌ %s", e.Status)
		} else if code, ok := detailsMap(e.Result)["exit_code"]; ok {
			fmt.Fprintf(&b, "\n\n✓ Done (exit %v)", code)
		} else {
			b.WriteString("\n\n✓ Done")
		}
		return b.String()
	default:
		return genericToolCard(e, args, str, failed)
	}
}

// bashOutput returns only the command's output for the card: the
// structured "output" detail when present, otherwise the result
// text with the echoed "$ command" first line and the trailing
// "[exit N]  Took Xs" footer stripped, so the card never repeats
// the command or the exit status it already shows.
func bashOutput(e core.EvToolResult) string {
	if out, ok := detailsMap(e.Result)["output"].(string); ok {
		return strings.TrimSpace(out)
	}
	lines := strings.Split(strings.TrimSpace(resultText(e.Result)), "\n")
	if len(lines) > 0 && (strings.HasPrefix(lines[0], "$ ") || strings.HasPrefix(lines[0], "> ")) {
		lines = lines[1:]
	}
	for len(lines) > 0 {
		last := strings.TrimSpace(lines[len(lines)-1])
		if last == "" || strings.HasPrefix(last, "[exit ") || strings.HasPrefix(last, "... [truncated") {
			lines = lines[:len(lines)-1]
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// genericToolCard renders any other tool (grep, glob, fetch, ...)
// as its own terminal-style card: bold name, the main argument, a
// truncated result preview, and a ✓/❌ status line. Every tool gets
// its own message, one by one; nothing is combined into a list.
func genericToolCard(e core.EvToolResult, args map[string]json.RawMessage, str func(string) string, failed bool) string {
	if e.Name == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**", e.Name)
	for _, key := range []string{"pattern", "query", "url", "path", "file_path", "command", "input", "name"} {
		if v := strings.TrimSpace(str(key)); v != "" {
			fmt.Fprintf(&b, " `%s`", oneLine(v, 160))
			break
		}
	}
	if out := strings.TrimSpace(resultText(e.Result)); out != "" {
		b.WriteString("\n\n" + codeBlock("text", previewLines(truncateChars(out, 2000), 12)))
	}
	if failed {
		fmt.Fprintf(&b, "\n\n❌ %s", e.Status)
	} else {
		b.WriteString("\n\n✓ Done")
	}
	return b.String()
}

func truncateChars(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

func resultText(r core.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	return b.String()
}

func detailsMap(r core.ToolResult) map[string]any {
	m, _ := r.Details.(map[string]any)
	return m
}

func detailInt(details map[string]any, key string) int {
	switch v := details[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// previewLines keeps the first max lines and notes how many follow.
func previewLines(s string, max int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= max {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:max], "\n") +
		fmt.Sprintf("\n... +%d lines", len(lines)-max)
}

func codeBlock(lang, body string) string {
	// A body containing a fence would break out of the block; use a
	// longer fence in that case.
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	return fence + lang + "\n" + body + "\n" + fence
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// langForPath maps a file extension to a markdown code-fence language
// tag so Telegram can syntax-highlight the block.
func langForPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx":
		return "typescript"
	case ".py":
		return "python"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".json":
		return "json"
	case ".md":
		return "markdown"
	case ".html":
		return "html"
	case ".css":
		return "css"
	case ".rs":
		return "rust"
	case ".c", ".h":
		return "c"
	case ".cpp", ".hpp":
		return "cpp"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".sql":
		return "sql"
	case ".php":
		return "php"
	case ".rb":
		return "ruby"
	case ".lua":
		return "lua"
	}
	return "text"
}

// hasToolCard reports whether a finished call of this tool renders
// as its own card. Every tool does — activity is shown one by one
// like the terminal, never as a combined list.
func hasToolCard(name string) bool {
	return name != ""
}

// editDiffMarkdown returns the edit diff with "- " / "+ " row
// prefixes so Telegram's diff highlighting paints deletions red and
// additions green, like the terminal. The edit tool already ships a
// context diff in Details (rows "-line" / "+line" / " line"); it is
// normalised here. Without it, the diff is rebuilt from the args'
// oldText/newText pairs.
func editDiffMarkdown(args map[string]json.RawMessage, details map[string]any) string {
	if d, ok := details["diff"].(string); ok && strings.TrimSpace(d) != "" {
		return normalizeDiffRows(d)
	}
	var edits []struct {
		OldText string `json:"oldText"`
		NewText string `json:"newText"`
	}
	if raw, ok := args["edits"]; ok {
		_ = json.Unmarshal(raw, &edits)
	}
	// Some callers use a single old/new pair instead of edits[].
	if len(edits) == 0 {
		var oldText, newText string
		for _, key := range []string{"oldText", "old_text", "old"} {
			if raw, ok := args[key]; ok {
				_ = json.Unmarshal(raw, &oldText)
			}
		}
		for _, key := range []string{"newText", "new_text", "new"} {
			if raw, ok := args[key]; ok {
				_ = json.Unmarshal(raw, &newText)
			}
		}
		if oldText != "" || newText != "" {
			edits = append(edits, struct {
				OldText string `json:"oldText"`
				NewText string `json:"newText"`
			}{oldText, newText})
		}
	}
	var hunks []string
	for _, e := range edits {
		if d := lineDiff(e.OldText, e.NewText); d != "" {
			hunks = append(hunks, d)
		}
	}
	return strings.Join(hunks, "\n...\n")
}

// normalizeDiffRows turns "-line" / "+line" rows into "- line" /
// "+ line"; context and "..." rows pass through.
func normalizeDiffRows(diff string) string {
	lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	for i, line := range lines {
		if len(line) > 1 && (line[0] == '-' || line[0] == '+') && line[1] != ' ' {
			lines[i] = line[:1] + " " + line[1:]
		}
	}
	return strings.Join(lines, "\n")
}

// lineDiff is a small LCS line diff with "- " / "+ " / "  " rows.
// Common leading/trailing lines are trimmed first so the LCS table
// only covers the changed middle; one context line is kept on each
// side. Oversized middles fall back to delete-all/add-all.
func lineDiff(oldText, newText string) string {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	var rows []string
	if prefix > 0 {
		rows = append(rows, "  "+oldLines[prefix-1])
	}
	midOld := oldLines[prefix : len(oldLines)-suffix]
	midNew := newLines[prefix : len(newLines)-suffix]
	if len(midOld)*len(midNew) > 250000 {
		for _, l := range midOld {
			rows = append(rows, "- "+l)
		}
		for _, l := range midNew {
			rows = append(rows, "+ "+l)
		}
	} else {
		rows = append(rows, lcsDiffRows(midOld, midNew)...)
	}
	if suffix > 0 {
		rows = append(rows, "  "+oldLines[len(oldLines)-suffix])
	}
	return strings.Join(rows, "\n")
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

func lcsDiffRows(a, b []string) []string {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := 0; i < m; i++ {
		for j := 0; j < n; j++ {
			if a[i] == b[j] {
				dp[i+1][j+1] = dp[i][j] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i+1][j+1] = dp[i+1][j]
			} else {
				dp[i+1][j+1] = dp[i][j+1]
			}
		}
	}
	var rows []string
	i, j := m, n
	for i > 0 && j > 0 {
		switch {
		case a[i-1] == b[j-1]:
			rows = append([]string{"  " + a[i-1]}, rows...)
			i--
			j--
		case dp[i][j-1] >= dp[i-1][j]:
			rows = append([]string{"+ " + b[j-1]}, rows...)
			j--
		default:
			rows = append([]string{"- " + a[i-1]}, rows...)
			i--
		}
	}
	for ; i > 0; i-- {
		rows = append([]string{"- " + a[i-1]}, rows...)
	}
	for ; j > 0; j-- {
		rows = append([]string{"+ " + b[j-1]}, rows...)
	}
	return rows
}
