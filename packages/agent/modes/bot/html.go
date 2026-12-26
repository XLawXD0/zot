package bot

import (
	"html"
	"regexp"
	"strings"
)

var (
	mdCodeBlock = regexp.MustCompile("(?s)```[a-zA-Z0-9_-]*\n?(.*?)```")
	mdInline    = regexp.MustCompile("`([^`\n]+)`")
	mdBold      = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	mdLink      = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
	mdHeading   = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
)

// MarkdownToTelegramHTML converts the small markdown subset agent
// replies use into Telegram's HTML parse mode. Everything else is
// escaped, so model output cannot inject markup.
func MarkdownToTelegramHTML(s string) string {
	var blocks []string
	s = mdCodeBlock.ReplaceAllStringFunc(s, func(m string) string {
		sub := mdCodeBlock.FindStringSubmatch(m)
		blocks = append(blocks, "<pre>"+html.EscapeString(strings.TrimRight(sub[1], "\n"))+"</pre>")
		return "\x00" + string(rune(len(blocks)-1)) + "\x00"
	})
	s = html.EscapeString(s)
	s = mdHeading.ReplaceAllString(s, "<b>$1</b>")
	s = mdLink.ReplaceAllString(s, `<a href="$2">$1</a>`)
	s = mdBold.ReplaceAllString(s, "<b>$1</b>")
	s = mdInline.ReplaceAllString(s, "<code>$1</code>")
	for i, b := range blocks {
		s = strings.Replace(s, "\x00"+string(rune(i))+"\x00", b, 1)
	}
	return s
}
