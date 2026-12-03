package store

import (
	"context"
	"encoding/json"
)

type Person struct {
	UserID      int64
	Name        string
	Preferences map[string]string
}

func (s *Store) EnsurePeople(ctx context.Context, users map[int64]string) error {
	for id, name := range users {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO people (tg_user_id, display_name) VALUES (?, ?)
			 ON CONFLICT(tg_user_id) DO UPDATE SET display_name = excluded.display_name`,
			id, name)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT tg_user_id, display_name, preferences FROM people ORDER BY display_name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var people []Person
	for rows.Next() {
		var p Person
		var prefs string
		if err := rows.Scan(&p.UserID, &p.Name, &prefs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(prefs), &p.Preferences); err != nil {
			return nil, err
		}
		people = append(people, p)
	}
	return people, rows.Err()
}

// SetPreference stores a preference; an empty value removes the key.
func (s *Store) SetPreference(ctx context.Context, userID int64, key, value string) error {
	if value == "" {
		_, err := s.db.ExecContext(ctx,
			"UPDATE people SET preferences = json_remove(preferences, '$.' || json_quote(?)) WHERE tg_user_id = ?",
			key, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE people SET preferences = json_set(preferences, '$.' || json_quote(?), ?) WHERE tg_user_id = ?",
		key, value, userID)
	return err
}
