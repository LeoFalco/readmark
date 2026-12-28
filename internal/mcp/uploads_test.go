package mcp_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/hub/internal/bridge"
	hubmcp "github.com/LeoFalco/hub/internal/mcp"
	"github.com/LeoFalco/hub/internal/uploads"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// serveWithUploads replaces the env's server with one that also serves PUT /uploads/{id}.
func serveWithUploads(t *testing.T, e *env) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	br := bridge.New(e.store, e.clients, log)
	up := uploads.NewStore(time.Minute, 5, nil)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.Handle("/", auth.RequireBearerToken(e.verify, nil)(hubmcp.NewHandler(hubmcp.Deps{
		Store: e.store, Bridge: br, Log: log, Uploads: up, BaseURL: srv.URL + "/"})))
	mux.Handle("PUT /uploads/{id}", &uploads.Handler{Store: up, Uploader: br, Log: log})
	e.srv = srv
}

func TestSendFileByUpload(t *testing.T) {
	e := setup(t)
	serveWithUploads(t, e)
	cs := e.connect(t, "a-read+send")

	res := call(t, e, cs, "create_upload", map[string]any{"filename": "shot.png"})
	var slot hubmcp.UploadSlot
	if err := json.Unmarshal([]byte(strings.Join(texts(res), "")), &slot); err != nil || slot.UploadID == "" {
		t.Fatalf("create_upload: %v %v", texts(res), err)
	}
	if slot.URL != e.srv.URL+"/uploads/"+slot.UploadID || !strings.HasPrefix(slot.Authorization, "Bearer ") ||
		!strings.Contains(slot.Curl, slot.Authorization) || !strings.Contains(slot.Curl, `"<path>"`) {
		t.Fatalf("slot %+v", slot)
	}
	if strings.Contains(slot.URL, strings.TrimPrefix(slot.Authorization, "Bearer ")) {
		t.Fatal("the upload secret is in the URL, where access logs record it")
	}

	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "upload_id": slot.UploadID})
	if !strings.Contains(strings.Join(texts(res), ""), "has not been sent yet") {
		t.Fatalf("send before the PUT: %v", texts(res))
	}

	req, _ := http.NewRequest(http.MethodPut, slot.URL, strings.NewReader("png bytes"))
	req.Header.Set("Authorization", slot.Authorization)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT: %v %v", resp, err)
	}
	resp.Body.Close()
	if n := len(e.wa.Uploads); n != 1 || string(e.wa.Uploads[0]) != "png bytes" {
		t.Fatalf("uploads to WhatsApp %d", n)
	}

	// Tenant B cannot send tenant A's upload.
	res = call(t, e, e.connect(t, "b-read+send"), "send_file", map[string]any{"recipient": "5511999990001", "upload_id": slot.UploadID})
	if !strings.Contains(strings.Join(texts(res), ""), "not found") {
		t.Fatalf("tenant B: %v", texts(res))
	}

	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "upload_id": slot.UploadID, "caption": "look"})
	if !strings.Contains(strings.Join(texts(res), ""), `"success": true`) {
		t.Fatalf("send_file: %v", texts(res))
	}
	sent := e.wa.SentMessages()
	if img := sent[len(sent)-1].Msg.GetImageMessage(); img.GetCaption() != "look" || img.GetMimetype() != "image/png" {
		t.Fatalf("sent %+v", sent[len(sent)-1].Msg)
	}
	if len(e.wa.Uploads) != 1 {
		t.Fatal("sending an upload uploaded the file again")
	}

	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "upload_id": slot.UploadID})
	if !strings.Contains(strings.Join(texts(res), ""), "not found") {
		t.Fatalf("an upload is sent once: %v", texts(res))
	}
	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "upload_id": "x", "content_base64": "eA=="})
	if !strings.Contains(strings.Join(texts(res), ""), "not both") {
		t.Fatalf("both sources: %v", texts(res))
	}
	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "content_base64": "eA=="})
	if !strings.Contains(strings.Join(texts(res), ""), "filename is required") {
		t.Fatalf("base64 without filename: %v", texts(res))
	}
	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001"})
	if !strings.Contains(strings.Join(texts(res), ""), "or upload_id") {
		t.Fatalf("no file at all: %v", texts(res))
	}
	res = call(t, e, cs, "create_upload", map[string]any{"filename": " "})
	if !strings.Contains(strings.Join(texts(res), ""), "filename is required") {
		t.Fatalf("blank filename: %v", texts(res))
	}
}

func TestCreateUploadNeedsSend(t *testing.T) {
	e := setup(t)
	serveWithUploads(t, e)
	res := call(t, e, e.connect(t, "a-read"), "create_upload", map[string]any{"filename": "a.png"})
	if !strings.Contains(strings.Join(texts(res), ""), "wa:send") {
		t.Fatalf("read-only token: %v", texts(res))
	}
}
