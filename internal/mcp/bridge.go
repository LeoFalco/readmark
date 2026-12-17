//go:build upstream

// HTTP calls to the bridge: everything that needs WhatsApp connected.
package mcp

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

	"github.com/LeoFalco/hub/internal/bridgeapi"
)

// Longer than the bridge's deadline, so the bridge always answers before this gives up.
var httpClient = &http.Client{Timeout: bridgeapi.RequestDeadline + 20*time.Second}

// authHeader is the token the bridge creates on its first start.
func authHeader() string {
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		return ""
	}
	return "Bearer " + strings.TrimSpace(string(token))
}

func post[Req any](route bridgeapi.Route[Req], payload Req) Result {
	body, err := json.Marshal(payload)
	if err != nil {
		return Result{Message: fmt.Sprintf("Request error: %v", err)}
	}
	req, err := http.NewRequest(http.MethodPost, bridgeURL+route.Path(), bytes.NewReader(body))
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
		var answer bridgeapi.Result
		if err := json.Unmarshal(data, &answer); err != nil {
			return Result{Message: fmt.Sprintf("Request error: %v", err)}
		}
		return Result{Success: answer.Success, Message: answer.Message}
	}
	message := fmt.Sprintf("Error: HTTP %d - %s", resp.StatusCode, strings.TrimSpace(string(data)))
	if resp.StatusCode == http.StatusUnauthorized {
		message += fmt.Sprintf(" (the bridge token is read from %s: is --bridge-dir the bridge's folder?)", tokenPath)
	}
	return Result{Message: message}
}

// write posts a call that changes WhatsApp.
func write[Req any](route bridgeapi.Route[Req], payload Req) Result {
	if readOnly {
		return Result{Message: readOnlyMsg}
	}
	return post(route, payload)
}

func downloadMedia(ref bridgeapi.MessageRef) Result {
	result := post(bridgeapi.Download, ref)
	if !result.Success {
		return Result{Message: "Failed to download media: " + result.Message}
	}
	return Result{Success: true, Message: "Media downloaded successfully", FilePath: result.Message}
}
