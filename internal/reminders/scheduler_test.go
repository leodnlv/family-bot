package reminders

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/store"
)

var ams, _ = time.LoadLocation("Europe/Amsterdam")

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, ams)
	if err != nil {
		panic(err)
	}
	return t
}

type sent struct {
	threadID int
	text     string
}

type fakeSender struct{ msgs []sent }

func (f *fakeSender) SendHTML(_ context.Context, threadID int, text string, _ []kb.Button) (int, error) {
	f.msgs = append(f.msgs, sent{threadID, text})
	return len(f.msgs), nil
}

func (f *fakeSender) take() []sent {
	m := f.msgs
	f.msgs = nil
	return m
}

func setup(t *testing.T) (*Scheduler, *store.Store, *fakeSender) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	snd := &fakeSender{}
	users := map[int64]string{1: "Leonid", 2: "Anna"}
	return New(st, snd, users, ams, slog.New(slog.NewTextHandler(io.Discard, nil))), st, snd
}

func addBirthdays(t *testing.T, st *store.Store, birthdays map[string]string) {
	t.Helper()
	tmpl, _ := json.Marshal(kb.Template{
		Fields: []kb.Field{{Name: "name", Type: kb.TypeText}, {Name: "birthday", Type: kb.TypeAnnualDate}},
		Reminders: []kb.ReminderRule{{
			Field: "birthday", DaysBefore: []int{3, 0},
			Text: "🎂 {{.name}}'s birthday is {{when .birthday}}",
		}},
	})
	ctx := context.Background()
	dirID, err := st.CreateDirectory(ctx, store.Directory{Slug: "birthdays", Title: "Birthdays", ThreadID: 77, Template: tmpl}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for name, date := range birthdays {
		if _, err := st.InsertEntry(ctx, dirID, map[string]any{"name": name, "birthday": date}, 1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuleReminders(t *testing.T) {
	ctx := context.Background()
	s, st, snd := setup(t)
	addBirthdays(t, st, map[string]string{"Bob": "1990-12-06"})

	s.Tick(ctx, at("2026-12-03 08:59"))
	if got := snd.take(); len(got) != 0 {
		t.Fatalf("fired too early: %+v", got)
	}

	s.Tick(ctx, at("2026-12-03 09:00"))
	got := snd.take()
	if len(got) != 1 || got[0].threadID != 77 || got[0].text != "⏰ 🎂 Bob's birthday is in 3 days" {
		t.Fatalf("3-days-before reminder: %+v", got)
	}

	s.Tick(ctx, at("2026-12-03 12:00"))
	if got := snd.take(); len(got) != 0 {
		t.Fatalf("must fire once: %+v", got)
	}

	// Bot was down overnight; the on-the-day reminder is caught up later that day.
	s.Tick(ctx, at("2026-12-06 18:30"))
	if got := snd.take(); len(got) != 1 || !strings.Contains(got[0].text, "is today") {
		t.Fatalf("on-the-day catch-up: %+v", got)
	}

	// Next year it fires again.
	s.Tick(ctx, at("2027-12-03 09:01"))
	if got := snd.take(); len(got) != 1 {
		t.Fatalf("next year: %+v", got)
	}
}

func TestRuleReminderTooLateIsSkipped(t *testing.T) {
	ctx := context.Background()
	s, st, snd := setup(t)
	addBirthdays(t, st, map[string]string{"Bob": "12-06"})

	s.Tick(ctx, at("2026-12-04 09:30")) // 3-days-before was 24.5h ago
	if got := snd.take(); len(got) != 0 {
		t.Fatalf("stale reminder should be skipped: %+v", got)
	}
}

func TestAdhocReminders(t *testing.T) {
	ctx := context.Background()
	s, st, snd := setup(t)
	now := at("2026-12-03 10:00")

	if _, err := s.Create(ctx, 5, 1, "call mom", "2026-12-03 09:00", "", now); err == nil {
		t.Fatal("past reminder should be rejected")
	}
	if _, err := s.Create(ctx, 5, 1, "call mom", "2026-12-04 18:00", "hourly", now); err == nil {
		t.Fatal("unknown recurrence should be rejected")
	}

	once, err := s.Create(ctx, 5, 1, "call mom", "2026-12-04 18:00", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, 0, 2, "pay rent", "2027-01-31 09:00", "monthly", now); err != nil {
		t.Fatal(err)
	}

	s.Tick(ctx, at("2026-12-04 18:00"))
	got := snd.take()
	if len(got) != 1 || got[0].threadID != 5 || got[0].text != "⏰ call mom\n<i>— reminder from Leonid</i>" {
		t.Fatalf("one-off: %+v", got)
	}
	s.Tick(ctx, at("2026-12-04 18:01"))
	if got := snd.take(); len(got) != 0 {
		t.Fatalf("one-off fired twice: %+v", got)
	}
	if err := s.Cancel(ctx, once.ID); err == nil {
		t.Fatal("cancelling a finished reminder should error")
	}

	s.Tick(ctx, at("2027-01-31 09:00"))
	if got := snd.take(); len(got) != 1 {
		t.Fatalf("monthly first: %+v", got)
	}
	active, _ := st.ActiveReminders(ctx)
	if len(active) != 1 || !active[0].Next.Equal(at("2027-02-28 09:00")) {
		t.Fatalf("monthly should clamp to Feb 28: %+v", active)
	}
	s.Tick(ctx, at("2027-02-28 09:00"))
	snd.take()
	active, _ = st.ActiveReminders(ctx)
	if !active[0].Next.Equal(at("2027-03-31 09:00")) {
		t.Fatalf("monthly should return to the 31st: %v", active[0].Next)
	}

	// Long downtime: missed occurrences are skipped, not replayed.
	s.Tick(ctx, at("2027-06-15 12:00"))
	if got := snd.take(); len(got) != 0 {
		t.Fatalf("missed reminders must not be replayed: %+v", got)
	}
	active, _ = st.ActiveReminders(ctx)
	if !active[0].Next.Equal(at("2027-06-30 09:00")) {
		t.Fatalf("should advance past now: %v", active[0].Next)
	}
}

func TestWeeklyKeepsWallClockAcrossDST(t *testing.T) {
	anchor := at("2027-03-22 09:00")
	if got := addPeriod(anchor, "weekly", 1); !got.Equal(at("2027-03-29 09:00")) {
		t.Fatalf("weekly across DST: %v", got)
	}
}

func TestUpcoming(t *testing.T) {
	ctx := context.Background()
	s, st, _ := setup(t)
	now := at("2026-12-03 10:00")
	addBirthdays(t, st, map[string]string{"Bob": "12-06", "Alice": "06-01"})
	s.Create(ctx, 0, 2, "buy tree", "2026-12-05 11:00", "", now)

	up, err := s.Upcoming(ctx, now, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, u := range up {
		lines = append(lines, u.When+" "+u.Kind+" "+u.Text)
	}
	want := []string{
		"Sat 2026-12-05 11:00 one-off buy tree",
		"Sun 2026-12-06 09:00 rule 🎂 Bob's birthday is today",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("upcoming:\n%s", strings.Join(lines, "\n"))
	}
}
