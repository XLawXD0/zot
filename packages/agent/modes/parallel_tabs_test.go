package modes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/provider"
	"github.com/patriceckhart/zot/packages/tui"
)

// TestParallelTabStripRender checks the tab strip: one segment per
// tab with number, name, and status icon; nil while there is only
// one tab; hard truncation to the terminal width.
func TestParallelTabStripRender(t *testing.T) {
	th := tui.Dark
	tabs := &parallelTabs{}
	ag := core.NewAgent(nil, "test", "", nil)
	tabs.addTabLocked(&parallelTab{name: "fix-login", path: "/s/1", agent: ag, status: tabWorking, startedAt: time.Now()})
	tabs.addTabLocked(&parallelTab{name: "terjemahan", path: "/s/2", agent: ag, status: tabIdle})
	tabs.addTabLocked(&parallelTab{name: "riset", path: "/s/3", agent: ag, status: tabDone, summary: "ringkasan"})
	tabs.active = 0

	lines := tabs.renderStripLocked(th, 120)
	if len(lines) != 2 {
		t.Fatalf("want 2 strip lines, got %d: %q", len(lines), lines)
	}
	plain := stripPlain(lines[0])
	for _, want := range []string{"[1] fix-login", "[2] terjemahan ○", "[3] riset ✓"} {
		if !strings.Contains(plain, want) {
			t.Errorf("strip %q should contain %q", plain, want)
		}
	}
	// Working tab shows one of the braille spinner frames.
	braille := "⠋⠙⠚⠞⠖⠦⠴⠲⠳⠓"
	found := false
	for _, r := range plain {
		if strings.ContainsRune(braille, r) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("working tab should show a spinner frame, strip is %q", plain)
	}

	// Narrow terminal truncates instead of wrapping.
	narrow := tabs.renderStripLocked(th, 12)
	if len(narrow) != 2 {
		t.Fatalf("narrow strip: want 2 lines, got %d", len(narrow))
	}
	if w := len([]rune(stripPlain(narrow[0]))); w > 12 {
		t.Errorf("narrow strip wider than cols: %d runes in %q", w, narrow[0])
	}

	// A single tab still renders its strip, so the tab count stays
	// visible instead of hiding behind the banner-only look.
	single := newParallelTabs(ag, "/s/1", "satu")
	singleLines := single.renderStripLocked(th, 120)
	if len(singleLines) != 2 {
		t.Fatalf("single tab: want 2 strip lines, got %d: %q", len(singleLines), singleLines)
	}
	if !strings.Contains(stripPlain(singleLines[0]), "[1] satu ○") {
		t.Errorf("single strip = %q, want it to contain %q", stripPlain(singleLines[0]), "[1] satu ○")
	}

	// Sparse slots render by number: tabs 1 and 3 show no tab 2.
	sparse := &parallelTabs{}
	sparse.addTabLocked(&parallelTab{num: 3, name: "tiga", path: "/s/3", agent: ag, status: tabIdle})
	sparse.addTabLocked(&parallelTab{num: 1, name: "satu", path: "/s/1", agent: ag, status: tabIdle})
	sparseLines := sparse.renderStripLocked(th, 120)
	if len(sparseLines) != 2 {
		t.Fatalf("sparse strip: want 2 lines, got %d: %q", len(sparseLines), sparseLines)
	}
	sparsePlain := stripPlain(sparseLines[0])
	for _, want := range []string{"[1] satu ○", "[3] tiga ○"} {
		if !strings.Contains(sparsePlain, want) {
			t.Errorf("sparse strip %q should contain %q", sparsePlain, want)
		}
	}
	if strings.Contains(sparsePlain, "[2]") {
		t.Errorf("sparse strip %q should not contain a tab 2", sparsePlain)
	}
}

// TestParallelTabStatusTransitions checks the working counter (and
// its atomic mirror for the render ticker) stays in sync through
// working -> done / error / idle transitions.
func TestParallelTabStatusTransitions(t *testing.T) {
	tabs := &parallelTabs{}
	ag := core.NewAgent(nil, "test", "", nil)
	a := &parallelTab{name: "a", agent: ag}
	b := &parallelTab{name: "b", agent: ag}
	tabs.addTabLocked(a)
	tabs.addTabLocked(b)

	check := func(want int) {
		t.Helper()
		if got := tabs.workingCountLocked(); got != want {
			t.Fatalf("workingCount = %d, want %d", got, want)
		}
		if got := tabs.anyWorking(); got != (want > 0) {
			t.Fatalf("anyWorking = %v, want %v", got, want > 0)
		}
	}
	check(0)
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	tabs.markWorkingLocked(a, cancel)
	check(1)
	// Marking working twice must not double-count.
	tabs.markWorkingLocked(a, cancel)
	check(1)
	tabs.markWorkingLocked(b, cancel)
	check(2)
	tabs.markDoneLocked(a, "selesai")
	check(1)
	tabs.markErrorLocked(b, "boom")
	check(0)
	if b.errText != "boom" {
		t.Fatalf("errText = %q, want %q", b.errText, "boom")
	}
	tabs.markWorkingLocked(a, cancel)
	tabs.markIdleLocked(a)
	check(0)
	if a.status != tabIdle {
		t.Fatalf("status after cancel = %v, want idle", a.status)
	}
}

// TestParallelTurnCap checks the cap on concurrent working tabs:
// the active tab may start while fewer than maxParallelWorkingSessions
// tabs work, is refused once the cap is reached, and is exempt while
// it is already working (follow-up turns).
func TestParallelTurnCap(t *testing.T) {
	ag := core.NewAgent(nil, "test", "", nil)
	iv := NewInteractive(InteractiveConfig{Agent: ag})
	iv.mu.Lock()
	defer iv.mu.Unlock()
	for i := 0; i < 3; i++ {
		iv.tabs.addTabLocked(&parallelTab{name: "t", agent: ag})
	}
	// Active tab is tabs[0] (idle); 0 working -> allowed.
	if ok, _ := iv.parallelTurnAllowedLocked(); !ok {
		t.Fatal("turn should be allowed with 0 working tabs")
	}
	_, cancel := context.WithCancel(context.Background())
	iv.tabs.markWorkingLocked(iv.tabs.tabs[1], cancel)
	iv.tabs.markWorkingLocked(iv.tabs.tabs[2], cancel)
	if ok, _ := iv.parallelTurnAllowedLocked(); !ok {
		t.Fatal("turn should be allowed with 2 working tabs")
	}
	iv.tabs.markWorkingLocked(iv.tabs.tabs[3], cancel)
	if ok, reason := iv.parallelTurnAllowedLocked(); ok {
		t.Fatal("turn should be refused with 3 working tabs")
	} else if !strings.Contains(reason, "3 sesi") {
		t.Fatalf("refusal should name the cap, got %q", reason)
	}
	// The active tab itself working is exempt (follow-up turn).
	iv.tabs.markWorkingLocked(iv.tabs.tabs[0], cancel)
	if ok, _ := iv.parallelTurnAllowedLocked(); !ok {
		t.Fatal("follow-up turn on a working tab should be allowed")
	}
}

// TestParallelTabSwitchKeepsBackgroundTurnRunning is the core
// behaviour test: start a turn in tab 1, switch to tab 2, and the
// first turn keeps running in the background; when it finishes, the
// foreground is untouched and the tab settles to done with a summary.
func TestParallelTabSwitchKeepsBackgroundTurnRunning(t *testing.T) {
	agent1 := core.NewAgent(nil, "test", "", nil)
	agent2 := core.NewAgent(nil, "test", "", nil)
	started := make(chan struct{})
	release := make(chan struct{})
	driver := func(_ context.Context, ag *core.Agent, _ string, sink func(core.AgentEvent)) error {
		close(started)
		<-release
		assistant := provider.Message{
			Role:    provider.RoleAssistant,
			Content: []provider.Content{provider.TextBlock{Text: "selesai"}},
		}
		ag.SetMessages(append(ag.Messages(),
			provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "kerjakan"}}},
			assistant,
		))
		sink(core.EvAssistantMessage{Message: assistant})
		return nil
	}
	iv := NewInteractive(InteractiveConfig{
		Agent:        agent1,
		PromptDriver: driver,
		NewParallelAgent: func(path string) (*core.Agent, string, error) {
			return agent2, path, nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iv.runCtx = ctx

	iv.startTurnWithImages(ctx, "kerjakan", nil)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not start")
	}
	// The turn is in flight on tab 1.
	iv.mu.Lock()
	if !iv.busy {
		iv.mu.Unlock()
		t.Fatal("foreground should be busy while tab 1 works")
	}
	iv.mu.Unlock()

	// Switch to tab 2 (a session that has no tab yet).
	iv.applySessionSelection("/tmp/fake-session-2.jsonl")
	deadline := time.Now().Add(2 * time.Second)
	for {
		iv.mu.Lock()
		switched := len(iv.tabs.tabs) == 2 && iv.tabs.active == 1 && iv.agent == agent2
		iv.mu.Unlock()
		if switched {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("switch to tab 2 did not settle")
		}
		time.Sleep(10 * time.Millisecond)
	}
	iv.mu.Lock()
	if iv.busy {
		iv.mu.Unlock()
		t.Fatal("foreground should be idle after switching away from the working tab")
	}
	if tab1 := iv.tabs.tabs[0]; tab1.status != tabWorking {
		iv.mu.Unlock()
		t.Fatalf("background tab status = %v, want working", tab1.status)
	}
	iv.mu.Unlock()

	// Let the background turn finish. The foreground must not move.
	close(release)
	deadline = time.Now().Add(2 * time.Second)
	for {
		iv.mu.Lock()
		done := iv.tabs.tabs[0].status == tabDone
		iv.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background turn did not settle to done")
		}
		time.Sleep(10 * time.Millisecond)
	}
	iv.mu.Lock()
	if iv.agent != agent2 {
		iv.mu.Unlock()
		t.Fatal("foreground agent moved when the background turn finished")
	}
	if iv.busy {
		iv.mu.Unlock()
		t.Fatal("foreground became busy when the background turn finished")
	}
	tab1 := iv.tabs.tabs[0]
	if tab1.summary != "selesai" {
		iv.mu.Unlock()
		t.Fatalf("background tab summary = %q, want %q", tab1.summary, "selesai")
	}
	iv.mu.Unlock()

	// Switch back: the finished transcript is there.
	iv.switchToTab(0)
	iv.mu.Lock()
	defer iv.mu.Unlock()
	if iv.agent != agent1 {
		t.Fatal("switching back did not restore tab 1's agent")
	}
	found := false
	for _, m := range iv.agent.Messages() {
		if m.Role == provider.RoleAssistant && strings.Contains(assistantText(m), "selesai") {
			found = true
		}
	}
	if !found {
		t.Fatal("tab 1 transcript lost the background turn's reply")
	}
}

// TestParallelTabCapRefusesFourthTurn checks the refusal surfaces as
// a status error through the normal turn entry point.
func TestParallelTabCapRefusesFourthTurn(t *testing.T) {
	ag := core.NewAgent(nil, "test", "", nil)
	iv := NewInteractive(InteractiveConfig{
		Agent:        ag,
		PromptDriver: func(context.Context, *core.Agent, string, func(core.AgentEvent)) error { return nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iv.runCtx = ctx
	iv.mu.Lock()
	_, cancelFn := context.WithCancel(context.Background())
	defer cancelFn()
	for i := 0; i < maxParallelWorkingSessions; i++ {
		iv.tabs.addTabLocked(&parallelTab{name: "t", agent: ag})
		iv.tabs.markWorkingLocked(iv.tabs.tabs[i+1], cancelFn)
	}
	iv.mu.Unlock()
	iv.startTurnWithImages(ctx, "halo", nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		iv.mu.Lock()
		err := iv.statusErr
		busy := iv.busy
		iv.mu.Unlock()
		if err != "" || busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cap refusal did not surface")
		}
		time.Sleep(10 * time.Millisecond)
	}
	iv.mu.Lock()
	defer iv.mu.Unlock()
	if iv.busy {
		t.Fatal("turn started despite the cap")
	}
	if !strings.Contains(iv.statusErr, "3 sesi") {
		t.Fatalf("statusErr = %q, want the cap message", iv.statusErr)
	}
}

// TestSameSessionPath checks the session identity comparison: the
// same file reached through different spellings (symlink, ./, ..)
// is one session, different files are not, and empty paths never
// match (an empty tab path must not claim a session).
func TestSameSessionPath(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(real, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(other, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !SameSessionPath(real, real) {
		t.Error("identical paths should match")
	}
	if !SameSessionPath(real, link) || !SameSessionPath(link, real) {
		t.Error("symlink spelling should match the real path")
	}
	if !SameSessionPath(filepath.Join(dir, ".", "real.jsonl"), real) {
		t.Error("./ spelling should match")
	}
	if !SameSessionPath(filepath.Join(dir, "sub", "..", "real.jsonl"), real) {
		t.Error("../ spelling should match")
	}
	if SameSessionPath(real, other) {
		t.Error("different files should not match")
	}
	if SameSessionPath("", real) || SameSessionPath(real, "") || SameSessionPath("", "") {
		t.Error("empty paths should never match")
	}
	// Missing files still compare by cleaned spelling.
	if !SameSessionPath(filepath.Join(dir, "gone.jsonl"), filepath.Join(dir, ".", "gone.jsonl")) {
		t.Error("missing files should compare by cleaned spelling")
	}
}

// TestTabByPathLockedNormalizesPaths is the regression test for the
// "session is already open in another writer" report: the tab
// registry stored one spelling of a session file while the picker
// passed another, so the raw string comparison missed a tab that
// already owned the session and the open was retried into the lock.
func TestTabByPathLockedNormalizesPaths(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(real, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(other, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ag := core.NewAgent(nil, "test", "", nil)
	tabs := newParallelTabs(ag, link, "sesi")
	if got := tabs.tabByPathLocked(real); got == nil {
		t.Fatal("tabByPathLocked(real) = nil, want the tab owning the symlinked path")
	}
	if got := tabs.tabByPathLocked(other); got != nil {
		t.Fatalf("tabByPathLocked(other) = %v, want nil", got)
	}
	if got := tabs.tabByPathLocked(""); got != nil {
		t.Fatalf("tabByPathLocked(\"\") = %v, want nil", got)
	}
}

// TestApplySessionSelectionSwitchesToTabOnSpellingDifference checks
// the synchronous path: picking a session whose tab is stored under
// a different spelling switches to that tab instead of opening it.
func TestApplySessionSelectionSwitchesToTabOnSpellingDifference(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(real, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	ag := core.NewAgent(nil, "test", "", nil)
	iv := NewInteractive(InteractiveConfig{
		Agent: ag,
		// Required by the selection guard; the early tab hit below
		// never calls it.
		NewParallelAgent: func(path string) (*core.Agent, string, error) { return ag, path, nil },
	})
	iv.tabs.tabs[0].path = link

	iv.applySessionSelection(real)

	iv.mu.Lock()
	defer iv.mu.Unlock()
	if iv.statusErr != "" {
		t.Fatalf("statusErr = %q, want empty", iv.statusErr)
	}
	if !strings.Contains(iv.statusOK, "resumed session:") {
		t.Fatalf("statusOK = %q, want resumed session", iv.statusOK)
	}
	if len(iv.tabs.tabs) != 1 {
		t.Fatalf("want 1 tab, got %d", len(iv.tabs.tabs))
	}
}

// TestApplySessionSelectionFallsBackToOpenTab is the end-to-end
// regression for the reported bug: the tab registry has no path for
// the live session (stale/empty tab path), so the picker misses it
// and the open fails with ErrSessionInUse — the writer is this TUI
// itself. The selection must fall back to the live tab instead of
// surfacing the lock error, and repair the tab path.
func TestApplySessionSelectionFallsBackToOpenTab(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(real, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	ag := core.NewAgent(nil, "test", "", nil)
	iv := NewInteractive(InteractiveConfig{
		Agent: ag,
		NewParallelAgent: func(path string) (*core.Agent, string, error) {
			return nil, "", fmt.Errorf("open session: %w", core.ErrSessionInUse)
		},
	})
	// Live session is the real file; the tab registry lost its path.
	iv.cfg.CurrentSessionPath = func() string { return real }
	iv.tabs.tabs[0].path = ""

	iv.applySessionSelection(link)

	deadline := time.Now().Add(2 * time.Second)
	for {
		iv.mu.Lock()
		// The synchronous "resuming session: ..." status is only a
		// placeholder; wait for the goroutine to settle on the
		// fallback status or an error.
		settled := strings.Contains(iv.statusOK, "already open:") || iv.statusErr != ""
		statusOK, statusErr := iv.statusOK, iv.statusErr
		nTabs := len(iv.tabs.tabs)
		tabPath := iv.tabs.tabs[0].path
		iv.mu.Unlock()
		if settled {
			if statusErr != "" {
				t.Fatalf("statusErr = %q, want empty (fallback to open tab)", statusErr)
			}
			if !strings.Contains(statusOK, "already open:") {
				t.Fatalf("statusOK = %q, want already open", statusOK)
			}
			if nTabs != 1 {
				t.Fatalf("want 1 tab, got %d", nTabs)
			}
			if tabPath != link {
				t.Fatalf("tab path = %q, want repaired to %q", tabPath, link)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("session selection did not settle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTabSlotNumbersSparse checks sparse slot numbering: tabs 1 and 3
// can exist without a tab 2, addTabLocked keeps the slice sorted by
// number, a numberless tab takes the lowest free slot, and inserting
// keeps the foreground tab (not just its index).
func TestTabSlotNumbersSparse(t *testing.T) {
	ag := core.NewAgent(nil, "test", "", nil)
	tabs := newParallelTabs(ag, "/s/1", "satu")
	if got := tabs.tabs[0].num; got != 1 {
		t.Fatalf("first tab num = %d, want 1", got)
	}
	three := &parallelTab{num: 3, name: "tiga", path: "/s/3", agent: ag}
	tabs.addTabLocked(three)
	if got := tabs.tabByNumberLocked(2); got != nil {
		t.Fatalf("tabByNumberLocked(2) = %v, want nil (slot stays empty)", got)
	}
	if got := tabs.lowestFreeNumberLocked(); got != 2 {
		t.Fatalf("lowestFreeNumberLocked = %d, want 2", got)
	}
	if got := tabs.tabByNumberLocked(3); got != three {
		t.Fatalf("tabByNumberLocked(3) did not find the tab")
	}
	// Make tab 3 active, then fill the gap: the foreground tab must
	// stay tab 3 even though its slice index shifts.
	tabs.setActiveLocked(three)
	two := &parallelTab{name: "dua", path: "/s/2", agent: ag}
	at := tabs.addTabLocked(two)
	if two.num != 2 {
		t.Fatalf("numberless tab num = %d, want lowest free 2", two.num)
	}
	if at != 1 {
		t.Fatalf("addTabLocked index = %d, want 1 (sorted between 1 and 3)", at)
	}
	if got := tabs.activeTabLocked(); got != three {
		t.Fatalf("active tab = %v, want tab 3 after the insert", got)
	}
	nums := []int{tabs.tabs[0].num, tabs.tabs[1].num, tabs.tabs[2].num}
	if nums[0] != 1 || nums[1] != 2 || nums[2] != 3 {
		t.Fatalf("tab order = %v, want [1 2 3]", nums)
	}
}

// TestSwitchToTabNumberCreatesFreshTab checks /tab (and Alt+digit)
// opening a fresh tab in an empty slot: /tab 3 with one tab creates
// slot 3 without a slot 2, switching to an existing slot builds
// nothing new, and slots beyond 1-3 are refused with a message
// instead of no-oping.
func TestSwitchToTabNumberCreatesFreshTab(t *testing.T) {
	dir := t.TempDir()
	agent1 := core.NewAgent(nil, "test", "", nil)
	agent2 := core.NewAgent(nil, "test", "", nil)
	calls := 0
	stub := func(path string) (*core.Agent, string, error) {
		calls++
		if path != "" {
			t.Errorf("fresh tab should be built with an empty path, got %q", path)
		}
		return agent2, filepath.Join(dir, "fresh.jsonl"), nil
	}
	iv := NewInteractive(InteractiveConfig{
		Agent:            agent1,
		CWD:              dir,
		SessionsRoot:     dir,
		NewSession:       func(string, string) error { return nil },
		NewParallelAgent: stub,
	})

	// /tab 3 with one tab: slot 3 is created, slot 2 stays empty.
	iv.switchToTabNumber(3)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 2 {
		iv.mu.Unlock()
		t.Fatalf("want 2 tabs, got %d", len(iv.tabs.tabs))
	}
	if iv.tabs.tabByNumberLocked(2) != nil {
		iv.mu.Unlock()
		t.Fatal("slot 2 should stay empty after /tab 3")
	}
	tab3 := iv.tabs.tabByNumberLocked(3)
	if tab3 == nil {
		iv.mu.Unlock()
		t.Fatal("slot 3 should exist after /tab 3")
	}
	if tab3.path != filepath.Join(dir, "fresh.jsonl") {
		iv.mu.Unlock()
		t.Fatalf("tab 3 path = %q, want the fresh session path", tab3.path)
	}
	if iv.agent != agent2 {
		iv.mu.Unlock()
		t.Fatal("foreground agent should be the fresh tab's agent")
	}
	if !strings.Contains(iv.statusOK, "tab baru:") {
		iv.mu.Unlock()
		t.Fatalf("statusOK = %q, want a fresh-tab message", iv.statusOK)
	}
	if calls != 1 {
		iv.mu.Unlock()
		t.Fatalf("NewParallelAgent calls = %d, want 1", calls)
	}
	iv.mu.Unlock()

	// /tab 3 again: switches, builds nothing new.
	iv.switchToTabNumber(3)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 2 || calls != 1 {
		iv.mu.Unlock()
		t.Fatalf("re-switching should not build a tab (tabs=%d calls=%d)", len(iv.tabs.tabs), calls)
	}
	if !strings.Contains(iv.statusOK, "sesi:") {
		iv.mu.Unlock()
		t.Fatalf("statusOK = %q, want a switch message", iv.statusOK)
	}
	iv.mu.Unlock()

	// /tab 2: fills the gap.
	iv.switchToTabNumber(2)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 3 || iv.tabs.tabByNumberLocked(2) == nil {
		iv.mu.Unlock()
		t.Fatalf("want 3 tabs with slot 2 filled, got %d", len(iv.tabs.tabs))
	}
	iv.mu.Unlock()

	// /tab 4: no tab cap — a fresh tab opens in any free slot.
	iv.switchToTabNumber(4)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 4 || iv.tabs.tabByNumberLocked(4) == nil {
		iv.mu.Unlock()
		t.Fatalf("want 4 tabs with slot 4 filled, got %d", len(iv.tabs.tabs))
	}
	if !strings.Contains(iv.statusOK, "tab baru:") {
		iv.mu.Unlock()
		t.Fatalf("statusOK = %q, want a fresh-tab message", iv.statusOK)
	}
	if calls != 3 {
		iv.mu.Unlock()
		t.Fatalf("NewParallelAgent calls = %d, want 3", calls)
	}
	iv.mu.Unlock()

	// /tab 100: slots are unbounded, not just 1-9.
	iv.switchToTabNumber(100)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 5 || iv.tabs.tabByNumberLocked(100) == nil {
		iv.mu.Unlock()
		t.Fatalf("want 5 tabs with slot 100 filled, got %d", len(iv.tabs.tabs))
	}
	iv.mu.Unlock()

	// /tab 0: usage error, no new tab.
	iv.switchToTabNumber(0)
	iv.mu.Lock()
	if len(iv.tabs.tabs) != 5 {
		iv.mu.Unlock()
		t.Fatalf("refused /tab 0 should not add a tab, got %d", len(iv.tabs.tabs))
	}
	if !strings.Contains(iv.statusErr, "usage: /tab") {
		iv.mu.Unlock()
		t.Fatalf("statusErr = %q, want the usage message", iv.statusErr)
	}
	iv.mu.Unlock()
}

// TestLookupTabNamePrefersFirstUserText checks the strip name order:
// a session title wins, otherwise the first prompt the user typed
// wins over the auto-generated alias, which is only a fallback for
// sessions with no prompt yet.
func TestLookupTabNamePrefersFirstUserText(t *testing.T) {
	dir := t.TempDir()
	sess, err := core.NewSession(dir, dir, "test", "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close() // release the session file handle so TempDir cleanup can remove it on Windows
	if err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "jelaskan linux dong"}}}); err != nil {
		t.Fatal(err)
	}
	if got := lookupTabName(dir, dir, sess.Path, nil); got != "jelaskan linux dong" {
		t.Fatalf("lookupTabName = %q, want the first user prompt, not the auto alias", got)
	}
	if err := core.RenameSession(sess.Path, "Linux 101"); err != nil {
		t.Fatal(err)
	}
	if got := lookupTabName(dir, dir, sess.Path, nil); got != "Linux 101" {
		t.Fatalf("lookupTabName after rename = %q, want the title", got)
	}
}

// TestRefreshTabNameLockedUsesFirstPrompt checks the post-turn refresh:
// a tab still showing its auto alias takes the first user prompt,
// while a renamed (titled) tab keeps its name.
func TestRefreshTabNameLockedUsesFirstPrompt(t *testing.T) {
	dir := t.TempDir()
	ag := core.NewAgent(nil, "test", "", nil)
	ag.SetMessages([]provider.Message{{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "cara pilih distro"}}}})
	tabs := newParallelTabs(ag, "", "sesi baru")
	tab := tabs.tabs[0]
	tab.name = "[steady-finch]"
	tabs.refreshTabNameLocked(dir, dir, tab)
	if tab.name != "cara pilih distro" {
		t.Fatalf("refreshed name = %q, want the first user prompt", tab.name)
	}

	sess, err := core.NewSession(dir, dir, "test", "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close() // release the session file handle so TempDir cleanup can remove it on Windows
	if err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "apa itu linux"}}}); err != nil {
		t.Fatal(err)
	}
	if err := core.RenameSession(sess.Path, "Distro"); err != nil {
		t.Fatal(err)
	}
	titled := &parallelTab{name: "Distro", path: sess.Path, agent: ag}
	tabs.refreshTabNameLocked(dir, dir, titled)
	if titled.name != "Distro" {
		t.Fatalf("titled tab name = %q, want the rename to survive the refresh", titled.name)
	}
}

// TestRenameCommandRenamesCurrentTab checks /rename: the title is
// stored in the session file and the strip shows it right away;
// a missing title is a usage error, and a tab with no saved
// session file yet reports that instead of failing on an empty path.
func TestRenameCommandRenamesCurrentTab(t *testing.T) {
	dir := t.TempDir()
	sess, err := core.NewSession(dir, dir, "test", "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close() // release the session file handle so TempDir cleanup can remove it on Windows
	if err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "apa itu linux"}}}); err != nil {
		t.Fatal(err)
	}
	agent1 := core.NewAgent(nil, "test", "", nil)
	iv := NewInteractive(InteractiveConfig{
		Agent:        agent1,
		CWD:          dir,
		SessionsRoot: dir,
		NewSession:   func(string, string) error { return nil },
	})
	iv.mu.Lock()
	iv.tabs.tabs[0].path = sess.Path
	iv.mu.Unlock()
	if done := iv.runSlash(context.Background(), "/rename   Linux 101  "); done {
		t.Fatal("/rename should not exit the TUI")
	}
	iv.mu.Lock()
	name := iv.tabs.tabs[0].name
	statusOK := iv.statusOK
	iv.mu.Unlock()
	if name != "Linux 101" {
		t.Fatalf("tab name = %q, want the new title", name)
	}
	if !strings.Contains(statusOK, "sesi:") {
		t.Fatalf("statusOK = %q, want a rename confirmation", statusOK)
	}
	found := false
	for _, s := range core.DescribeSessions(dir, dir) {
		if s.Path != sess.Path {
			continue
		}
		found = true
		if s.Title != "Linux 101" {
			t.Fatalf("stored title = %q, want it persisted in the session file", s.Title)
		}
	}
	if !found {
		t.Fatal("renamed session not found by DescribeSessions")
	}

	iv.runSlash(context.Background(), "/rename   ")
	iv.mu.Lock()
	statusErr := iv.statusErr
	iv.mu.Unlock()
	if !strings.Contains(statusErr, "usage: /rename") {
		t.Fatalf("statusErr = %q, want the usage message", statusErr)
	}

	iv2 := NewInteractive(InteractiveConfig{
		Agent:        agent1,
		CWD:          dir,
		SessionsRoot: dir,
		NewSession:   func(string, string) error { return nil },
	})
	iv2.runSlash(context.Background(), "/rename coba")
	iv2.mu.Lock()
	statusErr2 := iv2.statusErr
	iv2.mu.Unlock()
	if !strings.Contains(statusErr2, "belum ada sesi") {
		t.Fatalf("statusErr = %q, want the no-file message", statusErr2)
	}
}
