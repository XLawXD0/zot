// Package tokensaver implements zot's token-saving layer: caveman
// output mode, RTK-style tool-output compaction, and context-mode
// isolation for jumbo tool/MCP output.
package tokensaver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// CavemanPrompt is appended to the system prompt in caveman mode.
const CavemanPrompt = `CAVEMAN MODE: answer ultra-compact, straight to the technical core. No opening pleasantries, no filler, no repeating the question, no unrequested explanations. Short fragments OK. Code, commands, file paths and error messages stay exact and complete. Precision over politeness.`

const (
	DefaultMaxChars   = 4000
	DefaultJumboChars = 20000
)

var savedChars atomic.Int64
var processedChars atomic.Int64

// Stats returns total characters processed and saved this process.
func Stats() (processed, saved int64) { return processedChars.Load(), savedChars.Load() }

// Compact dedupes repeated lines, collapses blank runs, and middle-cuts
// long output to maxChars keeping head and tail.
func Compact(text string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = DefaultMaxChars
	}
	lines := strings.Split(text, "\n")
	var out []string
	blank := 0
	for i := 0; i < len(lines); {
		line := strings.TrimRight(lines[i], " \t\r")
		if strings.TrimSpace(line) == "" {
			blank++
			if blank <= 1 {
				out = append(out, "")
			}
			i++
			continue
		}
		blank = 0
		n := 1
		for i+n < len(lines) && strings.TrimRight(lines[i+n], " \t\r") == line {
			n++
		}
		if n > 1 {
			out = append(out, fmt.Sprintf("%s (×%d)", line, n))
		} else {
			out = append(out, line)
		}
		i += n
	}
	joined := strings.Join(out, "\n")
	if len(joined) <= maxChars {
		return joined
	}
	head := maxChars * 2 / 3
	tail := maxChars - head
	cut := len(joined) - head - tail
	return joined[:head] + fmt.Sprintf("\n[... %d chars cut by token-saver; re-run narrower or read the sandbox file ...]\n", cut) + joined[len(joined)-tail:]
}

// Process compacts tool output; jumbo output is written to a sandbox
// file and replaced by a summary plus the path (context-mode).
func Process(text, toolName, sandboxDir string) string {
	processedChars.Add(int64(len(text)))
	result := text
	if len(text) > DefaultJumboChars && sandboxDir != "" {
		if path, err := writeSandbox(text, toolName, sandboxDir); err == nil {
			lines := strings.Count(text, "\n") + 1
			var errs []string
			for _, l := range strings.Split(text, "\n") {
				low := strings.ToLower(l)
				if strings.Contains(low, "error") || strings.Contains(low, "fail") || strings.Contains(low, "panic") {
					errs = append(errs, strings.TrimSpace(l))
					if len(errs) >= 10 {
						break
					}
				}
			}
			result = fmt.Sprintf("[context-mode] %s output jumbo: %d chars, %d lines. Full output saved to %s — read it in slices with offset/limit instead of re-running.\nHead:\n%s\nTail:\n%s",
				toolName, len(text), lines, path, Compact(text[:2000], 1500), Compact(text[len(text)-2000:], 1500))
			if len(errs) > 0 {
				result += "\nError lines:\n" + strings.Join(errs, "\n")
			}
		}
	}
	if result == text {
		result = Compact(text, DefaultMaxChars)
	}
	if len(result) < len(text) {
		savedChars.Add(int64(len(text) - len(result)))
	}
	return result
}

func writeSandbox(text, toolName, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, toolName)
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.log", safe, time.Now().UnixNano()))
	return path, os.WriteFile(path, []byte(text), 0o644)
}

// Enabled reports whether token saving is on (ZOT_TOKEN_SAVER=0 disables).
func Enabled() bool { return os.Getenv("ZOT_TOKEN_SAVER") != "0" }

// CavemanEnabled reports caveman mode via env (flag sets it too).
func CavemanEnabled() bool { return os.Getenv("ZOT_CAVEMAN") == "1" }
