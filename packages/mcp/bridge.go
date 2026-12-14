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

// post sends to the bridge with the token; the answer is {"success": bool, "message": str}.
func post(path string, payload map[string]any) Result {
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
		answer := struct {
			Success bool    `json:"success"`
			Message *string `json:"message"`
		}{}
		if err := json.Unmarshal(data, &answer); err != nil {
			return Result{Message: fmt.Sprintf("Request error: %v", err)}
		}
		if answer.Message == nil {
			return Result{Success: answer.Success, Message: "Unknown response"}
		}
		return Result{Success: answer.Success, Message: *answer.Message}
	}
	return Result{Message: fmt.Sprintf("Error: HTTP %d - %s", resp.StatusCode, strings.TrimSpace(string(data)))}
}

// writeRefused is the answer to anything that would send on WhatsApp in read-only mode.
func writeRefused() (Result, bool) {
	return Result{Message: readOnlyMsg}, readOnly
}

func write(path string, payload map[string]any) Result {
	if refused, ok := writeRefused(); ok {
		return refused
	}
	return post(path, payload)
}

type SendMessageArgs struct {
	Recipient string   `json:"recipient"`
	Message   string   `json:"message"`
	ReplyTo   string   `json:"reply_to,omitempty"`
	Mentions  []string `json:"mentions,omitempty"`
}

func sendMessage(a SendMessageArgs) Result {
	payload := map[string]any{"recipient": a.Recipient, "message": a.Message}
	if a.ReplyTo != "" {
		payload["reply_to"] = a.ReplyTo
	}
	if len(a.Mentions) > 0 {
		payload["mentions"] = a.Mentions
	}
	return write("send", payload)
}

func sendFile(recipient, mediaPath string) Result {
	return write("send", map[string]any{"recipient": recipient, "media_path": mediaPath})
}

func downloadMedia(messageID, chatJID string) Result {
	result := post("download", map[string]any{"message_id": messageID, "chat_jid": chatJID})
	if !result.Success {
		return Result{Message: "Failed to download media: " + result.Message}
	}
	return Result{Success: true, Message: "Media downloaded successfully", FilePath: result.Message}
}
