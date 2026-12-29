package whatsapp

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

const group = "120@g.us"

var errOffline = errors.New("offline")

// fakeGroups answers every call with its fields.
type fakeGroups struct {
	info        *types.GroupInfo
	changed     []types.GroupParticipant
	left        types.JID
	createdWith whatsmeow.ReqCreateGroup
	reset       bool
	photo       []byte
	topic       string
	err         error
}

func (f *fakeGroups) GetGroupInviteLink(_ context.Context, jid types.JID, reset bool) (string, error) {
	f.reset = reset
	return "https://chat.whatsapp.com/" + jid.User, f.err
}

func (f *fakeGroups) SetGroupTopic(_ context.Context, _ types.JID, _, _, topic string) error {
	f.topic = topic
	return f.err
}

func (f *fakeGroups) SetGroupPhoto(_ context.Context, _ types.JID, avatar []byte) (string, error) {
	f.photo = avatar
	return "photo-id", f.err
}

func (f *fakeGroups) CreateGroup(_ context.Context, req whatsmeow.ReqCreateGroup) (*types.GroupInfo, error) {
	f.createdWith = req
	return f.info, f.err
}

func (f *fakeGroups) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	return f.info, f.err
}

func (f *fakeGroups) LeaveGroup(_ context.Context, jid types.JID) error {
	f.left = jid
	return f.err
}

func (f *fakeGroups) UpdateGroupParticipants(context.Context, types.JID, []types.JID, whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	return f.changed, f.err
}

func TestGroupActions(t *testing.T) {
	ctx := context.Background()
	ana := types.NewJID("5511001", types.DefaultUserServer)
	lid := types.NewJID("905", types.HiddenUserServer)
	names := func(jid types.JID) string {
		if jid == ana {
			return "Ana"
		}
		return ""
	}
	client := &fakeGroups{
		info: &types.GroupInfo{GroupName: types.GroupName{Name: "Team"}, Participants: []types.GroupParticipant{{JID: lid, PhoneNumber: ana}, {JID: lid}}},
	}
	list := func(jid string) (string, error) { return GroupParticipants(ctx, client, names, jid) }
	add := func(jid string) (string, error) { return AddGroupParticipants(ctx, client, jid, []string{"5511001"}) }
	leave := func(jid string) (string, error) { return LeaveGroup(ctx, client, jid) }
	invite := func(jid string) (string, error) { return GroupInviteLink(ctx, client, jid, true) }
	describe := func(jid string) (string, error) { return SetGroupDescription(ctx, client, jid, " Our team ") }
	photo := func(jid string) (string, error) { return SetGroupPhoto(ctx, client, jid, []byte("\xff\xd8\xff\x00")) }

	for _, c := range []struct {
		name    string
		run     func(string) (string, error)
		changed []types.GroupParticipant
		want    string
	}{
		{"list", list, nil, "Team: 2 participant(s)\nAna (5511001)\n (905)"},
		{"add", add, []types.GroupParticipant{{JID: ana}}, "1 participant(s) added"},
		{"leave", leave, nil, "left group " + group},
		{"invite", invite, nil, "https://chat.whatsapp.com/120"},
		{"photo", photo, nil, "photo set for group " + group},
		{"description", describe, nil, "description set for group " + group},
	} {
		t.Run(c.name, func(t *testing.T) {
			client.changed, client.err = c.changed, nil
			if got, err := c.run(group); err != nil || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
			if _, err := c.run("5511001@s.whatsapp.net"); err == nil {
				t.Error("a JID that is not a group was accepted")
			}
			// Callers recognize a lost connection by the wrapped error.
			client.err = errOffline
			if _, err := c.run(group); !errors.Is(err, errOffline) {
				t.Errorf("error %v does not wrap the client's", err)
			}
		})
	}
	if client.left.String() != group {
		t.Errorf("left %s", client.left)
	}
	if !client.reset || string(client.photo) != "\xff\xd8\xff\x00" || client.topic != "Our team" {
		t.Errorf("reset %v, photo %x, topic %q", client.reset, client.photo, client.topic)
	}
	client.err = nil
	if _, err := SetGroupDescription(ctx, client, group, strings.Repeat("é", MaxGroupDescriptionLength+1)); err == nil {
		t.Error("a description above the limit was accepted")
	}

	client.changed, client.err = []types.GroupParticipant{{JID: ana, Error: 403}}, nil
	if _, err := add(group); err == nil || err.Error() != "not added: 5511001@s.whatsapp.net (error 403)" {
		t.Errorf("refused participant: %v", err)
	}
	if _, err := AddGroupParticipants(ctx, client, group, []string{"+55 11"}); err == nil {
		t.Error("an invalid participant was accepted")
	}
}

func TestCreateGroup(t *testing.T) {
	ctx := context.Background()
	ana := types.NewJID("5511001", types.DefaultUserServer)
	bia := types.NewJID("5511002", types.DefaultUserServer)
	client := &fakeGroups{info: &types.GroupInfo{JID: types.NewJID("120", types.GroupServer), GroupName: types.GroupName{Name: "Team"},
		Participants: []types.GroupParticipant{{JID: ana}, {JID: bia, Error: 403}}}}

	got, err := CreateGroup(ctx, client, "  Team ", []string{"5511001", "5511002"})
	if err != nil || got != "created group Team ("+group+"); not added: 5511002@s.whatsapp.net (error 403)" {
		t.Errorf("got %q, %v", got, err)
	}
	if req := client.createdWith; req.Name != "Team" || len(req.Participants) != 2 || req.Participants[0] != ana {
		t.Errorf("request = %+v", req)
	}

	client.info.Participants = []types.GroupParticipant{{JID: ana}}
	if got, err := CreateGroup(ctx, client, "Team", []string{"5511001"}); err != nil || got != "created group Team ("+group+")" {
		t.Errorf("got %q, %v", got, err)
	}

	for _, name := range []string{"", "   ", "abcdefghijklmnopqrstuvwxyz"} {
		if _, err := CreateGroup(ctx, client, name, []string{"5511001"}); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
	if _, err := CreateGroup(ctx, client, strings.Repeat("é", MaxGroupNameLength), []string{"5511001"}); err != nil {
		t.Errorf("a 25 character name with accents was refused: %v", err)
	}
	if _, err := CreateGroup(ctx, client, "Team", []string{"+55 11"}); err == nil {
		t.Error("an invalid participant was accepted")
	}
	client.err = errOffline
	if _, err := CreateGroup(ctx, client, "Team", []string{"5511001"}); !errors.Is(err, errOffline) {
		t.Errorf("error %v does not wrap the client's", err)
	}
}

func TestSetGroupPhotoRefusesBadPhotos(t *testing.T) {
	ctx := context.Background()
	client := &fakeGroups{}
	tooBig := base64.StdEncoding.EncodeToString(append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, MaxGroupPhotoBytes)...))
	for name, photo := range map[string]string{
		"not base64": "not base64!",
		"png":        base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n")),
		"too big":    tooBig,
	} {
		jpeg, err := DecodeGroupPhoto(photo)
		if err == nil {
			_, err = SetGroupPhoto(ctx, client, group, jpeg)
		}
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if client.photo != nil {
		t.Error("a refused photo reached WhatsApp")
	}
}

func TestJIDs(t *testing.T) {
	for in, want := range map[string]string{"5511001": "5511001@s.whatsapp.net", group: group, "905@lid": "905@lid"} {
		if jid, err := ToJID(in); err != nil || jid.String() != want {
			t.Errorf("ToJID(%q) = %s, %v", in, jid, err)
		}
	}
	for _, in := range []string{"", "+5511001", "Ana"} {
		if _, err := ToJID(in); err == nil {
			t.Errorf("ToJID(%q) was accepted", in)
		}
	}
	if _, err := ParseChatJID("@s.whatsapp.net"); err == nil {
		t.Error("a chat without a user was accepted")
	}
}
