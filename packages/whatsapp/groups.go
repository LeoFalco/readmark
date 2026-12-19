package whatsapp

import (
	"context"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// GroupClient is the part of *whatsmeow.Client the group actions call.
type GroupClient interface {
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	LeaveGroup(ctx context.Context, jid types.JID) error
	UpdateGroupParticipants(ctx context.Context, jid types.JID, participantChanges []types.JID, action whatsmeow.ParticipantChange) ([]types.GroupParticipant, error)
}

// ParticipantJID is the phone number JID of a group member when WhatsApp gives one, else its LID.
func ParticipantJID(p types.GroupParticipant) types.JID {
	if !p.PhoneNumber.IsEmpty() {
		return p.PhoneNumber
	}
	return p.JID
}

// GroupParticipants lists a group's members: count, then one "name (number)" per line. contactName
// gives the name of a member, empty if unknown.
func GroupParticipants(ctx context.Context, client GroupClient, contactName func(types.JID) string, groupJID string) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	info, err := client.GetGroupInfo(ctx, group)
	if err != nil {
		return "", fmt.Errorf("error getting group info: %w", err)
	}
	lines := make([]string, 0, len(info.Participants))
	for _, p := range info.Participants {
		jid := ParticipantJID(p)
		lines = append(lines, fmt.Sprintf("%s (%s)", contactName(jid), jid.User))
	}
	return fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(lines), strings.Join(lines, "\n")), nil
}

// AddGroupParticipants works only if the session owner is a group admin.
func AddGroupParticipants(ctx context.Context, client GroupClient, groupJID string, participants []string) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	jids := make([]types.JID, 0, len(participants))
	for _, p := range participants {
		jid, err := ToJID(p)
		if err != nil {
			return "", fmt.Errorf("invalid participant %s: %w", p, err)
		}
		jids = append(jids, jid)
	}
	result, err := client.UpdateGroupParticipants(ctx, group, jids, whatsmeow.ParticipantChangeAdd)
	if err != nil {
		return "", fmt.Errorf("error adding participants: %w", err)
	}
	// Error != 0 per participant: 403 = privacy settings block the add (an invite is needed), 409 = already in the group.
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

func LeaveGroup(ctx context.Context, client GroupClient, groupJID string) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	if err := client.LeaveGroup(ctx, group); err != nil {
		return "", fmt.Errorf("error leaving group: %w", err)
	}
	return "left group " + group.String(), nil
}
