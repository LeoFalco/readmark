// Package sessions runs one WhatsApp (whatsmeow) client per tenant: pairing with a phone code,
// status, logout, and reconnecting the paired tenants on boot.
package sessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Status is a tenant's session state, stored in tenants.status.
type Status string

const (
	StatusUnpaired     Status = "unpaired"
	StatusPairing      Status = "pairing"
	StatusConnected    Status = "connected"
	StatusDisconnected Status = "disconnected"
	StatusLoggedOut    Status = "logged_out"
)

var (
	// ErrCapacity is returned by Pair when the beta's paired and pairing tenants are at the limit.
	ErrCapacity = errors.New("sessions: no free session slot")
	// ErrInvalidPhone is returned by Pair for a phone that is not 8 to 15 digits.
	ErrInvalidPhone = errors.New("sessions: invalid phone number")
	// ErrAlreadyPaired is returned by Pair for a tenant that has a device; it must log out first.
	ErrAlreadyPaired = errors.New("sessions: tenant already paired")
	// ErrTenantNotFound is returned for an unknown tenant.
	ErrTenantNotFound = errors.New("sessions: tenant not found")
)

// Options configure a Manager.
type Options struct {
	// MaxTenants caps the tenants that are paired or pairing (HUB_MAX_TENANTS). Default 20.
	MaxTenants int
	// ClientDisplayName is what the phone shows for the linked device; WhatsApp accepts only
	// "Browser (OS)" forms. Default "Chrome (Linux)".
	ClientDisplayName string
	// QRWait bounds the wait for the connection to be ready to pair after Connect. Default 20s.
	QRWait time.Duration
	// OnEvent, when set, receives every whatsmeow event of every tenant (the bridge hooks in here).
	OnEvent func(tenantID uuid.UUID, evt any)
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// Manager owns the clients of all tenants.
type Manager struct {
	pool    *pgxpool.Pool
	factory ClientFactory
	opts    Options

	mu      sync.Mutex
	clients map[uuid.UUID]Client
}

// NewManager returns a Manager whose tenant rows are in pool.
func NewManager(pool *pgxpool.Pool, factory ClientFactory, opts Options) *Manager {
	if opts.MaxTenants <= 0 {
		opts.MaxTenants = 20
	}
	if opts.ClientDisplayName == "" {
		opts.ClientDisplayName = "Chrome (Linux)"
	}
	if opts.QRWait <= 0 {
		opts.QRWait = 20 * time.Second
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Manager{pool: pool, factory: factory, opts: opts, clients: map[uuid.UUID]Client{}}
}

// NormalizePhone strips spaces, dashes, dots, parentheses and a leading + and checks that what
// remains is an international number of 8 to 15 digits.
func NormalizePhone(phone string) (string, error) {
	out := make([]byte, 0, len(phone))
	for i := 0; i < len(phone); i++ {
		c := phone[i]
		switch {
		case c >= '0' && c <= '9':
			out = append(out, c)
		case c == ' ' || c == '-' || c == '.' || c == '(' || c == ')':
		case c == '+' && len(out) == 0:
		default:
			return "", ErrInvalidPhone
		}
	}
	if len(out) < 8 || len(out) > 15 || out[0] == '0' {
		return "", ErrInvalidPhone
	}
	return string(out), nil
}

// Client returns the running client of a tenant.
func (m *Manager) Client(tenantID uuid.UUID) (Client, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[tenantID]
	return c, ok
}

// Pair starts pairing the tenant's session with phone and returns the 8 character code to type on
// the phone. The tenant's status becomes pairing; the PairSuccess event later stores the device.
func (m *Manager) Pair(ctx context.Context, tenantID uuid.UUID, phone string) (string, error) {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return "", err
	}
	previous, err := m.reserve(ctx, tenantID, phone)
	if err != nil {
		return "", err
	}

	code, err := m.startPairing(ctx, tenantID, phone)
	if err != nil {
		// Give the slot back.
		if _, uerr := m.pool.Exec(context.WithoutCancel(ctx),
			"UPDATE tenants SET status = $2 WHERE id = $1 AND status = 'pairing'", tenantID, string(previous)); uerr != nil {
			m.opts.Log.Error("restore tenant status", "tenant", tenantID, "err", uerr)
		}
		return "", err
	}
	return code, nil
}

// reserve checks the capacity and marks the tenant as pairing in one transaction, serialized by an
// advisory lock so two pairings cannot both take the last slot. It returns the previous status.
func (m *Manager) reserve(ctx context.Context, tenantID uuid.UUID, phone string) (Status, error) {
	var previous Status
	err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('hub_sessions_capacity'))"); err != nil {
			return err
		}
		var prev string
		var paired bool
		err := tx.QueryRow(ctx, "SELECT status, device_jid IS NOT NULL FROM tenants WHERE id = $1 FOR UPDATE",
			tenantID).Scan(&prev, &paired)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTenantNotFound
		}
		if err != nil {
			return err
		}
		if paired {
			return ErrAlreadyPaired
		}
		previous = Status(prev)

		var used int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM tenants WHERE id <> $1
			 AND (status IN ('pairing', 'connected', 'disconnected') OR device_jid IS NOT NULL)`,
			tenantID).Scan(&used); err != nil {
			return err
		}
		if used >= m.opts.MaxTenants {
			return ErrCapacity
		}
		_, err = tx.Exec(ctx, "UPDATE tenants SET status = 'pairing', phone = $2 WHERE id = $1", tenantID, phone)
		return err
	})
	if err != nil && !errors.Is(err, ErrCapacity) && !errors.Is(err, ErrTenantNotFound) && !errors.Is(err, ErrAlreadyPaired) {
		return "", fmt.Errorf("sessions: reserve slot: %w", err)
	}
	return previous, err
}

func (m *Manager) startPairing(ctx context.Context, tenantID uuid.UUID, phone string) (string, error) {
	m.stop(tenantID)

	client, err := m.factory.NewClient(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("sessions: new client: %w", err)
	}
	// The connection is ready for PairPhone once the server sends the first QR event.
	ready := make(chan struct{})
	var once sync.Once
	client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.QR); ok {
			once.Do(func() { close(ready) })
		}
	})
	client.AddEventHandler(m.handler(tenantID, client))

	if err := client.Connect(); err != nil {
		return "", fmt.Errorf("sessions: connect: %w", err)
	}
	select {
	case <-ready:
	case <-time.After(m.opts.QRWait):
		client.Disconnect()
		return "", errors.New("sessions: timed out waiting for the connection to pair")
	case <-ctx.Done():
		client.Disconnect()
		return "", ctx.Err()
	}

	code, err := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, m.opts.ClientDisplayName)
	if err != nil {
		client.Disconnect()
		return "", fmt.Errorf("sessions: pair phone: %w", err)
	}
	m.mu.Lock()
	m.clients[tenantID] = client
	m.mu.Unlock()
	return code, nil
}

// Status returns the tenant's session status.
func (m *Manager) Status(ctx context.Context, tenantID uuid.UUID) (Status, error) {
	var s string
	err := m.pool.QueryRow(ctx, "SELECT status FROM tenants WHERE id = $1", tenantID).Scan(&s)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrTenantNotFound
	}
	if err != nil {
		return "", fmt.Errorf("sessions: status: %w", err)
	}
	return Status(s), nil
}

// Logout unlinks the tenant's device from the phone, stops its client and forgets the device.
func (m *Manager) Logout(ctx context.Context, tenantID uuid.UUID) error {
	m.mu.Lock()
	client, ok := m.clients[tenantID]
	delete(m.clients, tenantID)
	m.mu.Unlock()

	if ok {
		var err error
		if client.DeviceID() != nil {
			err = client.Logout(ctx)
		}
		client.Disconnect()
		if err != nil {
			m.opts.Log.Warn("whatsapp logout failed; forgetting the device anyway", "tenant", tenantID, "err", err)
		}
	}
	tag, err := m.pool.Exec(ctx,
		"UPDATE tenants SET status = 'logged_out', device_jid = NULL, paired_at = NULL WHERE id = $1", tenantID)
	if err != nil {
		return fmt.Errorf("sessions: logout: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTenantNotFound
	}
	return nil
}

// StartAll connects every tenant with a stored device. A tenant that fails to start is marked
// disconnected and logged; StartAll returns how many started and fails only when it cannot list
// the tenants.
func (m *Manager) StartAll(ctx context.Context) (int, error) {
	rows, err := m.pool.Query(ctx,
		"SELECT id, device_jid FROM tenants WHERE device_jid IS NOT NULL AND status <> 'logged_out'")
	if err != nil {
		return 0, fmt.Errorf("sessions: list paired tenants: %w", err)
	}
	type paired struct {
		id  uuid.UUID
		jid string
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (paired, error) {
		var p paired
		return p, row.Scan(&p.id, &p.jid)
	})
	if err != nil {
		return 0, fmt.Errorf("sessions: list paired tenants: %w", err)
	}

	started := 0
	for _, p := range list {
		if err := m.start(ctx, p.id, p.jid); err != nil {
			m.opts.Log.Error("start session", "tenant", p.id, "err", err)
			m.setStatus(ctx, p.id, StatusDisconnected)
			continue
		}
		started++
	}
	return started, nil
}

func (m *Manager) start(ctx context.Context, tenantID uuid.UUID, deviceJID string) error {
	jid, err := types.ParseJID(deviceJID)
	if err != nil {
		return fmt.Errorf("parse device jid: %w", err)
	}
	m.stop(tenantID)
	client, err := m.factory.NewClient(ctx, &jid)
	if err != nil {
		return err
	}
	client.AddEventHandler(m.handler(tenantID, client))
	if err := client.Connect(); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	m.mu.Lock()
	m.clients[tenantID] = client
	m.mu.Unlock()
	return nil
}

// stop disconnects and forgets a tenant's running client, if any.
func (m *Manager) stop(tenantID uuid.UUID) {
	m.mu.Lock()
	client, ok := m.clients[tenantID]
	delete(m.clients, tenantID)
	m.mu.Unlock()
	if ok {
		client.Disconnect()
	}
}

// Close disconnects every client.
func (m *Manager) Close() {
	m.mu.Lock()
	clients := m.clients
	m.clients = map[uuid.UUID]Client{}
	m.mu.Unlock()
	for _, c := range clients {
		c.Disconnect()
	}
}
