package whatsapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// MaxGroupNameLength is the longest group name WhatsApp accepts; a longer one fails with 406.
const MaxGroupNameLength = 25

type GroupClient interface {
	CreateGroup(ctx context.Context, req whatsmeow.ReqCreateGroup) (*types.GroupInfo, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	GetGroupInviteLink(ctx context.Context, jid types.JID, reset bool) (string, error)
	LeaveGroup(ctx context.Context, jid types.JID) error
	SetGroupPhoto(ctx context.Context, jid types.JID, avatar []byte) (string, error)
	SetGroupTopic(ctx context.Context, jid types.JID, previousID, newID, topic string) error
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

func participantJIDs(participants []string) ([]types.JID, error) {
	jids := make([]types.JID, 0, len(participants))
	for _, p := range participants {
		jid, err := ToJID(p)
		if err != nil {
			return nil, fmt.Errorf("invalid participant %s: %w", p, err)
		}
		jids = append(jids, jid)
	}
	return jids, nil
}

// refused lists the participants WhatsApp did not add. Error != 0 per participant: 403 = privacy
// settings block the add (an invite is needed), 409 = already in the group.
func refused(participants []types.GroupParticipant) []string {
	var failures []string
	for _, p := range participants {
		if p.Error != 0 {
			failures = append(failures, fmt.Sprintf("%s (error %d)", p.JID, p.Error))
		}
	}
	return failures
}

// CreateGroup creates a group with the session owner as its admin. A participant WhatsApp refuses
// does not undo the group; the answer names them.
func CreateGroup(ctx context.Context, client GroupClient, name string, participants []string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > MaxGroupNameLength {
		return "", fmt.Errorf("the group name must have 1 to %d characters", MaxGroupNameLength)
	}
	jids, err := participantJIDs(participants)
	if err != nil {
		return "", err
	}
	info, err := client.CreateGroup(ctx, whatsmeow.ReqCreateGroup{Name: name, Participants: jids})
	if err != nil {
		return "", fmt.Errorf("error creating group: %w", err)
	}
	message := fmt.Sprintf("created group %s (%s)", info.Name, info.JID)
	if failures := refused(info.Participants); len(failures) > 0 {
		message += "; not added: " + strings.Join(failures, ", ")
	}
	return message, nil
}

// AddGroupParticipants works only if the session owner is a group admin.
func AddGroupParticipants(ctx context.Context, client GroupClient, groupJID string, participants []string) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	jids, err := participantJIDs(participants)
	if err != nil {
		return "", err
	}
	result, err := client.UpdateGroupParticipants(ctx, group, jids, whatsmeow.ParticipantChangeAdd)
	if err != nil {
		return "", fmt.Errorf("error adding participants: %w", err)
	}
	if failures := refused(result); len(failures) > 0 {
		return "", fmt.Errorf("not added: %s", strings.Join(failures, ", "))
	}
	return fmt.Sprintf("%d participant(s) added", len(result)), nil
}

// GroupInviteLink gives the group's invite link, the way to bring in someone whose privacy settings
// refuse being added. reset revokes the current link first. The owner must be a group admin.
func GroupInviteLink(ctx context.Context, client GroupClient, groupJID string, reset bool) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	link, err := client.GetGroupInviteLink(ctx, group, reset)
	if err != nil {
		return "", fmt.Errorf("error getting invite link: %w", err)
	}
	return link, nil
}

// MaxGroupPhotoBytes bounds the photo sent to WhatsApp, which expects a small square JPEG (640x640).
const MaxGroupPhotoBytes = 1 << 20

// MaxGroupDescriptionLength is the longest group description WhatsApp accepts.
const MaxGroupDescriptionLength = 2048

// SetGroupDescription replaces the group's description; an empty one removes it. The owner must be a
// group admin, unless the group lets everyone edit its info.
func SetGroupDescription(ctx context.Context, client GroupClient, groupJID, description string) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	description = strings.TrimSpace(description)
	if len([]rune(description)) > MaxGroupDescriptionLength {
		return "", fmt.Errorf("the description must have at most %d characters", MaxGroupDescriptionLength)
	}
	if err := client.SetGroupTopic(ctx, group, "", "", description); err != nil {
		return "", fmt.Errorf("error setting group description: %w", err)
	}
	return "description set for group " + group.String(), nil
}

// DecodeGroupPhoto decodes the photo_base64 argument, refusing one far above MaxGroupPhotoBytes
// before decoding it.
func DecodeGroupPhoto(photoBase64 string) ([]byte, error) {
	if base64.StdEncoding.DecodedLen(len(photoBase64)) > MaxGroupPhotoBytes+2 {
		return nil, fmt.Errorf("the photo must have at most %d bytes", MaxGroupPhotoBytes)
	}
	jpeg, err := base64.StdEncoding.DecodeString(photoBase64)
	if err != nil {
		return nil, fmt.Errorf("photo_base64 is not valid base64: %w", err)
	}
	return jpeg, nil
}

// SetGroupPhoto replaces the group's photo with a JPEG. WhatsApp does not resize it: the caller
// sends it square. The owner must be a group admin, unless the group lets everyone edit its info.
func SetGroupPhoto(ctx context.Context, client GroupClient, groupJID string, jpeg []byte) (string, error) {
	group, err := ParseGroupJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("invalid group_jid: %w", err)
	}
	if len(jpeg) > MaxGroupPhotoBytes {
		return "", fmt.Errorf("the photo must have at most %d bytes", MaxGroupPhotoBytes)
	}
	if !bytes.HasPrefix(jpeg, []byte{0xFF, 0xD8, 0xFF}) {
		return "", errors.New("the photo must be a JPEG")
	}
	if _, err := client.SetGroupPhoto(ctx, group, jpeg); err != nil {
		return "", fmt.Errorf("error setting group photo: %w", err)
	}
	return "photo set for group " + group.String(), nil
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
