package mcp

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/LeoFalco/hub/internal/bridge"
	"github.com/LeoFalco/hub/internal/oauth"
	"github.com/LeoFalco/hub/packages/bridgeapi"
	"github.com/LeoFalco/hub/packages/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type (
	SendFileArgs struct {
		Recipient     string `json:"recipient"`
		Filename      string `json:"filename"`
		ContentBase64 string `json:"content_base64"`
		Caption       string `json:"caption,omitempty"`
	}
	SendAudioArgs struct {
		Recipient     string `json:"recipient"`
		ContentBase64 string `json:"content_base64"`
	}
)

// result turns the answer of a bridge call into the tools' Result: a failure is reported in it,
// not as a tool error, so the model reads why.
func result(message string, err error) (any, error) {
	if err != nil {
		return Result{Message: err.Error()}, nil
	}
	return Result{Success: true, Message: message}, nil
}

func decodeFile(content string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(content))
	if err != nil {
		return nil, fmt.Errorf("content_base64 is not valid base64: %w", err)
	}
	return data, nil
}

func (t *toolset) addActionTools(s *mcp.Server) {
	const read, send = oauth.ScopeRead, oauth.ScopeSend
	b := t.Bridge

	addTool(s, send, tools.SendMessage, func(c call, a bridgeapi.SendRequest) (any, error) {
		return result(b.SendMessage(c.ctx, c.tenant, bridge.SendRequest{Recipient: a.Recipient, Message: a.Message, ReplyTo: a.ReplyTo, Mentions: a.Mentions}))
	})
	addTool(s, send, tools.Spec[SendFileArgs]{Name: "send_file", Description: fmt.Sprintf(`Send a file such as a picture, video or document via WhatsApp to the specified recipient. For group messages use the JID.
The kind comes from the file name's extension: images (jpg, png, gif, webp) and videos (mp4, mov, avi) are sent as such,
Ogg Opus audio (ogg, opus) as a voice note, anything else as a document. At most %d MiB.

Args:
    `+tools.RecipientArg+`
    filename: The file name, with its extension (e.g. "report.pdf")
    content_base64: The file content, base64 encoded
    caption: Optional text shown with an image, video or document`, bridge.MaxFileSize>>20)},
		func(c call, a SendFileArgs) (any, error) {
			data, err := decodeFile(a.ContentBase64)
			if err != nil {
				return result("", err)
			}
			return result(b.SendFile(c.ctx, c.tenant, bridge.FileRequest{Recipient: a.Recipient, Filename: a.Filename, Data: data, Caption: a.Caption}))
		})
	addTool(s, send, tools.Spec[SendAudioArgs]{Name: "send_audio_message", Description: `Send an Ogg Opus audio file as a WhatsApp voice note to the specified recipient. For group messages use the JID.
Other audio formats are not converted: send them with send_file as a document.

Args:
    ` + tools.RecipientArg + `
    content_base64: The Ogg Opus audio, base64 encoded`},
		func(c call, a SendAudioArgs) (any, error) {
			data, err := decodeFile(a.ContentBase64)
			if err != nil {
				return result("", err)
			}
			return result(b.SendFile(c.ctx, c.tenant, bridge.FileRequest{Recipient: a.Recipient, Filename: "voice.ogg", Data: data}))
		})
	addTool(s, read, tools.Spec[bridgeapi.MessageRef]{Name: "download_media", Description: fmt.Sprintf(`Download the media of a WhatsApp message (at most %d MiB). Images and audio come back as image or audio content,
other files as an embedded resource; the result also has the media type, file name and MIME type.

Args:
    message_id: The ID of the message containing the media
    chat_jid: The JID of the chat containing the message`, bridge.MaxFileSize>>20)}, t.downloadMedia)
	addTool(s, send, tools.MarkChatRead, func(c call, a bridgeapi.ChatRequest) (any, error) {
		return result(b.MarkRead(c.ctx, c.tenant, a.ChatJID))
	})
	addTool(s, send, tools.SendReaction, func(c call, a bridgeapi.ReactRequest) (any, error) {
		return result(b.React(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Emoji))
	})
	addTool(s, send, tools.EditMessage, func(c call, a bridgeapi.EditRequest) (any, error) {
		return result(b.Edit(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Message))
	})
	addTool(s, send, tools.DeleteMessage, func(c call, a bridgeapi.MessageRef) (any, error) {
		return result(b.Delete(c.ctx, c.tenant, a.ChatJID, a.MessageID))
	})
	addTool(s, send, tools.SetTyping, func(c call, a bridgeapi.TypingRequest) (any, error) {
		return result(b.SetTyping(c.ctx, c.tenant, a.ChatJID, a.State))
	})
	addTool(s, read, tools.GetLastSeen, func(c call, a bridgeapi.LastSeenRequest) (any, error) {
		return result(b.LastSeen(c.ctx, c.tenant, a.Recipient))
	})
	addTool(s, send, tools.ForwardMessage, func(c call, a bridgeapi.ForwardRequest) (any, error) {
		return result(b.Forward(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Recipient))
	})
	addTool(s, send, tools.AddGroupParticipants, func(c call, a bridgeapi.GroupAddRequest) (any, error) {
		return result(b.AddGroupParticipants(c.ctx, c.tenant, a.GroupJID, a.Participants))
	})
	addTool(s, send, tools.LeaveGroup, func(c call, a bridgeapi.GroupRequest) (any, error) {
		return result(b.LeaveGroup(c.ctx, c.tenant, a.GroupJID))
	})
	addTool(s, send, tools.SendPoll, func(c call, a bridgeapi.PollRequest) (any, error) {
		return result(b.SendPoll(c.ctx, c.tenant, a.ChatJID, a.Question, a.Options, a.SelectableCount))
	})
	addTool(s, read, tools.GetPollVotes("the session was connected"), func(c call, a bridgeapi.PollVotesRequest) (any, error) {
		if a.ChatJID == "" && a.PollID == "" {
			return result("", fmt.Errorf("chat_jid or poll_id is required"))
		}
		return result(b.PollVotes(c.ctx, c.tenant, a.ChatJID, a.PollID))
	})
	addTool(s, read, tools.GetGroupParticipants, func(c call, a bridgeapi.GroupRequest) (any, error) {
		return result(b.GroupParticipants(c.ctx, c.tenant, a.GroupJID))
	})
	addTool(s, read, tools.CheckNumbers, func(c call, a bridgeapi.CheckNumbersRequest) (any, error) {
		return result(b.CheckNumbers(c.ctx, c.tenant, a.Phones))
	})
	addTool(s, read, tools.RequestChatHistory, func(c call, a bridgeapi.HistoryRequest) (any, error) {
		return result(b.RequestHistory(c.ctx, c.tenant, a.ChatJID, a.Count))
	})
}

func (t *toolset) downloadMedia(c call, a bridgeapi.MessageRef) (any, error) {
	media, err := t.Bridge.DownloadMedia(c.ctx, c.tenant, a.ChatJID, a.MessageID)
	if err != nil {
		return Result{Message: "Failed to download media: " + err.Error()}, nil
	}
	info := DownloadResult{Success: true, Message: "Media downloaded successfully", MediaType: media.MediaType,
		Filename: media.Filename, Mimetype: media.Mimetype, Size: len(media.Data)}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: tools.IndentJSON(info)}}, StructuredContent: map[string]any{"result": info}}
	switch media.MediaType {
	case "image":
		res.Content = append(res.Content, &mcp.ImageContent{Data: media.Data, MIMEType: media.Mimetype})
	case "audio":
		res.Content = append(res.Content, &mcp.AudioContent{Data: media.Data, MIMEType: media.Mimetype})
	default:
		res.Content = append(res.Content, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
			URI: "whatsapp://" + a.ChatJID + "/" + a.MessageID + "/" + media.Filename, MIMEType: media.Mimetype, Blob: media.Data}})
	}
	return res, nil
}
