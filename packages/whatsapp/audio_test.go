package whatsapp

import (
	"bytes"
	"testing"
)

func TestPlaceholderWaveformStableForSameDuration(t *testing.T) {
	// The same duration must give the same waveform on every send.
	if !bytes.Equal(placeholderWaveform(12), placeholderWaveform(12)) {
		t.Fatal("waveform changed between calls with the same duration")
	}
}

// The parser reads bytes from any file, so it must not panic or hang.
func FuzzAnalyzeOggOpus(f *testing.F) {
	// A page header with 1 segment of 255 bytes, but the file ends before the segment.
	page := make([]byte, 28)
	copy(page, "OggS")
	page[26] = 1
	page[27] = 255
	f.Add(append(page, []byte("OpusHead")...))
	f.Add([]byte("OggS"))
	f.Fuzz(func(t *testing.T, data []byte) {
		AnalyzeOggOpus(data)
	})
}
