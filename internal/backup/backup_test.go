package backup

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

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

func newBackuper(t *testing.T, keep int) (*Backuper, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "familybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.EnsurePeople(context.Background(), map[int64]string{1: "Leonid"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backups")
	return New(st, dir, keep, ams, slog.New(slog.NewTextHandler(io.Discard, nil))), dir
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestSnapshotIsReadable(t *testing.T) {
	b, _ := newBackuper(t, 14)
	path, err := b.Now(context.Background(), at("2025-12-19 03:00"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "familybot-2025-12-19-030000.db" {
		t.Fatalf("unexpected name %s", path)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var name string
	if err := db.QueryRow("SELECT display_name FROM people WHERE tg_user_id = 1").Scan(&name); err != nil || name != "Leonid" {
		t.Fatalf("backup content: %q %v", name, err)
	}
}

func TestTickOncePerNight(t *testing.T) {
	ctx := context.Background()
	b, dir := newBackuper(t, 14)

	steps := []struct {
		now  string
		want int
	}{
		{"2025-12-19 01:00", 1}, // no backups yet: catch up immediately
		{"2025-12-19 02:59", 1}, // still the same night window
		{"2025-12-19 03:00", 2},
		{"2025-12-19 23:00", 2},
		{"2025-12-22 14:00", 3}, // laptop was off for days: one catch-up, not three
		{"2025-12-22 18:00", 3},
	}
	for _, s := range steps {
		if err := b.Tick(ctx, at(s.now)); err != nil {
			t.Fatal(err)
		}
		if got := len(names(t, dir)); got != s.want {
			t.Fatalf("at %s: %d backups, want %d", s.now, got, s.want)
		}
	}
}

func TestTickAcrossDST(t *testing.T) {
	ctx := context.Background()
	b, dir := newBackuper(t, 14)
	for _, now := range []string{"2025-03-29 12:00", "2025-03-30 03:00", "2025-03-30 04:00", "2025-10-26 02:30", "2025-10-26 03:00"} {
		if err := b.Tick(ctx, at(now)); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(names(t, dir)); got != 4 {
		t.Fatalf("%d backups, want 4: %v", got, names(t, dir))
	}
}

func TestPruneKeepsNewest(t *testing.T) {
	ctx := context.Background()
	b, dir := newBackuper(t, 3)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, "voice-messages-familybot.db")
	evicted := filepath.Join(dir, ".familybot-2025-12-01-030000.db.icloud")
	for _, p := range []string{unrelated, evicted} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, now := range []string{"2025-12-02 03:00", "2025-12-03 03:00", "2025-12-04 03:00", "2025-12-04 15:30"} {
		if _, err := b.Now(ctx, at(now)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"familybot-2025-12-03-030000.db",
		"familybot-2025-12-04-030000.db",
		"familybot-2025-12-04-153000.db",
		"voice-messages-familybot.db",
	}
	got := names(t, dir)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
