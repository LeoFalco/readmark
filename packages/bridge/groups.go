package main

import (
	"context"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"github.com/LeoFalco/readmark/packages/whatsapp"

	"go.mau.fi/whatsmeow/types"
)

func groupInfo(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	names := func(jid types.JID) string { return contactName(client, jid) }
	return whatsapp.GroupParticipants(ctx, client, names, req.GroupJID)
}

func createGroup(ctx context.Context, client *bridgeClient, req bridgeapi.GroupCreateRequest) (string, error) {
	return whatsapp.CreateGroup(ctx, client, req.Name, req.Participants)
}

func inviteLink(ctx context.Context, client *bridgeClient, req bridgeapi.GroupInviteRequest) (string, error) {
	return whatsapp.GroupInviteLink(ctx, client, req.GroupJID, req.Reset)
}

func setPhoto(ctx context.Context, client *bridgeClient, req bridgeapi.GroupPhotoRequest) (string, error) {
	jpeg, err := whatsapp.DecodeGroupPhoto(req.PhotoBase64)
	if err != nil {
		return "", err
	}
	return whatsapp.SetGroupPhoto(ctx, client, req.GroupJID, jpeg)
}

func setDescription(ctx context.Context, client *bridgeClient, req bridgeapi.GroupDescriptionRequest) (string, error) {
	return whatsapp.SetGroupDescription(ctx, client, req.GroupJID, req.Description)
}

func addParticipants(ctx context.Context, client *bridgeClient, req bridgeapi.GroupAddRequest) (string, error) {
	return whatsapp.AddGroupParticipants(ctx, client, req.GroupJID, req.Participants)
}

func leaveGroup(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	return whatsapp.LeaveGroup(ctx, client, req.GroupJID)
}
