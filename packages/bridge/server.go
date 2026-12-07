package main

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type SendMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type SendMessageRequest struct {
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	MediaPath string `json:"media_path,omitempty"`
	// ID of a message stored in messages.db, to reply with a quote.
	ReplyTo string `json:"reply_to,omitempty"`
	// Phone numbers or JIDs to mention. The text must contain "@<number>" for the mention to show.
	Mentions []string `json:"mentions,omitempty"`
}

// parseJIDParam validates a JID from a request: a group JID when group is true, otherwise a person's JID.
func parseJIDParam(s string, group bool) (types.JID, error) {
	jid, err := types.ParseJID(s)
	switch {
	case err != nil:
		return jid, err
	case group && jid.Server != types.GroupServer:
		return jid, errors.New("not a group JID")
	case jid.User == "":
		return jid, errors.New("missing user")
	}
	return jid, nil
}

// contactName returns the address book name, or else the name the person chose on WhatsApp.
func contactName(client *bridgeClient, jid types.JID) string {
	c, err := client.Store.Contacts.GetContact(context.Background(), jid)
	if err != nil {
		return ""
	}
	if c.FullName != "" {
		return c.FullName
	}
	return c.PushName
}

// How long after sending WhatsApp still applies an edit and a delete for everyone.
const (
	editWindow   = 15 * time.Minute
	deleteWindow = 60 * time.Hour
)

// ownMessage loads a stored message for an edit or a delete for everyone. WhatsApp applies them only
// from the author, so a message the owner did not send is refused. problem is empty when it can go ahead.
func ownMessage(messageStore *MessageStore, chatJID, id string) (chat types.JID, sentAt time.Time, mediaType string, problem string) {
	var isFromMe, deleted bool
	var media sql.NullString
	if err := messageStore.db.QueryRow(
		"SELECT timestamp, is_from_me, media_type, deleted_at IS NOT NULL FROM messages WHERE id = ? AND chat_jid = ?", id, chatJID,
	).Scan(&sentAt, &isFromMe, &media, &deleted); err != nil {
		return chat, sentAt, "", fmt.Sprintf("message not found: %s", id)
	}
	chat, err := parseJIDParam(chatJID, false)
	switch {
	case err != nil:
		return chat, sentAt, "", fmt.Sprintf("invalid chat_jid: %v", err)
	case !isFromMe:
		return chat, sentAt, "", "only your own messages can be edited or deleted"
	case deleted:
		return chat, sentAt, "", "message was already deleted"
	}
	return chat, sentAt, media.String, ""
}

// writeResult answers in the same format as /api/send.
func writeResult(w http.ResponseWriter, success bool, message string) {
	w.Header().Set("Content-Type", "application/json")
	if !success {
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(SendMessageResponse{Success: success, Message: message})
}

// requireToken refuses a call without the token from store/api_token. Without it, any local process
// (or a web page, through DNS rebinding) could send messages on behalf of the owner.
func requireToken(token string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// loadAPIToken reads store/api_token, or creates a new one that only the owner can read.
func loadAPIToken() (string, error) {
	const path = "store/api_token"
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 32)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	return token, os.WriteFile(path, []byte(token), 0600)
}

type DownloadMediaRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

type DownloadMediaResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Filename string `json:"filename,omitempty"`
	Path     string `json:"path,omitempty"`
}

// phoneFormatting strips what people type around the digits of a phone number.
var phoneFormatting = strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "")

// newRESTHandler builds the API routes behind the token check and the body size limit.
func newRESTHandler(client *bridgeClient, messageStore *MessageStore, token string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/send", func(w http.ResponseWriter, r *http.Request) {
		var req SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		if req.Recipient == "" {
			http.Error(w, "Recipient is required", http.StatusBadRequest)
			return
		}

		if req.Message == "" && req.MediaPath == "" {
			http.Error(w, "Message or media path is required", http.StatusBadRequest)
			return
		}

		success, message := sendWhatsAppMessage(client, messageStore, req.Recipient, req.Message, req.MediaPath, req.ReplyTo, req.Mentions)
		appLog.Infof("Send to %s: success=%t %s", req.Recipient, success, message)
		writeResult(w, success, message)
	})

	// Forwards a message stored in messages.db to another chat, with WhatsApp's "Forwarded" label.
	mux.HandleFunc("POST /api/forward", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MessageID string `json:"message_id"`
			ChatJID   string `json:"chat_jid"`
			Recipient string `json:"recipient"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.MessageID == "" || req.ChatJID == "" || req.Recipient == "" {
			http.Error(w, "POST with message_id, chat_jid and recipient is required", http.StatusBadRequest)
			return
		}
		// Media is downloaded first, so the same deadline as /api/download.
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		success, message := forwardMessage(ctx, client, messageStore, req.MessageID, req.ChatJID, req.Recipient)
		appLog.Infof("Forward %s to %s: success=%t %s", req.MessageID, req.Recipient, success, message)
		writeResult(w, success, message)
	})

	// Reacts to a message stored in messages.db. An empty emoji removes the reaction.
	mux.HandleFunc("POST /api/react", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID   string `json:"chat_jid"`
			MessageID string `json:"message_id"`
			Emoji     string `json:"emoji"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.MessageID == "" {
			http.Error(w, "POST with chat_jid and message_id is required", http.StatusBadRequest)
			return
		}
		var sender string
		var isFromMe bool
		if err := messageStore.db.QueryRow(
			"SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?", req.MessageID, req.ChatJID,
		).Scan(&sender, &isFromMe); err != nil {
			writeResult(w, false, fmt.Sprintf("message not found: %s", req.MessageID))
			return
		}
		chat, err := parseJIDParam(req.ChatJID, false)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		msg := client.BuildReaction(chat, senderJID(client, sender, isFromMe), req.MessageID, req.Emoji)
		if _, err := client.SendMessage(context.Background(), chat, msg); err != nil {
			writeResult(w, false, fmt.Sprintf("error sending reaction: %v", err))
			return
		}
		writeResult(w, true, "reaction sent")
	})

	// Edits the text of a message the owner sent.
	mux.HandleFunc("POST /api/edit", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID   string `json:"chat_jid"`
			MessageID string `json:"message_id"`
			Message   string `json:"message"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.MessageID == "" || req.Message == "" {
			http.Error(w, "POST with chat_jid, message_id and message is required", http.StatusBadRequest)
			return
		}
		chat, sentAt, mediaType, problem := ownMessage(messageStore, req.ChatJID, req.MessageID)
		switch {
		case problem != "":
			writeResult(w, false, problem)
			return
		case mediaType != "":
			writeResult(w, false, "only text messages can be edited")
			return
		case time.Since(sentAt) > editWindow:
			writeResult(w, false, "message is older than 15 minutes and can no longer be edited")
			return
		}
		edit := client.BuildEdit(chat, req.MessageID, &waE2E.Message{Conversation: proto.String(req.Message)})
		if _, err := client.SendMessage(context.Background(), chat, edit); err != nil {
			writeResult(w, false, fmt.Sprintf("error sending edit: %v", err))
			return
		}
		if _, err := messageStore.ApplyEdit([]string{req.ChatJID}, req.MessageID, true, nil, req.Message, time.Now()); err != nil {
			writeResult(w, false, fmt.Sprintf("edited on WhatsApp but failed to save the new text: %v", err))
			return
		}
		writeResult(w, true, "message edited")
	})

	// Deletes a message the owner sent, for everyone in the chat.
	mux.HandleFunc("POST /api/delete", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID   string `json:"chat_jid"`
			MessageID string `json:"message_id"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.MessageID == "" {
			http.Error(w, "POST with chat_jid and message_id is required", http.StatusBadRequest)
			return
		}
		chat, sentAt, _, problem := ownMessage(messageStore, req.ChatJID, req.MessageID)
		switch {
		case problem != "":
			writeResult(w, false, problem)
			return
		case time.Since(sentAt) > deleteWindow:
			// The other phones ignore a later revoke, so sending it would only erase the local copy.
			writeResult(w, false, "message is older than 60 hours and can no longer be deleted for everyone")
			return
		}
		if _, err := client.SendMessage(context.Background(), chat, client.BuildRevoke(chat, types.EmptyJID, req.MessageID)); err != nil {
			writeResult(w, false, fmt.Sprintf("error sending delete: %v", err))
			return
		}
		if _, err := messageStore.ApplyRevoke([]string{req.ChatJID}, req.MessageID, true, nil, time.Now()); err != nil {
			writeResult(w, false, fmt.Sprintf("deleted on WhatsApp but failed to save the deletion: %v", err))
			return
		}
		writeResult(w, true, "message deleted")
	})

	// Marks the chat's unread incoming messages as read (the other people see the blue ticks).
	mux.HandleFunc("POST /api/mark_read", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" {
			http.Error(w, "POST with chat_jid is required", http.StatusBadRequest)
			return
		}
		chat, err := parseJIDParam(req.ChatJID, false)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		rows, err := messageStore.db.Query(
			"SELECT m.id, m.sender, m.timestamp FROM messages m WHERE m.chat_jid = ? AND m.is_from_me = 0 AND m.timestamp > "+unreadSince,
			req.ChatJID,
		)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("database error: %v", err))
			return
		}
		defer rows.Close()
		bySender := map[string][]types.MessageID{}
		// The chat is read up to the newest message marked here, not up to now, so a message that
		// arrives while the receipts are sent stays unread.
		var newest time.Time
		for rows.Next() {
			var id, sender string
			var ts time.Time
			if err := rows.Scan(&id, &sender, &ts); err != nil {
				writeResult(w, false, fmt.Sprintf("database error: %v", err))
				return
			}
			bySender[sender] = append(bySender[sender], id)
			if ts.After(newest) {
				newest = ts
			}
		}
		if err := rows.Err(); err != nil {
			writeResult(w, false, fmt.Sprintf("database error: %v", err))
			return
		}
		rows.Close()

		total := 0
		for sender, ids := range bySender {
			// In a group the receipt needs the sender. In a direct chat it is empty.
			receiptSender := types.EmptyJID
			if chat.Server == types.GroupServer {
				receiptSender = senderJID(client, sender, false)
			}
			if err := client.MarkRead(context.Background(), ids, time.Now(), chat, receiptSender); err != nil {
				writeResult(w, false, fmt.Sprintf("error marking as read: %v", err))
				return
			}
			total += len(ids)
		}
		if total > 0 {
			if err := messageStore.MarkChatRead(req.ChatJID, newest); err != nil {
				writeResult(w, false, fmt.Sprintf("marked %d message(s) on WhatsApp but failed to save read state: %v", total, err))
				return
			}
		}
		writeResult(w, true, fmt.Sprintf("%d message(s) marked as read", total))
	})

	// Shows "typing…" or "recording audio…" in a chat, or stops it with state "paused".
	mux.HandleFunc("POST /api/typing", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
			State   string `json:"state"`
		}
		media := map[string]types.ChatPresenceMedia{"typing": types.ChatPresenceMediaText, "recording": types.ChatPresenceMediaAudio, "paused": ""}
		err := json.NewDecoder(r.Body).Decode(&req)
		if _, known := media[req.State]; err != nil || req.ChatJID == "" || !known {
			http.Error(w, "POST with chat_jid and state (typing, recording or paused) is required", http.StatusBadRequest)
			return
		}
		chat, err := toJID(req.ChatJID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		ctx := context.Background()
		if req.State == "paused" {
			if err := client.SendChatPresence(ctx, chat, types.ChatPresencePaused, ""); err != nil {
				writeResult(w, false, fmt.Sprintf("error stopping typing: %v", err))
				return
			}
			// The account went online for the indicator. Offline again, the phone gets notifications back.
			if err := client.SendPresence(ctx, types.PresenceUnavailable); err != nil {
				writeResult(w, false, fmt.Sprintf("typing stopped but failed to go offline: %v", err))
				return
			}
			writeResult(w, true, "typing stopped")
			return
		}
		// WhatsApp shows a chat state only from an account that is online.
		if err := client.SendPresence(ctx, types.PresenceAvailable); err != nil {
			writeResult(w, false, fmt.Sprintf("error going online: %v", err))
			return
		}
		if err := client.SendChatPresence(ctx, chat, types.ChatPresenceComposing, media[req.State]); err != nil {
			writeResult(w, false, fmt.Sprintf("error showing %s: %v", req.State, err))
			return
		}
		writeResult(w, true, req.State+" shown")
	})

	// Online state and last seen of a contact, as far as the contact's privacy settings allow.
	mux.HandleFunc("POST /api/last_seen", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Recipient string `json:"recipient"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Recipient == "" {
			http.Error(w, "POST with recipient is required", http.StatusBadRequest)
			return
		}
		jid, err := toJID(req.Recipient)
		if err == nil && (jid.User == "" || jid.Server == types.GroupServer) {
			err = errors.New("not a contact")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid recipient: %v", err))
			return
		}
		status, err := lookupPresence(r.Context(), client, jid.ToNonAD())
		if err != nil {
			writeResult(w, false, err.Error())
			return
		}
		writeResult(w, true, status)
	})

	// Adds people to a group. It works only if the session owner is a group admin.
	mux.HandleFunc("POST /api/group_add", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID     string   `json:"group_jid"`
			Participants []string `json:"participants"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" || len(req.Participants) == 0 {
			http.Error(w, "POST with group_jid and participants is required", http.StatusBadRequest)
			return
		}
		group, err := parseJIDParam(req.GroupJID, true)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		jids := make([]types.JID, 0, len(req.Participants))
		for _, p := range req.Participants {
			jid, err := toJID(p)
			if err != nil {
				writeResult(w, false, fmt.Sprintf("invalid participant %s: %v", p, err))
				return
			}
			jids = append(jids, jid)
		}
		result, err := client.UpdateGroupParticipants(context.Background(), group, jids, whatsmeow.ParticipantChangeAdd)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error adding participants: %v", err))
			return
		}
		// Error != 0 per participant: 403 = privacy settings block the add (an invite is needed), 409 = already in the group.
		var failures []string
		for _, p := range result {
			if p.Error != 0 {
				failures = append(failures, fmt.Sprintf("%s (error %d)", p.JID, p.Error))
			}
		}
		if len(failures) > 0 {
			writeResult(w, false, "not added: "+strings.Join(failures, ", "))
			return
		}
		writeResult(w, true, fmt.Sprintf("%d participant(s) added", len(result)))
	})

	// Creates a native poll. selectable_count 0 allows several answers, 1 allows only one.
	mux.HandleFunc("POST /api/poll", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID         string   `json:"chat_jid"`
			Question        string   `json:"question"`
			Options         []string `json:"options"`
			SelectableCount int      `json:"selectable_count"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.Question == "" || len(req.Options) < 2 || len(req.Options) > 12 {
			http.Error(w, "POST with chat_jid, question and 2 to 12 options is required", http.StatusBadRequest)
			return
		}
		chat, err := toJID(req.ChatJID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		resp, err := client.SendMessage(context.Background(), chat, client.BuildPollCreation(req.Question, req.Options, req.SelectableCount))
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error sending poll: %v", err))
			return
		}
		opts, _ := json.Marshal(req.Options)
		if _, err := messageStore.db.Exec("INSERT OR REPLACE INTO polls (id, chat_jid, question, options, created_at) VALUES (?, ?, ?, ?, ?)",
			resp.ID, chat.String(), req.Question, string(opts), resp.Timestamp); err != nil {
			writeResult(w, false, fmt.Sprintf("poll sent (id %s) but not saved, votes will not be readable: %v", resp.ID, err))
			return
		}
		writeResult(w, true, fmt.Sprintf("poll sent (id %s)", resp.ID))
	})

	// Votes of a poll sent by the bridge (the chat's latest poll if poll_id is empty) and, in a group, who has not voted yet.
	mux.HandleFunc("POST /api/poll_votes", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
			PollID  string `json:"poll_id"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || (req.ChatJID == "" && req.PollID == "") {
			http.Error(w, "POST with chat_jid or poll_id is required", http.StatusBadRequest)
			return
		}
		var pollID, chatJID, question string
		err := messageStore.db.QueryRow(`SELECT id, chat_jid, question FROM polls WHERE (? != '' AND id = ?) OR (? = '' AND chat_jid = ?) ORDER BY created_at DESC LIMIT 1`,
			req.PollID, req.PollID, req.PollID, req.ChatJID).Scan(&pollID, &chatJID, &question)
		if err != nil {
			writeResult(w, false, "no poll sent by the bridge was found")
			return
		}
		rows, err := messageStore.db.Query("SELECT voter, voter_alt, options FROM poll_votes WHERE poll_id = ? ORDER BY voted_at", pollID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error reading votes: %v", err))
			return
		}
		defer rows.Close()
		votedBy := map[string]bool{}
		var lines []string
		for rows.Next() {
			var voter, alt, opts string
			rows.Scan(&voter, &alt, &opts)
			hasVote := opts != "null"
			votedBy[voter] = hasVote
			// In a group with LID addressing the voter arrives as a LID, but the address book name is on the phone number.
			if alt == "" {
				if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), types.JID{User: voter, Server: types.HiddenUserServer}); err == nil && !pn.IsEmpty() {
					alt = pn.User
				}
			}
			// An empty key would match every participant without a phone number and hide them from "not voted yet".
			if alt != "" {
				votedBy[alt] = hasVote
			}
			number := voter
			if alt != "" {
				number = alt
			}
			name := contactName(client, types.JID{User: number, Server: types.DefaultUserServer})
			if opts == "null" {
				opts = "(vote withdrawn)"
			}
			lines = append(lines, fmt.Sprintf("%s (%s): %s", name, number, opts))
		}
		output := fmt.Sprintf("%s\npoll %s, %d vote(s)\n%s", question, pollID, len(lines), strings.Join(lines, "\n"))
		if group, err := types.ParseJID(chatJID); err == nil && group.Server == types.GroupServer {
			if info, err := client.GetGroupInfo(context.Background(), group); err == nil {
				var notVoted []string
				for _, p := range info.Participants {
					if votedBy[p.JID.User] || votedBy[p.PhoneNumber.User] || p.JID.User == client.Store.GetLID().User || p.PhoneNumber.User == client.Store.GetJID().User {
						continue
					}
					jid := p.JID
					if !p.PhoneNumber.IsEmpty() {
						jid = p.PhoneNumber
					}
					notVoted = append(notVoted, fmt.Sprintf("%s (%s)", contactName(client, jid), jid.User))
				}
				output += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(notVoted), strings.Join(notVoted, "\n"))
			}
		}
		writeResult(w, true, output)
	})

	// Asks the phone for messages older than the oldest one stored in the chat.
	mux.HandleFunc("POST /api/request_history", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
			Count   int    `json:"count"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" {
			http.Error(w, "POST with chat_jid is required", http.StatusBadRequest)
			return
		}
		chat, err := parseJIDParam(req.ChatJID, false)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		// The count whatsmeow recommends per request.
		if req.Count <= 0 {
			req.Count = 50
		}
		success, message := requestChatHistory(r.Context(), client, messageStore, chat, req.Count)
		writeResult(w, success, message)
	})

	// Lists the members of a group, one per line, with the address book name when there is one.
	mux.HandleFunc("POST /api/group_info", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID string `json:"group_jid"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" {
			http.Error(w, "POST with group_jid is required", http.StatusBadRequest)
			return
		}
		group, err := parseJIDParam(req.GroupJID, true)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		info, err := client.GetGroupInfo(context.Background(), group)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error getting group info: %v", err))
			return
		}
		lines := make([]string, 0, len(info.Participants))
		for _, p := range info.Participants {
			jid := p.JID
			if !p.PhoneNumber.IsEmpty() {
				jid = p.PhoneNumber
			}
			lines = append(lines, fmt.Sprintf("%s (%s)", contactName(client, jid), jid.User))
		}
		writeResult(w, true, fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(lines), strings.Join(lines, "\n")))
	})

	// Reports, one line per number, whether it is on WhatsApp and the JID WhatsApp resolved for it,
	// which can differ from the number typed (for example a Brazilian mobile with or without the ninth digit).
	mux.HandleFunc("POST /api/check_numbers", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Phones []string `json:"phones"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Phones) == 0 {
			http.Error(w, "POST with phones is required", http.StatusBadRequest)
			return
		}
		queries := make([]string, len(req.Phones))
		for i, phone := range req.Phones {
			digits := phoneFormatting.Replace(phone)
			if digits == "" || strings.Trim(digits, "0123456789") != "" {
				writeResult(w, false, fmt.Sprintf("invalid phone number %q: use digits with the country code", phone))
				return
			}
			queries[i] = "+" + digits
		}
		resp, err := client.IsOnWhatsApp(context.Background(), queries)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error checking numbers: %v", err))
			return
		}
		byQuery := make(map[string]types.IsOnWhatsAppResponse, len(resp))
		for _, info := range resp {
			byQuery[strings.TrimPrefix(info.Query, "+")] = info
		}
		lines := make([]string, len(queries))
		for i, q := range queries {
			number := q[1:]
			info, ok := byQuery[number]
			if !ok || !info.IsIn {
				lines[i] = number + ": not on WhatsApp"
				continue
			}
			// With LID addressing the JID is the LID, and the phone number JID comes separately.
			jid := info.PhoneNumber
			if jid.IsEmpty() {
				jid = info.JID
			}
			lines[i] = fmt.Sprintf("%s: on WhatsApp as %s", number, jid)
			if v := info.VerifiedName; v != nil && v.Details.GetVerifiedName() != "" {
				lines[i] += fmt.Sprintf(", business %q (verified level: %s)", v.Details.GetVerifiedName(), v.VerifiedLevel)
			}
		}
		writeResult(w, true, strings.Join(lines, "\n"))
	})

	// Connection state, so the MCP server and the LaunchAgent know whether the bridge is up and logged in.
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{
			"connected": client.IsConnected(),
			"logged_in": client.IsLoggedIn(),
		})
	})

	mux.HandleFunc("POST /api/download", func(w http.ResponseWriter, r *http.Request) {
		var req DownloadMediaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		if req.MessageID == "" || req.ChatJID == "" {
			http.Error(w, "Message ID and Chat JID are required", http.StatusBadRequest)
			return
		}

		// Longer than the Python client timeout (180 s in bridge.py), because after it nobody reads the response.
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		success, mediaType, filename, path, err := downloadMedia(ctx, client, messageStore, req.MessageID, req.ChatJID)

		w.Header().Set("Content-Type", "application/json")

		if !success || err != nil {
			errMsg := "Unknown error"
			if err != nil {
				errMsg = err.Error()
			}

			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(DownloadMediaResponse{
				Success: false,
				Message: fmt.Sprintf("Failed to download media: %s", errMsg),
			})
			return
		}

		json.NewEncoder(w).Encode(DownloadMediaResponse{
			Success:  true,
			Message:  fmt.Sprintf("Successfully downloaded %s media", mediaType),
			Filename: filename,
			Path:     path,
		})
	})

	// Everything requires the token except health, which neither exposes nor sends anything.
	protected := requireToken(token, mux.ServeHTTP)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Requests are small JSON (media goes by file path), so 1 MiB is more than enough.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.URL.Path == "/api/health" {
			mux.ServeHTTP(w, r)
			return
		}
		protected(w, r)
	})
}

// startRESTServer returns only after it binds the port. If the port is in use, the bridge exits
// instead of running without an API. Later Serve errors arrive on serveErr.
func startRESTServer(client *bridgeClient, messageStore *MessageStore, port int, serveErr chan<- error) (*http.Server, error) {
	// Bind the port and load the token before building the handler, so a failure here leaves nothing half done.
	serverAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on %s: %w", serverAddr, err)
	}
	token, err := loadAPIToken()
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("failed to load API token: %w", err)
	}
	appLog.Infof("REST API server listening on %s", serverAddr)

	// No WriteTimeout: media sends and downloads can take minutes and have their own deadlines.
	srv := &http.Server{
		Handler:           newRESTHandler(client, messageStore, token),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	return srv, nil
}
