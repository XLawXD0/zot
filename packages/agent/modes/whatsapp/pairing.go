package whatsapp

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// pairingTimeout bounds the whole setup flow (QR scan or code entry).
const pairingTimeout = 3 * time.Minute

// codeWaitTimeout bounds waiting for the phone to accept a pairing code.
const codeWaitTimeout = 120 * time.Second

// Setup runs the interactive first-time pairing flow: it opens (or
// creates) the device store, connects, and waits for the user to link
// the device from their phone (WhatsApp > Linked devices > Link a
// device). With phone == "" it prints a QR code in the terminal; with
// a phone number it prints an 8-digit pairing code instead. On success
// it saves the linked number to whatsapp.json and exits; the daemon is
// started separately with `zot whatsapp-bot start`.
//
// Setup never logs or prints session keys. Ctrl+C aborts cleanly.
func Setup(zotHome, phone string) error {
	phone, err := normalizePhone(phone)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, pairingTimeout)
	defer cancel()

	cfg, err := LoadConfig(zotHome)
	if err != nil {
		return err
	}

	log := waLog.Stdout("WA", "INFO", false)
	db, container, err := OpenStore(ctx, zotHome, log)
	if err != nil {
		return err
	}
	defer db.Close()

	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("load whatsapp device: %w", err)
	}
	if device.ID != nil {
		fmt.Printf("whatsapp already paired as %s\n", device.ID.User)
		fmt.Println("run `zot whatsapp-bot reset` first to pair a different number.")
		return nil
	}

	client := whatsmeow.NewClient(device, log)

	if phone != "" {
		return setupWithCode(ctx, client, phone, zotHome, cfg)
	}
	return setupWithQR(ctx, client, zotHome, cfg)
}

// setupWithQR prints QR codes until the phone scans one.
func setupWithQR(ctx context.Context, client *whatsmeow.Client, zotHome string, cfg Config) error {
	qrChan, err := client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("qr channel: %w", err)
	}
	if err := client.Connect(); err != nil {
		return fmt.Errorf("whatsapp connect: %w", err)
	}
	defer client.Disconnect()

	fmt.Println("scan this QR code from WhatsApp > Linked devices > Link a device:")
	for item := range qrChan {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			qrterminal.GenerateHalfBlock(item.Code, qrterminal.L, stdout())
			fmt.Println("(a new code appears if this one expires)")
		case whatsmeow.QRChannelEventPasskeyRequest:
			fmt.Println("whatsapp asked for a passkey — that flow is not supported here; use `zot whatsapp-bot setup --code <number>` instead.")
		case whatsmeow.QRChannelEventError:
			return fmt.Errorf("pairing failed: %w", item.Error)
		default:
			if item == whatsmeow.QRChannelSuccess {
				return finishSetup(client, zotHome, cfg)
			}
			return fmt.Errorf("pairing ended unexpectedly (%s) — run setup again", item.Event)
		}
	}
	return fmt.Errorf("pairing cancelled")
}

// setupWithCode prints an 8-digit pairing code and waits for the phone
// to accept it (WhatsApp > Linked devices > Link with phone number).
func setupWithCode(ctx context.Context, client *whatsmeow.Client, phone, zotHome string, cfg Config) error {
	if err := client.Connect(); err != nil {
		return fmt.Errorf("whatsapp connect: %w", err)
	}
	defer client.Disconnect()

	paired := make(chan struct{})
	client.AddEventHandler(func(evt interface{}) {
		if _, ok := evt.(*events.PairSuccess); ok {
			select {
			case <-paired:
			default:
				close(paired)
			}
		}
	})

	code, err := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		return fmt.Errorf("request pairing code: %w", err)
	}
	fmt.Printf("pairing code for +%s: %s\n", phone, code)
	fmt.Println("enter it on your phone: WhatsApp > Linked devices > Link with phone number.")
	fmt.Println("the code expires quickly — if it does, run setup again for a fresh one.")

	select {
	case <-paired:
		return finishSetup(client, zotHome, cfg)
	case <-time.After(codeWaitTimeout):
		if client.Store.ID != nil {
			return finishSetup(client, zotHome, cfg)
		}
		return fmt.Errorf("timed out waiting for the code to be entered — run setup again")
	case <-ctx.Done():
		return fmt.Errorf("pairing cancelled")
	}
}

// finishSetup records the linked number after a successful pairing.
func finishSetup(client *whatsmeow.Client, zotHome string, cfg Config) error {
	if client.Store.ID == nil {
		return fmt.Errorf("pairing reported success but no linked number is known — run setup again")
	}
	cfg.PhoneNumber = client.Store.ID.User
	if cfg.PhoneNumber == "" {
		cfg.PhoneNumber = client.Store.ID.String()
	}
	cfg.PushName = client.Store.PushName
	if err := SaveConfig(zotHome, cfg); err != nil {
		return err
	}
	fmt.Printf("\npaired as +%s (saved to %s)\n", cfg.PhoneNumber, ConfigPath(zotHome))
	fmt.Println("next: run `zot whatsapp-bot start` (background) or `zot whatsapp-bot run` (foreground).")
	fmt.Println("then send any message to this number from WhatsApp — the first sender claims the bot.")
	return nil
}

// normalizePhone strips a leading + and any separators. Empty stays
// empty (QR mode). Anything else must be 7–15 digits.
func normalizePhone(phone string) (string, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return "", nil
	}
	var b strings.Builder
	for _, r := range phone {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' || r == ' ' || r == '-' || r == '(' || r == ')':
		default:
			return "", fmt.Errorf("invalid phone number %q (digits and an optional leading + only)", phone)
		}
	}
	digits := b.String()
	if len(digits) < 7 || len(digits) > 15 {
		return "", fmt.Errorf("invalid phone number %q (need 7–15 digits with country code)", phone)
	}
	return digits, nil
}

// LinkedNumber returns the linked number from the store, or "" when the
// device has never been paired. It never connects and never creates
// the store: a missing store file means unpaired.
func LinkedNumber(zotHome string) string {
	if _, err := os.Stat(StorePath(zotHome)); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, container, err := OpenStore(ctx, zotHome, waLog.Noop)
	if err != nil {
		return ""
	}
	defer db.Close()
	device, err := container.GetFirstDevice(ctx)
	if err != nil || device == nil || device.ID == nil {
		return ""
	}
	return device.ID.User
}

// IsPaired reports whether the store holds a linked device.
func IsPaired(zotHome string) bool {
	return LinkedNumber(zotHome) != ""
}
