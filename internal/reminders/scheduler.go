package reminders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/store"
)

const (
	// catchUp is how late a reminder may still be delivered (e.g. after downtime).
	catchUp      = 24 * time.Hour
	tickInterval = 30 * time.Second
)

var Recurrences = []string{"", "daily", "weekly", "monthly", "yearly"}

type Sender interface {
	SendHTML(ctx context.Context, threadID int, text string, buttons []kb.Button) (int, error)
}

type Scheduler struct {
	store *store.Store
	ui    Sender
	users map[int64]string
	loc   *time.Location
	log   *slog.Logger
}

func New(st *store.Store, ui Sender, users map[int64]string, loc *time.Location, log *slog.Logger) *Scheduler {
	return &Scheduler{store: st, ui: ui, users: users, loc: loc, log: log}
}

func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(tickInterval)
	defer t.Stop()
	lastPrune := time.Time{}
	for {
		now := time.Now().In(s.loc)
		s.Tick(ctx, now)
		if now.Sub(lastPrune) > 24*time.Hour {
			if err := s.store.PruneReminderLog(ctx, 400*24*time.Hour); err != nil {
				s.log.Warn("prune reminder log", "err", err)
			}
			lastPrune = now
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Scheduler) Tick(ctx context.Context, now time.Time) {
	if err := s.fireRules(ctx, now); err != nil {
		s.log.Error("rule reminders", "err", err)
	}
	if err := s.fireAdhoc(ctx, now); err != nil {
		s.log.Error("ad-hoc reminders", "err", err)
	}
}

type ruleOccurrence struct {
	dir     store.Directory
	tmpl    kb.Template
	entry   store.Entry
	ruleIdx int
	offset  int
	date    time.Time // the occurrence of the date field
	fireAt  time.Time
}

func (o ruleOccurrence) key() string {
	return fmt.Sprintf("rule:%d:%d:%d:%d:%s", o.dir.ID, o.entry.ID, o.ruleIdx, o.offset, o.date.Format("2006-01-02"))
}

// ruleOccurrences calls fn for every rule reminder whose date occurrence falls on one of
// the candidate dates produced by candidates(date field, offset).
func (s *Scheduler) ruleOccurrences(ctx context.Context, candidates func(f kb.Field, value string, offset int) []time.Time, fn func(ruleOccurrence) error) error {
	dirs, err := s.store.Directories(ctx)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		var t kb.Template
		if err := json.Unmarshal(d.Template, &t); err != nil || len(t.Reminders) == 0 {
			continue
		}
		entries, err := s.store.Entries(ctx, d.ID)
		if err != nil {
			return err
		}
		for _, e := range entries {
			for ri, rule := range t.Reminders {
				f, ok := t.Field(rule.Field)
				value, _ := e.Data[rule.Field].(string)
				if !ok || value == "" {
					continue
				}
				hh, mm := clock(rule.At)
				for _, off := range rule.DaysBefore {
					seen := map[string]bool{}
					for _, date := range candidates(f, value, off) {
						o := ruleOccurrence{
							dir: d, tmpl: t, entry: e, ruleIdx: ri, offset: off, date: date,
							fireAt: time.Date(date.Year(), date.Month(), date.Day()-off, hh, mm, 0, 0, s.loc),
						}
						if seen[o.key()] {
							continue
						}
						seen[o.key()] = true
						if err := fn(o); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

// occurrencesNear returns date occurrences whose reminder (offset days earlier) may be due around now.
func (s *Scheduler) occurrencesNear(now time.Time) func(kb.Field, string, int) []time.Time {
	return func(f kb.Field, value string, offset int) []time.Time {
		switch f.Type {
		case kb.TypeAnnualDate:
			d, err := kb.ParseAnnualDate(value)
			if err != nil {
				return nil
			}
			base := now.AddDate(0, 0, offset)
			return []time.Time{d.Next(base.AddDate(0, 0, -1)), d.Next(base)}
		case kb.TypeDate:
			t, err := time.ParseInLocation("2006-01-02", value, s.loc)
			if err != nil {
				return nil
			}
			return []time.Time{t}
		}
		return nil
	}
}

func (s *Scheduler) fireRules(ctx context.Context, now time.Time) error {
	return s.ruleOccurrences(ctx, s.occurrencesNear(now), func(o ruleOccurrence) error {
		if o.fireAt.After(now) || now.Sub(o.fireAt) >= catchUp {
			return nil
		}
		fresh, err := s.store.MarkFired(ctx, o.key())
		if err != nil || !fresh {
			return err
		}
		rule := o.tmpl.Reminders[o.ruleIdx]
		text, err := o.tmpl.RenderText(rule.Text, o.entry.Data, now)
		if err != nil || strings.TrimSpace(text) == "" {
			text = html.EscapeString(fmt.Sprintf("%v", o.entry.Data))
		}
		s.log.Info("rule reminder", "directory", o.dir.Slug, "entry", o.entry.ID, "offset", o.offset)
		if _, err := s.ui.SendHTML(ctx, o.dir.ThreadID, "⏰ "+text, nil); err != nil {
			s.log.Error("send rule reminder", "err", err)
		}
		return nil
	})
}

func (s *Scheduler) fireAdhoc(ctx context.Context, now time.Time) error {
	active, err := s.store.ActiveReminders(ctx)
	if err != nil {
		return err
	}
	for _, r := range active {
		if r.Next.After(now) {
			continue
		}
		if now.Sub(r.Next) < catchUp {
			s.log.Info("ad-hoc reminder", "id", r.ID)
			text := fmt.Sprintf("⏰ %s\n<i>— reminder from %s</i>", html.EscapeString(r.Text), html.EscapeString(s.users[r.CreatedBy]))
			if _, err := s.ui.SendHTML(ctx, r.ThreadID, text, nil); err != nil {
				s.log.Error("send ad-hoc reminder", "id", r.ID, "err", err)
			}
		} else {
			s.log.Warn("skipping missed reminder", "id", r.ID, "due", r.Next)
		}

		if r.Recurrence == "" {
			if _, err := s.store.FinishReminder(ctx, r.ID); err != nil {
				return err
			}
			continue
		}
		seq, next := r.Seq, r.Next
		for !next.After(now) {
			seq++
			next = addPeriod(r.Anchor.In(s.loc), r.Recurrence, seq)
		}
		if err := s.store.AdvanceReminder(ctx, r.ID, next, seq); err != nil {
			return err
		}
	}
	return nil
}

// addPeriod returns anchor shifted by n periods, keeping the wall-clock time and clamping
// month ends (Jan 31 monthly → Feb 28 → Mar 31).
func addPeriod(anchor time.Time, recurrence string, n int) time.Time {
	switch recurrence {
	case "daily":
		return anchor.AddDate(0, 0, n)
	case "weekly":
		return anchor.AddDate(0, 0, 7*n)
	case "monthly":
		return addMonths(anchor, n)
	case "yearly":
		return addMonths(anchor, 12*n)
	}
	return anchor
}

func addMonths(t time.Time, n int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(n), 1, t.Hour(), t.Minute(), 0, 0, t.Location())
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(t.Day(), last), t.Hour(), t.Minute(), 0, 0, t.Location())
}

func clock(at string) (int, int) {
	if at == "" {
		at = kb.DefaultReminderTime
	}
	t, err := time.Parse("15:04", at)
	if err != nil {
		return 9, 0
	}
	return t.Hour(), t.Minute()
}

// Create schedules an ad-hoc reminder at a local time "YYYY-MM-DD HH:MM".
func (s *Scheduler) Create(ctx context.Context, threadID int, userID int64, text, at, recurrence string, now time.Time) (store.Reminder, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return store.Reminder{}, errors.New("text is required")
	}
	if !slices.Contains(Recurrences, recurrence) {
		return store.Reminder{}, fmt.Errorf("repeat must be one of daily, weekly, monthly, yearly or empty")
	}
	when, err := time.ParseInLocation("2006-01-02 15:04", strings.TrimSpace(at), s.loc)
	if err != nil {
		return store.Reminder{}, fmt.Errorf("at must be local time YYYY-MM-DD HH:MM: %w", err)
	}
	if !when.After(now) {
		return store.Reminder{}, fmt.Errorf("%s is in the past (now is %s)", when.Format("2006-01-02 15:04"), now.Format("2006-01-02 15:04"))
	}
	r := store.Reminder{Text: text, ThreadID: threadID, Anchor: when, Next: when, Recurrence: recurrence, CreatedBy: userID}
	r.ID, err = s.store.CreateReminder(ctx, r)
	return r, err
}

func (s *Scheduler) Cancel(ctx context.Context, id int64) error {
	ok, err := s.store.FinishReminder(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no active reminder %d", id)
	}
	return nil
}

type Upcoming struct {
	At       time.Time `json:"-"`
	When     string    `json:"when"`
	Text     string    `json:"text"`
	Kind     string    `json:"kind"`
	ID       int64     `json:"id,omitempty"`
	Repeat   string    `json:"repeat,omitempty"`
	Where    string    `json:"where"`
	SetBy    string    `json:"set_by,omitempty"`
	threadID int
}

// Upcoming lists ad-hoc reminders and template-rule reminders due within horizon.
func (s *Scheduler) Upcoming(ctx context.Context, now time.Time, horizon time.Duration) ([]Upcoming, error) {
	var out []Upcoming
	active, err := s.store.ActiveReminders(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range active {
		if r.Next.Sub(now) > horizon {
			continue
		}
		out = append(out, Upcoming{
			At: r.Next.In(s.loc), Text: r.Text, Kind: "one-off", ID: r.ID, Repeat: r.Recurrence,
			SetBy: s.users[r.CreatedBy], threadID: r.ThreadID,
		})
		if r.Recurrence != "" {
			out[len(out)-1].Kind = "repeating"
		}
	}

	upcomingDates := func(f kb.Field, value string, offset int) []time.Time {
		switch f.Type {
		case kb.TypeAnnualDate:
			d, err := kb.ParseAnnualDate(value)
			if err != nil {
				return nil
			}
			first := d.Next(now.AddDate(0, 0, offset))
			return []time.Time{first, d.Next(first.AddDate(0, 0, 1))}
		case kb.TypeDate:
			t, err := time.ParseInLocation("2006-01-02", value, s.loc)
			if err != nil {
				return nil
			}
			return []time.Time{t}
		}
		return nil
	}
	err = s.ruleOccurrences(ctx, upcomingDates, func(o ruleOccurrence) error {
		if o.fireAt.Before(now) || o.fireAt.Sub(now) > horizon {
			return nil
		}
		text, err := o.tmpl.RenderText(o.tmpl.Reminders[o.ruleIdx].Text, o.entry.Data, o.fireAt)
		if err != nil {
			return nil
		}
		out = append(out, Upcoming{At: o.fireAt, Text: stripTags(text), Kind: "rule", Where: o.dir.DisplayName(), threadID: o.dir.ThreadID})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	for i := range out {
		out[i].When = out[i].At.Format("Mon 2006-01-02 15:04")
		if out[i].Where == "" {
			out[i].Where = fmt.Sprintf("topic %d", out[i].threadID)
			if out[i].threadID == 0 {
				out[i].Where = "General"
			}
		}
	}
	return out, nil
}

func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return html.UnescapeString(b.String())
}
