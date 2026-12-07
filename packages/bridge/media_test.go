package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/gcmutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const (
	mediaChat = "5511999@s.whatsapp.net"
	mediaURL  = "https://mmg.whatsapp.net/v/t62/old.enc?ccb=1"
)

var mediaKey = []byte("0123456789abcdef0123456789abcdef")

// storeMedia stores a media message with everything a download needs.
func storeMedia(t *testing.T, ms *MessageStore, id, chat, mediaType string) {
	t.Helper()
	if err := ms.StoreChat(chat, "Ana", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ms.StoreMessage(id, chat, "5511999", "", time.Now(), false, mediaType, "file.bin", mediaURL, mediaKey, []byte("sha"), []byte("enc"), 3); err != nil {
		t.Fatal(err)
	}
}

// retryNotification is the phone's encrypted answer to a media retry receipt.
func retryNotification(t *testing.T, messageID string, result waMmsRetry.MediaRetryNotification_ResultType, directPath string) *events.MediaRetry {
	t.Helper()
	plain, err := proto.Marshal(&waMmsRetry.MediaRetryNotification{Result: result.Enum(), DirectPath: proto.String(directPath)})
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, 12)
	key := hkdfutil.SHA256(mediaKey, nil, []byte("WhatsApp Media Retry Notification"), 32)
	ciphertext, err := gcmutil.Encrypt(key, iv, plain, []byte(messageID))
	if err != nil {
		t.Fatal(err)
	}
	return &events.MediaRetry{MessageID: messageID, IV: iv, Ciphertext: ciphertext}
}

func TestDownloadMedia(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	storeMedia(t, ms, "img1", mediaChat, "image")
	var got *MediaDownloader
	api.download = func(msg whatsmeow.DownloadableMessage) ([]byte, error) {
		d := msg.(*MediaDownloader)
		got = &MediaDownloader{
			URL: d.GetURL(), DirectPath: d.GetDirectPath(), MediaKey: d.GetMediaKey(), FileLength: d.GetFileLength(),
			FileSHA256: d.GetFileSHA256(), FileEncSHA256: d.GetFileEncSHA256(), MediaType: d.GetMediaType(),
		}
		return []byte("jpg"), nil
	}

	ok, kind, name, path, err := downloadMedia(context.Background(), client, ms, "img1", mediaChat)
	if err != nil || !ok || kind != "image" || name != "img1_file.bin" {
		t.Fatalf("downloadMedia = %t %q %q %v", ok, kind, name, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "jpg" || !strings.HasSuffix(path, filepath.Join("store", "5511999@s.whatsapp.net", "img1_file.bin")) {
		t.Errorf("file %s = %q", path, data)
	}
	want := MediaDownloader{URL: mediaURL, DirectPath: "/v/t62/old.enc", MediaKey: mediaKey, FileLength: 3,
		FileSHA256: []byte("sha"), FileEncSHA256: []byte("enc"), MediaType: whatsmeow.MediaImage}
	if fmt.Sprint(*got) != fmt.Sprint(want) {
		t.Errorf("downloader = %+v\nwant %+v", *got, want)
	}

	// A file already on disk is not downloaded again.
	got = nil
	if ok, _, _, _, err := downloadMedia(context.Background(), client, ms, "img1", mediaChat); !ok || err != nil || got != nil {
		t.Errorf("second download: %t %v, downloaded again: %t", ok, err, got != nil)
	}

	for kind, want := range map[string]whatsmeow.MediaType{"video": whatsmeow.MediaVideo, "audio": whatsmeow.MediaAudio, "document": whatsmeow.MediaDocument} {
		storeMedia(t, ms, kind+"1", mediaChat, kind)
		if _, _, _, _, err := downloadMedia(context.Background(), client, ms, kind+"1", mediaChat); err != nil || got.MediaType != want {
			t.Errorf("%s: %v, media type %v", kind, err, got.MediaType)
		}
	}
}

func TestDownloadMediaErrors(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	api.download = func(whatsmeow.DownloadableMessage) ([]byte, error) { return nil, errors.New("network down") }
	storeMedia(t, ms, "img", mediaChat, "image")
	storeMedia(t, ms, "sticker", mediaChat, "sticker")
	if err := ms.StoreMessage("text", mediaChat, "5511999", "hi", time.Now(), false, "", "", "", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	// A NULL url fails the full media query, and the basic one finds the message without download data.
	if _, err := ms.db.Exec("INSERT INTO messages (id, chat_jid, media_type, filename) VALUES ('old', ?, 'image', 'a.jpg')", mediaChat); err != nil {
		t.Fatal(err)
	}
	// A file where the chat directory goes.
	const blocked = "5511333@s.whatsapp.net"
	storeMedia(t, ms, "blocked", blocked, "image")
	if err := os.WriteFile(filepath.Join("store", blocked), nil, 0600); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ id, chat, want string }{
		{"missing", mediaChat, "failed to find message"},
		{"text", mediaChat, "not a media message"},
		{"old", mediaChat, "incomplete media information"},
		{"sticker", mediaChat, "unsupported media type: sticker"},
		{"img", mediaChat, "failed to download media: network down"},
		{"blocked", blocked, "failed to create chat directory"},
	} {
		ok, _, _, _, err := downloadMedia(context.Background(), client, ms, c.id, c.chat)
		if ok || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %t %v, want %q", c.id, ok, err, c.want)
		}
	}

	// A chat directory that cannot be written fails the save, and leaves no partial file behind.
	api.download = func(whatsmeow.DownloadableMessage) ([]byte, error) { return []byte("x"), nil }
	dir := filepath.Join("store", mediaChat)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, _, _, _, err := downloadMedia(context.Background(), client, ms, "img", mediaChat); err == nil || !strings.Contains(err.Error(), "failed to save media file") {
		t.Errorf("err = %v, want a save error", err)
	}
}

// An expired CDN URL asks the phone to upload the media again and downloads from the new path.
func TestDownloadMediaRetriesExpiredURL(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	storeMedia(t, ms, "exp", mediaChat, "image")
	var paths []string
	api.download = func(msg whatsmeow.DownloadableMessage) ([]byte, error) {
		paths = append(paths, msg.GetDirectPath())
		if len(paths) == 1 {
			return nil, fmt.Errorf("download: %w", whatsmeow.ErrMediaDownloadFailedWith410)
		}
		return []byte("fresh"), nil
	}
	handle := eventHandler(client, ms, waLog.Noop)
	api.onRetryDone = func() {
		handle(retryNotification(t, "exp", waMmsRetry.MediaRetryNotification_SUCCESS, "/v/t62/new.enc"))
	}

	ok, _, _, path, err := downloadMedia(context.Background(), client, ms, "exp", mediaChat)
	if !ok || err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "fresh" || strings.Join(paths, ",") != "/v/t62/old.enc,/v/t62/new.enc" {
		t.Errorf("file = %q, download paths = %v", data, paths)
	}
	if info := api.retryInfo; info.ID != "exp" || info.Chat.String() != mediaChat || info.Sender.String() != mediaChat || info.IsGroup {
		t.Errorf("retry receipt info = %+v", info)
	}
	var url string
	ms.db.QueryRow("SELECT url FROM messages WHERE id = 'exp'").Scan(&url)
	if url != "https://mmg.whatsapp.net/v/t62/new.enc" {
		t.Errorf("stored url = %q", url)
	}
	if _, ok := mediaRetryWaiters.Load("exp"); ok {
		t.Error("retry waiter left registered")
	}
}

func TestRetryMediaDownloadErrors(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	handle := eventHandler(client, ms, waLog.Noop)
	storeMedia(t, ms, "m", mediaChat, "image")
	storeMedia(t, ms, "bad-chat", "1:x@s.whatsapp.net", "image")
	retry := func(ctx context.Context, id, chat string) error {
		_, err := retryMediaDownload(ctx, client, ms, &MediaDownloader{MediaKey: mediaKey}, id, chat)
		return err
	}
	answer := func(evt *events.MediaRetry) { api.onRetryDone = func() { handle(evt) } }

	if err := retry(context.Background(), "missing", mediaChat); err == nil || !strings.Contains(err.Error(), "failed to load message") {
		t.Errorf("missing message: %v", err)
	}
	if err := retry(context.Background(), "bad-chat", "1:x@s.whatsapp.net"); err == nil || !strings.Contains(err.Error(), "invalid chat JID") {
		t.Errorf("bad chat: %v", err)
	}

	api.retryErr = errors.New("offline")
	if err := retry(context.Background(), "m", mediaChat); err == nil || !strings.Contains(err.Error(), "failed to send media retry receipt") {
		t.Errorf("receipt error: %v", err)
	}
	api.retryErr = nil

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api.onRetryDone = nil
	if err := retry(ctx, "m", mediaChat); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("no answer: %v", err)
	}

	answer(&events.MediaRetry{MessageID: "m", Error: &events.MediaRetryError{Code: 2}})
	if err := retry(context.Background(), "m", mediaChat); !errors.Is(err, whatsmeow.ErrMediaNotAvailableOnPhone) {
		t.Errorf("not on phone: %v", err)
	}
	answer(retryNotification(t, "m", waMmsRetry.MediaRetryNotification_NOT_FOUND, ""))
	if err := retry(context.Background(), "m", mediaChat); err == nil || !strings.Contains(err.Error(), "phone answered NOT_FOUND") {
		t.Errorf("not found: %v", err)
	}

	// The new path is still used when it cannot be saved.
	api.download = func(msg whatsmeow.DownloadableMessage) ([]byte, error) { return []byte(msg.GetDirectPath()), nil }
	answer(retryNotification(t, "m", waMmsRetry.MediaRetryNotification_SUCCESS, "/new"))
	ms.db.Exec("DROP TABLE messages")
	ms.db.Exec("CREATE TABLE messages (id TEXT, chat_jid TEXT, sender TEXT, is_from_me BOOLEAN)")
	ms.db.Exec("INSERT INTO messages VALUES ('m', ?, '5511999', 0)", mediaChat)
	data, err := retryMediaDownload(context.Background(), client, ms, &MediaDownloader{MediaKey: mediaKey}, "m", mediaChat)
	if err != nil || string(data) != "/new" {
		t.Errorf("download after unsaved path = %q, %v", data, err)
	}
}

func TestMediaFileNameStaysInDir(t *testing.T) {
	for _, c := range [][2]string{{"../../x", "a.pdf"}, {"id", "a/b.pdf"}, {"id", "../../../etc/passwd"}, {"../..", ""}} {
		name := mediaFileName(c[0], c[1])
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			t.Errorf("mediaFileName(%q, %q) = %q", c[0], c[1], name)
		}
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jpg")
	if err := writeFileAtomic(path, []byte("content")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "content" {
		t.Fatalf("got %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary file left behind: %d entries", len(entries))
	}
}

func TestExtractDirectPathFromURL(t *testing.T) {
	cases := map[string]string{
		"https://mmg.whatsapp.net/v/t62.7118-24/1_2_n.enc?ccb=11-4&oh=x": "/v/t62.7118-24/1_2_n.enc",
		"https://mmg.whatsapp.net/v/t62/abc.enc":                         "/v/t62/abc.enc",
		"no-domain":                                                      "no-domain",
	}
	for in, want := range cases {
		if got := extractDirectPathFromURL(in); got != want {
			t.Errorf("extractDirectPathFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}
