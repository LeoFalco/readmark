package main

import (
	"context"

	"github.com/LeoFalco/hub/packages/bridgeapi"
	"github.com/LeoFalco/hub/packages/whatsapp"

	"go.mau.fi/whatsmeow/types"
)

func groupInfo(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	names := func(jid types.JID) string { return contactName(client, jid) }
	return whatsapp.GroupParticipants(ctx, client, names, req.GroupJID)
}

func createGroup(ctx context.Context, client *bridgeClient, req bridgeapi.GroupCreateRequest) (string, error) {
	return whatsapp.CreateGroup(ctx, client, req.Name, req.Participants)
}

func addParticipants(ctx context.Context, client *bridgeClient, req bridgeapi.GroupAddRequest) (string, error) {
	return whatsapp.AddGroupParticipants(ctx, client, req.GroupJID, req.Participants)
}

func leaveGroup(ctx context.Context, client *bridgeClient, req bridgeapi.GroupRequest) (string, error) {
	return whatsapp.LeaveGroup(ctx, client, req.GroupJID)
}
