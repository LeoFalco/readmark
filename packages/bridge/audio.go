package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
)

// analyzeOggOpus lê a duração de um Ogg Opus pelo granule da última página e gera uma forma de onda sintética.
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

		// O OpusHead fica nas primeiras páginas.
		if !foundOpusHead && pageSeqNum <= 1 {
			pageData := data[i : i+pageSize]
			headPos := bytes.Index(pageData, []byte("OpusHead"))
			if headPos >= 0 {
				// OpusHead format: Magic(8) + Version(1) + Channels(1) + PreSkip(2) + SampleRate(4) + ...
				// PreSkip fica no offset 10 do "OpusHead". O SampleRate do cabeçalho é só a taxa original
				// da gravação: o granule do Ogg Opus é sempre em 48 kHz (RFC 7845), então não o usamos.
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
		durationEstimate := float64(len(data)) / 2000.0 // estimativa grosseira, só quando falta o granule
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

// placeholderWaveform gera uma forma de onda sintética: o arquivo não é decodificado, então
// a onda só imita uma fala, com variação que depende da duração.
func placeholderWaveform(duration uint32) []byte {
	// WhatsApp expects a 64-byte waveform for voice messages
	const waveformLength = 64
	waveform := make([]byte, waveformLength)

	// Gerador próprio com a duração como semente, para a mesma duração dar a mesma forma de onda.
	// O rand.Seed global é ignorado a partir do Go 1.24.
	rng := rand.New(rand.NewSource(int64(duration)))

	// Mensagens mais longas ganham frequência maior.
	baseAmplitude := 35.0
	frequencyFactor := float64(min(int(duration), 120)) / 30.0

	for i := range waveform {
		pos := float64(i) / float64(waveformLength)

		// Senoides de frequências diferentes somadas imitam a variação de uma fala.
		val := baseAmplitude * math.Sin(pos*math.Pi*frequencyFactor*8)
		val += (baseAmplitude / 2) * math.Sin(pos*math.Pi*frequencyFactor*16)

		val += (rng.Float64() - 0.5) * 15

		fadeInOut := math.Sin(pos * math.Pi)
		val = val * (0.7 + 0.3*fadeInOut)

		// 50 é a linha de base de uma voz na escala 0 a 100 do WhatsApp.
		val = val + 50

		val = min(max(val, 0), 100)

		waveform[i] = byte(val)
	}

	return waveform
}
