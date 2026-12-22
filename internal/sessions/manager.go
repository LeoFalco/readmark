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
	// ErrAlreadyPairing is returned by Pair while another Pair call of the same tenant runs.
	ErrAlreadyPairing = errors.New("sessions: a pairing of this tenant is already starting")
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
	// PairTimeout is how long a pairing code waits to be typed on the phone. After it the client
	// is dropped and the tenant goes back to unpaired, freeing the slot. Default 3 minutes.
	PairTimeout time.Duration
	// OnEvent, when set, receives every whatsmeow event of every tenant with the client that
	// emitted it (the bridge hooks in here).
	OnEvent func(tenantID uuid.UUID, client Client, evt any)
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// pairing is a tenant's pairing in this process: starting (client nil) or waiting for the phone.
type pairing struct {
	client Client
	timer  *time.Timer
	// paired is set when PairSuccess arrives before Pair stored the client.
	paired bool
	// qr is the last batch of QR codes WhatsApp sent for a pairing by QR, received at qrAt.
	qr   []string
	qrAt time.Time
}

// Manager owns the clients of all tenants.
type Manager struct {
	pool    *pgxpool.Pool
	factory ClientFactory
	opts    Options

	mu       sync.Mutex
	clients  map[uuid.UUID]Client
	pairings map[uuid.UUID]*pairing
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
	if opts.PairTimeout <= 0 {
		opts.PairTimeout = 3 * time.Minute
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Manager{pool: pool, factory: factory, opts: opts,
		clients: map[uuid.UUID]Client{}, pairings: map[uuid.UUID]*pairing{}}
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
// A code not used within Options.PairTimeout expires and the tenant goes back to unpaired. Calling
// Pair again after it returned replaces the earlier pairing; calling it while another call of the
// same tenant runs returns ErrAlreadyPairing.
func (m *Manager) Pair(ctx context.Context, tenantID uuid.UUID, phone string) (string, error) {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return "", err
	}
	return m.begin(ctx, tenantID, phone)
}

// PairQR starts pairing the tenant's session by QR code: QR then returns the code to show. The
// slot, the timeout and the replacement of an earlier pairing work as in Pair.
func (m *Manager) PairQR(ctx context.Context, tenantID uuid.UUID) error {
	_, err := m.begin(ctx, tenantID, "")
	return err
}

// QR returns the QR code the phone should scan now, or "" when the tenant has no pairing by QR
// (none started, it finished, or its codes ran out). WhatsApp sends the codes in a batch: the
// first is valid for 60 seconds and each of the others for 20.
func (m *Manager) QR(tenantID uuid.UUID) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pairings[tenantID]
	if p == nil || len(p.qr) == 0 {
		return ""
	}
	i := 0
	if d := time.Since(p.qrAt); d > time.Minute {
		i = 1 + int((d-time.Minute)/(20*time.Second))
	}
	if i >= len(p.qr) {
		return ""
	}
	return p.qr[i]
}

// begin runs a pairing: by code for phone, by QR when phone is empty.
func (m *Manager) begin(ctx context.Context, tenantID uuid.UUID, phone string) (string, error) {
	m.mu.Lock()
	old := m.pairings[tenantID]
	if old != nil && old.client == nil && !old.paired {
		m.mu.Unlock()
		return "", ErrAlreadyPairing
	}
	if old != nil && old.timer != nil {
		old.timer.Stop()
	}
	p := &pairing{}
	m.pairings[tenantID] = p
	m.mu.Unlock()

	code, err := m.pair(ctx, tenantID, phone, p)
	if err != nil {
		m.mu.Lock()
		if m.pairings[tenantID] == p {
			delete(m.pairings, tenantID)
		}
		m.mu.Unlock()
		return "", err
	}
	return code, nil
}

func (m *Manager) pair(ctx context.Context, tenantID uuid.UUID, phone string, p *pairing) (string, error) {
	previous, err := m.reserve(ctx, tenantID, phone)
	if err != nil {
		return "", err
	}
	code, err := m.startPairing(ctx, tenantID, phone, p)
	if err != nil {
		// Give the slot back, with the number the tenant had before. A previous "pairing" belonged
		// to the pairing this call replaced, whose client is gone now: it becomes unpaired, or the
		// slot would stay taken with nothing to free it.
		restore := previous.status
		if restore == StatusPairing {
			restore = StatusUnpaired
		}
		if _, uerr := m.pool.Exec(context.WithoutCancel(ctx),
			"UPDATE tenants SET status = $2, phone = $3 WHERE id = $1 AND status = 'pairing'",
			tenantID, string(restore), previous.phone); uerr != nil {
			m.opts.Log.Error("restore tenant status", "tenant", tenantID, "err", uerr)
		}
		return "", err
	}
	return code, nil
}

type tenantState struct {
	status Status
	phone  *string
}

// reserve checks the capacity and marks the tenant as pairing in one transaction, serialized by an
// advisory lock so two pairings cannot both take the last slot. It returns the previous state.
func (m *Manager) reserve(ctx context.Context, tenantID uuid.UUID, phone string) (tenantState, error) {
	var previous tenantState
	err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('hub_sessions_capacity'))"); err != nil {
			return err
		}
		var prev string
		var paired bool
		err := tx.QueryRow(ctx, "SELECT status, phone, device_jid IS NOT NULL FROM tenants WHERE id = $1 FOR UPDATE",
			tenantID).Scan(&prev, &previous.phone, &paired)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTenantNotFound
		}
		if err != nil {
			return err
		}
		if paired {
			return ErrAlreadyPaired
		}
		previous.status = Status(prev)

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
		_, err = tx.Exec(ctx, "UPDATE tenants SET status = 'pairing', phone = NULLIF($2, '') WHERE id = $1", tenantID, phone)
		return err
	})
	if err != nil && !errors.Is(err, ErrCapacity) && !errors.Is(err, ErrTenantNotFound) && !errors.Is(err, ErrAlreadyPaired) {
		return previous, fmt.Errorf("sessions: reserve slot: %w", err)
	}
	return previous, err
}

func (m *Manager) startPairing(ctx context.Context, tenantID uuid.UUID, phone string, p *pairing) (string, error) {
	m.stop(tenantID)

	client, err := m.factory.NewClient(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("sessions: new client: %w", err)
	}
	// The connection is ready for PairPhone once the server sends the first QR event.
	ready := make(chan struct{})
	var once sync.Once
	client.AddEventHandler(func(evt any) {
		if qr, ok := evt.(*events.QR); ok {
			if phone == "" {
				m.mu.Lock()
				p.qr, p.qrAt = qr.Codes, time.Now()
				m.mu.Unlock()
			}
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

	var code string
	if phone != "" {
		code, err = client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, m.opts.ClientDisplayName)
		if err != nil {
			client.Disconnect()
			return "", fmt.Errorf("sessions: pair phone: %w", err)
		}
	}
	m.mu.Lock()
	m.clients[tenantID] = client
	p.client = client
	if p.paired {
		delete(m.pairings, tenantID)
	} else {
		p.timer = time.AfterFunc(m.opts.PairTimeout, func() { m.abandonPairing(tenantID, client, "pairing code expired") })
	}
	m.mu.Unlock()
	return code, nil
}

// pairingDone forgets the tenant's pairing of client after PairSuccess.
func (m *Manager) pairingDone(tenantID uuid.UUID, client Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pairings[tenantID]
	switch {
	case p == nil:
	case p.client == client:
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(m.pairings, tenantID)
	case p.client == nil:
		p.paired = true
	}
}

// abandonPairing drops a pairing client that did not pair (the code expired or the phone refused
// it) and puts the tenant back to unpaired, which frees its slot.
func (m *Manager) abandonPairing(tenantID uuid.UUID, client Client, reason string) {
	m.mu.Lock()
	p := m.pairings[tenantID]
	if p == nil || p.client != client {
		m.mu.Unlock()
		return
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	delete(m.pairings, tenantID)
	if m.clients[tenantID] == client {
		delete(m.clients, tenantID)
	}
	m.mu.Unlock()

	// Not from the event handler's goroutine: whatsmeow's Disconnect waits for it.
	go client.Disconnect()
	ctx, cancel := context.WithTimeout(context.Background(), eventWriteTimeout)
	defer cancel()
	if _, err := m.pool.Exec(ctx,
		"UPDATE tenants SET status = 'unpaired' WHERE id = $1 AND status = 'pairing' AND device_jid IS NULL",
		tenantID); err != nil {
		m.opts.Log.Error("reset abandoned pairing", "tenant", tenantID, "err", err)
	}
	m.opts.Log.Info("pairing abandoned", "tenant", tenantID, "reason", reason)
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

// Logout unlinks the tenant's device from the phone, stops its client and forgets the device,
// deleting its keys from the device store even when no client runs.
func (m *Manager) Logout(ctx context.Context, tenantID uuid.UUID) error {
	m.mu.Lock()
	client, ok := m.clients[tenantID]
	delete(m.clients, tenantID)
	if p := m.pairings[tenantID]; p != nil {
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(m.pairings, tenantID)
	}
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

	var device *string
	err := m.pool.QueryRow(ctx,
		`UPDATE tenants t SET status = 'logged_out', device_jid = NULL, paired_at = NULL
		 FROM (SELECT id, device_jid FROM tenants WHERE id = $1 FOR UPDATE) old
		 WHERE t.id = old.id RETURNING old.device_jid`, tenantID).Scan(&device)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTenantNotFound
	}
	if err != nil {
		return fmt.Errorf("sessions: logout: %w", err)
	}
	if device != nil {
		jid, err := types.ParseJID(*device)
		if err != nil {
			return fmt.Errorf("sessions: logout: parse device jid: %w", err)
		}
		if err := m.factory.DeleteDevice(ctx, jid); err != nil {
			return fmt.Errorf("sessions: logout: %w", err)
		}
	}
	return nil
}

// StartAll connects every tenant with a stored device. A tenant that fails to start is marked
// disconnected and logged; one whose device is gone from the device store goes back to unpaired.
// StartAll returns how many started and fails only when it cannot list the tenants.
func (m *Manager) StartAll(ctx context.Context) (int, error) {
	// A tenant left in "pairing" by an earlier process (restart while a code was pending) has no
	// client that could finish the pairing; give its slot back.
	m.mu.Lock()
	live := make([]uuid.UUID, 0, len(m.pairings))
	for id := range m.pairings {
		live = append(live, id)
	}
	m.mu.Unlock()
	if _, err := m.pool.Exec(ctx,
		"UPDATE tenants SET status = 'unpaired' WHERE status = 'pairing' AND device_jid IS NULL AND NOT (id = ANY($1))",
		live); err != nil {
		return 0, fmt.Errorf("sessions: reset stale pairings: %w", err)
	}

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
		err := m.start(ctx, p.id, p.jid)
		switch {
		case err == nil:
			started++
		case errors.Is(err, ErrDeviceNotFound):
			m.opts.Log.Warn("stored device is gone; tenant must pair again", "tenant", p.id)
			if _, uerr := m.pool.Exec(ctx,
				"UPDATE tenants SET status = 'unpaired', device_jid = NULL, paired_at = NULL WHERE id = $1",
				p.id); uerr != nil {
				m.opts.Log.Error("reset tenant without device", "tenant", p.id, "err", uerr)
			}
		default:
			m.opts.Log.Error("start session", "tenant", p.id, "err", err)
			m.setStatus(ctx, p.id, StatusDisconnected)
		}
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
	for _, p := range m.pairings {
		if p.timer != nil {
			p.timer.Stop()
		}
	}
	m.pairings = map[uuid.UUID]*pairing{}
	m.mu.Unlock()
	for _, c := range clients {
		c.Disconnect()
	}
}
