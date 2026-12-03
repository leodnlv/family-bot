package store

import (
	"context"
	"database/sql"
	"errors"
)

const globalPauseKey = "global_pause"

type Topic struct {
	ThreadID   int
	Paused     bool
	SessionGen int
}

func (s *Store) Topic(ctx context.Context, threadID int) (Topic, error) {
	t := Topic{ThreadID: threadID}
	err := s.db.QueryRowContext(ctx,
		"SELECT paused, session_gen FROM topics WHERE thread_id = ?", threadID,
	).Scan(&t.Paused, &t.SessionGen)
	if errors.Is(err, sql.ErrNoRows) {
		return t, nil
	}
	return t, err
}

func (s *Store) SetTopicPaused(ctx context.Context, threadID int, paused bool) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO topics (thread_id, paused) VALUES (?, ?)
		 ON CONFLICT(thread_id) DO UPDATE SET paused = excluded.paused`,
		threadID, paused)
	return err
}

func (s *Store) BumpSessionGen(ctx context.Context, threadID int) (int, error) {
	var gen int
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO topics (thread_id, session_gen) VALUES (?, 1)
		 ON CONFLICT(thread_id) DO UPDATE SET session_gen = session_gen + 1
		 RETURNING session_gen`,
		threadID).Scan(&gen)
	return gen, err
}

func (s *Store) GlobalPaused(ctx context.Context) (bool, error) {
	v, err := s.getSetting(ctx, globalPauseKey)
	return v == "1", err
}

func (s *Store) SetGlobalPaused(ctx context.Context, paused bool) error {
	v := "0"
	if paused {
		v = "1"
	}
	return s.setSetting(ctx, globalPauseKey, v)
}
