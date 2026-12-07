package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mdp/qrterminal"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func main() {
	logFile, out, err := openLog()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer logFile.Close()
	logger := dateLogger{module: "Client", out: out}
	appLog = dateLogger{module: "Bridge", out: out}
	logger.Infof("Starting WhatsApp client...")

	deviceStore, err := openDevice(logger, dateLogger{module: "Database", out: out})
	if err != nil {
		logger.Errorf("%v", err)
		return
	}

	wmClient := whatsmeow.NewClient(deviceStore, logger)
	client := newBridgeClient(wmClient)

	messageStore, err := NewMessageStore()
	if err != nil {
		logger.Errorf("Failed to initialize message store: %v", err)
		return
	}
	defer messageStore.Close()

	wmClient.AddEventHandler(eventHandler(client, messageStore, logger))

	if err := login(client, logger, os.Stdout); err != nil {
		logger.Errorf("%v", err)
		return
	}

	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, syscall.SIGINT, syscall.SIGTERM)
	if err := serve(client, messageStore, 8080, exitChan, logger); err != nil {
		logger.Errorf("%v", err)
	}
}

// openLog logs with the full date to stdout and logs/bridge.log, so that disconnections can be measured later.
func openLog() (*os.File, *log.Logger, error) {
	if err := os.MkdirAll("logs", 0700); err != nil {
		return nil, nil, fmt.Errorf("failed to create logs directory: %w", err)
	}
	logFile, err := os.OpenFile("logs/bridge.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open log file: %w", err)
	}
	// OpenFile applies the mode only when it creates the file, so an existing log gets the mode here.
	os.Chmod("logs/bridge.log", 0600)
	return logFile, log.New(io.MultiWriter(os.Stdout, logFile), "", log.LstdFlags), nil
}

// openDevice opens the session database in store/ and returns the paired device, or a new one.
func openDevice(logger, dbLog waLog.Logger) (*store.Device, error) {
	if err := os.MkdirAll("store", 0700); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %w", err)
	}
	// MkdirAll does not change the mode of an existing directory, and store/ holds the session keys and the media.
	if err := os.Chmod("store", 0700); err != nil {
		logger.Warnf("Failed to restrict store directory: %v", err)
	}

	container, err := sqlstore.New(context.Background(), "sqlite3", "file:store/whatsapp.db?_foreign_keys=on", dbLog)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	// Without a saved device this returns a new, unpaired one.
	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		return nil, fmt.Errorf("failed to get device: %w", err)
	}
	return deviceStore, nil
}

func eventHandler(client *bridgeClient, messageStore *MessageStore, logger waLog.Logger) func(any) {
	return func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			handleMessage(client, messageStore, v, logger)

		case *events.MediaRetry:
			if ch, ok := mediaRetryWaiters.Load(v.MessageID); ok {
				select {
				case ch.(chan *events.MediaRetry) <- v:
				default:
				}
			}

		case *events.Presence:
			recordPresence(v)

		case *events.HistorySync:
			handleHistorySync(client, messageStore, v, logger)

		case *events.GroupInfo:
			if v.Name != nil {
				if _, err := messageStore.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", v.Name.Name, v.JID.String()); err != nil {
					logger.Warnf("Failed to update group name: %v", err)
				}
			}

		case *events.Connected:
			logger.Infof("Connected to WhatsApp")

		case *events.LoggedOut:
			logger.Warnf("Device logged out, please scan QR code to log in again")

		case *events.Disconnected:
			logger.Warnf("Disconnected from WhatsApp")

		case *events.KeepAliveTimeout:
			logger.Warnf("Keepalive timeout (errors: %d)", v.ErrorCount)

		case *events.Receipt:
			// A read receipt from the account owner means the owner read the chat on the phone or on another device.
			if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
				if err := messageStore.MarkChatRead(v.Chat.String(), v.Timestamp); err != nil {
					logger.Warnf("Failed to store read receipt: %v", err)
				}
			}
		}
	}
}

// connectSettleDelay gives the connection time to settle before checking IsConnected.
var connectSettleDelay = 2 * time.Second

// login connects, pairing with a QR code printed to qrOut when the device has no session yet.
func login(client *bridgeClient, logger waLog.Logger, qrOut io.Writer) error {
	if client.Store.ID == nil {
		qrChan, err := client.GetQRChannel(context.Background())
		if err != nil {
			// On error the channel is nil, and a range over a nil channel blocks forever.
			return fmt.Errorf("failed to start QR pairing: %w", err)
		}
		if err := client.Connect(); err != nil {
			return fmt.Errorf("failed to connect: %w", err)
		}

		// The channel closes when pairing ends (success, QR timeout or error).
		paired := false
		for evt := range qrChan {
			switch evt.Event {
			case "code":
				fmt.Fprintln(qrOut, "\nScan this QR code with your WhatsApp app:")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, qrOut)
			case "success":
				paired = true
			default:
				logger.Warnf("QR pairing: %s", evt.Event)
			}
		}
		if !paired {
			return errors.New("QR pairing ended without success")
		}
		logger.Infof("Paired with the phone")
	} else if err := client.Connect(); err != nil {
		return fmt.Errorf("failed to connect: %w", err)
	}

	time.Sleep(connectSettleDelay)

	if !client.IsConnected() {
		return errors.New("failed to establish stable connection")
	}
	logger.Infof("Connected and ready")
	return nil
}

// serve runs the REST API until stop receives a signal or the server fails, then disconnects.
func serve(client *bridgeClient, messageStore *MessageStore, port int, stop <-chan os.Signal, logger waLog.Logger) error {
	serveErr := make(chan error, 1)
	srv, err := startRESTServer(client, messageStore, port, serveErr)
	if err != nil {
		client.Disconnect()
		return fmt.Errorf("REST API server: %w", err)
	}

	logger.Infof("REST server is running. Press Ctrl+C to disconnect and exit.")

	select {
	case <-stop:
	case err := <-serveErr:
		logger.Errorf("REST API server stopped: %v", err)
	}

	// Finish in-flight requests before disconnecting and closing the database (the caller's defer).
	logger.Infof("Disconnecting")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Warnf("REST API server shutdown: %v", err)
	}
	client.Disconnect()
	return nil
}
