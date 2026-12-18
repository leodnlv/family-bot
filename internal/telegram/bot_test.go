package telegram

import (
	"time"

	"github.com/go-telegram/bot/models"
	"strings"
	"testing"
)

func TestParseCommand(t *testing.T) {
	cases := map[string]string{
		"/pause":                "pause",
		"/pause@kit_kesa_bot":   "pause",
		"/reset now":            "reset",
		"/resume_all@any_bot x": "resume_all",
	}
	for in, want := range cases {
		if got, _, ok := parseCommand(in); !ok || got != want {
			t.Errorf("parseCommand(%q) = %q, %v", in, got, ok)
		}
	}
	if _, arg, _ := parseCommand("/newdir  gift ideas "); arg != "gift ideas" {
		t.Errorf("newdir arg = %q", arg)
	}
	for _, in := range []string{"pause", "/unknown", "hello /pause"} {
		if _, _, ok := parseCommand(in); ok {
			t.Errorf("parseCommand(%q) should not match", in)
		}
	}
}

func TestSplit(t *testing.T) {
	if got := split("short", 10); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short: %q", got)
	}

	para := strings.Repeat("a", 30) + "\n\n" + strings.Repeat("b", 30)
	got := split(para, 40)
	if len(got) != 2 || got[0] != strings.Repeat("a", 30) || got[1] != strings.Repeat("b", 30) {
		t.Fatalf("paragraph split: %q", got)
	}

	cyr := strings.Repeat("я", 25)
	for _, c := range split(cyr, 10) {
		if n := len([]rune(c)); n > 10 {
			t.Fatalf("chunk too long: %d runes", n)
		}
	}
}

func TestAudioOf(t *testing.T) {
	if _, ok := audioOf(&models.Message{Text: "hi"}); ok {
		t.Error("text message detected as audio")
	}
	f, ok := audioOf(&models.Message{Voice: &models.Voice{FileID: "v1", Duration: 7, FileSize: 1234}})
	if !ok || f.fileID != "v1" || f.name != "voice.oga" || f.duration != 7*time.Second || f.size != 1234 {
		t.Errorf("voice = %+v, %v", f, ok)
	}
	if f, _ := audioOf(&models.Message{VideoNote: &models.VideoNote{FileID: "n1"}}); f.fileID != "n1" {
		t.Errorf("video note = %+v", f)
	}
	if f, _ := audioOf(&models.Message{Audio: &models.Audio{FileID: "a1", FileName: "memo.m4a"}}); f.name != "memo.m4a" {
		t.Errorf("audio = %+v", f)
	}
}

func TestTranscriptCacheIsBounded(t *testing.T) {
	b := New(Options{})
	for i := 1; i <= transcriptsKept+5; i++ {
		b.rememberTranscript(i, "t")
	}
	if _, ok := b.transcript(1); ok {
		t.Error("oldest transcript should be evicted")
	}
	if _, ok := b.transcript(transcriptsKept + 5); !ok {
		t.Error("newest transcript missing")
	}
	if len(b.transcripts) != transcriptsKept {
		t.Errorf("kept %d transcripts", len(b.transcripts))
	}
}

func TestReplyToVoiceUsesTranscript(t *testing.T) {
	b := New(Options{})
	b.rememberTranscript(10, "купить молоко")
	msg := &models.Message{ReplyToMessage: &models.Message{ID: 10, Voice: &models.Voice{}}}
	if got := b.replyText(msg); got != "(voice) купить молоко" {
		t.Errorf("replyText = %q", got)
	}
}
