package prompt

import (
	"testing"
	"time"
)

func TestEnvelopeVoice(t *testing.T) {
	at := time.Date(2026, 12, 3, 17, 4, 0, 0, time.UTC)
	e := Envelope{From: "Лёша", Topic: "General", At: at, Voice: "напомни про молоко", Text: "срочно"}
	want := "[from: Лёша | topic: General | Thu 2026-12-03 17:04 UTC | voice, transcribed]\nнапомни про молоко\n(caption: срочно)"
	if got := e.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	e.Voice = ""
	if got := e.String(); got != "[from: Лёша | topic: General | Thu 2026-12-03 17:04 UTC]\nсрочно" {
		t.Errorf("text envelope changed: %q", got)
	}
}
