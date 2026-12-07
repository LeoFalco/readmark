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

// Extract text content from a message
func extractTextContent(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}

	// Try to get text content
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

// Extract media info from a message
func extractMediaInfo(msg *waE2E.Message) (mediaType string, filename string, url string, mediaKey []byte, fileSHA256 []byte, fileEncSHA256 []byte, fileLength uint64) {
	if msg == nil {
		return "", "", "", nil, nil, nil, 0
	}

	// Check for image message
	if img := msg.GetImageMessage(); img != nil {
		return "image", "image_" + time.Now().Format("20060102_150405") + ".jpg",
			img.GetURL(), img.GetMediaKey(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetFileLength()
	}

	// Check for video message
	if vid := msg.GetVideoMessage(); vid != nil {
		return "video", "video_" + time.Now().Format("20060102_150405") + ".mp4",
			vid.GetURL(), vid.GetMediaKey(), vid.GetFileSHA256(), vid.GetFileEncSHA256(), vid.GetFileLength()
	}

	// Check for audio message
	if aud := msg.GetAudioMessage(); aud != nil {
		return "audio", "audio_" + time.Now().Format("20060102_150405") + ".ogg",
			aud.GetURL(), aud.GetMediaKey(), aud.GetFileSHA256(), aud.GetFileEncSHA256(), aud.GetFileLength()
	}

	// Check for document message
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

// storePollVote grava o voto decifrado; cada voto novo traz a seleção inteira e substitui o anterior.
func storePollVote(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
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

// Handle regular incoming messages with media support
func handleMessage(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	// Save message to database
	chatJID := msg.Info.Chat.String()
	sender := msg.Info.Sender.User

	// Get appropriate chat name (pass nil for conversation since we don't have one for regular messages)
	name := GetChatName(client, messageStore, msg.Info.Chat, chatJID, nil, sender, logger)

	// Update chat in database with the message timestamp (keeps last message time updated)
	err := messageStore.StoreChat(chatJID, name, msg.Info.Timestamp)
	if err != nil {
		logger.Warnf("Failed to store chat: %v", err)
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		storePollVote(client, messageStore, msg, logger)
		return
	}

	// Extract text content
	content := extractTextContent(msg.Message)

	// Extract media info
	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := extractMediaInfo(msg.Message)

	// Skip if there's no content and no media
	if content == "" && mediaType == "" {
		return
	}

	// Store message in database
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

	if err != nil {
		logger.Warnf("Failed to store message: %v", err)
	} else {
		// Log message reception
		timestamp := msg.Info.Timestamp.Format("2006-01-02 15:04:05")
		direction := "←"
		if msg.Info.IsFromMe {
			direction = "→"
		}

		// Log based on message type
		if mediaType != "" {
			appLog.Infof("[%s] %s %s: [%s: %s] %d chars", timestamp, direction, sender, mediaType, filename, len(content))
		} else if content != "" {
			appLog.Infof("[%s] %s %s: %d chars", timestamp, direction, sender, len(content))
		}
	}
}

// GetChatName determines the appropriate name for a chat based on JID and other info
// groupInfoTried marca os grupos cujo nome já foi pedido à rede nesta execução.
var groupInfoTried sync.Map

func GetChatName(client *whatsmeow.Client, messageStore *MessageStore, jid types.JID, chatJID string, conversation *waHistorySync.Conversation, sender string, logger waLog.Logger) string {
	// First, check if chat already exists in database with a name
	var existingName string
	err := messageStore.db.QueryRow("SELECT name FROM chats WHERE jid = ?", chatJID).Scan(&existingName)
	// Nomes de fallback (número ou "Group <id>") não são reaproveitados, para que o nome real entre quando aparecer.
	if err == nil && existingName != "" && existingName != jid.User && existingName != sender && existingName != "Group "+jid.User {
		// Chat exists with a name, use that
		logger.Debugf("Using existing chat name for %s: %s", chatJID, existingName)
		return existingName
	}

	// Need to determine chat name
	var name string

	if jid.Server == "g.us" {
		// This is a group chat
		logger.Debugf("Getting name for group: %s", chatJID)

		// Use conversation data if provided (from history sync)
		if name = conversation.GetDisplayName(); name == "" {
			name = conversation.GetName()
		}

		// Uma consulta à rede por grupo e por execução: um grupo que ficou com o nome de
		// reserva não refaz a consulta a cada mensagem, e o events.GroupInfo traz renomeações.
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
		// This is an individual contact
		logger.Debugf("Getting name for contact: %s", chatJID)

		// Just use contact info (full name)
		contact, err := client.Store.Contacts.GetContact(context.Background(), jid)
		if err == nil && contact.FullName != "" {
			name = contact.FullName
		} else if sender != "" {
			// Fallback to sender
			name = sender
		} else {
			// Last fallback to JID
			name = jid.User
		}

		logger.Debugf("Using contact name: %s", name)
	}

	return name
}

// Handle history sync events
func handleHistorySync(client *whatsmeow.Client, messageStore *MessageStore, historySync *events.HistorySync, logger waLog.Logger) {
	logger.Infof("Received history sync event with %d conversations", len(historySync.Data.Conversations))

	syncedCount := 0
	for _, conversation := range historySync.Data.Conversations {
		// Parse JID from the conversation
		if conversation.ID == nil {
			continue
		}

		chatJID := *conversation.ID

		// Try to parse the JID
		jid, err := types.ParseJID(chatJID)
		if err != nil {
			logger.Warnf("Failed to parse JID %s: %v", chatJID, err)
			continue
		}

		// Get appropriate chat name by passing the history sync conversation directly
		name := GetChatName(client, messageStore, jid, chatJID, conversation, "", logger)

		// Process messages
		messages := conversation.Messages
		if len(messages) > 0 {
			// O horário do chat é o da mensagem mais recente que tem horário. A ordem da lista não é
			// garantida, e uma mensagem sem horário não pode descartar a conversa inteira.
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

			// Uma transação por conversa: um commit em vez de um fsync por mensagem. No SQLite um
			// INSERT que falha não desfaz a transação, então as demais mensagens continuam valendo.
			tx, err := messageStore.db.Begin()
			if err != nil {
				logger.Warnf("Failed to start history transaction for %s: %v", chatJID, err)
				continue
			}
			stored := 0

			// Store messages
			for _, msg := range messages {
				if msg == nil || msg.Message == nil {
					continue
				}

				content := extractTextContent(msg.Message.Message)

				// Extract media info
				var mediaType, filename, url string
				var mediaKey, fileSHA256, fileEncSHA256 []byte
				var fileLength uint64

				if msg.Message.Message != nil {
					mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength = extractMediaInfo(msg.Message.Message)
				}

				// Skip messages with no content and no media
				if content == "" && mediaType == "" {
					continue
				}

				// Determine sender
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

				// Store message
				msgID := ""
				if msg.Message.Key != nil && msg.Message.Key.ID != nil {
					msgID = *msg.Message.Key.ID
				}

				// Get message timestamp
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

	logger.Infof("History sync complete. Stored %d messages.", syncedCount)
}
