package telegram

import (
	"regexp"
	"strings"
)

// botTokenPattern matches a Telegram bot token as it appears in Bot API
// URLs (…/bot<id>:<secret>/method and …/file/bot<id>:<secret>/path).
var botTokenPattern = regexp.MustCompile(`bot[0-9]+:[A-Za-z0-9_-]+`)

// RedactToken removes bot tokens from s so it is safe to log. The exact
// configured token is removed wherever it appears, and any other
// bot<id>:<secret> segment (e.g. inside a URL wrapped by an HTTP client
// error) becomes bot***.
func RedactToken(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "***")
	}
	return botTokenPattern.ReplaceAllString(s, "bot***")
}

// redactedError carries a token-free message while keeping the original
// error reachable via errors.Is/As.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// sanitize returns err with any bot token redacted from its message.
// Every error leaving the Client passes through here, because HTTP
// client errors embed the full request URL — token included.
func (c *Client) sanitize(err error) error {
	if err == nil {
		return nil
	}
	msg := RedactToken(err.Error(), c.token)
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}

// logLine renders err as one token-free log line.
func logLine(err error, token string) string {
	return strings.ReplaceAll(RedactToken(err.Error(), token), "\n", " ")
}
