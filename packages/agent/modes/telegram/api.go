package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Telegram Bot API types used by the bridge. Only the subset we need.
type User struct {
	ID int64 `json:"id"`

	IsBot bool `json:"is_bot"`

	FirstName string `json:"first_name"`

	Username string `json:"username"`
}

type Chat struct {
	ID int64 `json:"id"`

	Type string `json:"type"` // "private" | "group" | ...
}

type PhotoSize struct {
	FileID string `json:"file_id"`

	FileSize int `json:"file_size,omitempty"`

	Width int `json:"width,omitempty"`

	Height int `json:"height,omitempty"`
}

type Document struct {
	FileID string `json:"file_id"`

	FileName string `json:"file_name,omitempty"`

	MimeType string `json:"mime_type,omitempty"`

	FileSize int `json:"file_size,omitempty"`
}

type Message struct {
	MessageID int `json:"message_id"`

	From *User `json:"from"`

	Chat Chat `json:"chat"`

	Date int64 `json:"date"`

	Text string `json:"text,omitempty"`

	Caption string `json:"caption,omitempty"`

	Photo []PhotoSize `json:"photo,omitempty"`

	Document *Document `json:"document,omitempty"`
}

type Update struct {
	UpdateID int64 `json:"update_id"`

	Message *Message `json:"message"`

	Edited *Message `json:"edited_message"`

	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *User    `json:"from"`
	Data    string   `json:"data"`
	Message *Message `json:"message"`
}

type File struct {
	FileID string `json:"file_id"`

	FilePath string `json:"file_path"`

	FileSize int `json:"file_size,omitempty"`
}

type BotCommand struct {
	Command string `json:"command"`

	Description string `json:"description"`
}

// apiResponse is Telegram's envelope.
type apiResponse[T any] struct {
	OK bool `json:"ok"`

	Description string `json:"description"`

	Result T `json:"result"`
}

// Client is a minimal Telegram Bot API client.
type Client struct {
	token string

	http *http.Client
}

func NewClient(token string) *Client {
	return &Client{token: token, http: &http.Client{Timeout: 0}}
}

func (c *Client) baseURL() string { return "https://api.telegram.org/bot" + c.token }

// GetMe verifies the token and returns the bot's own User.
func (c *Client) GetMe(ctx context.Context) (*User, error) {
	var resp apiResponse[User]

	if err := c.call(ctx, "getMe", nil, &resp); err != nil {
		return nil, c.sanitize(err)
	}

	if !resp.OK {
		return nil, c.sanitize(fmt.Errorf("getMe: %s", resp.Description))
	}

	return &resp.Result, nil
}

// DeleteWebhook removes any webhook so the bot can receive updates through
// long polling. Pending updates are preserved unless dropPendingUpdates is true.
func (c *Client) DeleteWebhook(ctx context.Context, dropPendingUpdates bool) error {
	body := map[string]any{"drop_pending_updates": dropPendingUpdates}

	var resp apiResponse[bool]

	if err := c.call(ctx, "deleteWebhook", body, &resp); err != nil {
		return c.sanitize(err)
	}

	if !resp.OK {
		return c.sanitize(fmt.Errorf("deleteWebhook: %s", resp.Description))
	}

	if !resp.Result {
		return c.sanitize(fmt.Errorf("deleteWebhook: telegram did not remove the webhook"))
	}

	return nil
}

// GetUpdates polls for new updates since offset with a long-poll timeout.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	q := url.Values{}

	if offset != 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}

	q.Set("timeout", strconv.Itoa(timeoutSec))

	q.Set("allowed_updates", `["message","edited_message","callback_query"]`)

	var resp apiResponse[[]Update]

	if err := c.call(ctx, "getUpdates?"+q.Encode(), nil, &resp); err != nil {
		return nil, c.sanitize(err)
	}

	if !resp.OK {
		return nil, c.sanitize(fmt.Errorf("getUpdates: %s", resp.Description))
	}

	return resp.Result, nil
}

// SendMessage sends a plain-text reply.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, replyTo int) error {
	_, err := c.SendMessageWithID(ctx, chatID, text, replyTo)
	return c.sanitize(err)
}

func (c *Client) SendMessageWithID(ctx context.Context, chatID int64, text string, replyTo int) (*Message, error) {
	return c.SendMessageWithMarkup(ctx, chatID, text, replyTo, nil)
}

func (c *Client) SendMessageHTML(ctx context.Context, chatID int64, text string, replyTo int) error {
	body := map[string]any{
		"chat_id":    chatID,
		"text":       text,
		"parse_mode": "HTML",
	}
	if replyTo > 0 {
		body["reply_to_message_id"] = replyTo
	}
	var resp apiResponse[Message]
	if err := c.call(ctx, "sendMessage", body, &resp); err != nil {
		return c.sanitize(err)
	}
	if !resp.OK {
		return c.sanitize(fmt.Errorf("sendMessage: %s", resp.Description))
	}
	return nil
}

// SendRichMessage sends GitHub-flavoured markdown as a Telegram rich
// message (Bot API 10.1+): headings, tables and language-tagged code
// blocks render natively with syntax highlighting and a copy button.
func (c *Client) SendRichMessage(ctx context.Context, chatID int64, markdown string, replyTo int) error {
	return c.sendRich(ctx, chatID, map[string]any{"markdown": markdown}, replyTo)
}

// SendRichHTML sends rich HTML as a Telegram rich message
// (rich_message.html, Bot API 10.1+). The html form is the primary
// rich path: h1 headings and language-classed pre blocks are what
// render at reference size with a code header on the user's phone.
func (c *Client) SendRichHTML(ctx context.Context, chatID int64, htmlDoc string, replyTo int) error {
	return c.sendRich(ctx, chatID, map[string]any{"html": htmlDoc}, replyTo)
}

// SendRichBlocks sends InputRichBlock JSON as a Telegram rich
// message (Bot API 10.2+). The blocks form renders section headings
// at their true size and pre blocks with a language header and copy
// button, which the markdown form does not reliably do.
func (c *Client) SendRichBlocks(ctx context.Context, chatID int64, blocks any, replyTo int) error {
	return c.sendRich(ctx, chatID, map[string]any{"blocks": blocks}, replyTo)
}

func (c *Client) sendRich(ctx context.Context, chatID int64, richMessage map[string]any, replyTo int) error {
	body := map[string]any{
		"chat_id":      chatID,
		"rich_message": richMessage,
	}
	if replyTo > 0 {
		body["reply_to_message_id"] = replyTo
	}
	var resp apiResponse[Message]
	if err := c.call(ctx, "sendRichMessage", body, &resp); err != nil {
		return c.sanitize(err)
	}
	if !resp.OK {
		return c.sanitize(fmt.Errorf("sendRichMessage: %s", resp.Description))
	}
	return nil
}

// SendWidget sends an HTML widget message (Bot API 10.4). Widgets
// render at full fidelity (large headings, code headers) where rich
// messages render small; production is private-chat only and the
// message is protected content that cannot be forwarded. Height is
// omitted so the app sizes the widget itself.
func (c *Client) SendWidget(ctx context.Context, chatID int64, htmlDoc, caption string, replyTo int) error {
	body := map[string]any{
		"chat_id": chatID,
		"html":    htmlDoc,
	}
	if caption != "" {
		body["caption"] = caption
	}
	if replyTo > 0 {
		body["reply_parameters"] = map[string]any{"message_id": replyTo}
	}
	var resp apiResponse[Message]
	if err := c.call(ctx, "sendWidget", body, &resp); err != nil {
		return c.sanitize(err)
	}
	if !resp.OK {
		return c.sanitize(fmt.Errorf("sendWidget: %s", resp.Description))
	}
	return nil
}

func (c *Client) SendMessageWithMarkup(ctx context.Context, chatID int64, text string, replyTo int, markup any) (*Message, error) {
	body := map[string]any{
		"chat_id": chatID,

		"text": text,
	}

	if replyTo > 0 {
		body["reply_to_message_id"] = replyTo
	}

	if markup != nil {
		body["reply_markup"] = markup
	}

	var resp apiResponse[Message]

	if err := c.call(ctx, "sendMessage", body, &resp); err != nil {
		return nil, c.sanitize(err)
	}

	if !resp.OK {
		return nil, c.sanitize(fmt.Errorf("sendMessage: %s", resp.Description))
	}

	return &resp.Result, nil
}

func (c *Client) EditMessageText(ctx context.Context, chatID int64, messageID int, text string) error {
	return c.EditMessageTextWithMarkup(ctx, chatID, messageID, text, nil)
}

func (c *Client) EditMessageTextWithMarkup(ctx context.Context, chatID int64, messageID int, text string, markup any) error {
	body := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"text":       text,
	}

	if markup != nil {
		body["reply_markup"] = markup
	}

	var resp apiResponse[json.RawMessage]

	if err := c.call(ctx, "editMessageText", body, &resp); err != nil {
		return c.sanitize(err)
	}

	if !resp.OK {
		return c.sanitize(fmt.Errorf("editMessageText: %s", resp.Description))
	}

	return nil
}

func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackQueryID, text string) error {
	body := map[string]any{"callback_query_id": callbackQueryID}

	if text != "" {
		body["text"] = text
	}

	var resp apiResponse[json.RawMessage]

	if err := c.call(ctx, "answerCallbackQuery", body, &resp); err != nil {
		return c.sanitize(err)
	}

	if !resp.OK {
		return c.sanitize(fmt.Errorf("answerCallbackQuery: %s", resp.Description))
	}

	return nil
}

func (c *Client) SetMyCommands(ctx context.Context, commands []BotCommand) error {
	body := map[string]any{"commands": commands}

	var resp apiResponse[json.RawMessage]

	if err := c.call(ctx, "setMyCommands", body, &resp); err != nil {
		return c.sanitize(err)
	}

	if !resp.OK {
		return c.sanitize(fmt.Errorf("setMyCommands: %s", resp.Description))
	}

	return nil
}

// SendChatAction keeps the "typing..." indicator alive. Call every ~4s.
func (c *Client) SendChatAction(ctx context.Context, chatID int64, action string) error {
	body := map[string]any{"chat_id": chatID, "action": action}

	var resp apiResponse[json.RawMessage]

	_ = c.call(ctx, "sendChatAction", body, &resp) // ignore errors; it's advisory

	return nil
}

// SendPhoto uploads a local image file as a Telegram photo. Telegram
// re-encodes / scales photos for inline preview; use SendDocument
// when the recipient needs the original bytes.
func (c *Client) SendPhoto(ctx context.Context, chatID int64, path, caption string) error {
	f, err := openFile(path)

	if err != nil {
		return c.sanitize(err)
	}

	defer f.Close()

	var buf bytes.Buffer

	w := multipart.NewWriter(&buf)

	_ = w.WriteField("chat_id", strconv.FormatInt(chatID, 10))

	if caption != "" {
		_ = w.WriteField("caption", caption)
	}

	part, err := w.CreateFormFile("photo", lastPathElem(path))

	if err != nil {
		return c.sanitize(err)
	}

	if _, err := io.Copy(part, f); err != nil {
		return c.sanitize(err)
	}

	w.Close()

	req, err := http.NewRequestWithContext(ctx, "POST", c.baseURL()+"/sendPhoto", &buf)

	if err != nil {
		return c.sanitize(err)
	}

	req.Header.Set("content-type", w.FormDataContentType())

	resp, err := c.http.Do(req)

	if err != nil {
		return c.sanitize(err)
	}

	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)

		return c.sanitize(fmt.Errorf("sendPhoto http %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
	}

	return nil
}

// SendDocument uploads a local file as a document attachment.
func (c *Client) SendDocument(ctx context.Context, chatID int64, path, caption string) error {
	f, err := openFile(path)

	if err != nil {
		return c.sanitize(err)
	}

	defer f.Close()

	var buf bytes.Buffer

	w := multipart.NewWriter(&buf)

	_ = w.WriteField("chat_id", strconv.FormatInt(chatID, 10))

	if caption != "" {
		_ = w.WriteField("caption", caption)
	}

	part, err := w.CreateFormFile("document", lastPathElem(path))

	if err != nil {
		return c.sanitize(err)
	}

	if _, err := io.Copy(part, f); err != nil {
		return c.sanitize(err)
	}

	w.Close()

	req, err := http.NewRequestWithContext(ctx, "POST", c.baseURL()+"/sendDocument", &buf)

	if err != nil {
		return c.sanitize(err)
	}

	req.Header.Set("content-type", w.FormDataContentType())

	resp, err := c.http.Do(req)

	if err != nil {
		return c.sanitize(err)
	}

	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)

		return c.sanitize(fmt.Errorf("sendDocument http %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
	}

	return nil
}

// GetFile resolves a file_id to a downloadable path.
func (c *Client) GetFile(ctx context.Context, fileID string) (*File, error) {
	q := url.Values{}

	q.Set("file_id", fileID)

	var resp apiResponse[File]

	if err := c.call(ctx, "getFile?"+q.Encode(), nil, &resp); err != nil {
		return nil, c.sanitize(err)
	}

	if !resp.OK {
		return nil, c.sanitize(fmt.Errorf("getFile: %s", resp.Description))
	}

	return &resp.Result, nil
}

// DownloadFile downloads the file at filePath (from GetFile) into memory.
func (c *Client) DownloadFile(ctx context.Context, filePath string) ([]byte, error) {
	u := "https://api.telegram.org/file/bot" + c.token + "/" + filePath

	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)

	if err != nil {
		return nil, c.sanitize(err)
	}

	resp, err := c.http.Do(req)

	if err != nil {
		return nil, c.sanitize(err)
	}

	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download %s: http %d", filePath, resp.StatusCode)
	}

	return io.ReadAll(resp.Body)
}

// call issues a GET or POST request depending on whether body is nil.
func (c *Client) call(ctx context.Context, endpoint string, body map[string]any, out any) error {
	var req *http.Request

	var err error

	if body == nil {
		req, err = http.NewRequestWithContext(ctx, "GET", c.baseURL()+"/"+endpoint, nil)
	} else {
		b, _ := json.Marshal(body)

		req, err = http.NewRequestWithContext(ctx, "POST", c.baseURL()+"/"+endpoint, bytes.NewReader(b))

		if err == nil {
			req.Header.Set("content-type", "application/json")
		}
	}

	if err != nil {
		return c.sanitize(err)
	}

	resp, err := c.http.Do(req)

	if err != nil {
		return c.sanitize(err)
	}

	defer resp.Body.Close()

	// Telegram returns 200 with ok=false for logical errors; read either way.
	respBody, _ := io.ReadAll(resp.Body)

	if len(respBody) == 0 {
		return fmt.Errorf("%s: empty response (status %d)", endpoint, resp.StatusCode)
	}

	if err := json.Unmarshal(respBody, out); err != nil {
		// A logical rejection (ok=false) may carry a result shape
		// that does not fit T; surface Telegram's description
		// instead of the unmarshal error so logs say why.
		var probe struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
		}
		if json.Unmarshal(respBody, &probe) == nil && !probe.OK && probe.Description != "" {
			return c.sanitize(fmt.Errorf("%s: %s", endpoint, probe.Description))
		}
		return c.sanitize(err)
	}
	return nil
}

// small helpers kept here so api.go has no other deps.
func lastPathElem(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			return p[i+1:]
		}
	}

	return p
}

func openFile(path string) (io.ReadCloser, error) {
	return osOpen(path)
}

// overridden in tests.
var osOpen = defaultOpen

// Sleep is a package-level hook so tests can stub it.
var sleep = func(d time.Duration) { time.Sleep(d) }
