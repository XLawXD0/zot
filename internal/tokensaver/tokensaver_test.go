package tokensaver

import (
	"os"
	"strings"
	"testing"
)

func TestCompactDedupesAndCuts(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("same log line\n")
	}
	for i := 0; i < 500; i++ {
		b.WriteString("unique line with some content to fill space here\n")
	}
	in := b.String()
	out := Compact(in, 4000)
	if len(out) > 4200 {
		t.Fatalf("compacted too long: %d", len(out))
	}
	if !strings.Contains(out, "×2000") {
		t.Fatalf("dedupe marker missing: %.200s", out)
	}
	t.Logf("before=%d after=%d saved=%.1f%%", len(in), len(out), 100*(1-float64(len(out))/float64(len(in))))
}

func TestProcessJumboToSandbox(t *testing.T) {
	dir := t.TempDir()
	in := strings.Repeat("log line ok\n", 3000) + "ERROR boom\n"
	out := Process(in, "bash", dir)
	if !strings.Contains(out, "[context-mode]") || !strings.Contains(out, "ERROR boom") {
		t.Fatalf("summary missing: %.300s", out)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("sandbox files=%d", len(entries))
	}
	if len(out) >= len(in)/2 {
		t.Fatalf("not saved enough: %d vs %d", len(out), len(in))
	}
	t.Logf("jumbo before=%d after=%d", len(in), len(out))
}
