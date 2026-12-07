package main

import (
	"fmt"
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
	port := busy.Addr().(*net.TCPAddr).Port

	// Porta ocupada: erro na hora, em vez de seguir no ar sem API.
	if _, err := startRESTServer(nil, nil, port, make(chan error, 1)); err == nil {
		t.Fatal("expected an error with the port in use")
	}

	busy.Close()
	srv, err := startRESTServer(nil, nil, port, make(chan error, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	token, err := os.ReadFile("store/api_token")
	if err != nil {
		t.Fatal(err)
	}

	// Corpo acima de 1 MiB é recusado antes de virar JSON.
	big := `{"recipient":"` + strings.Repeat("x", 2<<20) + `"}`
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/api/send", port), strings.NewReader(big))
	req.Header.Set("Authorization", "Bearer "+string(token))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// Sem o limite o JSON é válido e o erro seria outro ("Message or media path is required").
	if !strings.Contains(string(body), "Invalid request format") {
		t.Errorf("oversized body was decoded: %d %s", resp.StatusCode, body)
	}

	// O token vem antes do método: sem ele, qualquer rota protegida responde 401.
	status := func(method, path, tok string) int {
		t.Helper()
		req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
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
		{"GET", "/api/nao-existe", string(token), http.StatusNotFound},
	} {
		if got := status(c.method, c.path, c.tok); got != c.want {
			t.Errorf("%s %s (token=%t): %d, want %d", c.method, c.path, c.tok != "", got, c.want)
		}
	}
}

func TestParseJIDParam(t *testing.T) {
	for _, c := range []struct {
		in    string
		group bool
		ok    bool
	}{
		{"5511999@s.whatsapp.net", false, true},
		{"123-456@g.us", true, true},
		{"5511999@s.whatsapp.net", true, false},
		{"@s.whatsapp.net", false, false},
	} {
		if _, err := parseJIDParam(c.in, c.group); (err == nil) != c.ok {
			t.Errorf("parseJIDParam(%q, %t) err = %v, want ok=%t", c.in, c.group, err, c.ok)
		}
	}
}
