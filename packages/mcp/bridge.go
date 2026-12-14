// HTTP calls to the bridge: everything that needs WhatsApp connected.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Longer than requestDeadline in the bridge's server.go, so the bridge always answers before this gives up.
var httpClient = &http.Client{Timeout: 200 * time.Second}

// authHeader is the token the bridge creates in store/api_token on its first start.
func authHeader() string {
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		return ""
	}
	return "Bearer " + strings.TrimSpace(string(token))
}

// post sends the payload as JSON to the bridge with the token; the answer is {"success": bool, "message": str}.
func post(path string, payload any) Result {
	body, err := json.Marshal(payload)
	if err != nil {
		return Result{Message: fmt.Sprintf("Request error: %v", err)}
	}
	req, err := http.NewRequest(http.MethodPost, bridgeAPIBaseURL+"/"+path, bytes.NewReader(body))
	if err != nil {
		return Result{Message: fmt.Sprintf("Request error: %v", err)}
	}
	req.Header.Set("Content-Type", "application/json")
	if auth := authHeader(); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return Result{Message: bridgeDown()}
		}
		return Result{Message: fmt.Sprintf("Request error: %v", err)}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		var answer Result
		if err := json.Unmarshal(data, &answer); err != nil {
			return Result{Message: fmt.Sprintf("Request error: %v", err)}
		}
		return answer
	}
	message := fmt.Sprintf("Error: HTTP %d - %s", resp.StatusCode, strings.TrimSpace(string(data)))
	if resp.StatusCode == http.StatusUnauthorized {
		message += fmt.Sprintf(" (the bridge token is read from %s: is --bridge-dir the bridge's folder?)", tokenPath)
	}
	return Result{Message: message}
}

// write posts a call that changes WhatsApp, which read-only mode refuses.
func write(path string, payload any) Result {
	if readOnly {
		return Result{Message: readOnlyMsg}
	}
	return post(path, payload)
}

type SendMessageArgs struct {
	Recipient string   `json:"recipient"`
	Message   string   `json:"message"`
	ReplyTo   string   `json:"reply_to,omitempty"`
	Mentions  []string `json:"mentions,omitempty"`
}

type mediaArgs struct {
	Recipient string `json:"recipient"`
	MediaPath string `json:"media_path"`
}

type messageRef struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

func downloadMedia(ref messageRef) Result {
	result := post("download", ref)
	if !result.Success {
		return Result{Message: "Failed to download media: " + result.Message}
	}
	return Result{Success: true, Message: "Media downloaded successfully", FilePath: result.Message}
}
