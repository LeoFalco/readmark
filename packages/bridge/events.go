package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func extractTextContent(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}

	if text := msg.GetConversation(); text != "" {
		return text
	} else if extendedText := msg.GetExtendedTextMessage(); extendedText != nil {
		return extendedText.GetText()
	} else if img := msg.GetImageMessage(); img != nil {
		return img.GetCaption()
	} else if video := msg.GetVideoMessage(); video != nil {
		return video.GetCaption()
	} else if doc := msg.GetDocumentMessage(); doc != nil {
		return doc.GetCaption()
	}

	return ""
}

func extractMediaInfo(msg *waE2E.Message) (mediaType string, filename string, url string, mediaKey []byte, fileSHA256 []byte, fileEncSHA256 []byte, fileLength uint64) {
	if msg == nil {
		return "", "", "", nil, nil, nil, 0
	}

	if img := msg.GetImageMessage(); img != nil {
		return "image", "image_" + time.Now().Format("20060102_150405") + ".jpg",
			img.GetURL(), img.GetMediaKey(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetFileLength()
	}

	if vid := msg.GetVideoMessage(); vid != nil {
		return "video", "video_" + time.Now().Format("20060102_150405") + ".mp4",
			vid.GetURL(), vid.GetMediaKey(), vid.GetFileSHA256(), vid.GetFileEncSHA256(), vid.GetFileLength()
	}

	if aud := msg.GetAudioMessage(); aud != nil {
		return "audio", "audio_" + time.Now().Format("20060102_150405") + ".ogg",
			aud.GetURL(), aud.GetMediaKey(), aud.GetFileSHA256(), aud.GetFileEncSHA256(), aud.GetFileLength()
	}

	if doc := msg.GetDocumentMessage(); doc != nil {
		filename := doc.GetFileName()
		if filename == "" {
			filename = "document_" + time.Now().Format("20060102_150405")
		}
		return "document", filename,
			doc.GetURL(), doc.GetMediaKey(), doc.GetFileSHA256(), doc.GetFileEncSHA256(), doc.GetFileLength()
	}

	return "", "", "", nil, nil, nil, 0
}

// storePollVote stores the decrypted vote. Each new vote carries the full selection and replaces the previous one.
func storePollVote(client *bridgeClient, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	vote, err := client.DecryptPollVote(context.Background(), msg)
	if err != nil {
		logger.Warnf("Failed to decrypt poll vote %s: %v", msg.Info.ID, err)
		return
	}
	pollID := msg.Message.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()
	var options []string
	var raw string
	if messageStore.db.QueryRow("SELECT options FROM polls WHERE id = ?", pollID).Scan(&raw) == nil {
		var names []string
		json.Unmarshal([]byte(raw), &names)
		hashes := whatsmeow.HashPollOptions(names)
		for _, sel := range vote.GetSelectedOptions() {
			for i, h := range hashes {
				if bytes.Equal(sel, h) {
					options = append(options, names[i])
				}
			}
		}
	}
	chosen, _ := json.Marshal(options)
	_, err = messageStore.db.Exec(`INSERT INTO poll_votes (poll_id, voter, voter_alt, options, voted_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (poll_id, voter) DO UPDATE SET options = excluded.options, voted_at = excluded.voted_at WHERE excluded.voted_at >= poll_votes.voted_at`,
		pollID, msg.Info.Sender.User, msg.Info.SenderAlt.User, string(chosen), msg.Info.Timestamp)
	if err != nil {
		logger.Warnf("Failed to store poll vote: %v", err)
		return
	}
	appLog.Infof("[%s] poll vote %s by %s: %s", msg.Info.Timestamp.Format("2006-01-02 15:04:05"), pollID, msg.Info.Sender.User, chosen)
}

// counterpart returns the same account under its other address (the LID of a phone number JID and
// the reverse), or an empty JID when the session does not know the mapping.
func counterpart(client *bridgeClient, jid types.JID) types.JID {
	ctx := context.Background()
	var other types.JID
	switch jid.Server {
	case types.HiddenUserServer:
		other, _ = client.Store.LIDs.GetPNForLID(ctx, jid.ToNonAD())
	case types.DefaultUserServer:
		other, _ = client.Store.LIDs.GetLIDForPN(ctx, jid.ToNonAD())
	}
	return other
}

// applyEditOrRevoke updates the stored message an incoming edit or delete for everyone points to.
// The row may be keyed by phone number or by LID, in the chat and in the sender, depending on how
// WhatsApp addressed the original message, so every known spelling is matched.
func applyEditOrRevoke(client *bridgeClient, messageStore *MessageStore, msg *events.Message, pm *waE2E.ProtocolMessage, logger waLog.Logger) {
	chats := []string{msg.Info.Chat.String()}
	if other := counterpart(client, msg.Info.Chat); !other.IsEmpty() {
		chats = append(chats, other.String())
	}
	var authors []string
	for _, jid := range []types.JID{msg.Info.Sender, msg.Info.SenderAlt, counterpart(client, msg.Info.Sender)} {
		if jid.User != "" {
			authors = append(authors, jid.User)
		}
	}
	at := msg.Info.Timestamp
	if ms := pm.GetTimestampMS(); ms != 0 {
		at = time.UnixMilli(ms)
	}
	targetID := pm.GetKey().GetID()
	var applied bool
	var err error
	if pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		applied, err = messageStore.ApplyEdit(chats, targetID, msg.Info.IsFromMe, authors, extractTextContent(pm.GetEditedMessage()), at)
	} else {
		applied, err = messageStore.ApplyRevoke(chats, targetID, msg.Info.IsFromMe, authors, at)
	}
	if err != nil {
		logger.Warnf("Failed to apply %s of %s: %v", pm.GetType(), targetID, err)
		return
	}
	appLog.Infof("[%s] %s of %s by %s: applied=%t", at.Format("2006-01-02 15:04:05"), pm.GetType(), targetID, msg.Info.Sender.User, applied)
}

func handleMessage(client *bridgeClient, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	// An edit or a delete changes an existing message: it is not a new one and does not move the chat's last message time.
	if pm := msg.Message.GetProtocolMessage(); pm != nil &&
		(pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT || pm.GetType() == waE2E.ProtocolMessage_REVOKE) {
		applyEditOrRevoke(client, messageStore, msg, pm, logger)
		return
	}

	chatJID := msg.Info.Chat.String()
	sender := msg.Info.Sender.User

	name := GetChatName(client, messageStore, msg.Info.Chat, chatJID, nil, sender, logger)

	err := messageStore.StoreChat(chatJID, name, msg.Info.Timestamp)
	if err != nil {
		logger.Warnf("Failed to store chat: %v", err)
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		storePollVote(client, messageStore, msg, logger)
		return
	}

	content := extractTextContent(msg.Message)

	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := extractMediaInfo(msg.Message)

	if content == "" && mediaType == "" {
		return
	}

	err = messageStore.StoreMessage(
		msg.Info.ID,
		chatJID,
		sender,
		content,
		msg.Info.Timestamp,
		msg.Info.IsFromMe,
		mediaType,
		filename,
		url,
		mediaKey,
		fileSHA256,
		fileEncSHA256,
		fileLength,
	)

	if err == nil {
		err = setForwardingScore(messageStore.db, msg.Info.ID, chatJID, forwardingScore(msg.Message))
	}
	if err != nil {
		logger.Warnf("Failed to store message: %v", err)
	} else {
		messageWebhook.send(webhookEvent{
			ID: msg.Info.ID, ChatJID: chatJID, ChatName: name,
			SenderJID: msg.Info.Sender.String(), SenderName: msg.Info.PushName,
			Timestamp: msg.Info.Timestamp, Content: content, IsFromMe: msg.Info.IsFromMe, MediaType: mediaType,
		}, logger)

		timestamp := msg.Info.Timestamp.Format("2006-01-02 15:04:05")
		direction := "←"
		if msg.Info.IsFromMe {
			direction = "→"
		}

		if mediaType != "" {
			appLog.Infof("[%s] %s %s: [%s: %s] %d chars", timestamp, direction, sender, mediaType, filename, len(content))
		} else if content != "" {
			appLog.Infof("[%s] %s %s: %d chars", timestamp, direction, sender, len(content))
		}
	}
}

// groupInfoTried marks the groups whose name was already requested from the network in this run.
var groupInfoTried sync.Map

// GetChatName picks the chat name: the stored one, the one from history sync, the group name from the network, or the contact name.
func GetChatName(client *bridgeClient, messageStore *MessageStore, jid types.JID, chatJID string, conversation *waHistorySync.Conversation, sender string, logger waLog.Logger) string {
	var existingName string
	err := messageStore.db.QueryRow("SELECT name FROM chats WHERE jid = ?", chatJID).Scan(&existingName)
	// Fallback names (the number or "Group <id>") are not reused, so that the real name replaces them when it appears.
	if err == nil && existingName != "" && existingName != jid.User && existingName != sender && existingName != "Group "+jid.User {
		logger.Debugf("Using existing chat name for %s: %s", chatJID, existingName)
		return existingName
	}

	var name string

	if jid.Server == "g.us" {
		logger.Debugf("Getting name for group: %s", chatJID)

		if name = conversation.GetDisplayName(); name == "" {
			name = conversation.GetName()
		}

		// One network lookup per group per run: a group that kept the fallback name does not repeat
		// the lookup on every message, and events.GroupInfo delivers renames.
		if _, tried := groupInfoTried.LoadOrStore(chatJID, true); name == "" && !tried {
			groupInfo, err := client.GetGroupInfo(context.Background(), jid)
			if err == nil && groupInfo.Name != "" {
				name = groupInfo.Name
			}
		}
		if name == "" {
			name = fmt.Sprintf("Group %s", jid.User)
		}

		logger.Debugf("Using group name: %s", name)
	} else {
		logger.Debugf("Getting name for contact: %s", chatJID)

		contact, err := client.Store.Contacts.GetContact(context.Background(), jid)
		if err == nil && contact.FullName != "" {
			name = contact.FullName
		} else if sender != "" {
			name = sender
		} else {
			name = jid.User
		}

		logger.Debugf("Using contact name: %s", name)
	}

	return name
}

func handleHistorySync(client *bridgeClient, messageStore *MessageStore, historySync *events.HistorySync, logger waLog.Logger) {
	logger.Infof("Received history sync event with %d conversations", len(historySync.Data.Conversations))

	syncedCount := 0
	var answered []*historyWaiter
	for _, conversation := range historySync.Data.Conversations {
		if conversation.ID == nil {
			continue
		}

		chatJID := *conversation.ID
		if historySync.Data.GetSyncType() == waHistorySync.HistorySync_ON_DEMAND {
			if w, ok := historyWaiters.Load(chatJID); ok {
				waiter := w.(*historyWaiter)
				chatJID = waiter.chatJID
				answered = append(answered, waiter)
			}
		}

		jid, err := types.ParseJID(chatJID)
		if err != nil {
			logger.Warnf("Failed to parse JID %s: %v", chatJID, err)
			continue
		}

		name := GetChatName(client, messageStore, jid, chatJID, conversation, "", logger)

		messages := conversation.Messages
		if len(messages) > 0 {
			// The chat time is the time of the newest message that has one. The list order is not
			// guaranteed, and a message without a timestamp must not drop the whole conversation.
			var latest uint64
			for _, msg := range messages {
				if msg != nil && msg.Message != nil {
					latest = max(latest, msg.Message.GetMessageTimestamp())
				}
			}
			if latest == 0 {
				continue
			}
			if err := messageStore.StoreChat(chatJID, name, time.Unix(int64(latest), 0)); err != nil {
				logger.Warnf("Failed to store history chat %s: %v", chatJID, err)
				continue
			}

			// One transaction per conversation: one commit instead of one fsync per message. In SQLite a
			// failed INSERT does not roll back the transaction, so the other messages are still stored.
			tx, err := messageStore.db.Begin()
			if err != nil {
				logger.Warnf("Failed to start history transaction for %s: %v", chatJID, err)
				continue
			}
			stored := 0

			for _, msg := range messages {
				if msg == nil || msg.Message == nil {
					continue
				}

				content := extractTextContent(msg.Message.Message)

				var mediaType, filename, url string
				var mediaKey, fileSHA256, fileEncSHA256 []byte
				var fileLength uint64

				if msg.Message.Message != nil {
					mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength = extractMediaInfo(msg.Message.Message)
				}

				if content == "" && mediaType == "" {
					continue
				}

				var sender string
				isFromMe := false
				if msg.Message.Key != nil {
					if msg.Message.Key.FromMe != nil {
						isFromMe = *msg.Message.Key.FromMe
					}
					if !isFromMe && msg.Message.Key.Participant != nil && *msg.Message.Key.Participant != "" {
						sender = *msg.Message.Key.Participant
					} else if isFromMe && client.Store.ID != nil {
						sender = client.Store.ID.User
					} else if !isFromMe {
						sender = jid.User
					}
				} else {
					sender = jid.User
				}

				msgID := ""
				if msg.Message.Key != nil && msg.Message.Key.ID != nil {
					msgID = *msg.Message.Key.ID
				}

				timestamp := time.Time{}
				if ts := msg.Message.GetMessageTimestamp(); ts != 0 {
					timestamp = time.Unix(int64(ts), 0)
				} else {
					continue
				}

				err = storeMessage(
					tx,
					msgID,
					chatJID,
					sender,
					content,
					timestamp,
					isFromMe,
					mediaType,
					filename,
					url,
					mediaKey,
					fileSHA256,
					fileEncSHA256,
					fileLength,
				)
				if err == nil {
					err = setForwardingScore(tx, msgID, chatJID, forwardingScore(msg.Message.Message))
				}
				if err != nil {
					logger.Warnf("Failed to store history message: %v", err)
				} else {
					stored++
				}
			}
			if err := tx.Commit(); err != nil {
				logger.Warnf("Failed to commit history for %s: %v", chatJID, err)
				continue
			}
			syncedCount += stored
		}
	}

	// Only after the commits, so the waiting request counts the stored messages.
	for _, waiter := range answered {
		select {
		case waiter.done <- struct{}{}:
		default:
		}
	}
	logger.Infof("History sync complete. Stored %d messages.", syncedCount)
}
