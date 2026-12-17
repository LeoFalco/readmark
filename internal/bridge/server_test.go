//go:build upstream

package bridge

import (
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestStartRESTServer(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("store", 0700); err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	addr := busy.Addr().String()

	// Port in use: fail at once instead of running without an API.
	if _, err := startRESTServer(nil, addr, make(chan error, 1)); err == nil {
		t.Fatal("expected an error with the port in use")
	}

	busy.Close()
	srv, err := startRESTServer(nil, addr, make(chan error, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	token, err := os.ReadFile("store/api_token")
	if err != nil {
		t.Fatal(err)
	}

	// A body over 1 MiB is refused before it is decoded as JSON.
	big := `{"recipient":"` + strings.Repeat("x", 2<<20) + `"}`
	req, _ := http.NewRequest("POST", "http://"+addr+"/api/send", strings.NewReader(big))
	req.Header.Set("Authorization", "Bearer "+string(token))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// Without the limit the JSON is valid and the error is the usage text instead.
	if !strings.Contains(string(body), "Invalid request format") {
		t.Errorf("oversized body was decoded: %d %s", resp.StatusCode, body)
	}

	// The token check comes before the method check: without a token, any protected route answers 401.
	status := func(method, path, tok string) int {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+addr+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct {
		method, path, tok string
		want              int
	}{
		{"POST", "/api/send", "", http.StatusUnauthorized},
		{"GET", "/api/send", "", http.StatusUnauthorized},
		{"GET", "/api/send", string(token), http.StatusMethodNotAllowed},
		{"GET", "/api/does-not-exist", string(token), http.StatusNotFound},
	} {
		if got := status(c.method, c.path, c.tok); got != c.want {
			t.Errorf("%s %s (token=%t): %d, want %d", c.method, c.path, c.tok != "", got, c.want)
		}
	}
}

func TestLoadAPITokenKeepsExistingToken(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("store", 0700); err != nil {
		t.Fatal(err)
	}
	first, err := loadAPIToken()
	if err != nil || len(first) != 64 {
		t.Fatalf("token = %q, %v", first, err)
	}
	if again, err := loadAPIToken(); again != first || err != nil {
		t.Errorf("second load = %q, %v; want the same token", again, err)
	}
}

func TestStartRESTServerFailsWithoutToken(t *testing.T) {
	t.Chdir(t.TempDir())
	// A directory where the token file goes can be neither read nor written.
	if err := os.MkdirAll("store/api_token", 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	if _, err := startRESTServer(nil, addr, make(chan error, 1)); err == nil || !strings.Contains(err.Error(), "API token") {
		t.Fatalf("err = %v, want a token error", err)
	}
	// The port is released, so a later start can bind it.
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Errorf("port still bound: %v", err)
	} else {
		ln.Close()
	}
}
