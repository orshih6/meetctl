// Package telegram sends the meeting summary to your Telegram with
// the bot in TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID.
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
	"os"
	"path/filepath"
	"time"

	"github.com/orshih6/meetctl/internal/paths"
)

// Bot is a configured Telegram bot and chat.
type Bot struct {
	Token, Chat string
}

// FromSettings returns the bot, or ok=false when it is not configured.
func FromSettings() (Bot, bool) {
	b := Bot{Token: paths.Setting("TELEGRAM_BOT_TOKEN"), Chat: paths.Setting("TELEGRAM_CHAT_ID")}
	return b, b.Token != "" && b.Chat != ""
}

var client = &http.Client{Timeout: 60 * time.Second}

func check(resp *http.Response, err error) error {
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var r struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	json.Unmarshal(body, &r)
	if !r.OK {
		return fmt.Errorf("telegram: %s %s", resp.Status, r.Description)
	}
	return nil
}

// Send posts a text message (cut to Telegram's 4096 characters).
func (b Bot) Send(ctx context.Context, text string) error {
	r := []rune(text)
	if len(r) > 4000 {
		text = string(r[:4000]) + "…"
	}
	form := url.Values{"chat_id": {b.Chat}, "text": {text}, "disable_web_page_preview": {"true"}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+b.Token+"/sendMessage", bytes.NewBufferString(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return check(client.Do(req))
}

// SendFile uploads a file as a document.
func (b Bot) SendFile(ctx context.Context, path, caption string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("chat_id", b.Chat)
	if caption != "" {
		mw.WriteField("caption", caption)
	}
	fw, _ := mw.CreateFormFile("document", filepath.Base(path))
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+b.Token+"/sendDocument", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return check(client.Do(req))
}
