package sessions_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

type pairCall struct {
	phone       string
	push        bool
	clientType  whatsmeow.PairClientType
	displayName string
}

// fakeClient stands in for *whatsmeow.Client. Connect emits the QR event a real connection sends
// when it is ready to pair.
type fakeClient struct {
	sessions.Client // the calls the Manager does not make
	mu              sync.Mutex
	device          *types.JID
	handlers        []whatsmeow.EventHandler
	connected       bool
	pairCalls       []pairCall
	code            string
	pairErr         error
	loggedOut       bool
	disconnect      int
	// entered is closed when PairPhone starts; PairPhone then waits for gate, when set.
	entered chan struct{}
	gate    chan struct{}
}

func (f *fakeClient) Connect() error {
	f.mu.Lock()
	f.connected = true
	handlers := append([]whatsmeow.EventHandler(nil), f.handlers...)
	paired := f.device != nil
	f.mu.Unlock()
	if !paired {
		for _, h := range handlers {
			h(&events.QR{Codes: []string{"qr"}})
		}
	}
	return nil
}

func (f *fakeClient) disconnects() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disconnect
}

func (f *fakeClient) Disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = false
	f.disconnect++
}

func (f *fakeClient) PairPhone(_ context.Context, phone string, push bool, ct whatsmeow.PairClientType, name string) (string, error) {
	if f.entered != nil {
		close(f.entered)
	}
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairCalls = append(f.pairCalls, pairCall{phone, push, ct, name})
	return f.code, f.pairErr
}

func (f *fakeClient) IsConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeClient) Logout(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loggedOut = true
	return nil
}

func (f *fakeClient) AddEventHandler(h whatsmeow.EventHandler) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers = append(f.handlers, h)
	return uint32(len(f.handlers))
}

func (f *fakeClient) DeviceID() *types.JID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.device
}

// emit sends an event to the client's handlers, as whatsmeow does.
func (f *fakeClient) emit(evt any) {
	f.mu.Lock()
	handlers := append([]whatsmeow.EventHandler(nil), f.handlers...)
	f.mu.Unlock()
	for _, h := range handlers {
		h(evt)
	}
}

type fakeFactory struct {
	mu      sync.Mutex
	code    string
	pairErr error
	devices []*types.JID
	clients []*fakeClient
	// gone makes NewClient answer ErrDeviceNotFound for a stored device.
	gone    bool
	deleted []types.JID
	entered chan struct{}
	gate    chan struct{}
}

func (f *fakeFactory) NewClient(_ context.Context, device *types.JID) (sessions.Client, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if device != nil && f.gone {
		return nil, sessions.ErrDeviceNotFound
	}
	c := &fakeClient{device: device, code: f.code, pairErr: f.pairErr, entered: f.entered, gate: f.gate}
	f.entered = nil
	f.devices = append(f.devices, device)
	f.clients = append(f.clients, c)
	return c, nil
}

func (f *fakeFactory) DeleteDevice(_ context.Context, jid types.JID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, jid)
	return nil
}

func (f *fakeFactory) last() *fakeClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clients[len(f.clients)-1]
}

func newTenant(t *testing.T, d *dbtest.DB) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := d.Admin.QueryRow(context.Background(), "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func status(t *testing.T, m *sessions.Manager, id uuid.UUID) sessions.Status {
	t.Helper()
	st, err := m.State(context.Background(), id)
	s := st.Status
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPairReturnsCodeAndMarksPairing(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "ABCD-1234"}
	m := sessions.NewManager(d.App, factory, sessions.Options{MaxTenants: 5})
	defer m.Close()
	tenant := newTenant(t, d)

	code, err := m.Pair(ctx, tenant, "+55 (11) 98765-4321")
	if err != nil {
		t.Fatal(err)
	}
	if code != "ABCD-1234" {
		t.Fatalf("code = %q", code)
	}
	client := factory.last()
	if len(client.pairCalls) != 1 {
		t.Fatalf("PairPhone called %d times", len(client.pairCalls))
	}
	call := client.pairCalls[0]
	if call.phone != "5511987654321" || call.clientType != whatsmeow.PairClientChrome || call.displayName != "Chrome (Linux)" {
		t.Fatalf("PairPhone(%+v)", call)
	}
	if factory.devices[0] != nil {
		t.Fatal("pairing loaded a stored device instead of a new one")
	}
	if s := status(t, m, tenant); s != sessions.StatusPairing {
		t.Fatalf("status = %s, want pairing", s)
	}

	// The phone accepts the code: the device is stored and the tenant is connected.
	jid := types.NewJID("5511987654321", types.DefaultUserServer)
	jid.Device = 7
	client.emit(&events.PairSuccess{ID: jid})
	var stored string
	if err := d.Admin.QueryRow(ctx, "SELECT device_jid FROM tenants WHERE id = $1", tenant).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != jid.String() {
		t.Fatalf("device_jid = %q, want %q", stored, jid)
	}
	if s := status(t, m, tenant); s != sessions.StatusConnected {
		t.Fatalf("status after PairSuccess = %s", s)
	}
	if _, err := m.Pair(ctx, tenant, "5511987654321"); !errors.Is(err, sessions.ErrAlreadyPaired) {
		t.Fatalf("second pairing: err = %v, want ErrAlreadyPaired", err)
	}
}

func TestPairRejectsInvalidPhone(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	factory := &fakeFactory{code: "X"}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	tenant := newTenant(t, d)

	for _, phone := range []string{"", "123", "abc5511987654321", "55119876543210000", "0011987654321", "55+11987654321"} {
		if _, err := m.Pair(context.Background(), tenant, phone); !errors.Is(err, sessions.ErrInvalidPhone) {
			t.Errorf("Pair(%q): err = %v, want ErrInvalidPhone", phone, err)
		}
	}
	if len(factory.clients) != 0 {
		t.Fatal("a client was created for an invalid phone")
	}
	if s := status(t, m, tenant); s != sessions.StatusUnpaired {
		t.Fatalf("status = %s, want unpaired", s)
	}
}

func TestPairEnforcesCapacity(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "CODE"}
	m := sessions.NewManager(d.App, factory, sessions.Options{MaxTenants: 2})
	defer m.Close()

	first, second, third := newTenant(t, d), newTenant(t, d), newTenant(t, d)
	if _, err := m.Pair(ctx, first, "5511900000001"); err != nil {
		t.Fatal(err)
	}
	// A paired tenant takes a slot too.
	if _, err := d.Admin.Exec(ctx, "UPDATE tenants SET status = 'disconnected', device_jid = '1@s.whatsapp.net' WHERE id = $1", second); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Pair(ctx, third, "5511900000003"); !errors.Is(err, sessions.ErrCapacity) {
		t.Fatalf("third tenant: err = %v, want ErrCapacity", err)
	}
	if s := status(t, m, third); s != sessions.StatusUnpaired {
		t.Fatalf("rejected tenant status = %s", s)
	}
	// Retrying for a tenant that is already pairing does not count itself.
	if _, err := m.Pair(ctx, first, "5511900000001"); err != nil {
		t.Fatalf("re-pair of the pairing tenant: %v", err)
	}
	// A logout frees the slot.
	if err := m.Logout(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Pair(ctx, third, "5511900000003"); err != nil {
		t.Fatalf("after logout: %v", err)
	}
}

func TestPairFailureRestoresStatus(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	factory := &fakeFactory{pairErr: errors.New("rate limited")}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	tenant := newTenant(t, d)
	if _, err := d.Admin.Exec(context.Background(), "UPDATE tenants SET phone = '5511900000000' WHERE id = $1", tenant); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Pair(context.Background(), tenant, "5511987654321"); err == nil {
		t.Fatal("Pair succeeded with a failing PairPhone")
	}
	if s := status(t, m, tenant); s != sessions.StatusUnpaired {
		t.Fatalf("status = %s, want unpaired", s)
	}
	if c := factory.last(); c.connected {
		t.Fatal("client left connected after a failed pairing")
	}
	if p := phone(t, d, tenant); p != "5511900000000" {
		t.Fatalf("phone = %q, want the previous number back", p)
	}
	// The failed attempt does not block the next one.
	factory.mu.Lock()
	factory.pairErr = nil
	factory.mu.Unlock()
	if _, err := m.Pair(context.Background(), tenant, "5511987654321"); err != nil {
		t.Fatalf("retry after a failure: %v", err)
	}
}

func TestFailedRepairDoesNotKeepTheSlot(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	factory := &fakeFactory{code: "ABCD-1234"}
	m := sessions.NewManager(d.App, factory, sessions.Options{MaxTenants: 1})
	defer m.Close()
	tenant := newTenant(t, d)
	if _, err := m.Pair(context.Background(), tenant, "5511987654321"); err != nil {
		t.Fatal(err)
	}
	// A second Pair replaces the pending one and fails: nothing is pairing any more.
	factory.mu.Lock()
	factory.pairErr = errors.New("boom")
	factory.mu.Unlock()
	if _, err := m.Pair(context.Background(), tenant, "5511987654321"); err == nil {
		t.Fatal("second Pair succeeded")
	}
	if s := status(t, m, tenant); s != sessions.StatusUnpaired {
		t.Fatalf("status = %s, want unpaired", s)
	}
	factory.mu.Lock()
	factory.pairErr = nil
	factory.mu.Unlock()
	if _, err := m.Pair(context.Background(), newTenant(t, d), "5511987654322"); err != nil {
		t.Fatalf("slot still taken: %v", err)
	}
}

func TestStartAllResetsStalePairings(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	stale, live := newTenant(t, d), newTenant(t, d)
	m := sessions.NewManager(d.App, &fakeFactory{code: "ABCD-1234"}, sessions.Options{})
	defer m.Close()
	if _, err := m.Pair(ctx, live, "5511987654321"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Admin.Exec(ctx, "UPDATE tenants SET status = 'pairing' WHERE id = $1", stale); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	if s := status(t, m, stale); s != sessions.StatusUnpaired {
		t.Fatalf("stale pairing: %s", s)
	}
	if s := status(t, m, live); s != sessions.StatusPairing {
		t.Fatalf("live pairing: %s", s)
	}
}

func phone(t *testing.T, d *dbtest.DB, id uuid.UUID) string {
	t.Helper()
	var p *string
	if err := d.Admin.QueryRow(context.Background(), "SELECT phone FROM tenants WHERE id = $1", id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if p == nil {
		return ""
	}
	return *p
}

// eventually polls cond for up to two seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPairTimeoutFreesTheSlot(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "CODE"}
	m := sessions.NewManager(d.App, factory, sessions.Options{MaxTenants: 1, PairTimeout: 50 * time.Millisecond})
	defer m.Close()
	first, second := newTenant(t, d), newTenant(t, d)

	if _, err := m.Pair(ctx, first, "5511900000001"); err != nil {
		t.Fatal(err)
	}
	client := factory.last()
	eventually(t, "the expired pairing to reset", func() bool {
		st, err := m.State(ctx, first)
		s := st.Status
		return err == nil && s == sessions.StatusUnpaired
	})
	if _, ok := m.Client(first); ok {
		t.Fatal("expired pairing client still registered")
	}
	eventually(t, "the expired client to disconnect", func() bool { return client.disconnects() > 0 })
	if _, err := m.Pair(ctx, second, "5511900000002"); err != nil {
		t.Fatalf("slot not freed: %v", err)
	}
}

func TestPairSuccessStopsTheTimeout(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "CODE"}
	m := sessions.NewManager(d.App, factory, sessions.Options{PairTimeout: 50 * time.Millisecond})
	defer m.Close()
	tenant := newTenant(t, d)

	if _, err := m.Pair(ctx, tenant, "5511900000001"); err != nil {
		t.Fatal(err)
	}
	factory.last().emit(&events.PairSuccess{ID: types.NewJID("5511900000001", types.DefaultUserServer)})
	time.Sleep(150 * time.Millisecond)
	if s := status(t, m, tenant); s != sessions.StatusConnected {
		t.Fatalf("status = %s, want connected", s)
	}
	if _, ok := m.Client(tenant); !ok {
		t.Fatal("paired client dropped by the pairing timeout")
	}
}

func TestPairErrorResetsThePairing(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "CODE"}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	defer m.Close()
	tenant := newTenant(t, d)

	if _, err := m.Pair(ctx, tenant, "5511900000001"); err != nil {
		t.Fatal(err)
	}
	client := factory.last()
	client.emit(&events.PairError{Error: errors.New("bad signature")})
	if s := status(t, m, tenant); s != sessions.StatusUnpaired {
		t.Fatalf("status = %s, want unpaired", s)
	}
	if _, ok := m.Client(tenant); ok {
		t.Fatal("client still registered after a pair error")
	}
	eventually(t, "the refused client to disconnect", func() bool { return client.disconnects() > 0 })
}

func TestConcurrentPairIsRejected(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	entered, gate := make(chan struct{}), make(chan struct{})
	factory := &fakeFactory{code: "CODE", entered: entered, gate: gate}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	defer m.Close()
	tenant := newTenant(t, d)

	done := make(chan error, 1)
	go func() {
		_, err := m.Pair(ctx, tenant, "5511900000001")
		done <- err
	}()
	<-entered
	if _, err := m.Pair(ctx, tenant, "5511900000001"); !errors.Is(err, sessions.ErrAlreadyPairing) {
		t.Fatalf("concurrent Pair: err = %v, want ErrAlreadyPairing", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	factory.mu.Lock()
	n := len(factory.clients)
	factory.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d clients created, want 1", n)
	}
}

func TestLogoutWithoutClientDeletesTheDevice(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	tenant := newTenant(t, d)
	if _, err := d.Admin.Exec(ctx, `UPDATE tenants SET status = 'disconnected', device_jid = '5511900000009.0:3@s.whatsapp.net'
		WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := m.Logout(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	if len(factory.deleted) != 1 || factory.deleted[0].User != "5511900000009" || factory.deleted[0].Device != 3 {
		t.Fatalf("deleted devices %v", factory.deleted)
	}
	if s := status(t, m, tenant); s != sessions.StatusLoggedOut {
		t.Fatalf("status = %s", s)
	}
}

func TestStartAllForgetsAMissingDevice(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{gone: true}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	tenant := newTenant(t, d)
	if _, err := d.Admin.Exec(ctx, `UPDATE tenants SET status = 'connected', device_jid = '5511900000009.0:3@s.whatsapp.net',
		paired_at = now() WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if n, err := m.StartAll(ctx); err != nil || n != 0 {
		t.Fatalf("StartAll = %d, %v", n, err)
	}
	var device *string
	if err := d.Admin.QueryRow(ctx, "SELECT device_jid FROM tenants WHERE id = $1", tenant).Scan(&device); err != nil {
		t.Fatal(err)
	}
	if device != nil {
		t.Fatalf("device_jid = %q, want NULL", *device)
	}
	if s := status(t, m, tenant); s != sessions.StatusUnpaired {
		t.Fatalf("status = %s, want unpaired", s)
	}
}

func TestStartAllAndLogout(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{}
	m := sessions.NewManager(d.App, factory, sessions.Options{})
	defer m.Close()

	paired, unpaired, gone := newTenant(t, d), newTenant(t, d), newTenant(t, d)
	if _, err := d.Admin.Exec(ctx, `UPDATE tenants SET status = 'disconnected', device_jid = '5511900000009.0:3@s.whatsapp.net'
		WHERE id = $1`, paired); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Admin.Exec(ctx, `UPDATE tenants SET status = 'logged_out', device_jid = '5511900000008.0:3@s.whatsapp.net'
		WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}

	n, err := m.StartAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(factory.devices) != 1 || factory.devices[0] == nil || factory.devices[0].User != "5511900000009" {
		t.Fatalf("started %d with devices %v", n, factory.devices)
	}
	client := factory.last()
	if !client.IsConnected() {
		t.Fatal("client not connected")
	}
	client.emit(&events.Connected{})
	if s := status(t, m, paired); s != sessions.StatusConnected {
		t.Fatalf("status = %s, want connected", s)
	}
	if s := status(t, m, unpaired); s != sessions.StatusUnpaired {
		t.Fatalf("unpaired tenant status = %s", s)
	}

	if err := m.Logout(ctx, paired); err != nil {
		t.Fatal(err)
	}
	if !client.loggedOut || client.IsConnected() {
		t.Fatal("Logout did not log out and disconnect the client")
	}
	if s := status(t, m, paired); s != sessions.StatusLoggedOut {
		t.Fatalf("status = %s, want logged_out", s)
	}
	if _, ok := m.Client(paired); ok {
		t.Fatal("client still registered after logout")
	}
	if err := m.Logout(ctx, uuid.New()); !errors.Is(err, sessions.ErrTenantNotFound) {
		t.Fatalf("unknown tenant: err = %v", err)
	}
}

func TestNormalizePhone(t *testing.T) {
	got, err := sessions.NormalizePhone(" +1 (415) 555-0100 ")
	if err != nil || got != "14155550100" {
		t.Fatalf("NormalizePhone = %q, %v", got, err)
	}
}

func TestPairQRShowsTheCodeAndLearnsTheNumber(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	factory := &fakeFactory{code: "ABCD-1234"}
	m := sessions.NewManager(d.App, factory, sessions.Options{MaxTenants: 5})
	defer m.Close()
	tenant := newTenant(t, d)

	if got := m.QR(tenant); got != "" {
		t.Fatalf("QR before pairing = %q", got)
	}
	if err := m.PairQR(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	client := factory.last()
	if len(client.pairCalls) != 0 {
		t.Fatalf("PairPhone called %d times for a pairing by QR", len(client.pairCalls))
	}
	if got := m.QR(tenant); got != "qr" {
		t.Fatalf("QR = %q, want the code of the QR event", got)
	}
	if s := status(t, m, tenant); s != sessions.StatusPairing {
		t.Fatalf("status = %s", s)
	}

	client.emit(&events.PairSuccess{ID: types.NewJID("5511987654321", types.DefaultUserServer)})
	if got := m.QR(tenant); got != "" {
		t.Fatalf("QR after PairSuccess = %q", got)
	}
	var phone *string
	if err := d.Admin.QueryRow(ctx, "SELECT phone FROM tenants WHERE id = $1", tenant).Scan(&phone); err != nil {
		t.Fatal(err)
	}
	if phone == nil || *phone != "5511987654321" {
		t.Fatalf("phone after a pairing by QR = %v", phone)
	}
}
