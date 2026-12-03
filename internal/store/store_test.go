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

func TestDirectoriesAndEntries(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	id, err := s.CreateDirectory(ctx, Directory{Slug: "birthdays", Title: "Birthdays", Emoji: "🎂", ThreadID: 42, Template: []byte(`{"fields":[]}`)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDirectory(ctx, Directory{Slug: "birthdays", Title: "Dup", ThreadID: 43, Template: []byte(`{}`)}, 1); err == nil {
		t.Fatal("expected duplicate slug error")
	}

	e1, _ := s.InsertEntry(ctx, id, map[string]any{"name": "Bob"}, 1)
	e2, _ := s.InsertEntry(ctx, id, map[string]any{"name": "Alice"}, 2)
	if err := s.UpdateEntry(ctx, e1, map[string]any{"name": "Robert"}, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEntry(ctx, e2); err != nil {
		t.Fatal(err)
	}

	d, err := s.DirectoryByThread(ctx, 42)
	if err != nil || d.Slug != "birthdays" || d.EntryCount != 1 || d.DisplayName() != "🎂 Birthdays" {
		t.Fatalf("directory: %+v %v", d, err)
	}
	e, err := s.Entry(ctx, id, e1)
	if err != nil || e.Data["name"] != "Robert" || e.UpdatedBy != 2 {
		t.Fatalf("entry: %+v %v", e, err)
	}
	if _, err := s.Entry(ctx, id, e2); err != ErrNotFound {
		t.Fatalf("deleted entry: %v", err)
	}

	if err := s.DeleteDirectory(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DirectoryBySlug(ctx, "birthdays"); err != ErrNotFound {
		t.Fatalf("deleted directory: %v", err)
	}
	if _, err := s.CreateDirectory(ctx, Directory{Slug: "birthdays", Title: "Again", ThreadID: 44, Template: []byte(`{}`)}, 1); err != nil {
		t.Fatalf("slug should be reusable after delete: %v", err)
	}
}

func TestPendingResolvesOnce(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	id, err := s.CreatePending(ctx, Pending{Kind: "confirm", Payload: []byte(`{}`), ThreadID: 1, CreatedBy: 1})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ResolvePending(ctx, id); !ok || err != nil {
		t.Fatalf("first resolve: %v %v", ok, err)
	}
	if ok, _ := s.ResolvePending(ctx, id); ok {
		t.Fatal("second resolve should be a no-op")
	}
	p, err := s.Pending(ctx, id)
	if err != nil || !p.Resolved {
		t.Fatalf("pending: %+v %v", p, err)
	}
}
