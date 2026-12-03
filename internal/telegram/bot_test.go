package telegram

import (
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
