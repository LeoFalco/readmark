package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzeOggOpusTruncated(t *testing.T) {
	// Cabeçalho de página com 1 segmento de 255 bytes, mas o arquivo acaba antes.
	page := make([]byte, 28)
	copy(page, "OggS")
	page[26] = 1
	page[27] = 255
	data := append(page, []byte("OpusHead")...)
	if _, _, err := analyzeOggOpus(data); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMediaFileNameStaysInDir(t *testing.T) {
	for _, c := range [][2]string{{"../../x", "a.pdf"}, {"id", "a/b.pdf"}, {"id", "../../../etc/passwd"}, {"../..", ""}} {
		name := mediaFileName(c[0], c[1])
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			t.Errorf("mediaFileName(%q, %q) = %q", c[0], c[1], name)
		}
	}
}

func TestPlaceholderWaveformStableForSameDuration(t *testing.T) {
	// Mesma duração tem que gerar a mesma forma de onda em todo envio.
	if !bytes.Equal(placeholderWaveform(12), placeholderWaveform(12)) {
		t.Fatal("waveform changed between calls with the same duration")
	}
}

func TestReadMediaFileRefusesSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(p string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	photo := write(filepath.Join(dir, "fotos", "a.jpg"))
	downloaded := write(filepath.Join("store", "5511999@s.whatsapp.net", "b.jpg"))
	key := write(filepath.Join(dir, ".ssh", "id_rsa"))
	token := write(filepath.Join("store", "api_token"))
	link := filepath.Join(dir, "inocente.txt")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{photo, downloaded} {
		if _, err := readMediaFile(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range []string{key, token, filepath.Join(dir, "store", "api_token"), link, filepath.Join(dir, "fotos")} {
		if _, err := readMediaFile(p); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
}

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
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jpg")
	if err := writeFileAtomic(path, []byte("conteudo")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "conteudo" {
		t.Fatalf("got %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary file left behind: %d entries", len(entries))
	}
}
