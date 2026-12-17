package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// participantJID is the phone number JID of a group member when WhatsApp gives one, else its LID.
func participantJID(p types.GroupParticipant) types.JID {
	if !p.PhoneNumber.IsEmpty() {
		return p.PhoneNumber
	}
	return p.JID
}

// contactName is the address book name of jid, else the name the person chose on WhatsApp.
func (ss *session) contactName(ctx context.Context, jid types.JID) string {
	c, err := ss.wa.ContactInfo(ctx, jid)
	if err != nil {
		return ""
	}
	if c.FullName != "" {
		return c.FullName
	}
	return c.PushName
}

// GroupParticipants lists a group's members: count, then one "name (number)" per line.
func (s *Service) GroupParticipants(ctx context.Context, tenantID uuid.UUID, groupJID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	group, err := parseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	info, err := ss.wa.GetGroupInfo(ctx, group)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error getting group info: %w", err))
	}
	lines := make([]string, 0, len(info.Participants))
	for _, p := range info.Participants {
		jid := participantJID(p)
		lines = append(lines, fmt.Sprintf("%s (%s)", ss.contactName(ctx, jid), jid.User))
	}
	return fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(lines), strings.Join(lines, "\n")), nil
}

// AddGroupParticipants adds people to a group; the owner must be a group admin.
func (s *Service) AddGroupParticipants(ctx context.Context, tenantID uuid.UUID, groupJID string, participants []string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	group, err := parseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	jids := make([]types.JID, 0, len(participants))
	for _, p := range participants {
		jid, err := toJID(p)
		if err != nil {
			return "", fmt.Errorf("invalid participant %s: %w", p, err)
		}
		jids = append(jids, jid)
	}
	result, err := ss.wa.UpdateGroupParticipants(ctx, group, jids, whatsmeow.ParticipantChangeAdd)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error adding participants: %w", err))
	}
	// Error 403: privacy settings block the add (an invite is needed); 409: already in the group.
	var failures []string
	for _, p := range result {
		if p.Error != 0 {
			failures = append(failures, fmt.Sprintf("%s (error %d)", p.JID, p.Error))
		}
	}
	if len(failures) > 0 {
		return "", fmt.Errorf("not added: %s", strings.Join(failures, ", "))
	}
	return fmt.Sprintf("%d participant(s) added", len(result)), nil
}

// SendPoll sends a native poll and stores it, so the votes can be decoded.
func (s *Service) SendPoll(ctx context.Context, tenantID uuid.UUID, chatJID, question string, options []string, selectable int) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	if question == "" || len(options) < MinPollOptions || len(options) > MaxPollOptions {
		return "", fmt.Errorf("a poll needs a question and %d to %d options", MinPollOptions, MaxPollOptions)
	}
	chat, err := toJID(chatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	resp, err := ss.wa.SendMessage(ctx, chat, ss.wa.BuildPollCreation(question, options, selectable))
	if err != nil {
		return "", ss.explain(fmt.Errorf("error sending poll: %w", err))
	}
	if err := ss.store.StorePoll(ctx, tenantID, store.Poll{ID: resp.ID, ChatJID: chat.String(), Question: question,
		Options: options, CreatedAt: resp.Timestamp}); err != nil {
		return "", fmt.Errorf("poll sent (id %s) but not saved, votes will not be readable: %w", resp.ID, err)
	}
	return fmt.Sprintf("poll sent (id %s)", resp.ID), nil
}

// PollVotes lists the votes of a poll sent through the hub (the chat's latest poll when pollID is
// empty) and, in a group, who has not voted yet.
func (s *Service) PollVotes(ctx context.Context, tenantID uuid.UUID, chatJID, pollID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	poll, err := ss.store.GetPoll(ctx, tenantID, pollID, chatJID)
	if err != nil {
		return "", errors.New("no poll sent through the hub was found")
	}
	votes, err := ss.store.PollVotes(ctx, tenantID, poll.ID)
	if err != nil {
		return "", fmt.Errorf("error reading votes: %w", err)
	}
	votedBy := map[string]bool{}
	var lines []string
	for _, v := range votes {
		hasVote := v.Options != nil
		votedBy[v.Voter] = hasVote
		alt := v.VoterAlt
		// In a group with LID addressing the voter arrives as a LID, but the address book name
		// is on the phone number.
		if alt == "" {
			alt = ss.wa.Counterpart(ctx, types.JID{User: v.Voter, Server: types.HiddenUserServer}).User
		}
		number := v.Voter
		if alt != "" {
			votedBy[alt] = hasVote
			number = alt
		}
		choice := "(vote withdrawn)"
		if hasVote {
			choice = `["` + strings.Join(v.Options, `","`) + `"]`
			if len(v.Options) == 0 {
				choice = "[]"
			}
		}
		lines = append(lines, fmt.Sprintf("%s (%s): %s", ss.contactName(ctx, types.JID{User: number, Server: types.DefaultUserServer}), number, choice))
	}
	output := fmt.Sprintf("%s\npoll %s, %d vote(s)\n%s", poll.Question, poll.ID, len(lines), strings.Join(lines, "\n"))
	if group, err := types.ParseJID(poll.ChatJID); err == nil && group.Server == types.GroupServer {
		if info, err := ss.wa.GetGroupInfo(ctx, group); err == nil {
			own, ownLID := ownJID(ss.wa), ss.wa.OwnLID()
			var notVoted []string
			for _, p := range info.Participants {
				if votedBy[p.JID.User] || votedBy[p.PhoneNumber.User] || p.JID.User == ownLID.User || p.PhoneNumber.User == own.User || p.JID.User == own.User {
					continue
				}
				jid := participantJID(p)
				notVoted = append(notVoted, fmt.Sprintf("%s (%s)", ss.contactName(ctx, jid), jid.User))
			}
			output += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(notVoted), strings.Join(notVoted, "\n"))
		}
	}
	return output, nil
}

// SetTyping shows "typing", "recording" or stops it ("paused") in a chat.
func (s *Service) SetTyping(ctx context.Context, tenantID uuid.UUID, chatJID, state string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	chat, err := toJID(chatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	switch state {
	case TypingPaused:
		if err := ss.wa.SendChatPresence(ctx, chat, types.ChatPresencePaused, ""); err != nil {
			return "", ss.explain(fmt.Errorf("error stopping typing: %w", err))
		}
		// The account went online for the indicator. Offline again, the phone gets notifications back.
		if err := ss.wa.SendPresence(ctx, types.PresenceUnavailable); err != nil {
			return "", ss.explain(fmt.Errorf("typing stopped but failed to go offline: %w", err))
		}
		return "typing stopped", nil
	case TypingText, TypingAudio:
	default:
		return "", fmt.Errorf("state must be one of %s", strings.Join(TypingStates, ", "))
	}
	// WhatsApp shows a chat state only from an account that is online.
	if err := ss.wa.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", ss.explain(fmt.Errorf("error going online: %w", err))
	}
	media := types.ChatPresenceMediaText
	if state == TypingAudio {
		media = types.ChatPresenceMediaAudio
	}
	if err := ss.wa.SendChatPresence(ctx, chat, types.ChatPresenceComposing, media); err != nil {
		return "", ss.explain(fmt.Errorf("error showing %s: %w", state, err))
	}
	return state + " shown", nil
}

type knownPresence struct {
	*events.Presence
	at time.Time
}

func (ss *session) recordPresence(v *events.Presence) {
	key := v.From.ToNonAD().String()
	ss.st.lastPresence.Store(key, knownPresence{v, time.Now()})
	if ch, ok := ss.st.presenceWaiters.Load(key); ok {
		select {
		case ch.(chan struct{}) <- struct{}{}:
		default:
		}
	}
}

// LastSeen reports a contact's online state and last seen, as far as privacy settings allow.
func (s *Service) LastSeen(ctx context.Context, tenantID uuid.UUID, recipient string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	jid, err := toJID(recipient)
	if err == nil && (jid.User == "" || jid.Server == types.GroupServer) {
		err = errors.New("not a contact")
	}
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	jid = jid.ToNonAD()
	keys := []string{jid.String()}
	if other := ss.wa.Counterpart(ctx, jid); !other.IsEmpty() {
		keys = append(keys, other.String())
	}
	ch := make(chan struct{}, 1)
	for _, k := range keys {
		ss.st.presenceWaiters.Store(k, ch)
	}
	defer func() {
		for _, k := range keys {
			ss.st.presenceWaiters.CompareAndDelete(k, ch)
		}
	}()

	// WhatsApp sends presence only to an account that is online. Going offline again afterwards
	// lets the phone get notifications.
	if err := ss.wa.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", ss.explain(fmt.Errorf("error going online: %w", err))
	}
	defer func() {
		if err := ss.wa.SendPresence(context.WithoutCancel(ctx), types.PresenceUnavailable); err != nil {
			ss.log.Warn("go offline after a presence lookup", "tenant", tenantID, "err", err)
		}
	}()
	if err := ss.wa.SubscribePresence(ctx, jid); err != nil {
		return "", ss.explain(fmt.Errorf("error subscribing to presence: %w", err))
	}
	select {
	case <-ch:
	case <-time.After(ss.presenceWait):
	case <-ctx.Done():
	}

	var newest knownPresence
	for _, k := range keys {
		if p, ok := ss.st.lastPresence.Load(k); ok && p.(knownPresence).at.After(newest.at) {
			newest = p.(knownPresence)
		}
	}
	const layout = time.DateTime + " MST"
	switch {
	case newest.Presence == nil:
		return "no presence received: the contact hides it, or WhatsApp did not answer in time", nil
	case !newest.Unavailable:
		return fmt.Sprintf("online (as of %s)", newest.at.UTC().Format(layout)), nil
	case newest.LastSeen.IsZero():
		return fmt.Sprintf("offline, last seen hidden (as of %s)", newest.at.UTC().Format(layout)), nil
	}
	return fmt.Sprintf("offline, last seen %s (as of %s)", newest.LastSeen.UTC().Format(layout), newest.at.UTC().Format(layout)), nil
}
