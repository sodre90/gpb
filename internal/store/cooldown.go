package store

import (
	"database/sql"
	"fmt"
	"time"
)

// VideoCooldown records a persistent pause on video downloads after Google restricts them.
type VideoCooldown struct {
	Until  time.Time
	Reason string
	SetAt  time.Time
}

func (c VideoCooldown) Active(now time.Time) bool {
	return !c.Until.IsZero() && now.Before(c.Until)
}

func (s *Store) VideoCooldown() (VideoCooldown, error) {
	var until, setAt sql.NullString
	var reason string
	err := s.db.QueryRow(`SELECT until, reason, set_at FROM video_cooldown WHERE id = 1`).
		Scan(&until, &reason, &setAt)
	if err == sql.ErrNoRows {
		return VideoCooldown{}, nil
	}
	if err != nil {
		return VideoCooldown{}, fmt.Errorf("reading the video cooldown: %w", err)
	}
	return VideoCooldown{
		Until:  parseTime(until),
		Reason: reason,
		SetAt:  parseTime(setAt),
	}, nil
}

func (s *Store) SetVideoCooldown(until time.Time, reason string, setAt time.Time) error {
	_, err := s.db.Exec(`
		INSERT INTO video_cooldown (id, until, reason, set_at) VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			until = excluded.until,
			reason = excluded.reason,
			set_at = excluded.set_at`,
		formatTime(until), reason, formatTime(setAt))
	if err != nil {
		return fmt.Errorf("saving the video cooldown: %w", err)
	}
	return nil
}

func (s *Store) ClearVideoCooldown() error {
	if _, err := s.db.Exec(`DELETE FROM video_cooldown`); err != nil {
		return fmt.Errorf("clearing the video cooldown: %w", err)
	}
	return nil
}
