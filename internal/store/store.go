package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

var migrations = []string{
	`CREATE TABLE people (
		tg_user_id   INTEGER PRIMARY KEY,
		display_name TEXT NOT NULL,
		preferences  TEXT NOT NULL DEFAULT '{}'
	);
	CREATE TABLE topics (
		thread_id   INTEGER PRIMARY KEY,
		paused      INTEGER NOT NULL DEFAULT 0,
		session_gen INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE settings (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`,
	`CREATE TABLE directories (
		id             INTEGER PRIMARY KEY,
		slug           TEXT NOT NULL,
		title          TEXT NOT NULL,
		emoji          TEXT NOT NULL DEFAULT '',
		thread_id      INTEGER NOT NULL,
		template       TEXT NOT NULL,
		summary_msg_id INTEGER NOT NULL DEFAULT 0,
		created_by     INTEGER NOT NULL,
		created_at     TEXT NOT NULL DEFAULT (datetime('now')),
		deleted_at     TEXT
	);
	CREATE UNIQUE INDEX directories_slug ON directories(slug) WHERE deleted_at IS NULL;
	CREATE INDEX directories_thread ON directories(thread_id);
	CREATE TABLE entries (
		id           INTEGER PRIMARY KEY,
		directory_id INTEGER NOT NULL REFERENCES directories(id),
		data         TEXT NOT NULL,
		created_by   INTEGER NOT NULL,
		updated_by   INTEGER NOT NULL,
		created_at   TEXT NOT NULL DEFAULT (datetime('now')),
		updated_at   TEXT NOT NULL DEFAULT (datetime('now')),
		deleted_at   TEXT
	);
	CREATE INDEX entries_directory ON entries(directory_id) WHERE deleted_at IS NULL;
	CREATE TABLE pending (
		id          INTEGER PRIMARY KEY,
		kind        TEXT NOT NULL,
		payload     TEXT NOT NULL,
		thread_id   INTEGER NOT NULL,
		message_id  INTEGER NOT NULL DEFAULT 0,
		created_by  INTEGER NOT NULL,
		created_at  TEXT NOT NULL DEFAULT (datetime('now')),
		resolved_at TEXT
	);`,
	`CREATE TABLE reminders (
		id         INTEGER PRIMARY KEY,
		text       TEXT NOT NULL,
		thread_id  INTEGER NOT NULL,
		anchor_at  TEXT NOT NULL,
		next_at    TEXT NOT NULL,
		recurrence TEXT NOT NULL DEFAULT '',
		seq        INTEGER NOT NULL DEFAULT 0,
		created_by INTEGER NOT NULL,
		created_at TEXT NOT NULL DEFAULT (datetime('now')),
		done_at    TEXT
	);
	CREATE TABLE reminder_log (
		key      TEXT PRIMARY KEY,
		fired_at TEXT NOT NULL DEFAULT (datetime('now'))
	);`,
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// SnapshotTo writes a consistent copy of the database to path, which must not exist.
func (s *Store) SnapshotTo(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) getSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) setSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, value)
	return err
}
