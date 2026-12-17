// Package logintest provides a fake upstream OAuth provider for tests of the login flow.
package logintest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/LeoFalco/hub/internal/login"
	"golang.org/x/oauth2"
)

// Fake is an upstream OAuth 2.0 provider that signs in whichever account is set with SetUser.
// Its authorize endpoint redirects straight back, as if the user approved.
type Fake struct {
	Server *httptest.Server

	mu     sync.Mutex
	user   login.Identity
	codes  map[string]pending // code -> PKCE challenge and user
	tokens map[string]login.Identity
	n      int
}

type pending struct {
	challenge string
	user      login.Identity
}

// NewFake starts a fake provider, closed when the test ends.
func NewFake(t testing.TB) *Fake {
	f := &Fake{codes: map[string]pending{}, tokens: map[string]login.Identity{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", f.authorize)
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("GET /user", f.userinfo)
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

// SetUser sets the account the next logins sign in as.
func (f *Fake) SetUser(id login.Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.user = id
}

// Provider returns the login.Provider named "fake" that talks to f.
func (f *Fake) Provider() login.Provider {
	return login.Provider{
		Name:  "fake",
		Label: "Fake",
		OAuth2: oauth2.Config{
			ClientID:     "fake-client",
			ClientSecret: "fake-secret",
			Endpoint: oauth2.Endpoint{
				AuthURL:   f.Server.URL + "/authorize",
				TokenURL:  f.Server.URL + "/token",
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		FetchIdentity: func(ctx context.Context, c *http.Client) (login.Identity, error) {
			resp, err := c.Get(f.Server.URL + "/user")
			if err != nil {
				return login.Identity{}, err
			}
			defer resp.Body.Close()
			var id login.Identity
			err = json.NewDecoder(resp.Body).Decode(&id)
			return id, err
		},
	}
}

func (f *Fake) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "pkce required", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.n++
	code := "code-" + strings.Repeat("x", f.n)
	f.codes[code] = pending{challenge: q.Get("code_challenge"), user: f.user}
	f.mu.Unlock()
	u, _ := url.Parse(q.Get("redirect_uri"))
	v := u.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	tok := "tok-" + r.PostForm.Get("code")
	f.tokens[tok] = p.user
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": 3600})
}

func (f *Fake) userinfo(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	id, ok := f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	f.mu.Unlock()
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	json.NewEncoder(w).Encode(id)
}

// NoRedirectClient returns an HTTP client with a cookie jar that does not follow redirects, so
// tests can step through them.
func NoRedirectClient(t testing.TB) *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Login signs c in through the fake provider: it opens loginURL (a /login/{provider} URL of the
// service at base), follows the redirects through the provider and the callback, and returns the
// final redirect location.
func Login(t testing.TB, c *http.Client, base, loginURL string) string {
	t.Helper()
	next := loginURL
	for i := 0; i < 5; i++ {
		u, err := url.Parse(next)
		if err != nil {
			t.Fatal(err)
		}
		if !u.IsAbs() {
			b, _ := url.Parse(base)
			u = b.ResolveReference(u)
		}
		resp, err := c.Get(u.String())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("GET %s: status %d", u.Path, resp.StatusCode)
		}
		next = resp.Header.Get("Location")
		if strings.HasPrefix(u.Path, "/auth/callback/") {
			return next
		}
	}
	t.Fatal("login did not reach the callback")
	return ""
}
