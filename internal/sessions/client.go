package sessions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver for sqlstore
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Client is the part of *whatsmeow.Client the Manager uses, so tests can replace the network.
type Client interface {
	Connect() error
	Disconnect()
	PairPhone(ctx context.Context, phone string, showPushNotification bool, clientType whatsmeow.PairClientType, clientDisplayName string) (string, error)
	IsConnected() bool
	Logout(ctx context.Context) error
	AddEventHandler(handler whatsmeow.EventHandler) uint32
	// DeviceID is the JID of the paired device (Store.ID), nil before pairing.
	DeviceID() *types.JID
}

// ClientFactory creates the client of a tenant's session. A nil deviceJID asks for a new device to
// pair; otherwise it loads the stored device.
type ClientFactory interface {
	NewClient(ctx context.Context, deviceJID *types.JID) (Client, error)
	// DeleteDevice removes a device and its keys from the device store. A missing device is not an
	// error.
	DeleteDevice(ctx context.Context, deviceJID types.JID) error
}

// ErrDeviceNotFound is returned when the stored device of a tenant is gone from the device store.
var ErrDeviceNotFound = fmt.Errorf("sessions: device not found in the device store")

// WhatsmeowFactory creates real whatsmeow clients whose device store is whatsmeow's sqlstore.
//
// The device store (the whatsmeow_* tables) holds every tenant's keys and cannot use the tenant
// setting of row level security, so only the sessions manager touches it, through its own
// connection (see docs/design.md).
type WhatsmeowFactory struct {
	container *sqlstore.Container
	log       waLog.Logger
}

// DeviceStoreMaxConns caps the device store's connections. database/sql has no limit by default,
// and a hosted Postgres reached through a session pooler allows few connections per role (15 on
// Supabase's free plan, shared with the hub's own pool of 4); past the cap queries wait instead of
// failing.
const DeviceStoreMaxConns = 5

// NewWhatsmeowFactory opens whatsmeow's device store at the Postgres databaseURL (its tables are
// prefixed whatsmeow_ and live next to the hub's) and upgrades its schema.
func NewWhatsmeowFactory(ctx context.Context, databaseURL string, log waLog.Logger) (*WhatsmeowFactory, error) {
	// The name the phone lists under Linked devices; whatsmeow's default is "whatsmeow". It applies
	// to devices paired from now on. The icon is one of WhatsApp's own and cannot be replaced.
	store.DeviceProps.Os = new("Readmark")
	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		// The error can quote the URL, password included.
		return nil, errors.New("sessions: invalid device store URL")
	}
	sqlDB.SetMaxOpenConns(DeviceStoreMaxConns)
	sqlDB.SetMaxIdleConns(DeviceStoreMaxConns)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	container := sqlstore.NewWithDB(sqlDB, "pgx", log.Sub("Database"))
	if err := container.Upgrade(ctx); err != nil {
		_ = container.Close()
		return nil, fmt.Errorf("sessions: upgrade device store: %w", err)
	}
	return &WhatsmeowFactory{container: container, log: log}, nil
}

// Close closes the device store.
func (f *WhatsmeowFactory) Close() error { return f.container.Close() }

// NewClient implements ClientFactory.
func (f *WhatsmeowFactory) NewClient(ctx context.Context, deviceJID *types.JID) (Client, error) {
	device := f.container.NewDevice()
	if deviceJID != nil {
		var err error
		device, err = f.container.GetDevice(ctx, *deviceJID)
		if err != nil {
			return nil, fmt.Errorf("sessions: load device: %w", err)
		}
		if device == nil {
			return nil, ErrDeviceNotFound
		}
	}
	client := whatsmeow.NewClient(device, f.log.Sub("Client"))
	// The address book arrives in the first full app state sync; without this its contacts would
	// not reach the event handler, which copies them to the tenant's store.
	client.EmitAppStateEventsOnFullSync = true
	return whatsmeowClient{client}, nil
}

// DeleteDevice implements ClientFactory.
func (f *WhatsmeowFactory) DeleteDevice(ctx context.Context, deviceJID types.JID) error {
	device, err := f.container.GetDevice(ctx, deviceJID)
	if err != nil {
		return fmt.Errorf("sessions: load device: %w", err)
	}
	if device == nil {
		return nil
	}
	if err := f.container.DeleteDevice(ctx, device); err != nil {
		return fmt.Errorf("sessions: delete device: %w", err)
	}
	return nil
}

// whatsmeowClient adds the lookups the hub needs to *whatsmeow.Client.
type whatsmeowClient struct {
	*whatsmeow.Client
}

func (c whatsmeowClient) DeviceID() *types.JID { return c.Store.ID }

// OwnLID is the LID of the paired account, empty before pairing.
func (c whatsmeowClient) OwnLID() types.JID { return c.Store.GetLID() }

// Counterpart returns the same account under its other address (the LID of a phone number JID and
// the reverse), or an empty JID when the session does not know the mapping.
func (c whatsmeowClient) Counterpart(ctx context.Context, jid types.JID) types.JID {
	var other types.JID
	switch jid.Server {
	case types.HiddenUserServer:
		other, _ = c.Store.LIDs.GetPNForLID(ctx, jid.ToNonAD())
	case types.DefaultUserServer:
		other, _ = c.Store.LIDs.GetLIDForPN(ctx, jid.ToNonAD())
	}
	return other
}

// ContactInfo returns the address book entry of jid from the device store.
func (c whatsmeowClient) ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error) {
	return c.Store.Contacts.GetContact(ctx, jid)
}

// Whatsmeow returns the underlying *whatsmeow.Client of a client made by WhatsmeowFactory.
func Whatsmeow(c Client) (*whatsmeow.Client, bool) {
	wc, ok := c.(whatsmeowClient)
	return wc.Client, ok
}
