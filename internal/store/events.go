package store

import (
	"database/sql"
	"errors"
	"time"

	"takt.now/takt/internal/model"
)

// The events table is the dashboard's log of what happened outside jobs: a
// machine's Windows image build that failed, and when it tries again. Each
// shows until someone dismisses it (or retries it).

// AddEvent records an event and returns its id.
func (s *Store) AddEvent(e model.Event) (int64, error) {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	r := 0
	if e.Retryable {
		r = 1
	}
	res, err := s.db.Exec(`INSERT INTO events(machine, kind, text, retryable, at) VALUES(?, ?, ?, ?, ?)`,
		e.Machine, e.Kind, e.Text, r, e.At.UnixNano())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListEvents lists the events nobody dismissed, newest first.
func (s *Store) ListEvents(limit int) ([]model.Event, error) {
	rows, err := s.db.Query(`SELECT id, machine, kind, text, retryable, at FROM events WHERE dismissed = 0 ORDER BY at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Event{}
	for rows.Next() {
		var e model.Event
		var r int
		var at int64
		if err := rows.Scan(&e.ID, &e.Machine, &e.Kind, &e.Text, &r, &at); err != nil {
			return nil, err
		}
		e.Retryable, e.At = r == 1, time.Unix(0, at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetEvent returns one event, dismissed or not.
func (s *Store) GetEvent(id int64) (model.Event, bool, error) {
	var e model.Event
	var r int
	var at int64
	err := s.db.QueryRow(`SELECT id, machine, kind, text, retryable, at FROM events WHERE id = ?`, id).Scan(&e.ID, &e.Machine, &e.Kind, &e.Text, &r, &at)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return e, false, nil
		}
		return e, false, err
	}
	e.Retryable, e.At = r == 1, time.Unix(0, at)
	return e, true, nil
}

// DismissEvent hides an event from the log.
func (s *Store) DismissEvent(id int64) error {
	_, err := s.db.Exec(`UPDATE events SET dismissed = 1 WHERE id = ?`, id)
	return err
}

// DismissEventsOf hides a machine's events of a kind: what they said is
// over (the image is ready now).
func (s *Store) DismissEventsOf(machine, kind string) error {
	_, err := s.db.Exec(`UPDATE events SET dismissed = 1 WHERE machine = ? AND kind = ?`, machine, kind)
	return err
}
