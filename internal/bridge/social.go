package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeoFalco/readmark/internal/store"
	"github.com/LeoFalco/readmark/packages/whatsapp"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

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

func (s *Service) GroupParticipants(ctx context.Context, tenantID uuid.UUID, groupJID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	names := func(jid types.JID) string { return ss.contactName(ctx, jid) }
	message, err := whatsapp.GroupParticipants(ctx, ss.wa, names, groupJID)
	return message, ss.explain(err)
}

func (s *Service) CreateGroup(ctx context.Context, tenantID uuid.UUID, name string, participants []string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	message, err := whatsapp.CreateGroup(ctx, ss.wa, name, participants)
	return message, ss.explain(err)
}

// AddGroupParticipants adds people to a group; the owner must be a group admin.
func (s *Service) AddGroupParticipants(ctx context.Context, tenantID uuid.UUID, groupJID string, participants []string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	message, err := whatsapp.AddGroupParticipants(ctx, ss.wa, groupJID, participants)
	return message, ss.explain(err)
}

func (s *Service) GroupInviteLink(ctx context.Context, tenantID uuid.UUID, groupJID string, reset bool) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	link, err := whatsapp.GroupInviteLink(ctx, ss.wa, groupJID, reset)
	return link, ss.explain(err)
}

func (s *Service) SetGroupPhoto(ctx context.Context, tenantID uuid.UUID, groupJID, photoBase64 string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	jpeg, err := whatsapp.DecodeGroupPhoto(photoBase64)
	if err != nil {
		return "", badInput("%w", err)
	}
	message, err := whatsapp.SetGroupPhoto(ctx, ss.wa, groupJID, jpeg)
	return message, ss.explain(err)
}

func (s *Service) SetGroupDescription(ctx context.Context, tenantID uuid.UUID, groupJID, description string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	message, err := whatsapp.SetGroupDescription(ctx, ss.wa, groupJID, description)
	return message, ss.explain(err)
}

// SetGroupPhotoFromUpload sets the group photo from an image Upload of the same tenant. Readmark
// keeps only WhatsApp's reference to the file, so the photo is downloaded back from WhatsApp.
func (s *Service) SetGroupPhotoFromUpload(ctx context.Context, tenantID uuid.UUID, groupJID string, up Upload) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	image := up.message("").GetImageMessage()
	if image == nil || up.mimeType != "image/jpeg" {
		return "", badInput("the upload must be a JPEG image (.jpg or .jpeg)")
	}
	jpeg, err := ss.wa.Download(ctx, image)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error downloading the uploaded photo: %w", err))
	}
	message, err := whatsapp.SetGroupPhoto(ctx, ss.wa, groupJID, jpeg)
	return message, ss.explain(err)
}

func (s *Service) LeaveGroup(ctx context.Context, tenantID uuid.UUID, groupJID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	message, err := whatsapp.LeaveGroup(ctx, ss.wa, groupJID)
	return message, ss.explain(err)
}

// SendPoll sends a native poll and stores it, so the votes can be decoded.
func (s *Service) SendPoll(ctx context.Context, tenantID uuid.UUID, chatJID, question string, options []string, selectable int) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	if question == "" || len(options) < whatsapp.MinPollOptions || len(options) > whatsapp.MaxPollOptions {
		return "", fmt.Errorf("a poll needs a question and %d to %d options", whatsapp.MinPollOptions, whatsapp.MaxPollOptions)
	}
	chat, err := whatsapp.ToJID(chatJID)
	if err != nil {
		return "", badInput("invalid chat_jid: %w", err)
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

func (s *Service) PollVotes(ctx context.Context, tenantID uuid.UUID, chatJID, pollID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	poll, err := ss.store.GetPoll(ctx, tenantID, pollID, chatJID)
	if err != nil {
		return "", errors.New("no poll sent through Readmark was found")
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
				jid := whatsapp.ParticipantJID(p)
				notVoted = append(notVoted, fmt.Sprintf("%s (%s)", ss.contactName(ctx, jid), jid.User))
			}
			output += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(notVoted), strings.Join(notVoted, "\n"))
		}
	}
	return output, nil
}

func (s *Service) SetTyping(ctx context.Context, tenantID uuid.UUID, chatJID, state string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	chat, err := whatsapp.ToJID(chatJID)
	if err != nil {
		return "", badInput("invalid chat_jid: %w", err)
	}
	switch state {
	case whatsapp.TypingPaused:
		if err := ss.wa.SendChatPresence(ctx, chat, types.ChatPresencePaused, ""); err != nil {
			return "", ss.explain(fmt.Errorf("error stopping typing: %w", err))
		}
		// The account went online for the indicator. Offline again, the phone gets notifications back.
		if err := ss.wa.SendPresence(ctx, types.PresenceUnavailable); err != nil {
			return "", ss.explain(fmt.Errorf("typing stopped but failed to go offline: %w", err))
		}
		return "typing stopped", nil
	case whatsapp.TypingText, whatsapp.TypingAudio:
	default:
		return "", fmt.Errorf("state must be one of %s", strings.Join(whatsapp.TypingStates, ", "))
	}
	// WhatsApp shows a chat state only from an account that is online.
	if err := ss.wa.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", ss.explain(fmt.Errorf("error going online: %w", err))
	}
	media := types.ChatPresenceMediaText
	if state == whatsapp.TypingAudio {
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
	jid, err := whatsapp.ToJID(recipient)
	if err == nil && (jid.User == "" || jid.Server == types.GroupServer) {
		err = errors.New("not a contact")
	}
	if err != nil {
		return "", badInput("invalid recipient: %w", err)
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
	case <-time.After(presenceWait):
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
