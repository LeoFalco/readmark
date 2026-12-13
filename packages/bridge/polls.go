package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type pollRequest struct {
	ChatJID         string   `json:"chat_jid"`
	Question        string   `json:"question"`
	Options         []string `json:"options"`
	SelectableCount int      `json:"selectable_count"`
}

// sendPoll creates a native poll. selectable_count 0 allows several answers, 1 allows only one.
func sendPoll(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req pollRequest) (string, error) {
	chat, err := toJID(req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	resp, err := client.SendMessage(ctx, chat, client.BuildPollCreation(req.Question, req.Options, req.SelectableCount))
	if err != nil {
		return "", fmt.Errorf("error sending poll: %w", err)
	}
	opts, _ := json.Marshal(req.Options)
	if _, err := messageStore.db.Exec("INSERT OR REPLACE INTO polls (id, chat_jid, question, options, created_at) VALUES (?, ?, ?, ?, ?)",
		resp.ID, chat.String(), req.Question, string(opts), resp.Timestamp.Local()); err != nil {
		return "", fmt.Errorf("poll sent (id %s) but not saved, votes will not be readable: %w", resp.ID, err)
	}
	return fmt.Sprintf("poll sent (id %s)", resp.ID), nil
}

// storePollVote stores the decrypted vote. Each new vote carries the full selection and replaces the previous one.
func storePollVote(client *bridgeClient, messageStore *MessageStore, msg *events.Message) {
	vote, err := client.DecryptPollVote(context.Background(), msg)
	if err != nil {
		appLog.Warnf("Failed to decrypt poll vote %s: %v", msg.Info.ID, err)
		return
	}
	pollID := msg.Message.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()
	var options []string
	var raw string
	if messageStore.db.QueryRow("SELECT options FROM polls WHERE id = ?", pollID).Scan(&raw) == nil {
		var names []string
		if err := json.Unmarshal([]byte(raw), &names); err != nil {
			appLog.Warnf("Stored options of poll %s are unreadable, the vote is stored without choices: %v", pollID, err)
		}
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
		pollID, msg.Info.Sender.User, msg.Info.SenderAlt.User, string(chosen), msg.Info.Timestamp.Local())
	if err != nil {
		appLog.Warnf("Failed to store poll vote: %v", err)
		return
	}
	appLog.Infof("[%s] poll vote %s by %s: %s", msg.Info.Timestamp.Format("2006-01-02 15:04:05"), pollID, msg.Info.Sender.User, chosen)
}

type pollVotesRequest struct {
	ChatJID string `json:"chat_jid"`
	PollID  string `json:"poll_id"`
}

// pollVotes lists the votes of a poll sent by the bridge (the chat's latest poll if poll_id is empty)
// and, in a group, who has not voted yet.
func pollVotes(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req pollVotesRequest) (string, error) {
	var pollID, chatJID, question string
	err := messageStore.db.QueryRow(`SELECT id, chat_jid, question FROM polls WHERE (? != '' AND id = ?) OR (? = '' AND chat_jid = ?) ORDER BY created_at DESC LIMIT 1`,
		req.PollID, req.PollID, req.PollID, req.ChatJID).Scan(&pollID, &chatJID, &question)
	if err != nil {
		return "", errors.New("no poll sent by the bridge was found")
	}
	rows, err := messageStore.db.Query("SELECT voter, voter_alt, options FROM poll_votes WHERE poll_id = ? ORDER BY voted_at", pollID)
	if err != nil {
		return "", fmt.Errorf("error reading votes: %w", err)
	}
	defer rows.Close()
	votedBy := map[string]bool{}
	var lines []string
	for rows.Next() {
		var voter, alt, opts string
		if err := rows.Scan(&voter, &alt, &opts); err != nil {
			return "", fmt.Errorf("error reading votes: %w", err)
		}
		hasVote := opts != "null"
		votedBy[voter] = hasVote
		// In a group with LID addressing the voter arrives as a LID, but the address book name is on the phone number.
		if alt == "" {
			alt = counterpart(client, types.JID{User: voter, Server: types.HiddenUserServer}).User
		}
		// An empty key would match every participant without a phone number and hide them from "not voted yet".
		number := voter
		if alt != "" {
			votedBy[alt] = hasVote
			number = alt
		}
		if !hasVote {
			opts = "(vote withdrawn)"
		}
		lines = append(lines, fmt.Sprintf("%s (%s): %s", contactName(client, types.JID{User: number, Server: types.DefaultUserServer}), number, opts))
	}
	output := fmt.Sprintf("%s\npoll %s, %d vote(s)\n%s", question, pollID, len(lines), strings.Join(lines, "\n"))
	if group, err := types.ParseJID(chatJID); err == nil && group.Server == types.GroupServer {
		if info, err := client.GetGroupInfo(ctx, group); err == nil {
			var notVoted []string
			for _, p := range info.Participants {
				if votedBy[p.JID.User] || votedBy[p.PhoneNumber.User] || p.JID.User == client.Store.GetLID().User || p.PhoneNumber.User == client.Store.GetJID().User {
					continue
				}
				jid := participantJID(p)
				notVoted = append(notVoted, fmt.Sprintf("%s (%s)", contactName(client, jid), jid.User))
			}
			output += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(notVoted), strings.Join(notVoted, "\n"))
		}
	}
	return output, nil
}
