package main

import (
	"bytes"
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
