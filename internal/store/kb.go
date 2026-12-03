package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

var ErrNotFound = errors.New("not found")

type Directory struct {
	ID           int64
	Slug         string
	Title        string
	Emoji        string
	ThreadID     int
	Template     json.RawMessage
	SummaryMsgID int
	EntryCount   int
}

func (d Directory) DisplayName() string {
	if d.Emoji == "" {
		return d.Title
	}
	return d.Emoji + " " + d.Title
}

type Entry struct {
	ID          int64
	DirectoryID int64
	Data        map[string]any
	CreatedBy   int64
	UpdatedBy   int64
}

const directoryCols = `d.id, d.slug, d.title, d.emoji, d.thread_id, d.template, d.summary_msg_id,
	(SELECT count(*) FROM entries e WHERE e.directory_id = d.id AND e.deleted_at IS NULL)`

func scanDirectory(row interface{ Scan(...any) error }) (Directory, error) {
	var d Directory
	var tmpl string
	err := row.Scan(&d.ID, &d.Slug, &d.Title, &d.Emoji, &d.ThreadID, &tmpl, &d.SummaryMsgID, &d.EntryCount)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.Template = json.RawMessage(tmpl)
	return d, err
}

func (s *Store) Directories(ctx context.Context) ([]Directory, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+directoryCols+" FROM directories d WHERE d.deleted_at IS NULL ORDER BY d.title")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dirs []Directory
	for rows.Next() {
		d, err := scanDirectory(rows)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, d)
	}
	return dirs, rows.Err()
}

func (s *Store) DirectoryByID(ctx context.Context, id int64) (Directory, error) {
	return scanDirectory(s.db.QueryRowContext(ctx,
		"SELECT "+directoryCols+" FROM directories d WHERE d.id = ? AND d.deleted_at IS NULL", id))
}

func (s *Store) DirectoryBySlug(ctx context.Context, slug string) (Directory, error) {
	return scanDirectory(s.db.QueryRowContext(ctx,
		"SELECT "+directoryCols+" FROM directories d WHERE d.slug = ? AND d.deleted_at IS NULL", slug))
}

func (s *Store) DirectoryByThread(ctx context.Context, threadID int) (Directory, error) {
	return scanDirectory(s.db.QueryRowContext(ctx,
		"SELECT "+directoryCols+" FROM directories d WHERE d.thread_id = ? AND d.deleted_at IS NULL", threadID))
}

func (s *Store) CreateDirectory(ctx context.Context, d Directory, createdBy int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO directories (slug, title, emoji, thread_id, template, created_by) VALUES (?, ?, ?, ?, ?, ?)`,
		d.Slug, d.Title, d.Emoji, d.ThreadID, string(d.Template), createdBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateTemplate(ctx context.Context, dirID int64, tmpl json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, "UPDATE directories SET template = ? WHERE id = ?", string(tmpl), dirID)
	return err
}

func (s *Store) SetSummaryMessage(ctx context.Context, dirID int64, msgID int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE directories SET summary_msg_id = ? WHERE id = ?", msgID, dirID)
	return err
}

func (s *Store) DeleteDirectory(ctx context.Context, dirID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE entries SET deleted_at = datetime('now') WHERE directory_id = ? AND deleted_at IS NULL", dirID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE directories SET deleted_at = datetime('now') WHERE id = ?", dirID); err != nil {
		return err
	}
	return tx.Commit()
}

func scanEntry(row interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	var data string
	err := row.Scan(&e.ID, &e.DirectoryID, &data, &e.CreatedBy, &e.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, err
	}
	return e, json.Unmarshal([]byte(data), &e.Data)
}

func (s *Store) Entries(ctx context.Context, dirID int64) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, directory_id, data, created_by, updated_by FROM entries WHERE directory_id = ? AND deleted_at IS NULL ORDER BY id", dirID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func (s *Store) Entry(ctx context.Context, dirID, id int64) (Entry, error) {
	return scanEntry(s.db.QueryRowContext(ctx,
		"SELECT id, directory_id, data, created_by, updated_by FROM entries WHERE id = ? AND directory_id = ? AND deleted_at IS NULL", id, dirID))
}

func (s *Store) InsertEntry(ctx context.Context, dirID int64, data map[string]any, by int64) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO entries (directory_id, data, created_by, updated_by) VALUES (?, ?, ?, ?)", dirID, string(b), by, by)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateEntry(ctx context.Context, id int64, data map[string]any, by int64) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		"UPDATE entries SET data = ?, updated_by = ?, updated_at = datetime('now') WHERE id = ? AND deleted_at IS NULL", string(b), by, id)
	return err
}

func (s *Store) DeleteEntry(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE entries SET deleted_at = datetime('now') WHERE id = ?", id)
	return err
}

type Pending struct {
	ID        int64
	Kind      string
	Payload   json.RawMessage
	ThreadID  int
	MessageID int
	CreatedBy int64
	Resolved  bool
}

func (s *Store) CreatePending(ctx context.Context, p Pending) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO pending (kind, payload, thread_id, created_by) VALUES (?, ?, ?, ?)",
		p.Kind, string(p.Payload), p.ThreadID, p.CreatedBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SetPendingMessage(ctx context.Context, id int64, msgID int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE pending SET message_id = ? WHERE id = ?", msgID, id)
	return err
}

func (s *Store) Pending(ctx context.Context, id int64) (Pending, error) {
	var p Pending
	var payload string
	var resolved sql.NullString
	err := s.db.QueryRowContext(ctx,
		"SELECT id, kind, payload, thread_id, message_id, created_by, resolved_at FROM pending WHERE id = ?", id,
	).Scan(&p.ID, &p.Kind, &payload, &p.ThreadID, &p.MessageID, &p.CreatedBy, &resolved)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	p.Payload = json.RawMessage(payload)
	p.Resolved = resolved.Valid
	return p, err
}

// ResolvePending marks a pending action resolved; it returns false if it already was,
// so a double-tapped button only takes effect once.
func (s *Store) ResolvePending(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE pending SET resolved_at = datetime('now') WHERE id = ? AND resolved_at IS NULL", id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
