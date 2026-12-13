package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// captureLogger returns a dateLogger that writes into the returned buffer.
func captureLogger() (dateLogger, *bytes.Buffer) {
	var buf bytes.Buffer
	return dateLogger{module: "Test", out: log.New(&buf, "", 0)}, &buf
}

// captureAppLog sends the bridge log to a buffer for the rest of the test.
func captureAppLog(t *testing.T) *bytes.Buffer {
	logger, buf := captureLogger()
	prev := appLog
	appLog = logger
	t.Cleanup(func() { appLog = prev })
	return buf
}

func TestDateLogger(t *testing.T) {
	logger, buf := captureLogger()
	logger.Errorf("e %d", 1)
	logger.Debugf("hidden")
	logger.Sub("Sub").Warnf("w")
	want := "[Test ERROR] e 1\n[Test/Sub WARN] w\n"
	if buf.String() != want {
		t.Errorf("log = %q, want %q", buf.String(), want)
	}
}

func TestOpenLog(t *testing.T) {
	t.Chdir(t.TempDir())
	// An existing log with a loose mode is restricted.
	if err := os.Mkdir("logs", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("logs/bridge.log", []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	f, out, err := openLog()
	if err != nil {
		t.Fatal(err)
	}
	out.SetOutput(f) // keep the test output clean
	out.Print("new")
	f.Close()
	got, _ := os.ReadFile("logs/bridge.log")
	if !strings.HasPrefix(string(got), "old\n") || !strings.HasSuffix(string(got), "new\n") {
		t.Errorf("log file = %q, want the new line appended", got)
	}
	if info, _ := os.Stat("logs/bridge.log"); info.Mode().Perm() != 0600 {
		t.Errorf("log mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestOpenLogErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("logs", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openLog(); err == nil || !strings.Contains(err.Error(), "logs directory") {
		t.Errorf("err = %v, want logs directory error", err)
	}
	os.Remove("logs")
	if err := os.MkdirAll("logs/bridge.log", 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openLog(); err == nil || !strings.Contains(err.Error(), "open log file") {
		t.Errorf("err = %v, want open log file error", err)
	}
}

func TestOpenDevice(t *testing.T) {
	t.Chdir(t.TempDir())
	logger, _ := captureLogger()
	dev, err := openDevice(logger, waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	if dev.ID != nil {
		t.Fatalf("want a new unpaired device, got ID %v", dev.ID)
	}
	if info, _ := os.Stat("store"); info.Mode().Perm() != 0700 {
		t.Errorf("store mode = %v, want 0700", info.Mode().Perm())
	}

	// After pairing, the next start loads the same device.
	dev.ID = &types.JID{User: ownNumber, Server: types.DefaultUserServer, Device: 2}
	dev.Account = testAccount()
	if err := dev.Save(t.Context()); err != nil {
		t.Fatal(err)
	}
	again, err := openDevice(logger, waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID == nil || *again.ID != *dev.ID {
		t.Errorf("loaded device %v, want %v", again.ID, dev.ID)
	}
}

func TestOpenDeviceErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("store", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openDevice(waLog.Noop, waLog.Noop); err == nil || !strings.Contains(err.Error(), "store directory") {
		t.Errorf("err = %v, want store directory error", err)
	}
	os.Remove("store")
	// A directory where the database file goes makes the database fail to open.
	if err := os.MkdirAll("store/whatsapp.db", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := openDevice(waLog.Noop, waLog.Noop); err == nil || !strings.Contains(err.Error(), "database") {
		t.Errorf("err = %v, want database error", err)
	}
}

func TestEventHandler(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	buf := captureAppLog(t)
	handle := eventHandler(client, ms)
	const group = "123-456@g.us"
	if err := ms.StoreChat(group, "Old", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	groupJID, _ := types.ParseJID(group)

	handle(&events.GroupInfo{JID: groupJID, Name: &types.GroupName{Name: "New"}})
	handle(&events.GroupInfo{JID: groupJID}) // no name change
	var name string
	ms.db.QueryRow("SELECT name FROM chats WHERE jid = ?", group).Scan(&name)
	if name != "New" {
		t.Errorf("group name = %q, want New", name)
	}

	readAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.Local)
	handle(&events.Receipt{MessageSource: types.MessageSource{Chat: groupJID, IsFromMe: true}, Type: types.ReceiptTypeRead, Timestamp: readAt})
	// Someone else reading does not mark the chat as read for the owner.
	handle(&events.Receipt{MessageSource: types.MessageSource{Chat: groupJID}, Type: types.ReceiptTypeRead, Timestamp: readAt.Add(time.Hour)})
	var lastRead time.Time
	ms.db.QueryRow("SELECT last_read FROM chats WHERE jid = ?", group).Scan(&lastRead)
	if !lastRead.Equal(readAt) {
		t.Errorf("last_read = %v, want %v", lastRead, readAt)
	}

	handle(&events.Connected{})
	handle(&events.LoggedOut{})
	handle(&events.Disconnected{})
	handle(&events.KeepAliveTimeout{ErrorCount: 3})
	for _, want := range []string{"Connected to WhatsApp", "logged out", "Disconnected", "errors: 3"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log misses %q:\n%s", want, buf.String())
		}
	}

	// A media retry goes to the download waiting for it, and is dropped when nobody waits.
	ch := make(chan *events.MediaRetry, 1)
	mediaRetryWaiters.Store("waiting", ch)
	defer mediaRetryWaiters.Delete("waiting")
	handle(&events.MediaRetry{MessageID: "waiting"})
	handle(&events.MediaRetry{MessageID: "waiting"}) // the buffer is full, so this one is dropped instead of blocking
	handle(&events.MediaRetry{MessageID: "nobody"})
	if got := <-ch; got.MessageID != "waiting" {
		t.Errorf("waiter got %q", got.MessageID)
	}

	handle(&events.Presence{From: types.JID{User: "5511990", Server: types.DefaultUserServer, Device: 3}})
	if _, ok := lastPresence.Load("5511990@s.whatsapp.net"); !ok {
		t.Error("presence was not kept under the JID without device")
	}

	ms.db.Exec("DROP TABLE chats")
	handle(&events.GroupInfo{JID: groupJID, Name: &types.GroupName{Name: "X"}})
	handle(&events.Receipt{MessageSource: types.MessageSource{Chat: groupJID, IsFromMe: true}, Type: types.ReceiptTypeReadSelf, Timestamp: readAt})
	for _, want := range []string{"Failed to update group name", "Failed to store read receipt"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log misses %q", want)
		}
	}
}

func TestEventHandlerStoresMessagesAndHistory(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	handle := eventHandler(client, ms)
	handle(textMessage("m1", "5511999", "hello"))
	handle(&events.HistorySync{Data: historySync("5511888@s.whatsapp.net", historyMsg("h1", 1700000000))})
	var n int
	ms.db.QueryRow("SELECT COUNT(*) FROM messages").Scan(&n)
	if n != 2 {
		t.Errorf("stored %d messages, want 2", n)
	}
}

func TestLoginWithSession(t *testing.T) {
	client, api := newTestClient(t)
	logger, buf := captureLogger()
	if err := login(client, logger, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Connected and ready") {
		t.Errorf("log = %q", buf.String())
	}

	api.connected = false
	if err := login(client, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "stable connection") {
		t.Errorf("err = %v, want stable connection error", err)
	}
	api.connectErr = errors.New("boom")
	if err := login(client, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v, want connect error", err)
	}
}

func TestLoginPairsWithQRCode(t *testing.T) {
	client, api := newTestClient(t)
	client.Store.ID = nil
	pairing := func(items ...whatsmeow.QRChannelItem) {
		api.qr = make(chan whatsmeow.QRChannelItem, len(items))
		for _, it := range items {
			api.qr <- it
		}
		close(api.qr)
	}
	logger, buf := captureLogger()

	pairing(whatsmeow.QRChannelItem{Event: "code", Code: "2@abc"}, whatsmeow.QRChannelItem{Event: "success"})
	var qr bytes.Buffer
	if err := login(client, logger, &qr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(qr.String(), "Scan this QR code") || qr.Len() < 200 {
		t.Errorf("QR code not printed: %q", qr.String())
	}
	if !strings.Contains(buf.String(), "Paired with the phone") {
		t.Errorf("log = %q", buf.String())
	}

	pairing(whatsmeow.QRChannelItem{Event: "timeout"})
	if err := login(client, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "without success") {
		t.Errorf("err = %v, want pairing failure", err)
	}
	if !strings.Contains(buf.String(), "QR pairing: timeout") {
		t.Errorf("log = %q", buf.String())
	}

	pairing()
	api.connectErr = errors.New("offline")
	if err := login(client, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("err = %v, want connect error", err)
	}

	api.qrErr = errors.New("already connected")
	if err := login(client, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "QR pairing") {
		t.Errorf("err = %v, want QR channel error", err)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestServeStopsOnSignal(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	logger, buf := captureLogger()
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	if err := serve(client, ms, freePort(t), stop, logger); err != nil {
		t.Fatal(err)
	}
	if api.disconnects != 1 || !strings.Contains(buf.String(), "Disconnecting") {
		t.Errorf("disconnects = %d, log = %q", api.disconnects, buf.String())
	}
}

func TestServeFailsWhenPortIsBusy(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	err = serve(client, ms, busy.Addr().(*net.TCPAddr).Port, make(chan os.Signal), waLog.Noop)
	if err == nil || api.disconnects != 1 {
		t.Errorf("err = %v, disconnects = %d; want an error and a disconnect", err, api.disconnects)
	}
}
