package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/leodnlv/family-bot/internal/store"
)

type Button struct {
	Text string
	Data string
}

// UI is the chat surface the knowledge base drives; implemented by the Telegram bot.
type UI interface {
	CreateTopic(ctx context.Context, name string) (threadID int, err error)
	DeleteTopic(ctx context.Context, threadID int) error
	SendHTML(ctx context.Context, threadID int, text string, buttons []Button) (msgID int, err error)
	// EditHTML replaces a message's text and removes its buttons.
	EditHTML(ctx context.Context, msgID int, text string) error
	Pin(ctx context.Context, msgID int) error
}

// Notify injects an event into the agent's conversation for a topic.
type Notify func(threadID int, userID int64, text string)

type Caller struct {
	ThreadID int
	UserID   int64
	UserName string
}

type Service struct {
	store  *store.Store
	ui     UI
	notify Notify
	loc    *time.Location
	log    *slog.Logger

	summaryMu sync.Mutex
}

func NewService(st *store.Store, ui UI, notify Notify, loc *time.Location, log *slog.Logger) *Service {
	return &Service{store: st, ui: ui, notify: notify, loc: loc, log: log}
}

const (
	kindCreateDirectory = "create_directory"
	kindUpdateTemplate  = "update_template"
	kindDeleteEntry     = "delete_entry"
	kindDeleteDirectory = "delete_directory"
	kindQuestion        = "question"

	choiceConfirm = 0
)

func (s *Service) now() time.Time { return time.Now().In(s.loc) }

func parseTemplate(raw json.RawMessage) (Template, error) {
	var t Template
	err := json.Unmarshal(raw, &t)
	return t, err
}

func (s *Service) directory(ctx context.Context, slug string) (store.Directory, Template, error) {
	d, err := s.store.DirectoryBySlug(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		return d, Template{}, fmt.Errorf("no directory %q; call kb_list_directories to see existing ones", slug)
	}
	if err != nil {
		return d, Template{}, err
	}
	t, err := parseTemplate(d.Template)
	return d, t, err
}

type DirectoryInfo struct {
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	EntryCount int      `json:"entry_count"`
	Template   Template `json:"template"`
}

func (s *Service) ListDirectories(ctx context.Context) ([]DirectoryInfo, error) {
	dirs, err := s.store.Directories(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DirectoryInfo, 0, len(dirs))
	for _, d := range dirs {
		t, err := parseTemplate(d.Template)
		if err != nil {
			return nil, err
		}
		out = append(out, DirectoryInfo{Slug: d.Slug, Title: d.DisplayName(), EntryCount: d.EntryCount, Template: t})
	}
	return out, nil
}

type FoundEntry struct {
	Directory string         `json:"directory"`
	ID        int64          `json:"id"`
	Data      map[string]any `json:"data"`
}

// Search returns entries whose values contain every word of query (case-insensitive).
// An empty slug searches all directories; an empty query matches everything.
func (s *Service) Search(ctx context.Context, slug, query string, limit int) ([]FoundEntry, int, error) {
	var dirs []store.Directory
	if slug != "" {
		d, _, err := s.directory(ctx, slug)
		if err != nil {
			return nil, 0, err
		}
		dirs = []store.Directory{d}
	} else {
		var err error
		if dirs, err = s.store.Directories(ctx); err != nil {
			return nil, 0, err
		}
	}

	words := strings.Fields(strings.ToLower(query))
	var found []FoundEntry
	total := 0
	for _, d := range dirs {
		entries, err := s.store.Entries(ctx, d.ID)
		if err != nil {
			return nil, 0, err
		}
		for _, e := range entries {
			if !matches(e.Data, words) {
				continue
			}
			total++
			if len(found) < limit {
				found = append(found, FoundEntry{Directory: d.Slug, ID: e.ID, Data: e.Data})
			}
		}
	}
	return found, total, nil
}

func matches(data map[string]any, words []string) bool {
	if len(words) == 0 {
		return true
	}
	var b strings.Builder
	for _, v := range data {
		b.WriteString(strings.ToLower(formatValue(v)))
		b.WriteByte(' ')
	}
	hay := b.String()
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// Upsert creates an entry (id == 0) or patches an existing one.
func (s *Service) Upsert(ctx context.Context, c Caller, slug string, id int64, data map[string]any) (FoundEntry, bool, error) {
	d, t, err := s.directory(ctx, slug)
	if err != nil {
		return FoundEntry{}, false, err
	}

	created := id == 0
	var base map[string]any
	if !created {
		e, err := s.store.Entry(ctx, d.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			return FoundEntry{}, false, fmt.Errorf("no entry %d in %q", id, slug)
		}
		if err != nil {
			return FoundEntry{}, false, err
		}
		base = e.Data
	}

	normalized, err := t.Normalize(base, data)
	if err != nil {
		return FoundEntry{}, false, err
	}
	if created {
		if id, err = s.store.InsertEntry(ctx, d.ID, normalized, c.UserID); err != nil {
			return FoundEntry{}, false, err
		}
	} else if err := s.store.UpdateEntry(ctx, id, normalized, c.UserID); err != nil {
		return FoundEntry{}, false, err
	}

	verb := "updated"
	if created {
		verb = "added"
	}
	s.logChange(ctx, c, d, t, verb, normalized)
	s.RefreshSummary(ctx, d.ID)
	return FoundEntry{Directory: slug, ID: id, Data: normalized}, created, nil
}

// logChange posts a short note in the directory's topic when the change was made from another topic.
func (s *Service) logChange(ctx context.Context, c Caller, d store.Directory, t Template, verb string, data map[string]any) {
	if c.ThreadID == d.ThreadID {
		return
	}
	line, err := t.renderLine(data, s.now())
	if err != nil {
		line = t.defaultLine(data)
	}
	text := fmt.Sprintf("✏️ %s %s: %s", html.EscapeString(c.UserName), verb, line)
	if _, err := s.ui.SendHTML(ctx, d.ThreadID, text, nil); err != nil {
		s.log.Warn("log change", "err", err)
	}
}

// RefreshSummary re-renders the pinned summary for a directory, re-posting it if it was lost.
func (s *Service) RefreshSummary(ctx context.Context, dirID int64) {
	s.summaryMu.Lock()
	defer s.summaryMu.Unlock()

	if err := s.refreshSummary(ctx, dirID); err != nil {
		s.log.Error("refresh summary", "directory_id", dirID, "err", err)
	}
}

func (s *Service) refreshSummary(ctx context.Context, dirID int64) error {
	d, err := s.store.DirectoryByID(ctx, dirID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	t, err := parseTemplate(d.Template)
	if err != nil {
		return err
	}
	rows, err := s.store.Entries(ctx, d.ID)
	if err != nil {
		return err
	}
	entries := make([]Entry, len(rows))
	for i, r := range rows {
		entries[i] = Entry{ID: r.ID, Data: r.Data}
	}
	text := RenderSummary(d.DisplayName(), t, entries, s.now())

	if d.SummaryMsgID != 0 {
		err := s.ui.EditHTML(ctx, d.SummaryMsgID, text)
		if err == nil || strings.Contains(err.Error(), "message is not modified") {
			return nil
		}
		s.log.Warn("summary edit failed, re-posting", "err", err)
	}
	msgID, err := s.ui.SendHTML(ctx, d.ThreadID, text, nil)
	if err != nil {
		return err
	}
	if err := s.ui.Pin(ctx, msgID); err != nil {
		s.log.Warn("pin summary", "err", err)
	}
	return s.store.SetSummaryMessage(ctx, d.ID, msgID)
}

func (s *Service) propose(ctx context.Context, c Caller, kind string, payload any, text string, buttons []string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	id, err := s.store.CreatePending(ctx, store.Pending{Kind: kind, Payload: raw, ThreadID: c.ThreadID, CreatedBy: c.UserID})
	if err != nil {
		return err
	}
	btns := make([]Button, len(buttons))
	for i, b := range buttons {
		btns[i] = Button{Text: b, Data: fmt.Sprintf("p:%d:%d", id, i)}
	}
	msgID, err := s.ui.SendHTML(ctx, c.ThreadID, text, btns)
	if err != nil {
		return err
	}
	return s.store.SetPendingMessage(ctx, id, msgID)
}

type createDirectoryPayload struct {
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Emoji    string   `json:"emoji"`
	Template Template `json:"template"`
}

func (s *Service) ProposeDirectory(ctx context.Context, c Caller, slug, title, emoji string, t Template) error {
	if !ValidSlug(slug) {
		return fmt.Errorf("slug %q must be lowercase letters, digits and dashes", slug)
	}
	if strings.TrimSpace(title) == "" {
		return errors.New("title is required")
	}
	if _, err := s.store.DirectoryBySlug(ctx, slug); err == nil {
		return fmt.Errorf("directory %q already exists", slug)
	}
	if err := t.Validate(); err != nil {
		return err
	}
	name := strings.TrimSpace(emoji + " " + title)
	text := fmt.Sprintf("📁 <b>New directory: %s</b>\n\n%s", html.EscapeString(name), DescribeTemplate(t))
	return s.propose(ctx, c, kindCreateDirectory,
		createDirectoryPayload{Slug: slug, Title: title, Emoji: emoji, Template: t},
		text, []string{"✅ Create", "✖️ Cancel"})
}

type updateTemplatePayload struct {
	DirectoryID int64    `json:"directory_id"`
	Template    Template `json:"template"`
}

func (s *Service) ProposeTemplateChange(ctx context.Context, c Caller, slug string, t Template) error {
	d, _, err := s.directory(ctx, slug)
	if err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	text := fmt.Sprintf("🛠 <b>Update template of %s</b>\n\n%s", html.EscapeString(d.DisplayName()), DescribeTemplate(t))
	return s.propose(ctx, c, kindUpdateTemplate, updateTemplatePayload{DirectoryID: d.ID, Template: t},
		text, []string{"✅ Apply", "✖️ Cancel"})
}

type deleteEntryPayload struct {
	DirectoryID int64 `json:"directory_id"`
	EntryID     int64 `json:"entry_id"`
}

func (s *Service) ProposeDeleteEntry(ctx context.Context, c Caller, slug string, id int64) error {
	d, t, err := s.directory(ctx, slug)
	if err != nil {
		return err
	}
	e, err := s.store.Entry(ctx, d.ID, id)
	if err != nil {
		return fmt.Errorf("no entry %d in %q", id, slug)
	}
	line, _ := t.renderLine(e.Data, s.now())
	text := fmt.Sprintf("🗑 Delete from %s?\n\n%s", html.EscapeString(d.DisplayName()), line)
	return s.propose(ctx, c, kindDeleteEntry, deleteEntryPayload{DirectoryID: d.ID, EntryID: id},
		text, []string{"🗑 Delete", "✖️ Keep"})
}

type deleteDirectoryPayload struct {
	DirectoryID int64 `json:"directory_id"`
}

func (s *Service) ProposeDeleteDirectory(ctx context.Context, c Caller, slug string) error {
	d, _, err := s.directory(ctx, slug)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("⚠️ Delete the whole directory <b>%s</b> with its %d %s and its topic? This can't be undone from the chat.",
		html.EscapeString(d.DisplayName()), d.EntryCount, plural(d.EntryCount, "entry", "entries"))
	return s.propose(ctx, c, kindDeleteDirectory, deleteDirectoryPayload{DirectoryID: d.ID},
		text, []string{"🗑 Delete directory", "✖️ Keep"})
}

type questionPayload struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

func (s *Service) AskUser(ctx context.Context, c Caller, question string, options []string) error {
	if strings.TrimSpace(question) == "" || len(options) < 2 || len(options) > 8 {
		return errors.New("need a question and 2 to 8 options")
	}
	for _, o := range options {
		if l := len([]rune(o)); l == 0 || l > 40 {
			return errors.New("each option must be 1 to 40 characters")
		}
	}
	return s.propose(ctx, c, kindQuestion, questionPayload{Question: question, Options: options},
		html.EscapeString(question), options)
}

// HandleButton resolves a pending action. It returns a short toast for the presser.
func (s *Service) HandleButton(ctx context.Context, data string, userID int64, userName string) string {
	var id int64
	var choice int
	if _, err := fmt.Sscanf(data, "p:%d:%d", &id, &choice); err != nil {
		return "Unknown button"
	}
	p, err := s.store.Pending(ctx, id)
	if err != nil {
		return "This button has expired"
	}
	ok, err := s.store.ResolvePending(ctx, id)
	if err != nil {
		s.log.Error("resolve pending", "err", err)
		return "Something went wrong"
	}
	if !ok {
		return "Already handled"
	}

	r, err := s.apply(ctx, p, choice, userName)
	if err != nil {
		s.log.Error("apply pending", "kind", p.Kind, "err", err)
		r = result{
			outcome: "⚠️ Failed: " + html.EscapeString(err.Error()),
			event:   fmt.Sprintf("%s confirmed, but it failed: %v", userName, err),
		}
	}
	thread := p.ThreadID
	if r.topicDeleted {
		thread = 0
	} else if p.MessageID != 0 {
		if err := s.ui.EditHTML(ctx, p.MessageID, r.outcome); err != nil {
			s.log.Warn("edit pending message", "err", err)
		}
	}
	s.notify(thread, userID, "[event] "+r.event)
	return "Done"
}

type result struct {
	outcome string
	event   string
	// topicDeleted is set when the topic holding the buttons was itself deleted.
	topicDeleted bool
}

func (s *Service) apply(ctx context.Context, p store.Pending, choice int, who string) (result, error) {
	whoHTML := html.EscapeString(who)
	done := func(outcome, event string) (result, error) {
		return result{outcome: outcome, event: event}, nil
	}
	cancelled := func(what string) (result, error) {
		return done(fmt.Sprintf("✖️ %s — cancelled by %s", what, whoHTML), fmt.Sprintf("%s cancelled: %s", who, what))
	}

	switch p.Kind {
	case kindCreateDirectory:
		var pl createDirectoryPayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil {
			return result{}, err
		}
		name := strings.TrimSpace(pl.Emoji + " " + pl.Title)
		if choice != choiceConfirm {
			return cancelled("new directory " + name)
		}
		if _, err := s.store.DirectoryBySlug(ctx, pl.Slug); err == nil {
			return result{}, fmt.Errorf("directory %q already exists", pl.Slug)
		}
		threadID, err := s.ui.CreateTopic(ctx, name)
		if err != nil {
			return result{}, fmt.Errorf("create topic: %w", err)
		}
		tmpl, _ := json.Marshal(pl.Template)
		dirID, err := s.store.CreateDirectory(ctx, store.Directory{
			Slug: pl.Slug, Title: pl.Title, Emoji: pl.Emoji, ThreadID: threadID, Template: tmpl,
		}, p.CreatedBy)
		if err != nil {
			return result{}, err
		}
		s.RefreshSummary(ctx, dirID)
		return done(fmt.Sprintf("✅ Created <b>%s</b> — by %s", html.EscapeString(name), whoHTML),
			fmt.Sprintf("%s confirmed: directory %q created with its own topic %q", who, pl.Slug, name))

	case kindUpdateTemplate:
		var pl updateTemplatePayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil {
			return result{}, err
		}
		if choice != choiceConfirm {
			return cancelled("template change")
		}
		tmpl, _ := json.Marshal(pl.Template)
		if err := s.store.UpdateTemplate(ctx, pl.DirectoryID, tmpl); err != nil {
			return result{}, err
		}
		s.RefreshSummary(ctx, pl.DirectoryID)
		return done("✅ Template updated — by "+whoHTML, who+" confirmed: template updated")

	case kindDeleteEntry:
		var pl deleteEntryPayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil {
			return result{}, err
		}
		if choice != choiceConfirm {
			return cancelled(fmt.Sprintf("deleting entry %d", pl.EntryID))
		}
		if err := s.store.DeleteEntry(ctx, pl.EntryID); err != nil {
			return result{}, err
		}
		s.RefreshSummary(ctx, pl.DirectoryID)
		return done("🗑 Deleted — by "+whoHTML, fmt.Sprintf("%s confirmed: entry %d deleted", who, pl.EntryID))

	case kindDeleteDirectory:
		var pl deleteDirectoryPayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil {
			return result{}, err
		}
		if choice != choiceConfirm {
			return cancelled("deleting the directory")
		}
		d, err := s.store.DirectoryByID(ctx, pl.DirectoryID)
		if err != nil {
			return result{}, errors.New("directory no longer exists")
		}
		if err := s.store.DeleteDirectory(ctx, d.ID); err != nil {
			return result{}, err
		}
		r := result{
			outcome: fmt.Sprintf("🗑 Deleted directory <b>%s</b> — by %s", html.EscapeString(d.DisplayName()), whoHTML),
			event:   fmt.Sprintf("%s confirmed: directory %q and its topic deleted", who, d.Slug),
		}
		if err := s.ui.DeleteTopic(ctx, d.ThreadID); err != nil {
			s.log.Warn("delete topic", "err", err)
		} else {
			r.topicDeleted = d.ThreadID == p.ThreadID
		}
		return r, nil

	case kindQuestion:
		var pl questionPayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil {
			return result{}, err
		}
		if choice < 0 || choice >= len(pl.Options) {
			return result{}, errors.New("unknown option")
		}
		answer := pl.Options[choice]
		return done(fmt.Sprintf("%s\n\n<b>%s</b> → %s", html.EscapeString(pl.Question), whoHTML, html.EscapeString(answer)),
			fmt.Sprintf("%s answered %q to your question %q", who, answer, pl.Question))
	}
	return result{}, fmt.Errorf("unknown pending kind %q", p.Kind)
}
