package kb

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/leodnlv/family-bot/internal/store"
)

type sentMsg struct {
	threadID int
	text     string
	buttons  []Button
}

type fakeUI struct {
	nextID  int
	topics  map[int]string
	msgs    map[int]*sentMsg
	pinned  []int
	deleted []int
}

func newFakeUI() *fakeUI {
	return &fakeUI{nextID: 100, topics: map[int]string{}, msgs: map[int]*sentMsg{}}
}

func (f *fakeUI) CreateTopic(_ context.Context, name string) (int, error) {
	f.nextID++
	f.topics[f.nextID] = name
	return f.nextID, nil
}

func (f *fakeUI) DeleteTopic(_ context.Context, threadID int) error {
	f.deleted = append(f.deleted, threadID)
	return nil
}

func (f *fakeUI) SendHTML(_ context.Context, threadID int, text string, buttons []Button) (int, error) {
	f.nextID++
	f.msgs[f.nextID] = &sentMsg{threadID: threadID, text: text, buttons: buttons}
	return f.nextID, nil
}

func (f *fakeUI) EditHTML(_ context.Context, msgID int, text string) error {
	f.msgs[msgID].text = text
	f.msgs[msgID].buttons = nil
	return nil
}

func (f *fakeUI) Pin(_ context.Context, msgID int) error {
	f.pinned = append(f.pinned, msgID)
	return nil
}

func (f *fakeUI) lastWithButtons() *sentMsg {
	var last *sentMsg
	lastID := 0
	for id, m := range f.msgs {
		if len(m.buttons) > 0 && id > lastID {
			last, lastID = m, id
		}
	}
	return last
}

type event struct {
	threadID int
	text     string
}

func setup(t *testing.T) (*Service, *fakeUI, *[]event) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ui := newFakeUI()
	var events []event
	notify := func(threadID int, _ int64, text string) { events = append(events, event{threadID, text}) }
	return NewService(st, ui, notify, ams, slog.New(slog.NewTextHandler(io.Discard, nil))), ui, &events
}

var general = Caller{ThreadID: 0, UserID: 1, UserName: "Leonid"}

func TestDirectoryLifecycle(t *testing.T) {
	ctx := context.Background()
	s, ui, events := setup(t)

	if err := s.ProposeDirectory(ctx, general, "birthdays", "Birthdays", "🎂", birthdays()); err != nil {
		t.Fatal(err)
	}
	proposal := ui.lastWithButtons()
	if proposal == nil || proposal.threadID != 0 || !strings.Contains(proposal.text, "🎂 Birthdays") {
		t.Fatalf("proposal: %+v", proposal)
	}

	create := proposal.buttons[0].Data
	if toast := s.HandleButton(ctx, create, 2, "Anna"); toast != "Done" {
		t.Fatalf("toast: %q", toast)
	}
	if toast := s.HandleButton(ctx, create, 1, "Leonid"); toast != "Already handled" {
		t.Fatalf("double press toast: %q", toast)
	}
	if len(ui.topics) != 1 || len(ui.pinned) != 1 {
		t.Fatalf("topics %v pinned %v", ui.topics, ui.pinned)
	}
	if !strings.Contains(proposal.text, "Created") || proposal.buttons != nil {
		t.Fatalf("proposal not finalized: %+v", proposal)
	}
	if len(*events) != 1 || !strings.Contains((*events)[0].text, `directory "birthdays" created`) {
		t.Fatalf("events: %+v", *events)
	}

	d, err := s.store.DirectoryBySlug(ctx, "birthdays")
	if err != nil {
		t.Fatal(err)
	}
	summary := ui.msgs[d.SummaryMsgID]

	e, created, err := s.Upsert(ctx, general, "birthdays", 0, map[string]any{"name": "Bob", "birthday": "1990-03-14"})
	if err != nil || !created {
		t.Fatalf("upsert: %v", err)
	}
	if !strings.Contains(summary.text, "Bob") || !strings.Contains(summary.text, "1 entry") {
		t.Fatalf("summary not refreshed: %q", summary.text)
	}
	logged := false
	for _, m := range ui.msgs {
		if m.threadID == d.ThreadID && strings.HasPrefix(m.text, "✏️ Leonid added") {
			logged = true
		}
	}
	if !logged {
		t.Fatal("change from General should be logged in the directory topic")
	}

	if _, _, err := s.Upsert(ctx, general, "birthdays", e.ID, map[string]any{"nickname": "B"}); err == nil {
		t.Fatal("unknown field should be rejected")
	}

	inTopic := Caller{ThreadID: d.ThreadID, UserID: 2, UserName: "Anna"}
	if err := s.ProposeDeleteEntry(ctx, inTopic, "birthdays", e.ID); err != nil {
		t.Fatal(err)
	}
	del := ui.lastWithButtons()
	s.HandleButton(ctx, del.buttons[1].Data, 2, "Anna")
	if found, _, _ := s.Search(ctx, "birthdays", "bob", 10); len(found) != 1 {
		t.Fatal("cancel must keep the entry")
	}

	if err := s.ProposeDeleteEntry(ctx, inTopic, "birthdays", e.ID); err != nil {
		t.Fatal(err)
	}
	s.HandleButton(ctx, ui.lastWithButtons().buttons[0].Data, 2, "Anna")
	if found, _, _ := s.Search(ctx, "", "", 10); len(found) != 0 {
		t.Fatalf("entry should be deleted: %+v", found)
	}

	if err := s.ProposeDeleteDirectory(ctx, inTopic, "birthdays"); err != nil {
		t.Fatal(err)
	}
	s.HandleButton(ctx, ui.lastWithButtons().buttons[0].Data, 2, "Anna")
	if len(ui.deleted) != 1 || ui.deleted[0] != d.ThreadID {
		t.Fatalf("topic should be deleted: %v", ui.deleted)
	}
	if last := (*events)[len(*events)-1]; last.threadID != 0 {
		t.Fatalf("event for a deleted topic should go to General, got thread %d", last.threadID)
	}
}

func TestAskUser(t *testing.T) {
	ctx := context.Background()
	s, ui, events := setup(t)

	if err := s.AskUser(ctx, general, "Which day?", []string{"Sat", "Sun"}); err != nil {
		t.Fatal(err)
	}
	q := ui.lastWithButtons()
	s.HandleButton(ctx, q.buttons[1].Data, 2, "Anna")
	if !strings.Contains(q.text, "Anna</b> → Sun") {
		t.Fatalf("question not updated: %q", q.text)
	}
	if got := (*events)[0].text; !strings.Contains(got, `Anna answered "Sun"`) {
		t.Fatalf("event: %q", got)
	}

	if err := s.AskUser(ctx, general, "Only one?", []string{"Yes"}); err == nil {
		t.Fatal("single option should be rejected")
	}
}

func TestSearchMatchesAllWords(t *testing.T) {
	ctx := context.Background()
	s, ui, _ := setup(t)
	s.ProposeDirectory(ctx, general, "birthdays", "Birthdays", "", birthdays())
	s.HandleButton(ctx, ui.lastWithButtons().buttons[0].Data, 1, "Leonid")

	s.Upsert(ctx, general, "birthdays", 0, map[string]any{"name": "Иван Петров", "birthday": "05-01", "gift_ideas": []any{"Whiskey"}})
	s.Upsert(ctx, general, "birthdays", 0, map[string]any{"name": "Ivan Smith", "birthday": "06-01"})

	if found, total, _ := s.Search(ctx, "birthdays", "иван whiskey", 10); total != 1 || found[0].Data["name"] != "Иван Петров" {
		t.Fatalf("cyrillic + list search: %+v", found)
	}
	if _, total, _ := s.Search(ctx, "", "ivan", 10); total != 1 {
		t.Fatalf("latin search total = %d", total)
	}
	if _, _, err := s.Search(ctx, "nope", "", 10); err == nil {
		t.Fatal("unknown directory should error")
	}
}
