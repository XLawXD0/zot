package tui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// testScreen is a minimal terminal emulator for asserting final frame
// layout: a grid of runes plus a cursor, applying the cursor-movement,
// erase, and scroll sequences the renderer emits. It is intentionally
// small — it only understands the sequences Draw/DrawLog/DrawHistory
// emit — and treats every other escape as a no-op. Test data is ASCII
// plus single-cell glyphs (●, braille spinner frames); wide runes are
// counted as one cell, which is exact for the data used here.
type testScreen struct {
	rows, cols int
	grid       [][]rune
	r, c       int // 0-based cursor
}

func newTestScreen(cols, rows int) *testScreen {
	s := &testScreen{rows: rows, cols: cols}
	s.grid = make([][]rune, rows)
	for i := range s.grid {
		s.grid[i] = make([]rune, cols)
		for j := range s.grid[i] {
			s.grid[i][j] = ' '
		}
	}
	return s
}

func (s *testScreen) rowText(row int) string {
	if row < 0 || row >= s.rows {
		return ""
	}
	return strings.TrimRight(string(s.grid[row]), " ")
}

func (s *testScreen) blankRow(row int) {
	for j := range s.grid[row] {
		s.grid[row][j] = ' '
	}
}

func (s *testScreen) scrollUp() {
	copy(s.grid, s.grid[1:])
	s.grid[s.rows-1] = make([]rune, s.cols)
	for j := range s.grid[s.rows-1] {
		s.grid[s.rows-1][j] = ' '
	}
}

// feed applies raw renderer output to the screen.
func (s *testScreen) feed(out string) {
	i := 0
	for i < len(out) {
		b := out[i]
		switch {
		case b == 0x1b:
			i = s.feedEscape(out, i)
		case b == '\r':
			s.c = 0
			i++
		case b == '\n':
			s.r++
			if s.r >= s.rows {
				s.scrollUp()
				s.r = s.rows - 1
			}
			i++
		case b < 0x20 || b == 0x7f:
			i++
		default:
			r, size := utf8.DecodeRuneInString(out[i:])
			if s.r >= 0 && s.r < s.rows && s.c >= 0 && s.c < s.cols {
				s.grid[s.r][s.c] = r
			}
			if s.c < s.cols {
				s.c++
			}
			i += size
		}
	}
}

// feedEscape consumes one escape sequence starting at out[i] (the ESC
// byte) and returns the index just past it.
func (s *testScreen) feedEscape(out string, i int) int {
	if i+1 >= len(out) {
		return len(out)
	}
	switch out[i+1] {
	case '[':
		// CSI: parameter/intermediate bytes, then a final byte.
		j := i + 2
		for j < len(out) && out[j] >= 0x20 && out[j] <= 0x3f {
			j++
		}
		if j >= len(out) {
			return len(out)
		}
		params := out[i+2 : j]
		final := out[j]
		s.applyCSI(params, final)
		return j + 1
	case ']', '_':
		// OSC / APC: skip to BEL or ST (ESC \).
		j := i + 2
		for j < len(out) {
			if out[j] == 0x07 {
				return j + 1
			}
			if out[j] == 0x1b && j+1 < len(out) && out[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return len(out)
	default:
		// Simple two-byte escape.
		return i + 2
	}
}

func csiNum(params string, def int) int {
	n := 0
	seen := false
	for k := 0; k < len(params); k++ {
		if params[k] >= '0' && params[k] <= '9' {
			n = n*10 + int(params[k]-'0')
			seen = true
		}
	}
	if !seen {
		return def
	}
	return n
}

func (s *testScreen) applyCSI(params string, final byte) {
	// Private-mode sequences (?...) and SGR (m) are no-ops here.
	if strings.Contains(params, "?") || final == 'm' {
		return
	}
	switch final {
	case 'H', 'f':
		parts := strings.SplitN(params, ";", 2)
		row := 1
		col := 1
		if len(parts) > 0 {
			row = csiNum(parts[0], 1)
		}
		if len(parts) > 1 {
			col = csiNum(parts[1], 1)
		}
		s.r = row - 1
		s.c = col - 1
		if s.r < 0 {
			s.r = 0
		}
		if s.r >= s.rows {
			s.r = s.rows - 1
		}
		if s.c < 0 {
			s.c = 0
		}
		if s.c >= s.cols {
			s.c = s.cols - 1
		}
	case 'A':
		s.r -= csiNum(params, 1)
		if s.r < 0 {
			s.r = 0
		}
	case 'B':
		s.r += csiNum(params, 1)
		if s.r >= s.rows {
			s.r = s.rows - 1
		}
	case 'C':
		s.c += csiNum(params, 1)
		if s.c >= s.cols {
			s.c = s.cols - 1
		}
	case 'D':
		s.c -= csiNum(params, 1)
		if s.c < 0 {
			s.c = 0
		}
	case 'G':
		s.c = csiNum(params, 1) - 1
		if s.c < 0 {
			s.c = 0
		}
		if s.c >= s.cols {
			s.c = s.cols - 1
		}
	case 'K':
		switch csiNum(params, 0) {
		case 0:
			for j := s.c; j < s.cols; j++ {
				s.grid[s.r][j] = ' '
			}
		case 2:
			s.blankRow(s.r)
		}
	case 'J':
		switch csiNum(params, 0) {
		case 0:
			for j := s.c; j < s.cols; j++ {
				s.grid[s.r][j] = ' '
			}
			for k := s.r + 1; k < s.rows; k++ {
				s.blankRow(k)
			}
		case 2:
			for k := 0; k < s.rows; k++ {
				s.blankRow(k)
			}
		case 3:
			// Clear scrollback: no visible effect.
		}
	}
}

func testChatLines(n int) []string {
	chat := make([]string, n)
	for i := range chat {
		chat[i] = fmt.Sprintf("chat %02d", i+1)
	}
	return chat
}

// TestDrawLogTopBandStaysOnTop is the regression test for the pinned
// tab strip: with a band present, the strip must stay on the top row
// of the viewport while the chat grows underneath it, and the bottom
// band must stay on the bottom row.
func TestDrawLogTopBandStaysOnTop(t *testing.T) {
	var out bytes.Buffer
	r := NewRenderer(&out)
	r.Resize(80, 10)
	top := []string{"[1] alpha ●", ""}
	chat := testChatLines(20)
	bottom := []string{"editor"}
	r.DrawLog(top, chat, bottom, 0, 2)

	scr := newTestScreen(80, 10)
	scr.feed(out.String())
	if got := scr.rowText(0); got != "[1] alpha ●" {
		t.Fatalf("row 0 = %q, want strip", got)
	}
	if got := scr.rowText(1); got != "" {
		t.Fatalf("row 1 = %q, want blank strip separator", got)
	}
	if got := scr.rowText(7); got != "chat 20" {
		t.Fatalf("row 7 = %q, want last chat line", got)
	}
	if got := scr.rowText(8); got != "editor" {
		t.Fatalf("row 8 = %q, want editor", got)
	}

	// Append more chat: the viewport follows the tail, the strip
	// must still be on top and no chat row may hide behind it.
	chat = append(chat, "chat 21", "chat 22", "chat 23")
	out.Reset()
	r.DrawLog(top, chat, bottom, 0, 2)
	scr.feed(out.String())
	if got := scr.rowText(0); got != "[1] alpha ●" {
		t.Fatalf("after append, row 0 = %q, want strip", got)
	}
	if got := scr.rowText(7); got != "chat 23" {
		t.Fatalf("after append, row 7 = %q, want newest chat line", got)
	}
	if got := scr.rowText(8); got != "editor" {
		t.Fatalf("after append, row 8 = %q, want editor", got)
	}
}

// TestDrawLogTopBandSpinnerRepaints guards the DrawLog idle fast path:
// a strip-only change (a working tab's spinner frame) must still
// produce output, otherwise the spinner would freeze.
func TestDrawLogTopBandSpinnerRepaints(t *testing.T) {
	var out bytes.Buffer
	r := NewRenderer(&out)
	r.Resize(80, 10)
	chat := []string{"chat 1"}
	bottom := []string{"editor"}
	r.DrawLog([]string{"[1] alpha ⠋", ""}, chat, bottom, 0, 2)
	out.Reset()
	r.DrawLog([]string{"[1] alpha ⠙", ""}, chat, bottom, 0, 2)
	if out.Len() == 0 {
		t.Fatal("strip-only change produced no output; idle fast path swallowed the spinner frame")
	}
	if !strings.Contains(out.String(), "⠙") {
		t.Fatalf("new spinner frame not painted: %q", out.String())
	}
	// And the identical frame right after must be a no-op again.
	out.Reset()
	r.DrawLog([]string{"[1] alpha ⠙", ""}, chat, bottom, 0, 2)
	if out.Len() != 0 {
		t.Fatalf("unchanged frame produced output: %q", out.String())
	}
}

// TestDrawLogTopBandAppearDisappear checks the band-height transitions:
// appearing and disappearing must rebase the viewport (full repaint)
// and must not move the bottom band.
func TestDrawLogTopBandAppearDisappear(t *testing.T) {
	var out bytes.Buffer
	r := NewRenderer(&out)
	r.Resize(80, 10)
	chat := testChatLines(20)
	bottom := []string{"editor"}
	r.DrawLog(nil, chat, bottom, 0, 2)
	if got := r.BottomScreenRow(0); got != 8 {
		t.Fatalf("no band: BottomScreenRow(0) = %d, want 8", got)
	}

	scr := newTestScreen(80, 10)
	scr.feed(out.String())
	if got := scr.rowText(0); got != "chat 13" {
		t.Fatalf("no band: row 0 = %q, want oldest visible chat line", got)
	}
	out.Reset()
	r.DrawLog([]string{"[1] alpha ●", ""}, chat, bottom, 0, 2)
	if !strings.Contains(out.String(), "[1] alpha ●") {
		t.Fatalf("band did not appear: %q", out.String())
	}
	if got := r.BottomScreenRow(0); got != 8 {
		t.Fatalf("band shown: BottomScreenRow(0) = %d, want 8 (bottom band unmoved)", got)
	}
	scr.feed(out.String())
	if got := scr.rowText(0); got != "[1] alpha ●" {
		t.Fatalf("band shown: row 0 = %q, want strip", got)
	}
	if got := scr.rowText(7); got != "chat 20" {
		t.Fatalf("band shown: row 7 = %q, want last chat line", got)
	}

	out.Reset()
	r.DrawLog(nil, chat, bottom, 0, 2)
	if got := r.BottomScreenRow(0); got != 8 {
		t.Fatalf("band hidden: BottomScreenRow(0) = %d, want 8", got)
	}
	scr.feed(out.String())
	if got := scr.rowText(0); got != "chat 13" {
		t.Fatalf("band hidden: row 0 = %q, want oldest visible chat line again", got)
	}
}

// TestDrawHistoryTopBandStaysOnTop checks the history (scrolled-up)
// path: the strip opens the alt-screen frame and the chat window
// below it shows the selected rows without losing any to the strip.
func TestDrawHistoryTopBandStaysOnTop(t *testing.T) {
	var out bytes.Buffer
	r := NewRenderer(&out)
	r.Resize(80, 10)
	top := []string{"[1] alpha ●", ""}
	chat := []string{"old 1", "old 2", "old 3", "old 4", "old 5", "old 6", "old 7"}
	bottom := []string{"editor"}
	r.DrawHistory(top, chat, bottom, 0, 2)
	scr := newTestScreen(80, 10)
	scr.feed(out.String())
	if got := scr.rowText(0); got != "[1] alpha ●" {
		t.Fatalf("row 0 = %q, want strip", got)
	}
	if got := scr.rowText(2); got != "old 1" {
		t.Fatalf("row 2 = %q, want first history row", got)
	}
	if got := scr.rowText(8); got != "old 7" {
		t.Fatalf("row 8 = %q, want last history row", got)
	}
	if got := scr.rowText(9); got != "editor" {
		t.Fatalf("row 9 = %q, want editor", got)
	}
}
