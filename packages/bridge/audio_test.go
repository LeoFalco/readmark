package main

import (
	"bytes"
	"testing"
)

func TestAnalyzeOggOpusTruncated(t *testing.T) {
	// A page header with 1 segment of 255 bytes, but the file ends before the segment.
	page := make([]byte, 28)
	copy(page, "OggS")
	page[26] = 1
	page[27] = 255
	data := append(page, []byte("OpusHead")...)
	if _, _, err := analyzeOggOpus(data); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPlaceholderWaveformStableForSameDuration(t *testing.T) {
	// The same duration must give the same waveform on every send.
	if !bytes.Equal(placeholderWaveform(12), placeholderWaveform(12)) {
		t.Fatal("waveform changed between calls with the same duration")
	}
}

// The parser reads bytes from any file, so it must not panic or hang.
func FuzzAnalyzeOggOpus(f *testing.F) {
	page := make([]byte, 28)
	copy(page, "OggS")
	page[26] = 1
	page[27] = 255
	f.Add(append(page, []byte("OpusHead")...))
	f.Add([]byte("OggS"))
	f.Fuzz(func(t *testing.T, data []byte) {
		analyzeOggOpus(data)
	})
}
