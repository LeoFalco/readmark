package sessions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/LeoFalco/readmark/packages/whatsapp"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver for sqlstore
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Client is a tenant's WhatsApp client: the part of *whatsmeow.Client Readmark calls, plus the
// device store lookups whatsmeowClient adds. The Manager runs it and the bridge acts through it;
// tests replace it.
type Client interface {
	Connect() error
	Disconnect()
	IsConnected() bool
	PairPhone(ctx context.Context, phone string, showPushNotification bool, clientType whatsmeow.PairClientType, clientDisplayName string) (string, error)
	Logout(ctx context.Context) error
	AddEventHandler(handler whatsmeow.EventHandler) uint32

	BuildPollCreation(name string, optionNames []string, selectableOptionCount int) *waE2E.Message
	BuildHistorySyncRequest(lastKnownMessageInfo *types.MessageInfo, count int) *waE2E.Message
	BuildEdit(chat types.JID, id types.MessageID, newContent *waE2E.Message) *waE2E.Message
	BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message
	BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message
	whatsapp.GroupClient
	whatsapp.NumberClient
	DecryptPollVote(ctx context.Context, vote *events.Message) (*waE2E.PollVoteMessage, error)
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, receiptTypeExtra ...types.ReceiptType) error
	SendChatPresence(ctx context.Context, jid types.JID, state types.ChatPresence, media types.ChatPresenceMedia) error
	SendMediaRetryReceipt(ctx context.Context, message *types.MessageInfo, mediaKey []byte) error
	SendPeerMessage(ctx context.Context, message *waE2E.Message) (whatsmeow.SendResponse, error)
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	SendPresence(ctx context.Context, state types.Presence) error
	SubscribePresence(ctx context.Context, jid types.JID) error
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)

	// DeviceID is the JID of the paired device (Store.ID), nil before pairing.
	DeviceID() *types.JID
	// OwnLID is the LID of the paired account, empty before pairing.
	OwnLID() types.JID
	// Counterpart is the same account under its other address (the LID of a phone number JID and
	// the reverse), empty when the session does not know the mapping.
	Counterpart(ctx context.Context, jid types.JID) types.JID
	// ContactInfo is the address book entry of a JID, from the device store.
	ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error)
}

// ClientFactory creates the client of a tenant's session. A nil deviceJID asks for a new device to
// pair; otherwise it loads the stored device.
type ClientFactory interface {
	NewClient(ctx context.Context, deviceJID *types.JID) (Client, error)
	// DeleteDevice removes a device and its keys from the device store. A missing device is not an
	// error.
	DeleteDevice(ctx context.Context, deviceJID types.JID) error
}

var ErrDeviceNotFound = fmt.Errorf("sessions: device not found in the device store")

// The device store (the whatsmeow_* tables) holds every tenant's keys and cannot use the tenant
// setting of row level security, so only the sessions manager touches it, through its own
// connection (see docs/design.md).
type WhatsmeowFactory struct {
	container *sqlstore.Container
	log       waLog.Logger
}

// DeviceStoreMaxConns caps the device store's connections. database/sql has no limit by default,
// and a hosted Postgres reached through a session pooler allows few connections per role (15 on
// Supabase's free plan, shared with Readmark's own pool of 4); past the cap queries wait instead of
// failing.
const DeviceStoreMaxConns = 5

// NewWhatsmeowFactory opens whatsmeow's device store at the Postgres databaseURL (its tables are
// prefixed whatsmeow_ and live next to Readmark's) and upgrades its schema.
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

func (f *WhatsmeowFactory) Close() error { return f.container.Close() }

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

type whatsmeowClient struct {
	*whatsmeow.Client
}

func (c whatsmeowClient) DeviceID() *types.JID { return c.Store.ID }

func (c whatsmeowClient) OwnLID() types.JID { return c.Store.GetLID() }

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

func (c whatsmeowClient) ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error) {
	return c.Store.Contacts.GetContact(ctx, jid)
}
