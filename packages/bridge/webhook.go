package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// webhookEvent is the JSON body posted for each new live message.
type webhookEvent struct {
	ID         string    `json:"id"`
	ChatJID    string    `json:"chat_jid"`
	ChatName   string    `json:"chat_name"`
	SenderJID  string    `json:"sender_jid"`
	SenderName string    `json:"sender_name"`
	Timestamp  time.Time `json:"timestamp"`
	Content    string    `json:"content"`
	IsFromMe   bool      `json:"is_from_me"`
	MediaType  string    `json:"media_type"`
}

type webhook struct {
	url, secret string
	attempts    int
	backoff     time.Duration
	client      *http.Client
}

var messageWebhook = webhook{
	url:      os.Getenv("WHATSAPP_WEBHOOK_URL"),
	secret:   os.Getenv("WHATSAPP_WEBHOOK_SECRET"),
	attempts: 3,
	backoff:  time.Second,
	client:   &http.Client{Timeout: 5 * time.Second},
}

// send posts the event in the background, so a slow receiver never blocks the whatsmeow event handler.
func (h webhook) send(evt webhookEvent, logger waLog.Logger) {
	if h.url == "" {
		return
	}
	body, _ := json.Marshal(evt)
	go func() {
		if err := h.deliver(body); err != nil {
			logger.Warnf("Webhook for message %s failed: %v", evt.ID, err)
		}
	}()
}

func (h webhook) deliver(body []byte) error {
	var err error
	for i := range h.attempts {
		if i > 0 {
			time.Sleep(h.backoff << (i - 1))
		}
		if err = h.post(body); err == nil {
			return nil
		}
	}
	return err
}

func (h webhook) post(body []byte) error {
	req, err := http.NewRequest(http.MethodPost, h.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.secret != "" {
		mac := hmac.New(sha256.New, []byte(h.secret))
		mac.Write(body)
		req.Header.Set("X-Webhook-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
