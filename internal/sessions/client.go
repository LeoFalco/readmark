package sessions

import (
	"context"
	"fmt"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver for sqlstore
	"go.mau.fi/whatsmeow"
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
}

// ErrDeviceNotFound is returned when the stored device of a tenant is gone from the device store.
var ErrDeviceNotFound = fmt.Errorf("sessions: device not found in the device store")

// WhatsmeowFactory creates real whatsmeow clients whose device store is whatsmeow's sqlstore.
type WhatsmeowFactory struct {
	container *sqlstore.Container
	log       waLog.Logger
}

// NewWhatsmeowFactory opens whatsmeow's device store at the Postgres databaseURL (its tables are
// prefixed whatsmeow_ and live next to the hub's) and upgrades its schema.
func NewWhatsmeowFactory(ctx context.Context, databaseURL string, log waLog.Logger) (*WhatsmeowFactory, error) {
	container, err := sqlstore.New(ctx, "pgx", databaseURL, log.Sub("Database"))
	if err != nil {
		return nil, fmt.Errorf("sessions: open device store: %w", err)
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
	return whatsmeowClient{whatsmeow.NewClient(device, f.log.Sub("Client"))}, nil
}

// whatsmeowClient adds DeviceID to *whatsmeow.Client.
type whatsmeowClient struct {
	*whatsmeow.Client
}

func (c whatsmeowClient) DeviceID() *types.JID { return c.Store.ID }

// Whatsmeow returns the underlying *whatsmeow.Client of a client made by WhatsmeowFactory.
func Whatsmeow(c Client) (*whatsmeow.Client, bool) {
	wc, ok := c.(whatsmeowClient)
	return wc.Client, ok
}
