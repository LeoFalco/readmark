package main

import (
	"context"
	"database/sql"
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
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func main() {
	// Log com data completa em stdout e em logs/bridge.log, para dar para medir as quedas depois.
	if err := os.MkdirAll("logs", 0700); err != nil {
		fmt.Printf("Failed to create logs directory: %v\n", err)
		return
	}
	logFile, err := os.OpenFile("logs/bridge.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Printf("Failed to open log file: %v\n", err)
		return
	}
	// O modo do OpenFile só vale quando o arquivo é criado, então um log que já existe recebe o modo aqui.
	os.Chmod("logs/bridge.log", 0600)
	defer logFile.Close()
	out := log.New(io.MultiWriter(os.Stdout, logFile), "", log.LstdFlags)
	logger := dateLogger{module: "Client", out: out}
	appLog = dateLogger{module: "Bridge", out: out}
	logger.Infof("Starting WhatsApp client...")

	dbLog := dateLogger{module: "Database", out: out}

	if err := os.MkdirAll("store", 0700); err != nil {
		logger.Errorf("Failed to create store directory: %v", err)
		return
	}
	// O MkdirAll não muda o modo de uma pasta que já existe, e store/ guarda as chaves da sessão e as mídias.
	if err := os.Chmod("store", 0700); err != nil {
		logger.Warnf("Failed to restrict store directory: %v", err)
	}

	container, err := sqlstore.New(context.Background(), "sqlite3", "file:store/whatsapp.db?_foreign_keys=on", dbLog)
	if err != nil {
		logger.Errorf("Failed to connect to database: %v", err)
		return
	}

	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			deviceStore = container.NewDevice()
			logger.Infof("Created new device")
		} else {
			logger.Errorf("Failed to get device: %v", err)
			return
		}
	}

	client := whatsmeow.NewClient(deviceStore, logger)
	if client == nil {
		logger.Errorf("Failed to create WhatsApp client")
		return
	}

	messageStore, err := NewMessageStore()
	if err != nil {
		logger.Errorf("Failed to initialize message store: %v", err)
		return
	}
	defer messageStore.Close()

	client.AddEventHandler(func(evt any) {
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
			// Recibo de leitura do próprio dono = ele leu o chat no celular ou em outro aparelho.
			if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
				if err := messageStore.MarkChatRead(v.Chat.String(), v.Timestamp); err != nil {
					logger.Warnf("Failed to store read receipt: %v", err)
				}
			}
		}
	})

	if client.Store.ID == nil {
		qrChan, err := client.GetQRChannel(context.Background())
		if err != nil {
			// Com erro o canal é nil, e um range num canal nil bloqueia para sempre.
			logger.Errorf("Failed to start QR pairing: %v", err)
			return
		}
		if err := client.Connect(); err != nil {
			logger.Errorf("Failed to connect: %v", err)
			return
		}

		// O canal fecha sozinho quando o pareamento acaba (sucesso, QR expirado ou erro).
		paired := false
		for evt := range qrChan {
			switch evt.Event {
			case "code":
				fmt.Println("\nScan this QR code with your WhatsApp app:")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
			case "success":
				paired = true
			default:
				logger.Warnf("QR pairing: %s", evt.Event)
			}
		}
		if !paired {
			logger.Errorf("QR pairing ended without success")
			return
		}
		logger.Infof("Paired with the phone")
	} else {
		err = client.Connect()
		if err != nil {
			logger.Errorf("Failed to connect: %v", err)
			return
		}
	}

	// Espera a conexão assentar antes de conferir IsConnected.
	time.Sleep(2 * time.Second)

	if !client.IsConnected() {
		logger.Errorf("Failed to establish stable connection")
		return
	}

	logger.Infof("Connected and ready")

	serveErr := make(chan error, 1)
	srv, err := startRESTServer(client, messageStore, 8080, serveErr)
	if err != nil {
		logger.Errorf("REST API server: %v", err)
		client.Disconnect()
		return
	}

	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, syscall.SIGINT, syscall.SIGTERM)

	logger.Infof("REST server is running. Press Ctrl+C to disconnect and exit.")

	select {
	case <-exitChan:
	case err := <-serveErr:
		logger.Errorf("REST API server stopped: %v", err)
	}

	// Termina as requisições em andamento antes de desconectar e fechar o banco (o defer acima).
	logger.Infof("Disconnecting")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Warnf("REST API server shutdown: %v", err)
	}
	client.Disconnect()
}
