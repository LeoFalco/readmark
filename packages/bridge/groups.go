package main

import (
	"context"
	"fmt"
	"strings"

	"whatsapp-mcp/bridgeapi"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// participantJID is the phone number JID of a group member when WhatsApp gives one, else its LID.
func participantJID(p types.GroupParticipant) types.JID {
	if !p.PhoneNumber.IsEmpty() {
		return p.PhoneNumber
	}
	return p.JID
}

func groupInfo(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	group, err := parseGroupJID(req.GroupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	info, err := client.GetGroupInfo(ctx, group)
	if err != nil {
		return "", fmt.Errorf("error getting group info: %w", err)
	}
	lines := make([]string, 0, len(info.Participants))
	for _, p := range info.Participants {
		jid := participantJID(p)
		lines = append(lines, fmt.Sprintf("%s (%s)", contactName(client, jid), jid.User))
	}
	return fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(lines), strings.Join(lines, "\n")), nil
}

// Adding people works only if the session owner is a group admin.
func addParticipants(ctx context.Context, client *bridgeClient, req bridgeapi.GroupAddRequest) (string, error) {
	group, err := parseGroupJID(req.GroupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	jids := make([]types.JID, 0, len(req.Participants))
	for _, p := range req.Participants {
		jid, err := toJID(p)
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

func leaveGroup(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	group, err := parseGroupJID(req.GroupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	if err := client.LeaveGroup(ctx, group); err != nil {
		return "", fmt.Errorf("error leaving group: %w", err)
	}
	return "left group " + group.String(), nil
}
