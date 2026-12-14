package main

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// oggPage builds one Ogg page with a single segment.
func oggPage(seq uint32, granule uint64, payload []byte) []byte {
	page := make([]byte, 28, 28+len(payload))
	copy(page, "OggS")
	binary.LittleEndian.PutUint64(page[6:], granule)
	binary.LittleEndian.PutUint32(page[18:], seq)
	page[26] = 1
	page[27] = byte(len(payload))
	return append(page, payload...)
}

// validOgg is a 5 second Ogg Opus stream with a pre-skip of 312 samples.
func validOgg() []byte {
	head := []byte("OpusHead\x01\x01")
	head = binary.LittleEndian.AppendUint16(head, 312)
	head = append(head, 0x80, 0xbb, 0, 0, 0, 0, 0)
	return append(oggPage(0, 0, head), oggPage(2, 5*48000+312, []byte("audio"))...)
}

func TestAnalyzeOggOpusDuration(t *testing.T) {
	seconds, waveform, err := analyzeOggOpus(validOgg())
	if err != nil || seconds != 5 || len(waveform) != 64 {
		t.Errorf("analyzeOggOpus = %d s, %d bytes, %v; want 5 s, 64 bytes", seconds, len(waveform), err)
	}
	if _, _, err := analyzeOggOpus([]byte("RIFF....")); err == nil {
		t.Error("a non-Ogg file was accepted")
	}
}

func TestToJID(t *testing.T) {
	for in, want := range map[string]string{
		"5511999":                "5511999@s.whatsapp.net",
		"5511999@s.whatsapp.net": "5511999@s.whatsapp.net",
		"123-456@g.us":           "123-456@g.us",
	} {
		if got, err := toJID(in); err != nil || got.String() != want {
			t.Errorf("toJID(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	if _, err := toJID("1:x@s.whatsapp.net"); err == nil {
		t.Error("invalid JID accepted")
	}
}

func TestSenderJID(t *testing.T) {
	client, _ := newTestClient(t)
	lid := types.JID{User: "777", Server: types.HiddenUserServer}
	if err := client.Store.LIDs.PutLIDMapping(context.Background(), lid, types.JID{User: "5511777", Server: types.DefaultUserServer}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		sender string
		mine   bool
		want   string
	}{
		{"x", true, ownNumber + "@s.whatsapp.net"},
		{"777", false, "777@lid"},
		{"5511888", false, "5511888@s.whatsapp.net"},
	} {
		if got := senderJID(client, c.sender, c.mine); got.String() != c.want {
			t.Errorf("senderJID(%q, %t) = %s, want %s", c.sender, c.mine, got, c.want)
		}
	}
}

// outcome turns a feature's answer into the success flag and text the HTTP result carries.
func outcome(msg string, err error) (bool, string) {
	if err != nil {
		return false, err.Error()
	}
	return true, msg
}

func send(client *bridgeClient, ms *MessageStore, recipient, message, mediaPath, replyTo string, mentions []string) (bool, string) {
	return outcome(sendMessage(context.Background(), client, ms, sendRequest{recipient, message, mediaPath, replyTo, mentions}))
}

func forward(ctx context.Context, client *bridgeClient, ms *MessageStore, id, chat, recipient string) (bool, string) {
	return outcome(forwardMessage(ctx, client, ms, forwardRequest{messageRef{ChatJID: chat, MessageID: id}, recipient}))
}

func TestSendTextMessage(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	api.sendResp = whatsmeow.SendResponse{ID: "s1", Timestamp: time.Now()}

	ok, msg := send(client, ms, "5511999", "hi", "", "", nil)
	if !ok || msg != "Message sent to 5511999 (ID: s1)" || len(api.sent) != 1 {
		t.Fatalf("send = %t %q, sent %d", ok, msg, len(api.sent))
	}
	if s := api.sent[0]; s.to.String() != "5511999@s.whatsapp.net" || s.msg.GetConversation() != "hi" {
		t.Errorf("sent %v to %v", s.msg, s.to)
	}
	// No echo reaches the sending device, so the bridge stores its own message to edit or delete it later.
	var sender, content string
	var mine bool
	if err := ms.db.QueryRow("SELECT sender, content, is_from_me FROM messages WHERE id = 's1' AND chat_jid = '5511999@s.whatsapp.net'").Scan(&sender, &content, &mine); err != nil ||
		sender != ownNumber || content != "hi" || !mine {
		t.Errorf("stored sent message = %q %q %t, %v", sender, content, mine, err)
	}

	// A failure to store the copy does not fail a message WhatsApp already accepted.
	buf := captureAppLog(t)
	ms.db.Exec("DROP TABLE messages")
	if ok, _ := send(client, ms, "5511999", "hi", "", "", nil); !ok || !strings.Contains(buf.String(), "Failed to store sent message") {
		t.Errorf("send with broken messages table = %t, log %q", ok, buf)
	}
	ms.db.Exec("DROP TABLE chats")
	if ok, _ := send(client, ms, "5511999", "hi", "", "", nil); !ok || !strings.Contains(buf.String(), "Failed to store chat of sent message") {
		t.Errorf("send with broken chats table = %t, log %q", ok, buf)
	}

	for _, c := range []struct {
		name      string
		setup     func()
		recipient string
		want      string
	}{
		{"offline", func() { api.connected = false }, "5511999", "not connected to WhatsApp"},
		{"bad recipient", func() {}, "1:x@s.whatsapp.net", "error parsing JID"},
		{"send error", func() { api.sendErr = errors.New("timeout") }, "5511999", "error sending message: timeout"},
	} {
		api.connected, api.sendErr = true, nil
		c.setup()
		if ok, msg := send(client, ms, c.recipient, "hi", "", "", nil); ok || !strings.Contains(msg, c.want) {
			t.Errorf("%s: send = %t %q, want failure with %q", c.name, ok, msg, c.want)
		}
	}
}

func TestSendReplyAndMentions(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	const chat = "5511999@s.whatsapp.net"
	ms.StoreChat(chat, "Ana", time.Now())
	if err := putMessage(ms.db, storedMessage{ID: "q1", ChatJID: chat, Sender: "5511999", Content: "original", Timestamp: time.Now(), IsFromMe: false}); err != nil {
		t.Fatal(err)
	}

	ok, msg := send(client, ms, chat, "@5511888 yes", "", "q1", []string{"5511888", "123@lid"})
	if !ok {
		t.Fatal(msg)
	}
	ctx := api.sent[0].msg.GetExtendedTextMessage().GetContextInfo()
	if api.sent[0].msg.GetExtendedTextMessage().GetText() != "@5511888 yes" ||
		ctx.GetStanzaID() != "q1" || ctx.GetParticipant() != chat || ctx.GetQuotedMessage().GetConversation() != "original" ||
		strings.Join(ctx.GetMentionedJID(), ",") != "5511888@s.whatsapp.net,123@lid" {
		t.Errorf("context info = %v", ctx)
	}

	// Mentions without a reply carry no quote.
	if ok, msg := send(client, ms, chat, "hey", "", "", []string{"5511888"}); !ok {
		t.Fatal(msg)
	}
	if ctx := api.sent[1].msg.GetExtendedTextMessage().GetContextInfo(); ctx.StanzaID != nil || len(ctx.GetMentionedJID()) != 1 {
		t.Errorf("context info = %v", ctx)
	}

	for _, c := range []struct {
		replyTo  string
		mentions []string
		want     string
	}{
		{"missing", nil, "message to reply not found: missing"},
		{"", []string{"1:x@s.whatsapp.net"}, "invalid mention"},
	} {
		if ok, msg := send(client, ms, chat, "x", "", c.replyTo, c.mentions); ok || !strings.Contains(msg, c.want) {
			t.Errorf("send = %t %q, want %q", ok, msg, c.want)
		}
	}
	ms.db.Exec("DROP TABLE messages")
	if ok, msg := send(client, ms, chat, "x", "", "q1", nil); ok || !strings.Contains(msg, "failed to load message to reply") {
		t.Errorf("send = %t %q, want a database error", ok, msg)
	}
}

func TestSendMedia(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	dir := t.TempDir()
	file := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for _, c := range []struct {
		name     string
		data     []byte
		kind     whatsmeow.MediaType
		mimeType func(*waE2E.Message) string
		want     string
	}{
		{"a.JPG", []byte("x"), whatsmeow.MediaImage, func(m *waE2E.Message) string { return m.GetImageMessage().GetMimetype() }, "image/jpeg"},
		{"a.png", []byte("x"), whatsmeow.MediaImage, func(m *waE2E.Message) string { return m.GetImageMessage().GetMimetype() }, "image/png"},
		{"a.gif", []byte("x"), whatsmeow.MediaImage, func(m *waE2E.Message) string { return m.GetImageMessage().GetMimetype() }, "image/gif"},
		{"a.webp", []byte("x"), whatsmeow.MediaImage, func(m *waE2E.Message) string { return m.GetImageMessage().GetMimetype() }, "image/webp"},
		{"a.mp4", []byte("x"), whatsmeow.MediaVideo, func(m *waE2E.Message) string { return m.GetVideoMessage().GetMimetype() }, "video/mp4"},
		{"a.avi", []byte("x"), whatsmeow.MediaVideo, func(m *waE2E.Message) string { return m.GetVideoMessage().GetMimetype() }, "video/avi"},
		{"a.mov", []byte("x"), whatsmeow.MediaVideo, func(m *waE2E.Message) string { return m.GetVideoMessage().GetMimetype() }, "video/quicktime"},
		{"report.pdf", []byte("x"), whatsmeow.MediaDocument, func(m *waE2E.Message) string {
			return m.GetDocumentMessage().GetTitle() + " " + m.GetDocumentMessage().GetMimetype()
		}, "report.pdf application/octet-stream"},
		{"voice.ogg", validOgg(), whatsmeow.MediaAudio, func(m *waE2E.Message) string {
			a := m.GetAudioMessage()
			if a.GetSeconds() != 5 || !a.GetPTT() || len(a.GetWaveform()) != 64 {
				return "bad audio fields"
			}
			return a.GetMimetype()
		}, "audio/ogg; codecs=opus"},
	} {
		api.sent, api.uploaded = nil, nil
		ok, msg := send(client, ms, "5511999", "caption", file(c.name, c.data), "", nil)
		if !ok {
			t.Errorf("%s: %s", c.name, msg)
			continue
		}
		if len(api.uploaded) != 1 || api.uploaded[0] != c.kind {
			t.Errorf("%s: uploaded as %v, want %v", c.name, api.uploaded, c.kind)
		}
		if got := c.mimeType(api.sent[0].msg); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}

	if ok, msg := send(client, ms, "5511999", "", file("bad.ogg", []byte("not ogg")), "", nil); ok || !strings.Contains(msg, "failed to analyze Ogg Opus") {
		t.Errorf("invalid ogg: %t %q", ok, msg)
	}
	if ok, msg := send(client, ms, "5511999", "", filepath.Join(dir, "missing.jpg"), "", nil); ok || !strings.Contains(msg, "error reading media file") {
		t.Errorf("missing file: %t %q", ok, msg)
	}
	api.uploadErr = errors.New("quota")
	if ok, msg := send(client, ms, "5511999", "", file("b.jpg", []byte("x")), "", nil); ok || !strings.Contains(msg, "error uploading media: quota") {
		t.Errorf("upload error: %t %q", ok, msg)
	}
}

func TestReadMediaFileRefusesSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(p string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	photo := write(filepath.Join(dir, "photos", "a.jpg"))
	downloaded := write(filepath.Join("store", "5511999@s.whatsapp.net", "b.jpg"))
	key := write(filepath.Join(dir, ".ssh", "id_rsa"))
	token := write(filepath.Join("store", "api_token"))
	link := filepath.Join(dir, "innocent.txt")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{photo, downloaded} {
		if _, err := readMediaFile(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range []string{key, token, filepath.Join(dir, "store", "api_token"), link, filepath.Join(dir, "photos")} {
		if _, err := readMediaFile(p); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
}

// After a logout Store.ID is nil, and reacting or replying to one of my own messages must not panic.
func TestSenderJIDAfterLogout(t *testing.T) {
	client := &bridgeClient{Store: &store.Device{}}
	if got := senderJID(client, "5511999", true); got != types.EmptyJID {
		t.Errorf("senderJID = %v, want empty", got)
	}
}

func TestForwardMessage(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	ms.StoreChat(mediaChat, "Ana", time.Now())
	for _, m := range []struct {
		id, kind, name, content string
		score                   uint32
	}{
		{"t1", "", "", "news", 0},
		{"doc1", "document", "photo.jpg", "", 4}, // a document with an image name stays a document
		{"aud1", "audio", "audio_1.ogg", "", 0},
	} {
		if err := putMessage(ms.db, storedMessage{ID: m.id, ChatJID: mediaChat, Sender: "5511999", Content: m.content, Timestamp: time.Now(),
			mediaInfo: mediaInfo{m.kind, m.name, mediaURL, mediaKey, []byte("sha"), []byte("enc"), 3}, ForwardingScore: m.score}); err != nil {
			t.Fatal(err)
		}
	}
	download := func(whatsmeow.DownloadableMessage) ([]byte, error) { return []byte("pdf"), nil }
	api.download = download
	api.sendResp = whatsmeow.SendResponse{ID: "f1", Timestamp: time.Now()}
	ctx := context.Background()

	if ok, msg := forward(ctx, client, ms, "t1", mediaChat, "5511888"); !ok || msg != "Message forwarded to 5511888" {
		t.Fatalf("forward text = %t %q", ok, msg)
	}
	text := api.sent[0].msg.GetExtendedTextMessage()
	if api.sent[0].to.String() != "5511888@s.whatsapp.net" || text.GetText() != "news" ||
		!text.GetContextInfo().GetIsForwarded() || text.GetContextInfo().GetForwardingScore() != 1 {
		t.Errorf("forwarded text = %v to %v", api.sent[0].msg, api.sent[0].to)
	}
	// The forward is stored like any sent message, so it can be listed, edited and deleted.
	if m, err := ms.Message("5511888@s.whatsapp.net", "f1"); err != nil || m.Content != "news" || !m.IsFromMe {
		t.Errorf("stored forward = %+v, %v", m, err)
	}

	if ok, msg := forward(ctx, client, ms, "doc1", mediaChat, "5511888"); !ok {
		t.Fatalf("forward document = %t %q", ok, msg)
	}
	doc := api.sent[1].msg.GetDocumentMessage()
	if len(api.uploaded) != 1 || api.uploaded[0] != whatsmeow.MediaDocument || doc.GetTitle() != "photo.jpg" ||
		!doc.GetContextInfo().GetIsForwarded() || doc.GetContextInfo().GetForwardingScore() != 5 {
		t.Errorf("forwarded document = %v, uploaded %v", doc, api.uploaded)
	}

	for _, c := range []struct {
		name, id, recipient string
		setup               func()
		want                string
	}{
		{"offline", "t1", "5511888", func() { api.connected = false }, "not connected to WhatsApp"},
		{"bad recipient", "t1", "1:x@s.whatsapp.net", func() {}, "error parsing JID"},
		{"missing", "nope", "5511888", func() {}, "message to forward not found: nope"},
		{"download error", "aud1", "5511888", func() {
			api.download = func(whatsmeow.DownloadableMessage) ([]byte, error) { return nil, errors.New("network down") }
		}, "error downloading media to forward"},
		{"not ogg", "aud1", "5511888", func() { api.download = download }, "failed to analyze Ogg Opus"},
		{"send error", "t1", "5511888", func() { api.sendErr = errors.New("timeout") }, "error sending message: timeout"},
		{"database error", "t1", "5511888", func() { ms.db.Exec("DROP TABLE messages") }, "failed to load message to forward"},
	} {
		api.connected, api.sendErr = true, nil
		c.setup()
		if ok, msg := forward(ctx, client, ms, c.id, mediaChat, c.recipient); ok || !strings.Contains(msg, c.want) {
			t.Errorf("%s: forward = %t %q, want failure with %q", c.name, ok, msg, c.want)
		}
	}
}

func TestForwardingScore(t *testing.T) {
	scored := &waE2E.ContextInfo{ForwardingScore: proto.Uint32(3)}
	for _, c := range []struct {
		msg  *waE2E.Message
		want uint32
	}{
		{nil, 0},
		{&waE2E.Message{Conversation: proto.String("x")}, 0},
		{&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{ContextInfo: scored}}, 3},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{ContextInfo: scored}}, 3},
		{&waE2E.Message{VideoMessage: &waE2E.VideoMessage{ContextInfo: scored}}, 3},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{ContextInfo: scored}}, 3},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, 0},
	} {
		if got := forwardingScore(c.msg); got != c.want {
			t.Errorf("forwardingScore(%v) = %d, want %d", c.msg, got, c.want)
		}
	}
}
