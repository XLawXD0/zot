package tui

import (
	"strings"
	"testing"
)

func TestNormalizeInputStyleDefaultsToBlock(t *testing.T) {
	if got := NormalizeInputStyle(""); got != InputStyleBlock {
		t.Fatalf("empty style = %q, want block", got)
	}
	if got := NormalizeInputStyle("plain"); got != InputStylePlain {
		t.Fatalf("plain style = %q", got)
	}
}

func TestInputBlockFooterRowInsideBox(t *testing.T) {
	out := InputBlockFooter(Dark, []string{"hai"}, "Build · model provider", 40)
	if len(out) != 3 {
		t.Fatalf("rows = %d, want 3", len(out))
	}
	if !strings.Contains(out[2], "Build") || !strings.Contains(out[1], "hai") {
		t.Fatalf("footer/editor rows wrong: %q", out)
	}
}
