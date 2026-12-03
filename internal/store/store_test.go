package store

import (
	"context"
	"path/filepath"
	"testing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTopics(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	topic, err := s.Topic(ctx, 7)
	if err != nil || topic.Paused || topic.SessionGen != 0 {
		t.Fatalf("default topic: %+v %v", topic, err)
	}

	if err := s.SetTopicPaused(ctx, 7, true); err != nil {
		t.Fatal(err)
	}
	if gen, err := s.BumpSessionGen(ctx, 7); err != nil || gen != 1 {
		t.Fatalf("bump: %d %v", gen, err)
	}
	if gen, _ := s.BumpSessionGen(ctx, 7); gen != 2 {
		t.Fatalf("second bump: %d", gen)
	}
	topic, _ = s.Topic(ctx, 7)
	if !topic.Paused || topic.SessionGen != 2 {
		t.Fatalf("topic: %+v", topic)
	}

	if err := s.SetGlobalPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	if paused, _ := s.GlobalPaused(ctx); !paused {
		t.Fatal("expected global pause")
	}
}

func TestPreferences(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	if err := s.EnsurePeople(ctx, map[int64]string{1: "Leonid", 2: "Anna"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPreference(ctx, 1, "units.weird key", "metric"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPreference(ctx, 1, "tone", "short"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPreference(ctx, 1, "tone", ""); err != nil {
		t.Fatal(err)
	}

	people, err := s.People(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 2 {
		t.Fatalf("people: %+v", people)
	}
	for _, p := range people {
		if p.UserID == 1 && (len(p.Preferences) != 1 || p.Preferences["units.weird key"] != "metric") {
			t.Fatalf("prefs: %+v", p.Preferences)
		}
	}
}
