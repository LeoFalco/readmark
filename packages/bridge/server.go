package main

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// SendMessageResponse represents the response for the send message API
type SendMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// SendMessageRequest represents the request body for the send message API
type SendMessageRequest struct {
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	MediaPath string `json:"media_path,omitempty"`
	// ID de uma mensagem já gravada em messages.db, para responder citando.
	ReplyTo string `json:"reply_to,omitempty"`
	// Números ou JIDs a mencionar; o texto precisa trazer "@<número>" para a menção aparecer.
	Mentions []string `json:"mentions,omitempty"`
}

// writeResult responde no mesmo formato do /api/send.
func writeResult(w http.ResponseWriter, success bool, message string) {
	w.Header().Set("Content-Type", "application/json")
	if !success {
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(SendMessageResponse{Success: success, Message: message})
}

// requireToken recusa a chamada sem o token de store/api_token: sem ele, qualquer processo
// local (ou página web, por DNS rebinding) mandaria mensagem em nome do dono.
func requireToken(token string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// loadAPIToken lê store/api_token ou cria um novo, legível só pelo dono.
func loadAPIToken() (string, error) {
	const path = "store/api_token"
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 32)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	return token, os.WriteFile(path, []byte(token), 0600)
}

// DownloadMediaRequest represents the request body for the download media API
type DownloadMediaRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

// DownloadMediaResponse represents the response for the download media API
type DownloadMediaResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Filename string `json:"filename,omitempty"`
	Path     string `json:"path,omitempty"`
}

// Start a REST API server to expose the WhatsApp client functionality
// startRESTServer só volta depois de ocupar a porta: se ela já estiver em uso, a ponte sai em vez de
// ficar no ar sem API. Erros do Serve depois disso chegam por serveErr.
func startRESTServer(client *whatsmeow.Client, messageStore *MessageStore, port int, serveErr chan<- error) (*http.Server, error) {
	// Porta e token antes de registrar as rotas: falhar aqui não deixa nada pela metade.
	serverAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on %s: %w", serverAddr, err)
	}
	token, err := loadAPIToken()
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("failed to load API token: %w", err)
	}
	fmt.Printf("REST API server listening on %s\n", serverAddr)

	// Handler for sending messages
	http.HandleFunc("/api/send", func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Parse the request body
		var req SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.Recipient == "" {
			http.Error(w, "Recipient is required", http.StatusBadRequest)
			return
		}

		if req.Message == "" && req.MediaPath == "" {
			http.Error(w, "Message or media path is required", http.StatusBadRequest)
			return
		}

		fmt.Println("Received request to send message to", req.Recipient)

		// Send the message
		success, message := sendWhatsAppMessage(client, messageStore, req.Recipient, req.Message, req.MediaPath, req.ReplyTo, req.Mentions)
		fmt.Println("Message sent", success, message)
		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Set appropriate status code
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}

		// Send response
		json.NewEncoder(w).Encode(SendMessageResponse{
			Success: success,
			Message: message,
		})
	})

	// Reage a uma mensagem gravada em messages.db; emoji vazio tira a reação.
	http.HandleFunc("/api/react", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID   string `json:"chat_jid"`
			MessageID string `json:"message_id"`
			Emoji     string `json:"emoji"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.MessageID == "" {
			http.Error(w, "POST with chat_jid and message_id is required", http.StatusBadRequest)
			return
		}
		var sender string
		var isFromMe bool
		if err := messageStore.db.QueryRow(
			"SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?", req.MessageID, req.ChatJID,
		).Scan(&sender, &isFromMe); err != nil {
			writeResult(w, false, fmt.Sprintf("message not found: %s", req.MessageID))
			return
		}
		chat, err := types.ParseJID(req.ChatJID)
		if err == nil && chat.User == "" {
			err = errors.New("missing user")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		msg := client.BuildReaction(chat, senderJID(client, sender, isFromMe), req.MessageID, req.Emoji)
		if _, err := client.SendMessage(context.Background(), chat, msg); err != nil {
			writeResult(w, false, fmt.Sprintf("error sending reaction: %v", err))
			return
		}
		writeResult(w, true, "reaction sent")
	})

	// Marca como lidas as mensagens recebidas ainda não lidas do chat (os outros veem o tique azul).
	http.HandleFunc("/api/mark_read", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" {
			http.Error(w, "POST with chat_jid is required", http.StatusBadRequest)
			return
		}
		chat, err := types.ParseJID(req.ChatJID)
		if err == nil && chat.User == "" {
			err = errors.New("missing user")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		rows, err := messageStore.db.Query(
			"SELECT m.id, m.sender, m.timestamp FROM messages m WHERE m.chat_jid = ? AND m.is_from_me = 0 AND m.timestamp > "+unreadSince,
			req.ChatJID,
		)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("database error: %v", err))
			return
		}
		defer rows.Close()
		porRemetente := map[string][]types.MessageID{}
		// O chat fica lido até a última mensagem marcada aqui, não até agora: o que chegar durante
		// os recibos continua não lido.
		var ultima time.Time
		for rows.Next() {
			var id, sender string
			var ts time.Time
			if err := rows.Scan(&id, &sender, &ts); err != nil {
				writeResult(w, false, fmt.Sprintf("database error: %v", err))
				return
			}
			porRemetente[sender] = append(porRemetente[sender], id)
			if ts.After(ultima) {
				ultima = ts
			}
		}
		if err := rows.Err(); err != nil {
			writeResult(w, false, fmt.Sprintf("database error: %v", err))
			return
		}
		rows.Close()

		total := 0
		for sender, ids := range porRemetente {
			// Em grupo o recibo precisa do remetente; em conversa direta vai vazio.
			remetente := types.EmptyJID
			if chat.Server == types.GroupServer {
				remetente = senderJID(client, sender, false)
			}
			if err := client.MarkRead(context.Background(), ids, time.Now(), chat, remetente); err != nil {
				writeResult(w, false, fmt.Sprintf("error marking as read: %v", err))
				return
			}
			total += len(ids)
		}
		if total > 0 {
			if err := messageStore.MarkChatRead(req.ChatJID, ultima); err != nil {
				writeResult(w, false, fmt.Sprintf("marked %d message(s) on WhatsApp but failed to save read state: %v", total, err))
				return
			}
		}
		writeResult(w, true, fmt.Sprintf("%d message(s) marked as read", total))
	})

	// Adiciona pessoas a um grupo; só funciona se o dono da sessão for admin do grupo.
	http.HandleFunc("/api/group_add", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID     string   `json:"group_jid"`
			Participants []string `json:"participants"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" || len(req.Participants) == 0 {
			http.Error(w, "POST with group_jid and participants is required", http.StatusBadRequest)
			return
		}
		group, err := types.ParseJID(req.GroupJID)
		if err == nil && group.Server != types.GroupServer {
			err = errors.New("not a group JID")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		jids := make([]types.JID, 0, len(req.Participants))
		for _, p := range req.Participants {
			jid, err := toJID(p)
			if err != nil {
				writeResult(w, false, fmt.Sprintf("invalid participant %s: %v", p, err))
				return
			}
			jids = append(jids, jid)
		}
		result, err := client.UpdateGroupParticipants(context.Background(), group, jids, whatsmeow.ParticipantChangeAdd)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error adding participants: %v", err))
			return
		}
		// Error != 0 por participante: 403 = privacidade não deixa adicionar (precisa de convite), 409 = já está no grupo.
		var falhas []string
		for _, p := range result {
			if p.Error != 0 {
				falhas = append(falhas, fmt.Sprintf("%s (erro %d)", p.JID, p.Error))
			}
		}
		if len(falhas) > 0 {
			writeResult(w, false, "not added: "+strings.Join(falhas, ", "))
			return
		}
		writeResult(w, true, fmt.Sprintf("%d participant(s) added", len(result)))
	})

	// Cria uma enquete nativa; selectable_count 0 libera várias respostas, 1 deixa uma só.
	http.HandleFunc("/api/poll", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID         string   `json:"chat_jid"`
			Question        string   `json:"question"`
			Options         []string `json:"options"`
			SelectableCount int      `json:"selectable_count"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.Question == "" || len(req.Options) < 2 || len(req.Options) > 12 {
			http.Error(w, "POST with chat_jid, question and 2 to 12 options is required", http.StatusBadRequest)
			return
		}
		chat, err := toJID(req.ChatJID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		resp, err := client.SendMessage(context.Background(), chat, client.BuildPollCreation(req.Question, req.Options, req.SelectableCount))
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error sending poll: %v", err))
			return
		}
		opts, _ := json.Marshal(req.Options)
		if _, err := messageStore.db.Exec("INSERT OR REPLACE INTO polls (id, chat_jid, question, options, created_at) VALUES (?, ?, ?, ?, ?)",
			resp.ID, chat.String(), req.Question, string(opts), resp.Timestamp); err != nil {
			writeResult(w, false, fmt.Sprintf("poll sent (id %s) but not saved, votes will not be readable: %v", resp.ID, err))
			return
		}
		writeResult(w, true, fmt.Sprintf("poll sent (id %s)", resp.ID))
	})

	// Votos de uma enquete enviada pela ponte (a última do chat se poll_id vier vazio) e, em grupo, quem ainda não votou.
	http.HandleFunc("/api/poll_votes", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
			PollID  string `json:"poll_id"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || (req.ChatJID == "" && req.PollID == "") {
			http.Error(w, "POST with chat_jid or poll_id is required", http.StatusBadRequest)
			return
		}
		var pollID, chatJID, question string
		err := messageStore.db.QueryRow(`SELECT id, chat_jid, question FROM polls WHERE (? != '' AND id = ?) OR (? = '' AND chat_jid = ?) ORDER BY created_at DESC LIMIT 1`,
			req.PollID, req.PollID, req.PollID, req.ChatJID).Scan(&pollID, &chatJID, &question)
		if err != nil {
			writeResult(w, false, "no poll sent by the bridge was found")
			return
		}
		nomeDe := func(jid types.JID) string {
			if c, err := client.Store.Contacts.GetContact(context.Background(), jid); err == nil {
				if c.FullName != "" {
					return c.FullName
				}
				return c.PushName
			}
			return ""
		}
		rows, err := messageStore.db.Query("SELECT voter, voter_alt, options FROM poll_votes WHERE poll_id = ? ORDER BY voted_at", pollID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error reading votes: %v", err))
			return
		}
		defer rows.Close()
		votaram := map[string]bool{}
		var linhas []string
		for rows.Next() {
			var voter, alt, opts string
			rows.Scan(&voter, &alt, &opts)
			votou := opts != "null"
			votaram[voter], votaram[alt] = votou, votou
			// Em grupo com endereçamento por LID o votante vem como LID; o nome da agenda está no número.
			if alt == "" {
				if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), types.JID{User: voter, Server: types.HiddenUserServer}); err == nil && !pn.IsEmpty() {
					alt = pn.User
					votaram[alt] = opts != "null"
				}
			}
			numero := voter
			if alt != "" {
				numero = alt
			}
			nome := nomeDe(types.JID{User: numero, Server: types.DefaultUserServer})
			if opts == "null" {
				opts = "(tirou o voto)"
			}
			linhas = append(linhas, fmt.Sprintf("%s (%s): %s", nome, numero, opts))
		}
		saida := fmt.Sprintf("%s\npoll %s, %d vote(s)\n%s", question, pollID, len(linhas), strings.Join(linhas, "\n"))
		if group, err := types.ParseJID(chatJID); err == nil && group.Server == types.GroupServer {
			if info, err := client.GetGroupInfo(context.Background(), group); err == nil {
				var faltam []string
				for _, p := range info.Participants {
					if votaram[p.JID.User] || votaram[p.PhoneNumber.User] || p.JID.User == client.Store.GetLID().User || p.PhoneNumber.User == client.Store.GetJID().User {
						continue
					}
					jid := p.JID
					if !p.PhoneNumber.IsEmpty() {
						jid = p.PhoneNumber
					}
					faltam = append(faltam, fmt.Sprintf("%s (%s)", nomeDe(jid), jid.User))
				}
				saida += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(faltam), strings.Join(faltam, "\n"))
			}
		}
		writeResult(w, true, saida)
	})

	// Lista os membros de um grupo, um por linha, com o nome da agenda quando houver.
	http.HandleFunc("/api/group_info", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID string `json:"group_jid"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" {
			http.Error(w, "POST with group_jid is required", http.StatusBadRequest)
			return
		}
		group, err := types.ParseJID(req.GroupJID)
		if err == nil && group.Server != types.GroupServer {
			err = errors.New("not a group JID")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		info, err := client.GetGroupInfo(context.Background(), group)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error getting group info: %v", err))
			return
		}
		linhas := make([]string, 0, len(info.Participants))
		for _, p := range info.Participants {
			jid := p.JID
			if !p.PhoneNumber.IsEmpty() {
				jid = p.PhoneNumber
			}
			nome := ""
			if c, err := client.Store.Contacts.GetContact(context.Background(), jid); err == nil {
				nome = c.FullName
				if nome == "" {
					nome = c.PushName
				}
			}
			linhas = append(linhas, fmt.Sprintf("%s (%s)", nome, jid.User))
		}
		writeResult(w, true, fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(linhas), strings.Join(linhas, "\n")))
	})

	// Estado da conexão, para o MCP e o LaunchAgent saberem se a ponte está de pé e logada.
	http.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{
			"connected": client.IsConnected(),
			"logged_in": client.IsLoggedIn(),
		})
	})

	// Handler for downloading media
	http.HandleFunc("/api/download", func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Parse the request body
		var req DownloadMediaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.MessageID == "" || req.ChatJID == "" {
			http.Error(w, "Message ID and Chat JID are required", http.StatusBadRequest)
			return
		}

		// Download the media
		// O cliente Python espera até 180 s; depois disso não adianta continuar baixando.
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		success, mediaType, filename, path, err := downloadMedia(ctx, client, messageStore, req.MessageID, req.ChatJID)

		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Handle download result
		if !success || err != nil {
			errMsg := "Unknown error"
			if err != nil {
				errMsg = err.Error()
			}

			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(DownloadMediaResponse{
				Success: false,
				Message: fmt.Sprintf("Failed to download media: %s", errMsg),
			})
			return
		}

		// Send successful response
		json.NewEncoder(w).Encode(DownloadMediaResponse{
			Success:  true,
			Message:  fmt.Sprintf("Successfully downloaded %s media", mediaType),
			Filename: filename,
			Path:     path,
		})
	})

	// Tudo exige o token, menos o health (que não expõe nem envia nada).
	protegido := requireToken(token, http.DefaultServeMux.ServeHTTP)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Os pedidos são JSON pequenos (mídia vai por caminho de arquivo); 1 MiB sobra.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.URL.Path == "/api/health" {
			http.DefaultServeMux.ServeHTTP(w, r)
			return
		}
		protegido(w, r)
	})

	// Sem WriteTimeout: envio e download de mídia podem levar minutos e já têm prazo próprio.
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	return srv, nil
}
