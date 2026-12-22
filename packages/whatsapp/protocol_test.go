package whatsapp

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waVnameCert"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// oggPage builds one Ogg page with a single segment.
func oggPage(seq uint32, granule uint64, payload []byte) []byte {
	page := make([]byte, 27, 28+len(payload))
	copy(page, "OggS")
	binary.LittleEndian.PutUint64(page[6:], granule)
	binary.LittleEndian.PutUint32(page[18:], seq)
	page[26] = 1
	page = append(page, byte(len(payload)))
	return append(page, payload...)
}

func TestAnalyzeOggOpus(t *testing.T) {
	head := append([]byte("OpusHead"), 1, 1) // version, channels
	head = binary.LittleEndian.AppendUint16(head, 312)
	head = append(head, make([]byte, 7)...)
	// 2.5 s of audio after the pre-skip: the duration rounds up.
	file := append(oggPage(0, 0, head), oggPage(2, 312+120000, []byte("audio"))...)

	seconds, waveform, err := AnalyzeOggOpus(file)
	if err != nil || seconds != 3 || len(waveform) != 64 {
		t.Fatalf("seconds %d, waveform of %d bytes, err %v; want 3 s and 64 bytes", seconds, len(waveform), err)
	}
	for _, v := range waveform {
		if v > 100 {
			t.Fatalf("waveform value %d is over WhatsApp's maximum of 100", v)
		}
	}
	if _, _, err := AnalyzeOggOpus([]byte("RIFF....")); err == nil {
		t.Fatal("a file that is not Ogg was accepted")
	}
	// Without a granule the duration is estimated from the size, and is never zero.
	if seconds, _, err := AnalyzeOggOpus(oggPage(0, 0, head)); err != nil || seconds != 1 {
		t.Fatalf("no granule: %d s, err %v; want 1 s", seconds, err)
	}
}

func TestTextAndMediaOfMessages(t *testing.T) {
	sent := time.Date(2024, 5, 1, 12, 30, 45, 0, time.UTC)
	key, sha, enc := []byte("key"), []byte("sha"), []byte("enc")
	image := &waE2E.ImageMessage{Caption: proto.String("look"), URL: proto.String("https://mmg.whatsapp.net/v/a.enc?oh=1"),
		MediaKey: key, FileSHA256: sha, FileEncSHA256: enc, FileLength: proto.Uint64(7)}
	cases := []struct {
		name     string
		msg      *waE2E.Message
		text     string
		kind     string
		filename string
		download whatsmeow.MediaType
	}{
		{"nil", nil, "", "", "", ""},
		{"plain", &waE2E.Message{Conversation: proto.String("hi")}, "hi", "", "", ""},
		{"extended", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("quoted")}}, "quoted", "", "", ""},
		{"image", &waE2E.Message{ImageMessage: image}, "look", "image", "image_20240501_123045.jpg", whatsmeow.MediaImage},
		{"video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("clip")}}, "clip", "video", "video_20240501_123045.mp4", whatsmeow.MediaVideo},
		{"audio", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, "", "audio", "audio_20240501_123045.ogg", whatsmeow.MediaAudio},
		{"named document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("a.pdf"), Caption: proto.String("report")}},
			"report", "document", "a.pdf", whatsmeow.MediaDocument},
		{"unnamed document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, "", "document", "document_20240501_123045", whatsmeow.MediaDocument},
	}
	for _, c := range cases {
		if got := Text(c.msg); got != c.text {
			t.Errorf("%s: text %q, want %q", c.name, got, c.text)
		}
		m := MediaOf(c.msg, sent)
		if m.Type != c.kind || m.Filename != c.filename || m.GetMediaType() != c.download {
			t.Errorf("%s: media %q named %q downloaded as %q", c.name, m.Type, m.Filename, m.GetMediaType())
		}
	}

	// What a download needs comes from the message as it is.
	m := MediaOf(&waE2E.Message{ImageMessage: image}, sent)
	if m.GetURL() != image.GetURL() || m.GetDirectPath() != "/v/a.enc?oh=1" || m.GetFileLength() != 7 ||
		string(m.GetMediaKey()) != "key" || string(m.GetFileSHA256()) != "sha" || string(m.GetFileEncSHA256()) != "enc" {
		t.Errorf("download fields: %+v", m)
	}
}

func TestForwardingScore(t *testing.T) {
	forwarded := &waE2E.ContextInfo{ForwardingScore: proto.Uint32(4)}
	for name, msg := range map[string]*waE2E.Message{
		"text":     {ExtendedTextMessage: &waE2E.ExtendedTextMessage{ContextInfo: forwarded}},
		"image":    {ImageMessage: &waE2E.ImageMessage{ContextInfo: forwarded}},
		"video":    {VideoMessage: &waE2E.VideoMessage{ContextInfo: forwarded}},
		"audio":    {AudioMessage: &waE2E.AudioMessage{ContextInfo: forwarded}},
		"document": {DocumentMessage: &waE2E.DocumentMessage{ContextInfo: forwarded}},
	} {
		if got := ForwardingScore(msg); got != 4 {
			t.Errorf("%s: score %d, want 4", name, got)
		}
	}
	// A plain text message and a missing one carry no context.
	if ForwardingScore(&waE2E.Message{Conversation: proto.String("hi")}) != 0 || ForwardingScore(nil) != 0 {
		t.Error("a message without context info has a forwarding score")
	}
	// Forwarding writes through the same field.
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	*ContextInfoField(msg) = forwarded
	if msg.GetImageMessage().GetContextInfo() != forwarded {
		t.Error("ContextInfoField does not point into the message")
	}
}

func TestIsFallbackName(t *testing.T) {
	group := types.NewJID("123", types.GroupServer)
	person := types.NewJID("5511999990000", types.DefaultUserServer)
	for _, c := range []struct {
		name string
		jid  types.JID
		want bool
	}{
		{"", group, true}, {"Group 123", group, true}, {"Family", group, false}, {"123", group, false},
		{"", person, true}, {"5511999990000", person, true}, {"Alice", person, false},
	} {
		if got := IsFallbackName(c.name, c.jid); got != c.want {
			t.Errorf("IsFallbackName(%q, %s) = %v, want %v", c.name, c.jid, got, c.want)
		}
	}
}

type fakeNumbers struct {
	asked []string
	err   error
}

func (f *fakeNumbers) IsOnWhatsApp(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	f.asked = phones
	if f.err != nil {
		return nil, f.err
	}
	return []types.IsOnWhatsAppResponse{
		// WhatsApp resolved the number without the ninth digit.
		{Query: "+5511999990000", IsIn: true, JID: types.NewJID("551199990000", types.DefaultUserServer)},
		{Query: "+5511888880000", IsIn: true, JID: types.NewJID("77", types.HiddenUserServer),
			PhoneNumber:  types.NewJID("5511888880000", types.DefaultUserServer),
			VerifiedName: &types.VerifiedName{Details: &waVnameCert.VerifiedNameCertificate_Details{VerifiedName: proto.String("Shop")}}},
		{Query: "+5511777770000", IsIn: false},
	}, nil
}

func TestCheckNumbers(t *testing.T) {
	f := &fakeNumbers{}
	got, err := CheckNumbers(context.Background(), f, []string{"+55 (11) 99999-0000", "5511888880000", "5511777770000", "5511666660000"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.asked, ",") != "+5511999990000,+5511888880000,+5511777770000,+5511666660000" {
		t.Errorf("asked WhatsApp for %v", f.asked)
	}
	lines := strings.Split(got, "\n")
	want := []string{
		"5511999990000: on WhatsApp as 551199990000@s.whatsapp.net",
		`5511888880000: on WhatsApp as 5511888880000@s.whatsapp.net, business "Shop" (verified level: `,
		"5511777770000: not on WhatsApp",
		"5511666660000: not on WhatsApp", // WhatsApp did not answer for it
	}
	if len(lines) != len(want) {
		t.Fatalf("got %q", got)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Errorf("line %d: %q, want it to start with %q", i, lines[i], want[i])
		}
	}

	for _, bad := range []string{"", "+", "55 11 abc"} {
		if _, err := CheckNumbers(context.Background(), f, []string{bad}); err == nil {
			t.Errorf("phone %q was accepted", bad)
		}
	}
	f.err = errors.New("offline")
	if _, err := CheckNumbers(context.Background(), f, []string{"5511999990000"}); !errors.Is(err, f.err) {
		t.Errorf("a failed lookup answered %v", err)
	}
}
