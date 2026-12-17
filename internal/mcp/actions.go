package mcp

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/LeoFalco/hub/internal/bridge"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type (
	SendArgs struct {
		Recipient string   `json:"recipient"`
		Message   string   `json:"message"`
		ReplyTo   string   `json:"reply_to,omitempty"`
		Mentions  []string `json:"mentions,omitempty"`
	}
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
	MessageRef struct {
		MessageID string `json:"message_id"`
		ChatJID   string `json:"chat_jid"`
	}
	ChatArgs struct {
		ChatJID string `json:"chat_jid"`
	}
	ReactArgs struct {
		ChatJID   string `json:"chat_jid"`
		MessageID string `json:"message_id"`
		Emoji     string `json:"emoji"`
	}
	EditArgs struct {
		ChatJID   string `json:"chat_jid"`
		MessageID string `json:"message_id"`
		Message   string `json:"message"`
	}
	TypingArgs struct {
		ChatJID string `json:"chat_jid"`
		State   string `json:"state,omitempty"`
	}
	RecipientArgs struct {
		Recipient string `json:"recipient"`
	}
	ForwardArgs struct {
		ChatJID   string `json:"chat_jid"`
		MessageID string `json:"message_id"`
		Recipient string `json:"recipient"`
	}
	GroupArgs struct {
		GroupJID string `json:"group_jid"`
	}
	GroupAddArgs struct {
		GroupJID     string   `json:"group_jid"`
		Participants []string `json:"participants"`
	}
	PollArgs struct {
		ChatJID         string   `json:"chat_jid"`
		Question        string   `json:"question"`
		Options         []string `json:"options"`
		SelectableCount int      `json:"selectable_count,omitempty"`
	}
	PollVotesArgs struct {
		ChatJID string `json:"chat_jid,omitempty"`
		PollID  string `json:"poll_id,omitempty"`
	}
	HistoryArgs struct {
		ChatJID string `json:"chat_jid"`
		Count   int    `json:"count,omitempty"`
	}
	CheckNumbersArgs struct {
		Phones []string `json:"phones"`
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

func (t *tools) addActionTools(s *mcp.Server) {
	send := func(name, description string) def { return def{s, ScopeSend, name, description} }
	read := func(name, description string) def { return def{s, ScopeRead, name, description} }
	b := t.Bridge
	const recipientArg = `recipient: The recipient - either a phone number with country code but no + or other symbols,
             or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")`

	addTool(send("send_message", `Send a WhatsApp message to a person or group. For group chats use the JID.

Args:
    `+recipientArg+`
    message: The message text to send
    reply_to: Optional message ID (from list_messages) to reply quoting it
    mentions: Optional phone numbers or JIDs to mention; the text must contain "@<number>" for each`),
		func(c call, a SendArgs) (any, error) {
			return result(b.SendMessage(c.ctx, c.tenant, bridge.SendRequest{Recipient: a.Recipient, Message: a.Message, ReplyTo: a.ReplyTo, Mentions: a.Mentions}))
		})
	addTool(send("send_file", fmt.Sprintf(`Send a file such as a picture, video or document via WhatsApp to the specified recipient. For group messages use the JID.
The kind comes from the file name's extension: images (jpg, png, gif, webp) and videos (mp4, mov, avi) are sent as such,
Ogg Opus audio (ogg, opus) as a voice note, anything else as a document. At most %d MiB.

Args:
    `+recipientArg+`
    filename: The file name, with its extension (e.g. "report.pdf")
    content_base64: The file content, base64 encoded
    caption: Optional text shown with an image, video or document`, bridge.MaxFileSize>>20)),
		func(c call, a SendFileArgs) (any, error) {
			data, err := decodeFile(a.ContentBase64)
			if err != nil {
				return result("", err)
			}
			return result(b.SendFile(c.ctx, c.tenant, bridge.FileRequest{Recipient: a.Recipient, Filename: a.Filename, Data: data, Caption: a.Caption}))
		})
	addTool(send("send_audio_message", `Send an Ogg Opus audio file as a WhatsApp voice note to the specified recipient. For group messages use the JID.
Other audio formats are not converted: send them with send_file as a document.

Args:
    `+recipientArg+`
    content_base64: The Ogg Opus audio, base64 encoded`),
		func(c call, a SendAudioArgs) (any, error) {
			data, err := decodeFile(a.ContentBase64)
			if err != nil {
				return result("", err)
			}
			return result(b.SendFile(c.ctx, c.tenant, bridge.FileRequest{Recipient: a.Recipient, Filename: "voice.ogg", Data: data}))
		})
	addTool(read("download_media", fmt.Sprintf(`Download the media of a WhatsApp message (at most %d MiB). Images and audio come back as image or audio content,
other files as an embedded resource; the result also has the media type, file name and MIME type.

Args:
    message_id: The ID of the message containing the media
    chat_jid: The JID of the chat containing the message`, bridge.MaxFileSize>>20)), t.downloadMedia)
	addTool(send("mark_chat_read", `Mark the unread incoming messages of a chat as read. Senders will see the blue ticks.

Args:
    chat_jid: The JID of the chat (from list_unread_chats or list_chats)`),
		func(c call, a ChatArgs) (any, error) { return result(b.MarkRead(c.ctx, c.tenant, a.ChatJID)) })
	addTool(send("send_reaction", `React to a message with an emoji. An empty emoji removes the reaction.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    emoji: A single emoji, e.g. "👍", or "" to remove`),
		func(c call, a ReactArgs) (any, error) {
			return result(b.React(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Emoji))
		})
	addTool(send("edit_message", fmt.Sprintf(`Replace the text of a text message you sent, up to %.0f minutes after sending it.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)
    message: The new text`, bridge.EditWindow.Minutes())),
		func(c call, a EditArgs) (any, error) {
			return result(b.Edit(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Message))
		})
	addTool(send("delete_message", fmt.Sprintf(`Delete a message you sent for everyone in the chat, up to %.0f hours after sending it. It cannot be undone.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)`, bridge.DeleteWindow.Hours())),
		func(c call, a MessageRef) (any, error) {
			return result(b.Delete(c.ctx, c.tenant, a.ChatJID, a.MessageID))
		})
	addTool(send("set_typing", fmt.Sprintf(`Show "typing…" or "recording audio…" in a chat while working out a reply, or stop it.
WhatsApp hides the indicator by itself after a while, or when a message is sent; call again to keep it.
Always finish with state %q: until then the account shows as online and the phone gets no notifications.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    state: %q, %q (audio) or %q to stop`, bridge.TypingPaused, bridge.TypingText, bridge.TypingAudio, bridge.TypingPaused)),
		func(c call, a TypingArgs) (any, error) {
			return result(b.SetTyping(c.ctx, c.tenant, a.ChatJID, a.State))
		},
		defaults(map[string]any{"state": bridge.TypingText}), enum("state", bridge.TypingStates...))
	addTool(read("get_last_seen", `Tell whether a contact is online now and, if not, when they were last seen.
The contact's privacy settings (or yours) may hide the last seen; then the answer says so.
Takes a few seconds, and shows your account as online for that time.

Args:
    recipient: Phone number with country code (no + or symbols) or the contact JID`),
		func(c call, a RecipientArgs) (any, error) { return result(b.LastSeen(c.ctx, c.tenant, a.Recipient)) })
	addTool(send("forward_message", `Forward a text, image, video, audio or document message to another chat, shown with WhatsApp's "Forwarded" label.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    recipient: A phone number with country code but no + or other symbols, or a JID (group JIDs end with @g.us)`),
		func(c call, a ForwardArgs) (any, error) {
			return result(b.Forward(c.ctx, c.tenant, a.ChatJID, a.MessageID, a.Recipient))
		})
	addTool(send("add_group_participants", `Add people to a WhatsApp group. Requires being an admin of the group.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    participants: Phone numbers with country code (no + or symbols) or contact JIDs`),
		func(c call, a GroupAddArgs) (any, error) {
			return result(b.AddGroupParticipants(c.ctx, c.tenant, a.GroupJID, a.Participants))
		})
	addTool(send("send_poll", fmt.Sprintf(`Send a native WhatsApp poll to a chat or group.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    question: The poll question
    options: %d to %d answer options
    selectable_count: How many options each person may pick; 1 = single choice, 0 = any number`, bridge.MinPollOptions, bridge.MaxPollOptions)),
		func(c call, a PollArgs) (any, error) {
			return result(b.SendPoll(c.ctx, c.tenant, a.ChatJID, a.Question, a.Options, a.SelectableCount))
		}, defaults(map[string]any{"selectable_count": 1}))
	addTool(read("get_poll_votes", `Show who voted what in a poll sent with send_poll and, in groups, who has not voted yet.
Only votes received while the session was connected are known.

Args:
    chat_jid: The chat JID; uses the latest poll sent there when poll_id is empty
    poll_id: The poll message ID returned by send_poll`),
		func(c call, a PollVotesArgs) (any, error) {
			if a.ChatJID == "" && a.PollID == "" {
				return result("", fmt.Errorf("chat_jid or poll_id is required"))
			}
			return result(b.PollVotes(c.ctx, c.tenant, a.ChatJID, a.PollID))
		}, defaults(map[string]any{"chat_jid": "", "poll_id": ""}))
	addTool(read("get_group_participants", `List the members of a WhatsApp group: count, then one "name (number)" per line.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`),
		func(c call, a GroupArgs) (any, error) {
			return result(b.GroupParticipants(c.ctx, c.tenant, a.GroupJID))
		})
	addTool(read("check_whatsapp_numbers", `Check whether phone numbers are on WhatsApp, one line per number.

A registered number comes with the JID WhatsApp resolved for it, which can differ from the number
given (for example a Brazilian mobile with or without the ninth digit); send to that JID. Business
accounts also show their verified name.

Args:
    phones: Phone numbers with the country code, e.g. ["5511999990000"]`),
		func(c call, a CheckNumbersArgs) (any, error) {
			return result(b.CheckNumbers(c.ctx, c.tenant, a.Phones))
		})
	addTool(read("request_chat_history", fmt.Sprintf(`Ask the phone for messages older than the oldest one stored for a chat, then read them with list_messages.
The phone must be online. Waits up to %.0f s for the answer and reports how many older messages were stored.
Call again to go further back.

Args:
    chat_jid: The JID of the chat (from list_chats); the chat needs at least one stored message
    count: How many older messages to ask for (default %d)`, bridge.HistoryAnswerTimeout.Seconds(), bridge.DefaultHistoryCount)),
		func(c call, a HistoryArgs) (any, error) {
			return result(b.RequestHistory(c.ctx, c.tenant, a.ChatJID, a.Count))
		}, defaults(map[string]any{"count": bridge.DefaultHistoryCount}))
}

func (t *tools) downloadMedia(c call, a MessageRef) (any, error) {
	media, err := t.Bridge.DownloadMedia(c.ctx, c.tenant, a.ChatJID, a.MessageID)
	if err != nil {
		return Result{Message: "Failed to download media: " + err.Error()}, nil
	}
	info := DownloadResult{Success: true, Message: "Media downloaded successfully", MediaType: media.MediaType,
		Filename: media.Filename, Mimetype: media.Mimetype, Size: len(media.Data)}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: indentJSON(info)}}, StructuredContent: map[string]any{"result": info}}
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
