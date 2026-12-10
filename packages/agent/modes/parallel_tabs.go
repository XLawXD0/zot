// Parallel session tabs for the interactive TUI.
//
// One tab owns one session file and one *core.Agent. The tab in the
// foreground is the session the user is looking at (its agent is the
// Interactive's i.agent); the other tabs keep running their agent
// loops in the background when the user switches away. Switching tabs
// never cancels a running turn — the turn's goroutine is owned by the
// tab, not by the foreground — and background output never hijacks
// the foreground view: agent events are routed to the live UI only
// while their tab is active, otherwise they only update the tab's
// short activity line.
//
// All parallelTabs methods require the Interactive mutex (i.mu) to be
// held, except anyWorking, which is lock-free so the render ticker
// can poll it. The working counter is an atomic mirror of the number
// of tabs in tabWorking status, kept in sync by the mark* methods.
package modes

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mattn/go-runewidth"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
	"github.com/patriceckhart/zot/packages/tui"
)

// maxParallelWorkingSessions caps how many tabs may run an agent loop
// at the same time. Each working tab holds its transcript (bounded by
// the 100-message resume window) plus one provider client in memory,
// so the cost grows linearly per working tab; three is a conservative
// default for a single terminal. Idle tabs hold only their agent
// struct and transcript — no model calls, no extra goroutines.
// Raise the constant (and the README) if the cap ever needs tuning;
// there is no config plumbing for it today.
const maxParallelWorkingSessions = 3

// tabStatus is the lifecycle state shown in the tab strip and the
// /sessions picker.
type tabStatus int

const (
	tabIdle tabStatus = iota
	tabWorking
	tabDone
	tabError
)

// icon returns the static glyph for a non-working tab. Working tabs
// render the animated spinner frame instead (see frame()).
func (s tabStatus) icon() string {
	switch s {
	case tabWorking:
		return "●"
	case tabDone:
		return "✓"
	case tabError:
		return "✗"
	default:
		return "○"
	}
}

// parallelTab is one session in the tab strip.
type parallelTab struct {
	// num is the slot number shown in the strip and addressed by
	// Alt+digit / /tab. Slots are sparse: a tab opened as slot 3
	// does not force a slot 2 to exist. Always >= 1 once the tab
	// is registered (addTabLocked assigns one when missing).
	num int
	// name is the display name: session title, alias, or first user
	// prompt, truncated to tabNameMaxRunes. Never empty.
	name string
	// path is the session file on disk. Empty for a fresh unsaved
	// session (e.g. right after /new, before the first prompt).
	path string
	// agent runs this tab's turns. It is the foreground Interactive's
	// i.agent while the tab is active, and keeps running its turn
	// goroutine untouched while the tab is in the background.
	agent *core.Agent
	// status is the lifecycle state rendered in the strip.
	status tabStatus
	// activity is a one-line note for a working tab ("tool: edit",
	// "menulis…"). Display-only; cleared when the turn settles.
	activity string
	// summary is the last assistant reply (single line, truncated)
	// for a finished tab, so the user can tell at a glance what a
	// background tab produced.
	summary string
	// errText is the failure reason for an errored tab.
	errText string
	// cancel aborts the tab's in-flight turn. Set while working,
	// nil otherwise.
	cancel context.CancelFunc
	// startedAt marks the beginning of the current working run; it
	// drives the spinner frame. doneAt marks the last settle time.
	startedAt time.Time
	doneAt    time.Time
	// queued holds prompts typed for this tab while another tab was
	// in the foreground. They move back into the Interactive queue
	// when the tab becomes active again.
	queued []queuedPrompt
}

// parallelTabs is the ordered tab registry. Tabs carry a sparse slot
// number (num, 1-based) shown in the strip and addressed by Alt+digit
// / /tab; the slice itself stays sorted by that number. A slot may
// stay empty — tabs 1 and 3 can exist without a tab 2.
type parallelTabs struct {
	tabs    []*parallelTab
	active  int
	working atomic.Int32
}

func newParallelTabs(agent *core.Agent, path, name string) *parallelTabs {
	t := &parallelTabs{}
	if name == "" {
		name = "sesi baru"
	}
	t.tabs = []*parallelTab{{num: 1, name: name, path: path, agent: agent, status: tabIdle}}
	return t
}

// activeTabLocked returns the foreground tab, or nil when no tab
// exists yet (startup before the first agent is built).
func (t *parallelTabs) activeTabLocked() *parallelTab {
	if t == nil || len(t.tabs) == 0 || t.active < 0 || t.active >= len(t.tabs) {
		return nil
	}
	return t.tabs[t.active]
}

// SameSessionPath reports whether two session file paths name the same
// transcript. Paths are compared after cleaning and best-effort
// symlink resolution: the tab registry stores the path as opened,
// while the session lock layer resolves symlinks before flocking, so
// comparing raw spellings can make one open session look like two
// different files. A path that cannot be resolved (for example a
// session that no longer exists on disk) still compares by its
// cleaned spelling. Empty paths never match.
func SameSessionPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	na := normalizeSessionPath(a)
	nb := normalizeSessionPath(b)
	return na != "" && na == nb
}

// normalizeSessionPath cleans p and resolves symlinks when the file
// exists. Resolution failures keep the cleaned path.
func normalizeSessionPath(p string) string {
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// tabByPathLocked finds the tab owning the session file at path.
func (t *parallelTabs) tabByPathLocked(path string) *parallelTab {
	if t == nil || path == "" {
		return nil
	}
	for _, tab := range t.tabs {
		if tab.path != "" && SameSessionPath(tab.path, path) {
			return tab
		}
	}
	return nil
}

// tabByNumberLocked finds the tab in slot n, or nil when the slot
// is empty. Slot numbers are sparse, so this is a scan, not an
// index into the slice.
func (t *parallelTabs) tabByNumberLocked(n int) *parallelTab {
	if t == nil || n < 1 {
		return nil
	}
	for _, tab := range t.tabs {
		if tab.num == n {
			return tab
		}
	}
	return nil
}

// lowestFreeNumberLocked returns the smallest slot number not in
// use (1, 2, 3, ...), for tabs resumed from /sessions that arrive
// without a requested slot. It never returns 0.
func (t *parallelTabs) lowestFreeNumberLocked() int {
	for n := 1; ; n++ {
		if t.tabByNumberLocked(n) == nil {
			return n
		}
	}
}

// addTabLocked inserts a tab keeping the slice sorted by slot
// number, and returns its index. A tab without a number (num == 0,
// e.g. resumed from /sessions) takes the lowest free slot. The
// foreground tab survives the insert: its slice index may shift,
// so the active tab is re-resolved by pointer afterwards.
func (t *parallelTabs) addTabLocked(tab *parallelTab) int {
	if tab.num < 1 {
		tab.num = t.lowestFreeNumberLocked()
	}
	active := t.activeTabLocked()
	at := len(t.tabs)
	for idx, cand := range t.tabs {
		if cand.num > tab.num {
			at = idx
			break
		}
	}
	t.tabs = append(t.tabs, nil)
	copy(t.tabs[at+1:], t.tabs[at:])
	t.tabs[at] = tab
	if active != nil {
		for idx, cand := range t.tabs {
			if cand == active {
				t.active = idx
				break
			}
		}
	}
	return at
}

// setActiveLocked makes tab the foreground tab. The caller must have
// resolved tab to an element of t.tabs.
func (t *parallelTabs) setActiveLocked(tab *parallelTab) {
	for idx, cand := range t.tabs {
		if cand == tab {
			t.active = idx
			return
		}
	}
}

// isActiveLocked reports whether tab is the foreground tab.
func (t *parallelTabs) isActiveLocked(tab *parallelTab) bool {
	return tab != nil && t.activeTabLocked() == tab
}

// workingCountLocked counts tabs whose agent loop is in flight.
func (t *parallelTabs) workingCountLocked() int {
	n := 0
	for _, tab := range t.tabs {
		if tab.status == tabWorking {
			n++
		}
	}
	return n
}

// anyWorking is the lock-free mirror of workingCountLocked() > 0 for
// the render ticker, which must not take the Interactive mutex.
func (t *parallelTabs) anyWorking() bool {
	return t != nil && t.working.Load() > 0
}

// markWorkingLocked records that tab started a turn. cancel aborts
// that turn; it is kept on the tab so Esc still works after the user
// switches back to the tab.
func (t *parallelTabs) markWorkingLocked(tab *parallelTab, cancel context.CancelFunc) {
	if tab.status != tabWorking {
		t.working.Add(1)
	}
	tab.status = tabWorking
	tab.cancel = cancel
	tab.activity = ""
	tab.summary = ""
	tab.errText = ""
	tab.startedAt = time.Now()
}

// markDoneLocked records a clean turn finish and keeps a one-line
// summary of what the tab produced.
func (t *parallelTabs) markDoneLocked(tab *parallelTab, summary string) {
	if tab.status == tabWorking {
		t.working.Add(-1)
	}
	tab.status = tabDone
	tab.cancel = nil
	tab.activity = ""
	tab.summary = summary
	tab.errText = ""
	tab.doneAt = time.Now()
}

// markErrorLocked records a failed turn. Cancellation is not an
// error: callers route ctx.Err() to markIdleLocked instead.
func (t *parallelTabs) markErrorLocked(tab *parallelTab, errText string) {
	if tab.status == tabWorking {
		t.working.Add(-1)
	}
	tab.status = tabError
	tab.cancel = nil
	tab.activity = ""
	tab.summary = ""
	tab.errText = errText
	tab.doneAt = time.Now()
}

// markIdleLocked returns a tab to idle, e.g. after its turn was
// cancelled by the user.
func (t *parallelTabs) markIdleLocked(tab *parallelTab) {
	if tab.status == tabWorking {
		t.working.Add(-1)
	}
	tab.status = tabIdle
	tab.cancel = nil
	tab.activity = ""
	tab.doneAt = time.Now()
}

// statusByPathLocked maps session paths to their tab status for the
// /sessions picker.
func (t *parallelTabs) statusByPathLocked() map[string]tabStatus {
	out := make(map[string]tabStatus, len(t.tabs))
	for _, tab := range t.tabs {
		if tab.path != "" {
			out[tab.path] = tab.status
		}
	}
	return out
}

// noteEventLocked records a short activity line for a background
// tab's in-flight turn. It is the background counterpart of
// handleEventLocked: no transcript, streaming, or tool state is
// touched here, so a background turn can never disturb the
// foreground view.
func (t *parallelTabs) noteEventLocked(tab *parallelTab, ev core.AgentEvent) {
	switch e := ev.(type) {
	case core.EvToolCall:
		tab.activity = "tool: " + e.Name
	case core.EvTextDelta:
		tab.activity = "menulis…"
	case core.EvAssistantMessage:
		// The reply landed; the summary is filled in by the turn
		// completion path from the transcript.
		tab.activity = ""
	}
}

// frame returns the current spinner glyph for a working tab. It
// reuses the theme's braille frames at the spinner's 80ms interval
// (see spinner.go), so the strip animates on the render tick
// without a ticker of its own.
func (t *parallelTabs) frame(th tui.Theme, tab *parallelTab) string {
	frames := th.SpinnerFrames
	if len(frames) == 0 {
		frames = []string{"⠋", "⠙", "⠚", "⠞", "⠖", "⠦", "⠴", "⠲", "⠳", "⠓"}
	}
	interval := th.SpinnerIntervalMS
	if interval <= 0 {
		interval = 80
	}
	if tab.startedAt.IsZero() {
		return frames[0]
	}
	idx := int(time.Since(tab.startedAt)/time.Duration(interval)*time.Millisecond) % len(frames)
	return frames[idx]
}

// renderStripLocked renders the tab strip: one line, one segment per
// tab ("[1] fix-login ●"), the active tab in the accent color. The
// strip always renders, even for a single tab, so the user can always
// see how many tabs exist and which slot is active. The caller holds
// i.mu.
func (t *parallelTabs) renderStripLocked(th tui.Theme, cols int) []string {
	if t == nil || len(t.tabs) == 0 || cols < 12 {
		return nil
	}
	var sb strings.Builder
	for idx, tab := range t.tabs {
		if idx > 0 {
			sb.WriteString("  ")
		}
		icon := tab.status.icon()
		if tab.status == tabWorking {
			icon = t.frame(th, tab)
		}
		seg := fmt.Sprintf("[%d] %s %s", tab.num, tab.name, icon)
		if idx == t.active {
			seg = th.FG256(th.Accent, seg)
		} else {
			seg = th.FG256(th.Muted, seg)
		}
		sb.WriteString(seg)
	}
	line := sb.String()
	// Hard-truncate to the visible width. The active tab is usually
	// first or last in a short list; truncating the tail is better
	// than soft-wrapping the strip into the timeline.
	if w := runewidth.StringWidth(stripPlain(line)); w > cols {
		line = runewidth.Truncate(stripPlain(line), cols, "…")
	}
	return []string{line, ""}
}

// stripPlain strips ANSI escapes for width measurement.
func stripPlain(s string) string {
	var sb strings.Builder
	inEsc := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			inEsc = true
		case inEsc && r == 'm':
			inEsc = false
		case !inEsc:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// stripKeyLocked encodes the strip's visible state for the chat
// render cache: any tab change (number, name, status, activity,
// active tab) must invalidate the cache, and a working tab must
// disable it entirely (the spinner animates every tick).
func (t *parallelTabs) stripKeyLocked() string {
	if t == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "active=%d;", t.active)
	for _, tab := range t.tabs {
		fmt.Fprintf(&sb, "%d|%s|%d|%s|%s;", tab.num, tab.name, tab.status, tab.activity, tab.summary)
	}
	return sb.String()
}

// tabNameMaxRunes bounds display names in the strip.
const tabNameMaxRunes = 24

// lookupTabName resolves a session's display name from its file
// (title, first user prompt, then alias), falling back to the live
// agent transcript and finally to "sesi baru". Only called when a
// tab is created or renamed, never per frame. The alias is the
// session's stable id, not its display name: a tab shows what the
// user actually asked first, and only falls back to [alias] when
// the session has no first prompt yet.
func lookupTabName(root, cwd, path string, agent *core.Agent) string {
	if path != "" {
		for _, s := range core.DescribeSessions(root, cwd) {
			if s.Path != path {
				continue
			}
			if name := strings.TrimSpace(s.Title); name != "" {
				return truncateTabName(name)
			}
			if name := strings.TrimSpace(s.FirstUserText); name != "" {
				return truncateTabName(name)
			}
			if name := strings.TrimSpace(s.Alias); name != "" {
				return truncateTabName("[" + name + "]")
			}
		}
	}
	if agent != nil {
		for _, m := range agent.Messages() {
			if m.Role != provider.RoleUser {
				continue
			}
			if name := strings.TrimSpace(assistantText(m)); name != "" {
				return truncateTabName(name)
			}
		}
	}
	return "sesi baru"
}

// refreshTabNameLocked re-derives a tab's name from its live
// transcript after a turn, unless the session has an explicit
// title: a renamed tab keeps its name. A tab still showing the
// auto alias (or the "sesi baru" placeholder) takes the first
// user prompt instead, so the strip shows what the user actually
// asked. Renames are applied by the caller, not here.
func (t *parallelTabs) refreshTabNameLocked(root, cwd string, tab *parallelTab) {
	if tab == nil || tab.agent == nil {
		return
	}
	if tab.path != "" {
		for _, s := range core.DescribeSessions(root, cwd) {
			if s.Path == tab.path && strings.TrimSpace(s.Title) != "" {
				return
			}
		}
	}
	for _, m := range tab.agent.Messages() {
		if m.Role != provider.RoleUser {
			continue
		}
		if name := strings.TrimSpace(assistantText(m)); name != "" {
			tab.name = truncateTabName(name)
			return
		}
	}
}

// truncateTabName keeps one display line: no newlines, bounded width.
func truncateTabName(name string) string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\n", " ")
	if len([]rune(name)) > tabNameMaxRunes {
		name = string([]rune(name)[:tabNameMaxRunes-1]) + "…"
	}
	return name
}

// lastAssistantSummary returns the last assistant reply as one
// truncated line for a finished tab's strip/dialog display.
func lastAssistantSummary(agent *core.Agent, maxRunes int) string {
	if agent == nil {
		return ""
	}
	msgs := agent.Messages()
	for idx := len(msgs) - 1; idx >= 0; idx-- {
		if msgs[idx].Role != provider.RoleAssistant {
			continue
		}
		text := strings.TrimSpace(assistantText(msgs[idx]))
		if text == "" {
			return ""
		}
		text = strings.ReplaceAll(text, "\n", " ")
		if len([]rune(text)) > maxRunes {
			text = string([]rune(text)[:maxRunes-1]) + "…"
		}
		return text
	}
	return ""
}
