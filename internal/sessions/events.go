package sessions

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.mau.fi/whatsmeow/types/events"
)

const eventWriteTimeout = 10 * time.Second

// handler keeps the tenant row in step with the client's connection events and forwards every
// event to Options.OnEvent.
func (m *Manager) handler(tenantID uuid.UUID, client Client) func(any) {
	return func(evt any) {
		ctx, cancel := context.WithTimeout(context.Background(), eventWriteTimeout)
		defer cancel()
		switch v := evt.(type) {
		case *events.PairSuccess:
			m.pairingDone(tenantID, client)
			if _, err := m.pool.Exec(ctx,
				// A pairing by QR learns the number only now.
				"UPDATE tenants SET device_jid = $2, status = 'connected', paired_at = now(), phone = COALESCE(phone, $3) WHERE id = $1",
				tenantID, v.ID.String(), v.ID.User); err != nil {
				m.opts.Log.Error("store paired device", "tenant", tenantID, "err", err)
			}
		case *events.PairError:
			m.opts.Log.Warn("phone refused the pairing", "tenant", tenantID, "err", v.Error)
			m.abandonPairing(tenantID, client, "pair error")
		case *events.Connected:
			m.setStatus(ctx, tenantID, StatusConnected)
		case *events.Disconnected:
			m.setStatus(ctx, tenantID, StatusDisconnected)
		case *events.LoggedOut:
			// The phone unlinked the device: whatsmeow already deleted it from the device store.
			m.mu.Lock()
			if m.clients[tenantID] == client {
				delete(m.clients, tenantID)
			}
			m.mu.Unlock()
			if _, err := m.pool.Exec(ctx,
				"UPDATE tenants SET status = 'logged_out', device_jid = NULL, paired_at = NULL WHERE id = $1",
				tenantID); err != nil {
				m.opts.Log.Error("store logout", "tenant", tenantID, "err", err)
			}
		}
		if m.opts.OnEvent != nil {
			m.opts.OnEvent(tenantID, client, evt)
		}
	}
}

// setStatus records a connection status. It does not overwrite logged_out or pairing with a
// connection event of a client that is not paired yet.
func (m *Manager) setStatus(ctx context.Context, tenantID uuid.UUID, s Status) {
	if _, err := m.pool.Exec(ctx,
		"UPDATE tenants SET status = $2 WHERE id = $1 AND device_jid IS NOT NULL AND status <> 'logged_out'",
		tenantID, string(s)); err != nil {
		m.opts.Log.Error("store session status", "tenant", tenantID, "err", err)
	}
}
