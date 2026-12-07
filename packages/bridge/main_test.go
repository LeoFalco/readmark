package main

import (
	"bytes"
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
