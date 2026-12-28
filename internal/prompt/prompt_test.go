package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leodnlv/family-bot/internal/store"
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

func TestLoadPersona(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")

	if got, err := LoadPersona(path); err != nil || got != DefaultPersona {
		t.Fatalf("missing file: got %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadPersona(path); got != DefaultPersona {
		t.Errorf("blank file should fall back to default, got %q", got)
	}
	if err := os.WriteFile(path, []byte("Your name is Ботя."), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadPersona(path); got != "Your name is Ботя." {
		t.Errorf("got %q", got)
	}
	if _, err := LoadPersona(dir); err == nil {
		t.Error("expected an error when the path is a directory")
	}
}

func TestSystemIncludesPersonaAndPeople(t *testing.T) {
	got, err := System([]store.Person{{Name: "Анна", Preferences: map[string]string{"tone": "calm"}}}, "\nYour name is Ботя.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- Анна — preferences: tone: calm;", "# Family customization", "Your name is Ботя.\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if strings.Index(got, "Ботя") < strings.Index(got, "# Family customization") {
		t.Error("persona text leaked into the generic part of the prompt")
	}
}
