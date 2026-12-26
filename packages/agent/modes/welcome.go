package modes

import (
	"strings"

	"github.com/patriceckhart/zot/packages/tui"
)

// Block-letter logo shown on an empty startup screen, centred when
// the terminal is wide enough.
var zotLogo = []string{
	"███████╗ ██████╗ ████████╗",
	"╚══███╔╝██╔═══██╗╚══██╔══╝",
	"  ███╔╝ ██║   ██║   ██║   ",
	" ███╔╝  ██║   ██║   ██║   ",
	"███████╗╚██████╔╝   ██║   ",
	"╚══════╝ ╚═════╝    ╚═╝   ",
}

func welcomeBanner(th tui.Theme, version string, showVersion bool, cols int) []string {
	text := "zot. yet another coding agent harness."
	if showVersion && version != "" {
		text = "zot (" + version + "). yet another coding agent harness."
	}
	if cols < 40 {
		headline := th.AccentBar(th.Assistant) + th.FG256(th.Assistant, tui.Bold(text))
		return []string{
			headline,
			th.FG256(th.Muted, "  ask anything, or type /help to see commands."),
			"",
		}
	}
	const logoW = 27
	pad := strings.Repeat(" ", max(0, (cols-logoW)/2))
	out := []string{""}
	for _, line := range zotLogo {
		out = append(out, pad+th.FG256(th.Accent, line))
	}
	tagPad := strings.Repeat(" ", max(0, (cols-len(text))/2))
	out = append(out, "", tagPad+th.FG256(th.Muted, text), "")
	return out
}
