package oauth

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// Registration limits.
const (
	maxRegisterBody   = 16 << 10
	maxRedirectURIs   = 10
	maxRedirectURILen = 1000
	maxClientNameLen  = 100
)

type registerRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
}

type registerResponse struct {
	ClientID                string   `json:"client_id"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if cors(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.allowRegister != nil && !s.allowRegister(r) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "too_many_requests", "registration rate limit reached")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRegisterBody+1))
	if err != nil || len(body) > maxRegisterBody {
		writeError(w, http.StatusBadRequest, "invalid_client_metadata", "request body too large")
		return
	}
	var req registerRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_client_metadata", "body is not valid JSON client metadata")
		return
	}

	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		writeError(w, http.StatusBadRequest, "invalid_redirect_uri", "between 1 and 10 redirect_uris are required")
		return
	}
	for _, u := range req.RedirectURIs {
		if err := validateRedirectURI(u); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
	}
	// Public clients only. A client asking for a secret-based method gets "none" back (RFC 7591
	// lets the server replace requested metadata).
	for _, g := range req.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			writeError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported grant type")
			return
		}
	}
	for _, rt := range req.ResponseTypes {
		if rt != "code" {
			writeError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported response type")
			return
		}
	}
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "Unnamed client"
	}
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxClientNameLen || strings.ContainsFunc(name, isControl) {
		writeError(w, http.StatusBadRequest, "invalid_client_metadata", "client_name is too long or invalid")
		return
	}

	clientID := newToken("hub_client_")
	var issued int64
	err = s.pool.QueryRow(r.Context(), `INSERT INTO oauth_clients (client_id, name, redirect_uris)
		VALUES ($1, $2, $3) RETURNING extract(epoch FROM created_at)::bigint`,
		clientID, name, req.RedirectURIs).Scan(&issued)
	if err != nil {
		slog.Error("oauth: register client", "err", err)
		writeError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	writeJSON(w, http.StatusCreated, registerResponse{
		ClientID:                clientID,
		ClientIDIssuedAt:        issued,
		ClientName:              name,
		RedirectURIs:            req.RedirectURIs,
		TokenEndpointAuthMethod: "none",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		Scope:                   ScopeRead + " " + ScopeSend,
	})
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// validateRedirectURI accepts https URLs and http URLs on a loopback host, without fragment or
// user info.
func validateRedirectURI(raw string) error {
	if raw == "" || len(raw) > maxRedirectURILen || strings.ContainsFunc(raw, isControl) {
		return errors.New("redirect_uri is empty, too long or invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return errors.New("redirect_uri must be an absolute URL")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("redirect_uri must not have a fragment")
	}
	if u.User != nil {
		return errors.New("redirect_uri must not have user info")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopback(u.Hostname()) {
			return nil
		}
		return errors.New("http redirect_uri is allowed only on localhost or a loopback address")
	}
	return errors.New("redirect_uri must use https (or http on loopback)")
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// matchRedirectURI reports whether got is one of the registered URIs: an exact match, or for
// loopback http URIs a match that ignores the port (RFC 8252 section 7.3).
func matchRedirectURI(registered []string, got string) bool {
	if slices.Contains(registered, got) {
		return true
	}
	g, err := url.Parse(got)
	if err != nil || g.Scheme != "http" || !isLoopback(g.Hostname()) {
		return false
	}
	for _, reg := range registered {
		r, err := url.Parse(reg)
		if err != nil || r.Scheme != "http" || !isLoopback(r.Hostname()) {
			continue
		}
		if r.Hostname() == g.Hostname() && r.EscapedPath() == g.EscapedPath() && r.RawQuery == g.RawQuery &&
			g.Fragment == "" && g.User == nil {
			return true
		}
	}
	return false
}
