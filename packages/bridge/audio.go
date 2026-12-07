package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
)

// analyzeOggOpus reads the duration of an Ogg Opus file from the granule of its last page and generates a synthetic waveform.
func analyzeOggOpus(data []byte) (duration uint32, waveform []byte, err error) {
	if len(data) < 4 || string(data[0:4]) != "OggS" {
		return 0, nil, errors.New("not a valid Ogg file (missing OggS signature)")
	}

	var lastGranule uint64
	const sampleRate = 48000 // granule do Opus é sempre em 48 kHz
	var preSkip uint16 = 0
	var foundOpusHead bool

	for i := 0; i < len(data); {
		if i+27 >= len(data) {
			break
		}

		if string(data[i:i+4]) != "OggS" {
			i++
			continue
		}

		granulePos := binary.LittleEndian.Uint64(data[i+6 : i+14])
		pageSeqNum := binary.LittleEndian.Uint32(data[i+18 : i+22])
		numSegments := int(data[i+26])

		if i+27+numSegments >= len(data) {
			break
		}
		segmentTable := data[i+27 : i+27+numSegments]

		pageSize := 27 + numSegments
		for _, segLen := range segmentTable {
			pageSize += int(segLen)
		}
		if i+pageSize > len(data) {
			break
		}

		// The OpusHead packet is in the first pages.
		if !foundOpusHead && pageSeqNum <= 1 {
			pageData := data[i : i+pageSize]
			headPos := bytes.Index(pageData, []byte("OpusHead"))
			if headPos >= 0 {
				// OpusHead format: Magic(8) + Version(1) + Channels(1) + PreSkip(2) + SampleRate(4) + ...
				// PreSkip is at offset 10 of "OpusHead". The header SampleRate is only the original rate of
				// the recording: the Ogg Opus granule is always 48 kHz (RFC 7845), so it is not used.
				if headPos+12 <= len(pageData) {
					preSkip = binary.LittleEndian.Uint16(pageData[headPos+10 : headPos+12])
					foundOpusHead = true
					appLog.Debugf("Found OpusHead: sampleRate=%d, preSkip=%d", sampleRate, preSkip)
				}
			}
		}

		if granulePos != 0 {
			lastGranule = granulePos
		}

		i += pageSize
	}

	if !foundOpusHead {
		appLog.Warnf("OpusHead not found, using default values")
	}

	if lastGranule > uint64(preSkip) {
		durationSeconds := float64(lastGranule-uint64(preSkip)) / float64(sampleRate)
		duration = uint32(math.Ceil(durationSeconds))
		appLog.Debugf("Calculated Opus duration from granule: %f seconds (lastGranule=%d)",
			durationSeconds, lastGranule)
	} else {
		appLog.Warnf("No valid granule position found, using estimation")
		durationEstimate := float64(len(data)) / 2000.0 // rough estimate, used only when no granule was found
		duration = uint32(durationEstimate)
	}

	if duration < 1 {
		duration = 1
	}

	waveform = placeholderWaveform(duration)

	appLog.Infof("Ogg Opus analysis: size=%d bytes, calculated duration=%d sec, waveform=%d bytes",
		len(data), duration, len(waveform))

	return duration, waveform, nil
}

// placeholderWaveform generates a synthetic waveform. The file is not decoded, so the waveform
// only imitates speech, with a variation that depends on the duration.
func placeholderWaveform(duration uint32) []byte {
	// WhatsApp expects a 64-byte waveform for voice messages
	const waveformLength = 64
	waveform := make([]byte, waveformLength)

	// A local generator seeded with the duration, so that the same duration gives the same waveform.
	// The global rand.Seed is ignored from Go 1.24 on.
	rng := rand.New(rand.NewSource(int64(duration)))

	// Longer messages get a higher frequency.
	baseAmplitude := 35.0
	frequencyFactor := float64(min(int(duration), 120)) / 30.0

	for i := range waveform {
		pos := float64(i) / float64(waveformLength)

		// The sum of sine waves with different frequencies imitates the variation of speech.
		val := baseAmplitude * math.Sin(pos*math.Pi*frequencyFactor*8)
		val += (baseAmplitude / 2) * math.Sin(pos*math.Pi*frequencyFactor*16)

		val += (rng.Float64() - 0.5) * 15

		fadeInOut := math.Sin(pos * math.Pi)
		val = val * (0.7 + 0.3*fadeInOut)

		// 50 is the baseline of a voice on the WhatsApp 0 to 100 scale.
		val = val + 50

		val = min(max(val, 0), 100)

		waveform[i] = byte(val)
	}

	return waveform
}
