//go:build upstream

// Voice messages: sending any audio file as a WhatsApp voice note, and transcribing received ones locally.
package mcp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/LeoFalco/hub/internal/bridgeapi"
)

var (
	ffmpegPath = "ffmpeg"
	whisperCLI = envOr("WHISPER_CLI", "whisper-cli")
	// whisper.cpp model in GGML format; see the README for the download.
	whisperModel = envOr("WHISPER_MODEL", filepath.Join(homeDir(), ".cache", "whisper-cpp", "ggml-large-v3-turbo-q5_0.bin"))
)

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

// convertAudio runs ffmpeg into a temporary file with the given extension, which the caller removes.
func convertAudio(input, ext string, codecArgs ...string) (string, error) {
	if info, err := os.Stat(input); err != nil || info.IsDir() {
		return "", fmt.Errorf("input file not found: %s", input)
	}
	tmp, err := os.CreateTemp("", "whatsapp-*"+ext)
	if err != nil {
		return "", err
	}
	tmp.Close()
	args := append(append([]string{"-i", input}, codecArgs...), "-y", tmp.Name())
	out, err := exec.Command(ffmpegPath, args...).CombinedOutput()
	if err != nil {
		os.Remove(tmp.Name())
		if missingCommand(err) {
			return "", errors.New("ffmpeg is not installed")
		}
		return "", fmt.Errorf("ffmpeg failed: %s", strings.TrimSpace(string(out)))
	}
	return tmp.Name(), nil
}

// convertToOpusOgg makes a WhatsApp voice note: Opus in an Ogg container.
func convertToOpusOgg(input string) (string, error) {
	return convertAudio(input, ".ogg", "-c:a", "libopus", "-b:a", "32k", "-ar", "24000", "-application", "voip",
		"-vbr", "on", "-compression_level", "10", "-frame_duration", "60")
}

func sendAudioMessage(a bridgeapi.SendFileRequest) Result {
	// Nothing to convert when the file is already Ogg Opus, or when read-only mode will refuse the send.
	if readOnly || strings.HasSuffix(a.MediaPath, ".ogg") {
		return write(bridgeapi.SendFile, a)
	}
	path, err := convertToOpusOgg(a.MediaPath)
	if err != nil {
		return Result{Message: fmt.Sprintf("Error converting file to opus ogg: %v", err)}
	}
	defer os.Remove(path)
	a.MediaPath = path
	return write(bridgeapi.SendFile, a)
}

// transcribe runs whisper.cpp, which reads WAV but not the Opus of WhatsApp voice notes.
func transcribe(audioPath string) (string, error) {
	wav, err := convertAudio(audioPath, ".wav", "-ar", "16000", "-ac", "1")
	if err != nil {
		return "", err
	}
	defer os.Remove(wav)
	cmd := exec.Command(whisperCLI, "-l", "pt", "-m", whisperModel, "-f", wav, "-np", "-nt")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if missingCommand(err) {
			return "", fmt.Errorf("%s is not installed (brew install whisper-cpp)", whisperCLI)
		}
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	// whisper.cpp prints one line per segment, each starting with a space.
	return strings.Join(strings.Fields(string(out)), " "), nil
}

func transcribeAudio(ref bridgeapi.MessageRef) Result {
	download := downloadMedia(ref)
	if !download.Success {
		return download
	}
	text, err := transcribe(download.FilePath)
	if err != nil {
		return Result{Message: fmt.Sprintf("Transcription failed: %v", err), FilePath: download.FilePath}
	}
	return Result{Success: true, Text: &text, FilePath: download.FilePath}
}

// missingCommand tells whether the command was not found, on the PATH or at its absolute path.
func missingCommand(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}
