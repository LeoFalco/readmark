package login

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// signer signs cookie values with HMAC-SHA256. The cookie name is part of the signed data, so a
// value cannot be moved from one cookie to another.
type signer struct {
	key []byte
}

func newSigner(key []byte, purpose string) signer {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("hub cookie key: " + purpose))
	return signer{key: m.Sum(nil)}
}

func (s signer) mac(name, payload string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(name))
	m.Write([]byte{0})
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// encode returns the signed cookie value for v.
func (s signer) encode(name string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + base64.RawURLEncoding.EncodeToString(s.mac(name, payload)), nil
}

var errBadCookie = errors.New("login: bad cookie")

// decode checks the signature of value and unmarshals it into v.
func (s signer) decode(name, value string, v any) error {
	payload, sig, ok := strings.Cut(value, ".")
	if !ok {
		return errBadCookie
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(name, payload)) {
		return errBadCookie
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return errBadCookie
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errBadCookie
	}
	return nil
}

// cookieName is the name the browser stores: on https it carries the __Host- prefix, which makes
// the browser accept the cookie only when it is Secure, has Path=/ and no Domain, so a sibling
// subdomain cannot set or shadow it. Plain http (local development, tests) cannot use the prefix.
func (s *Service) cookieName(name string) string {
	if s.secure {
		return "__Host-" + name
	}
	return name
}

// setCookie writes a signed, HttpOnly, SameSite=Lax cookie. Secure is set when the service runs on
// https (always in production; tests run on plain http).
func (s *Service) setCookie(w http.ResponseWriter, name string, v any, ttl time.Duration) error {
	value, err := s.signer.encode(name, v)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(name),
		Value:    value,
		Path:     "/",
		MaxAge:   int(ttl / time.Second),
		Expires:  s.now().Add(ttl),
		Secure:   s.secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func (s *Service) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(name),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   s.secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Service) readCookie(r *http.Request, name string, v any) error {
	c, err := r.Cookie(s.cookieName(name))
	if err != nil {
		return err
	}
	return s.signer.decode(name, c.Value, v)
}
