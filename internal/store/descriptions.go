package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// PictureDescription is what a chat model last made of one picture. MadeBy is the model and
// language it was last asked under. Failed says that this asking brought nothing usable; Text is
// then whatever an earlier one brought, or empty.
type PictureDescription struct {
	MediaKey    string
	Text        string
	MadeBy      string
	Failed      bool
	DescribedAt time.Time
}

const awaitsDescription = `NOT EXISTS (
	SELECT 1 FROM picture_descriptions d
	WHERE d.media_key = media_items.media_key AND d.made_by = ? AND (d.failed = 0 OR d.described_at >= ?))`

// WaitingForDescription is the next backed-up pictures that have not been asked about under madeBy,
// or were in vain before retryBefore. It walks them as WaitingForScan does.
func (s *Store) WaitingForDescription(madeBy string, retryBefore time.Time, after ScanPosition, limit int) ([]MediaItem, ScanPosition, error) {
	keys, next, err := walkNewestFirst(after, limit,
		func(from ScanPosition, limit int, where condition) ([]string, ScanPosition, error) {
			query, args := undescribedQuery(madeBy, retryBefore, limit, where)
			return s.keysAndPosition(from, query, args)
		})
	if err != nil {
		return nil, after, err
	}
	waiting, err := s.Items(keys)
	if err != nil {
		return nil, after, err
	}
	return waiting, next, nil
}

func undescribedQuery(madeBy string, retryBefore time.Time, limit int, where condition) (string, []any) {
	return `SELECT media_key, captured_at FROM media_items
		WHERE ` + where.text + ` AND local_path IS NOT NULL AND local_path != ''
		  AND ` + awaitsDescription + `
		ORDER BY captured_at DESC, media_key LIMIT ?`,
		slices.Concat(where.args, []any{madeBy, formatTime(retryBefore), limit})
}

func (s *Store) keysAndPosition(after ScanPosition, query string, args []any) ([]string, ScanPosition, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, after, fmt.Errorf("finding pictures to describe: %w", err)
	}
	defer rows.Close()

	var keys []string
	position := after
	for rows.Next() {
		if err := rows.Scan(&position.mediaKey, &position.capturedAt); err != nil {
			return nil, after, fmt.Errorf("finding pictures to describe: %w", err)
		}
		keys = append(keys, position.mediaKey)
	}
	if err := rows.Err(); err != nil {
		return nil, after, fmt.Errorf("finding pictures to describe: %w", err)
	}
	return keys, position, nil
}

// SaveDescription records what came of asking about a picture and reports whether it wrote. A
// photo that has left the store is left out. A failure never takes a text away, and never undoes a
// success under the same MadeBy.
func (s *Store) SaveDescription(asked PictureDescription) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("recording a description: %w", err)
	}
	defer tx.Rollback()

	held, err := holds(tx, asked.MediaKey)
	if err != nil {
		return false, fmt.Errorf("recording a description: %w", err)
	}
	if !held {
		return false, nil
	}
	text := asked.Text
	if asked.Failed {
		text = ""
	}
	result, err := tx.Exec(`
		INSERT INTO picture_descriptions (media_key, text, made_by, failed, described_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(media_key) DO UPDATE SET
			text = CASE WHEN excluded.failed THEN picture_descriptions.text ELSE excluded.text END,
			made_by = excluded.made_by, failed = excluded.failed, described_at = excluded.described_at
		WHERE NOT excluded.failed OR picture_descriptions.failed OR picture_descriptions.made_by != excluded.made_by`,
		asked.MediaKey, text, asked.MadeBy, asked.Failed, formatTime(asked.DescribedAt))
	if err != nil {
		return false, fmt.Errorf("recording a description: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("recording a description: %w", err)
	}
	return rowsAffected(result) > 0, nil
}

// Description is what is stored about one picture, and false when it has never been asked about.
func (s *Store) Description(mediaKey string) (PictureDescription, bool, error) {
	var found PictureDescription
	var describedAt sql.NullString
	err := s.db.QueryRow(`SELECT media_key, text, made_by, failed, described_at
		FROM picture_descriptions WHERE media_key = ?`, mediaKey).
		Scan(&found.MediaKey, &found.Text, &found.MadeBy, &found.Failed, &describedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PictureDescription{}, false, nil
	}
	if err != nil {
		return PictureDescription{}, false, fmt.Errorf("reading a description: %w", err)
	}
	found.DescribedAt = parseTime(describedAt)
	return found, true, nil
}

// DescriptionProgress is how much of the backed-up library has been asked about under madeBy.
// Unreadable counts those of them that brought nothing usable.
func (s *Store) DescriptionProgress(madeBy string) (ScanProgress, error) {
	var progress ScanProgress
	err := s.db.QueryRow(`
		SELECT COUNT(*),
			COUNT(d.media_key),
			COALESCE(SUM(CASE WHEN d.failed THEN 1 ELSE 0 END), 0)
		FROM media_items m
		LEFT JOIN picture_descriptions d ON d.media_key = m.media_key AND d.made_by = ?
		WHERE m.local_path IS NOT NULL AND m.local_path != ''`, madeBy).
		Scan(&progress.Library, &progress.Scanned, &progress.Unreadable)
	if err != nil {
		return ScanProgress{}, fmt.Errorf("counting the pictures described: %w", err)
	}
	return progress, nil
}

// AnyDescriptions reports whether anything is stored about any picture.
func (s *Store) AnyDescriptions() (bool, error) {
	var found bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM picture_descriptions)`).Scan(&found); err != nil {
		return false, fmt.Errorf("looking for descriptions: %w", err)
	}
	return found, nil
}

// DeleteAllDescriptions erases every description, and leaves the database copy owed a successor.
func (s *Store) DeleteAllDescriptions() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("deleting the descriptions: %w", err)
	}
	defer tx.Rollback()

	for _, step := range []string{
		`DELETE FROM picture_descriptions`,
		`UPDATE recognition_state SET erasures = erasures + 1`,
	} {
		if _, err := tx.Exec(step); err != nil {
			return fmt.Errorf("deleting the descriptions: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("deleting the descriptions: %w", err)
	}
	return nil
}
