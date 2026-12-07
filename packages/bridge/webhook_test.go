package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

func testWebhook(t *testing.T, url string) {
	t.Helper()
	saved := messageWebhook
	t.Cleanup(func() { messageWebhook = saved })
	messageWebhook = webhook{url: url, secret: "secret", attempts: 3, backoff: time.Millisecond, client: &http.Client{Timeout: time.Second}}
}

func TestHandleMessagePostsSignedWebhook(t *testing.T) {
	got := make(chan *http.Request, 1)
	bodies := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r
		bodies <- b
	}))
	defer srv.Close()
	testWebhook(t, srv.URL)
	client, _ := newTestClient(t)
	msg := textMessage("w1", "5511999", "hello")
	msg.Info.PushName = "Ana"

	handleMessage(client, newTestStore(t), msg, waLog.Noop)

	var r *http.Request
	select {
	case r = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("webhook not called")
	}
	body := <-bodies
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(body)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); r.Header.Get("X-Webhook-Signature") != want {
		t.Errorf("signature = %q, want %q", r.Header.Get("X-Webhook-Signature"), want)
	}
	var evt webhookEvent
	if err := json.Unmarshal(body, &evt); err != nil {
		t.Fatal(err)
	}
	if evt.ID != "w1" || evt.Content != "hello" || evt.SenderName != "Ana" || evt.ChatJID != "5511999@s.whatsapp.net" || evt.SenderJID != "5511999@s.whatsapp.net" || evt.ChatName == "" {
		t.Errorf("event = %+v", evt)
	}
}

func TestWebhookOffWithoutURL(t *testing.T) {
	testWebhook(t, "")
	client, _ := newTestClient(t)
	ms := newTestStore(t)
	// Without the early return, the post to an empty URL would fail and log a warning.
	messageWebhook.attempts = 1
	logger, buf := captureLogger()
	handleMessage(client, ms, textMessage("w2", "5511999", "hello"), logger)
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(buf.String(), "Webhook") {
		t.Errorf("webhook attempted without a URL: %s", buf.String())
	}
}

func TestWebhookRetriesThenGivesUp(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	h := webhook{url: srv.URL, attempts: 3, backoff: time.Millisecond, client: srv.Client()}

	if err := h.deliver([]byte("{}")); err != nil || calls.Load() != 3 {
		t.Errorf("deliver = %v after %d calls, want success on the third", err, calls.Load())
	}
	calls.Store(-10)
	if err := h.deliver([]byte("{}")); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("deliver = %v, want the last status", err)
	}
	h.url = "http://127.0.0.1:0"
	if err := h.deliver([]byte("{}")); err == nil {
		t.Error("deliver to a closed port succeeded")
	}
	h.url = "::bad"
	if err := h.deliver([]byte("{}")); err == nil {
		t.Error("deliver to an invalid URL succeeded")
	}
}

func TestWebhookSendLogsFailure(t *testing.T) {
	// A pipe, because the log is written from the delivery goroutine.
	pr, pw := io.Pipe()
	defer pr.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	webhook{url: srv.URL, attempts: 1, client: srv.Client()}.send(webhookEvent{ID: "w3"}, dateLogger{module: "Test", out: log.New(pw, "", 0)})
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil || !strings.Contains(line, "Webhook for message w3 failed: status 502") {
		t.Errorf("log = %q, %v", line, err)
	}
}
