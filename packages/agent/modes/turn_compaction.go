package modes

import (
	"context"
	"errors"
	"fmt"

	"github.com/patriceckhart/zot/packages/core"
	"github.com/patriceckhart/zot/packages/tui"
)

// compactTranscript tracks completed compactions, side fallbacks, and failures.
// Both manual and automatic paths use it, without changing core event streams.
func (i *Interactive) compactTranscript(ctx context.Context, keepTail int, sink func(string)) (string, error) {
	return i.compactTranscriptFor(ctx, keepTail, sink, i.agent)
}

// compactTranscriptFor is compactTranscript against an explicit agent.
// Between-turns compaction captures its agent up front so a tab switch
// mid-compaction can't redirect the summary onto another tab's
// transcript.
func (i *Interactive) compactTranscriptFor(ctx context.Context, keepTail int, sink func(string), ag *core.Agent) (string, error) {
	summary, stats, err := ag.CompactWithStats(ctx, keepTail, sink)
	i.mu.Lock()
	if err == nil {
		i.compactionsSinceInput++
	} else if !errors.Is(err, context.Canceled) {
		i.failedCompactionsSinceInput++
	}
	if stats.SideFallback {
		i.compactionFallbacksSinceInput++
	}
	i.mu.Unlock()
	i.invalidate()
	return summary, err
}

// resetCompactionCountsLocked starts a new display-only counting interval.
func (i *Interactive) resetCompactionCountsLocked() {
	i.compactionsSinceInput = 0
	i.compactionFallbacksSinceInput = 0
	i.failedCompactionsSinceInput = 0
}

// compactBetweenTurns runs synchronously at the agent loop's safe boundary.
// The active run retains ownership of cancellation, queues, and busy state.
// turnAgent is the agent whose loop invoked the hook; the compaction only
// proceeds while that agent is still the foreground one, so a tab switch
// can never condense another tab's transcript.
func (i *Interactive) compactBetweenTurns(ctx context.Context, turnAgent *core.Agent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i.mu.Lock()
	if i.agent != turnAgent || !i.shouldAutoCompactLocked() {
		i.mu.Unlock()
		return nil
	}
	ag := i.agent
	i.compacting = true
	i.autoCompacting = true
	i.resetStreamingStateLocked()
	i.spin.StartFixed("condensing history")
	i.mu.Unlock()
	i.invalidate()

	keepTail := 4
	if count := len(ag.Messages()); keepTail >= count {
		keepTail = count - 1
	}
	_, err := i.compactTranscriptFor(ctx, keepTail, nil, ag)

	i.mu.Lock()
	// The user may have switched tabs mid-compaction. The transcript
	// work above already targeted the right agent (ag); only touch
	// foreground display state when we're still on it.
	sameAgent := i.agent == ag
	i.compacting = false
	i.autoCompacting = false
	var queued []queuedPrompt
	if err == nil && sameAgent {
		queued, i.queued = i.queued, nil
		i.lastCtxInput = estimateTimelineMessageTokens(ag.Messages())
		i.toolCalls = map[string]*tui.ToolCallView{}
		i.toolOrder = nil
		i.toolGate = map[string]int{}
		i.view.InvalidateRenderCache()
	}
	i.spin.Start()
	i.mu.Unlock()
	// Prompts entered during compaction were held by the host. Inject them
	// at this same safe boundary rather than waiting for the run to finish.
	for _, prompt := range queued {
		ag.QueueMessage(prompt.Text)
	}
	i.invalidate()
	if err != nil {
		return fmt.Errorf("compaction failed: %w", err)
	}
	return nil
}
