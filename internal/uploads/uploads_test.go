package uploads

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/bridge"
	"github.com/LeoFalco/readmark/internal/ratelimit"
	"github.com/google/uuid"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type fakeUploader struct {
	calls []string
	err   error
}

func (f *fakeUploader) Upload(_ context.Context, tenant uuid.UUID, filename string, data []byte) (bridge.Upload, error) {
	f.calls = append(f.calls, tenant.String()+" "+filename+" "+string(data))
	return bridge.Upload{}, f.err
}

func put(h http.Handler, id, authz, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle("PUT /uploads/{id}", h)
	r := httptest.NewRequest(http.MethodPut, "/uploads/"+id, strings.NewReader(body))
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestUploadThenGet(t *testing.T) {
	c := &clock{time.Unix(1_000_000, 0)}
	s := NewStore(time.Minute, 5, c.now)
	a, b := uuid.New(), uuid.New()
	up := &fakeUploader{}
	h := &Handler{Store: s, Uploader: up}

	r, err := s.Reserve(a, "shot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Claim(a, r.ID); !errors.Is(err, ErrNotUploaded) {
		t.Fatalf("before the PUT: %v", err)
	}
	w := put(h, r.ID, "Bearer "+r.Secret, "png bytes")
	if w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	var body map[string]string
	json.Unmarshal(w.Body.Bytes(), &body)
	if body["upload_id"] != r.ID || body["expires_at"] == "" {
		t.Fatalf("answer %v", body)
	}
	if len(up.calls) != 1 || up.calls[0] != a.String()+" shot.png png bytes" {
		t.Fatalf("uploader calls %v", up.calls)
	}
	_, release, err := s.Claim(a, r.ID)
	if err != nil {
		t.Fatalf("after the PUT: %v", err)
	}
	if _, _, err := s.Claim(a, r.ID); !errors.Is(err, ErrSending) {
		t.Fatalf("second claim while sending: %v", err)
	}
	release(false)
	if _, _, err := s.Claim(b, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant got the upload: %v", err)
	}
	if w := put(h, r.ID, "Bearer "+r.Secret, "again"); w.Code != http.StatusConflict {
		t.Fatalf("second PUT: %d", w.Code)
	}

	// The file lives for the TTL counted from the upload, then goes.
	c.t = c.t.Add(59 * time.Second)
	_, release, err = s.Claim(a, r.ID)
	if err != nil {
		t.Fatalf("within the TTL, after a failed send: %v", err)
	}
	release(false)
	c.t = c.t.Add(2 * time.Second)
	if _, _, err := s.Claim(a, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after the TTL: %v", err)
	}
}

func TestClaimSentForgetsTheUpload(t *testing.T) {
	s := NewStore(time.Minute, 5, nil)
	a := uuid.New()
	r, _ := s.Reserve(a, "a.jpg")
	if w := put(&Handler{Store: s, Uploader: &fakeUploader{}}, r.ID, "Bearer "+r.Secret, "x"); w.Code != http.StatusOK {
		t.Fatalf("PUT: %d", w.Code)
	}
	_, release, err := s.Claim(a, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	release(true)
	if _, _, err := s.Claim(a, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after a send: %v", err)
	}
}

func TestPutRefusals(t *testing.T) {
	c := &clock{time.Unix(1_000_000, 0)}
	s := NewStore(time.Minute, 5, c.now)
	a := uuid.New()
	up := &fakeUploader{}
	h := &Handler{Store: s, Uploader: up}
	r, _ := s.Reserve(a, "doc.pdf")

	cases := []struct {
		name, id, authz string
		code            int
	}{
		{"no secret", r.ID, "", http.StatusUnauthorized},
		{"wrong secret", r.ID, "Bearer nope", http.StatusUnauthorized},
		{"not bearer", r.ID, "Basic " + r.Secret, http.StatusUnauthorized},
		{"unknown id", "missing", "Bearer " + r.Secret, http.StatusNotFound},
	}
	for _, tc := range cases {
		if w := put(h, tc.id, tc.authz, "x"); w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
	}
	if len(up.calls) != 0 {
		t.Fatalf("refused PUTs reached WhatsApp: %v", up.calls)
	}

	c.t = c.t.Add(time.Minute)
	if w := put(h, r.ID, "Bearer "+r.Secret, "x"); w.Code != http.StatusNotFound {
		t.Fatalf("expired reservation: %d", w.Code)
	}
}

func TestPutTooLarge(t *testing.T) {
	s := NewStore(time.Minute, 5, nil)
	up := &fakeUploader{}
	r, _ := s.Reserve(uuid.New(), "big.bin")
	w := put(&Handler{Store: s, Uploader: up}, r.ID, "Bearer "+r.Secret, strings.Repeat("x", bridge.MaxFileSize+1))
	if w.Code != http.StatusRequestEntityTooLarge || len(up.calls) != 0 {
		t.Fatalf("PUT of 16 MiB + 1: %d, calls %d", w.Code, len(up.calls))
	}
	// The reservation stays usable after a refused file.
	if w := put(&Handler{Store: s, Uploader: up}, r.ID, "Bearer "+r.Secret, "small"); w.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
}

func TestPutUploadFailures(t *testing.T) {
	s := NewStore(time.Minute, 5, nil)
	r, _ := s.Reserve(uuid.New(), "a.jpg")
	for _, tc := range []struct {
		err  error
		code int
	}{
		{bridge.ErrNotConnected, http.StatusConflict},
		{errors.New("media server down"), http.StatusBadGateway},
	} {
		w := put(&Handler{Store: s, Uploader: &fakeUploader{err: tc.err}}, r.ID, "Bearer "+r.Secret, "x")
		if w.Code != tc.code {
			t.Errorf("%v: %d, want %d", tc.err, w.Code, tc.code)
		}
	}
	if w := put(&Handler{Store: s, Uploader: &fakeUploader{}}, r.ID, "Bearer "+r.Secret, "x"); w.Code != http.StatusOK {
		t.Fatalf("retry after failures: %d %s", w.Code, w.Body)
	}
}

func TestPutRateLimited(t *testing.T) {
	s := NewStore(time.Minute, 5, nil)
	a := uuid.New()
	r, _ := s.Reserve(a, "a.jpg")
	limiter := ratelimit.New(1, time.Minute, time.Now)
	limiter.Allow(a.String())
	up := &fakeUploader{}
	h := &Handler{Store: s, Uploader: up, Limit: func(tenant uuid.UUID) error { return limiter.Check(tenant.String(), "requests") }}
	if w := put(h, r.ID, "Bearer "+r.Secret, "x"); w.Code != http.StatusTooManyRequests || len(up.calls) != 0 {
		t.Fatalf("over the limit: %d, calls %d", w.Code, len(up.calls))
	}
}

func TestReserveLimitAndDelete(t *testing.T) {
	s := NewStore(time.Minute, 2, nil)
	a, b := uuid.New(), uuid.New()
	r1, _ := s.Reserve(a, "1.jpg")
	if _, err := s.Reserve(a, "2.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(a, "3.jpg"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("third reservation: %v", err)
	}
	if _, err := s.Reserve(b, "1.jpg"); err != nil {
		t.Fatalf("other tenant is not limited by A: %v", err)
	}
	s.Delete(r1.ID)
	if _, err := s.Reserve(a, "3.jpg"); err != nil {
		t.Fatalf("after Delete: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	s := NewStore(0, 0, nil)
	if s.TTL() != DefaultTTL || s.maxPerTenant != DefaultMaxPerTenant {
		t.Fatalf("defaults %v %d", s.TTL(), s.maxPerTenant)
	}
}
