package store

import (
	"context"
	"strconv"
	"time"
)

type Reminder struct {
	ID         int64
	Text       string
	ThreadID   int
	Anchor     time.Time
	Next       time.Time
	Recurrence string
	Seq        int
	CreatedBy  int64
}

func (s *Store) CreateReminder(ctx context.Context, r Reminder) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO reminders (text, thread_id, anchor_at, next_at, recurrence, created_by) VALUES (?, ?, ?, ?, ?, ?)`,
		r.Text, r.ThreadID, r.Anchor.UTC().Format(time.RFC3339), r.Next.UTC().Format(time.RFC3339), r.Recurrence, r.CreatedBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ActiveReminders returns reminders that haven't finished or been cancelled, soonest first.
func (s *Store) ActiveReminders(ctx context.Context) ([]Reminder, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, text, thread_id, anchor_at, next_at, recurrence, seq, created_by
		 FROM reminders WHERE done_at IS NULL ORDER BY next_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		var r Reminder
		var anchor, next string
		if err := rows.Scan(&r.ID, &r.Text, &r.ThreadID, &anchor, &next, &r.Recurrence, &r.Seq, &r.CreatedBy); err != nil {
			return nil, err
		}
		if r.Anchor, err = time.Parse(time.RFC3339, anchor); err != nil {
			return nil, err
		}
		if r.Next, err = time.Parse(time.RFC3339, next); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) AdvanceReminder(ctx context.Context, id int64, next time.Time, seq int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE reminders SET next_at = ?, seq = ? WHERE id = ?",
		next.UTC().Format(time.RFC3339), seq, id)
	return err
}

// FinishReminder marks a reminder done; it returns false if it was already done or doesn't exist.
func (s *Store) FinishReminder(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE reminders SET done_at = datetime('now') WHERE id = ? AND done_at IS NULL", id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MarkFired records a rule reminder occurrence; it returns false if it was already recorded.
func (s *Store) MarkFired(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO reminder_log (key) VALUES (?)", key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) PruneReminderLog(ctx context.Context, olderThan time.Duration) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM reminder_log WHERE fired_at < datetime('now', ?)",
		"-"+strconv.Itoa(int(olderThan.Seconds()))+" seconds")
	return err
}
