package whatsapp

import "time"

const (
	HistoryAnswerTimeout = 45 * time.Second
	// DefaultHistoryCount is the count whatsmeow recommends per history request.
	DefaultHistoryCount = 50

	// How long after sending WhatsApp still applies an edit and a delete for everyone.
	EditWindow   = 15 * time.Minute
	DeleteWindow = 60 * time.Hour

	// WhatsApp's limits for a poll.
	MinPollOptions = 2
	MaxPollOptions = 12
)

const (
	TypingText   = "typing"
	TypingAudio  = "recording"
	TypingPaused = "paused"
)

var TypingStates = []string{TypingText, TypingAudio, TypingPaused}
