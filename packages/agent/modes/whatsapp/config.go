// Package whatsapp implements zot's WhatsApp bot adapter on top of
// whatsmeow (the WhatsApp Web multi-device protocol, pure Go).
//
// Unlike Telegram, WhatsApp has no Bot API: the daemon connects as a
// linked device of the user's own phone number, like the jadibot bots.
// The session (identity keys, signal state) lives in a SQLite store
// under $ZOT_HOME/whatsapp/; the pairing (QR code or 8-digit code) is
// done once with `zot whatsapp-bot setup`.
//
// State (linked number, paired user) lives in $ZOT_HOME/whatsapp.json.
// Only direct messages are answered; groups, status broadcasts and
// channels are ignored, mirroring the Telegram adapter's private-only
// rule.
package whatsapp

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Config is the on-disk state for the WhatsApp adapter.
type Config struct {
	// PhoneNumber is the linked number in digits, e.g. 6281234567890.
	// Set by setup after a successful pairing.
	PhoneNumber string `json:"phone_number,omitempty"`
	// PushName is the display name reported by the linked device.
	PushName string `json:"push_name,omitempty"`
	// AllowedJID is the WhatsApp JID of the user allowed to talk to the
	// bot (e.g. "6281234567890@s.whatsapp.net"). The first sender claims
	// the bot; everyone else is told it is paired with someone else.
	// Empty means unpaired.
	AllowedJID string `json:"allowed_jid,omitempty"`
}

// ConfigPath returns the path to whatsapp.json.
func ConfigPath(zotHome string) string {
	return filepath.Join(zotHome, "whatsapp.json")
}

// LoadConfig reads whatsapp.json, returning a zero Config if it doesn't exist.
func LoadConfig(zotHome string) (Config, error) {
	var c Config
	b, err := os.ReadFile(ConfigPath(zotHome))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	return c, nil
}

// SaveConfig writes whatsapp.json atomically.
func SaveConfig(zotHome string, c Config) error {
	if err := os.MkdirAll(zotHome, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	path := ConfigPath(zotHome)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
