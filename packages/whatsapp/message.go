package whatsapp

import (
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func Text(msg *waE2E.Message) string {
	switch {
	case msg == nil:
		return ""
	case msg.GetConversation() != "":
		return msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetCaption()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetCaption()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetCaption()
	}
	return ""
}

// Media is the file of a media message: its kind, a name for it, and where it is and how to
// decrypt it, which is enough to download it later. It implements whatsmeow.DownloadableMessage.
type Media struct {
	// Type is "image", "video", "audio" or "document"; empty when the message has no media.
	Type          string
	Filename      string
	URL           string
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	FileLength    uint64
}

var mediaKinds = map[string]whatsmeow.MediaType{
	"image":    whatsmeow.MediaImage,
	"video":    whatsmeow.MediaVideo,
	"audio":    whatsmeow.MediaAudio,
	"document": whatsmeow.MediaDocument,
}

type remoteMedia interface {
	GetURL() string
	GetMediaKey() []byte
	GetFileSHA256() []byte
	GetFileEncSHA256() []byte
	GetFileLength() uint64
}

// MediaOf returns the media of msg. Only documents carry a file name; the others are named after
// sent, in its time zone, so a message delivered again gets the same name.
func MediaOf(msg *waE2E.Message, sent time.Time) Media {
	stamp := sent.Format("20060102_150405")
	var m Media
	var media remoteMedia
	switch {
	case msg.GetImageMessage() != nil:
		m.Type, m.Filename, media = "image", "image_"+stamp+".jpg", msg.GetImageMessage()
	case msg.GetVideoMessage() != nil:
		m.Type, m.Filename, media = "video", "video_"+stamp+".mp4", msg.GetVideoMessage()
	case msg.GetAudioMessage() != nil:
		m.Type, m.Filename, media = "audio", "audio_"+stamp+".ogg", msg.GetAudioMessage()
	case msg.GetDocumentMessage() != nil:
		m.Type, m.Filename, media = "document", msg.GetDocumentMessage().GetFileName(), msg.GetDocumentMessage()
		if m.Filename == "" {
			m.Filename = "document_" + stamp
		}
	default:
		return m
	}
	m.URL, m.MediaKey, m.FileSHA256, m.FileEncSHA256, m.FileLength =
		media.GetURL(), media.GetMediaKey(), media.GetFileSHA256(), media.GetFileEncSHA256(), media.GetFileLength()
	return m
}

// GetDirectPath recovers the direct path from a CDN URL such as
// https://mmg.whatsapp.net/v/t62.7118-24/13812002_698058036224062_3424455886509161511_n.enc?ccb=11-4&oh=...
// The query stays: whatsmeow appends "&hash=..." to the direct path, and the CDN checks oh and oe.
func (m Media) GetDirectPath() string {
	_, pathPart, ok := strings.Cut(m.URL, ".net/")
	if !ok {
		return m.URL
	}
	return "/" + pathPart
}
func (m Media) GetURL() string                    { return m.URL }
func (m Media) GetMediaKey() []byte               { return m.MediaKey }
func (m Media) GetFileLength() uint64             { return m.FileLength }
func (m Media) GetFileSHA256() []byte             { return m.FileSHA256 }
func (m Media) GetFileEncSHA256() []byte          { return m.FileEncSHA256 }
func (m Media) GetMediaType() whatsmeow.MediaType { return mediaKinds[m.Type] }

func ContextInfoField(msg *waE2E.Message) **waE2E.ContextInfo {
	switch {
	case msg == nil:
		return nil
	case msg.ExtendedTextMessage != nil:
		return &msg.ExtendedTextMessage.ContextInfo
	case msg.ImageMessage != nil:
		return &msg.ImageMessage.ContextInfo
	case msg.VideoMessage != nil:
		return &msg.VideoMessage.ContextInfo
	case msg.AudioMessage != nil:
		return &msg.AudioMessage.ContextInfo
	case msg.DocumentMessage != nil:
		return &msg.DocumentMessage.ContextInfo
	}
	return nil
}

// ForwardingScore is how many times the message was already forwarded. WhatsApp labels it
// "Forwarded many times" from 5.
func ForwardingScore(msg *waE2E.Message) uint32 {
	if f := ContextInfoField(msg); f != nil {
		return (*f).GetForwardingScore()
	}
	return 0
}

// IsFallbackName tells a chat name made up for lack of a real one, so a real name replaces it when
// one appears: "Group <id>" for a group, a number (the chat's or the sender's) for a person.
func IsFallbackName(name string, jid types.JID) bool {
	if jid.Server == types.GroupServer {
		return name == "" || name == "Group "+jid.User
	}
	return IsDigits(name)
}

// IsDigits reports whether s has nothing but digits; the empty string has nothing else.
func IsDigits(s string) bool { return strings.Trim(s, "0123456789") == "" }
