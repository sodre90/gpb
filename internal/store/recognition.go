package store

import (
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// ScanService is which of the two services looked at a picture.
type ScanService string

const (
	ScanSearch ScanService = "search"
	ScanFaces  ScanService = "faces"
)

// ScanWanted says which services are to be asked, each by the identity its answers are kept under.
// An empty identity leaves that service out. A picture that could not be read is offered again once
// it was last tried before RetryBefore.
type ScanWanted struct {
	Search      string
	Faces       string
	RetryBefore time.Time
}

// ScanItem is one picture and which of the wanted services have yet to look at it.
type ScanItem struct {
	MediaItem
	WantsSearch bool
	WantsFaces  bool
}

// ScanPosition is how far a round has walked. The zero value is the newest picture.
type ScanPosition struct {
	capturedAt sql.NullString
	mediaKey   string
	undated    bool
}

const awaitsScan = `(? != '' AND NOT EXISTS (
	SELECT 1 FROM picture_scans s
	WHERE s.media_key = media_items.media_key AND s.service = ? AND s.model = ?
	  AND (s.readable = 1 OR s.scanned_at >= ?)))`

// WaitingForScan is the next backed-up pictures a wanted service has not looked at, newest capture
// first, after the position given. It returns the position to ask from next, and the undated
// pictures come last, as they do in the grid.
func (s *Store) WaitingForScan(wanted ScanWanted, after ScanPosition, limit int) ([]ScanItem, ScanPosition, error) {
	return walkNewestFirst(after, limit,
		func(from ScanPosition, limit int, where condition) ([]ScanItem, ScanPosition, error) {
			return s.waitingWhere(wanted, from, limit, where)
		})
}

// walkNewestFirst gathers the next page of a walk through the pictures: the dated newest first, and
// then the undated. pageWhere returns what meets the condition and how far that reaches.
func walkNewestFirst[T any](after ScanPosition, limit int,
	pageWhere func(from ScanPosition, limit int, where condition) ([]T, ScanPosition, error)) ([]T, ScanPosition, error) {
	var found []T
	position := after
	// The dated and the undated are two queries because SQLite walks the capture-date index for a
	// plain range and reads the whole of it for the same conditions joined by OR.
	if !position.undated {
		dated, next, err := pageWhere(position, limit, position.datedCondition())
		if err != nil {
			return nil, after, err
		}
		found, position = dated, next
		if len(found) == limit {
			return found, position, nil
		}
		position = ScanPosition{undated: true}
	}
	undated, next, err := pageWhere(position, limit-len(found), position.undatedCondition())
	if err != nil {
		return nil, after, err
	}
	if len(undated) > 0 {
		position = next
	}
	return append(found, undated...), position, nil
}

type condition struct {
	text string
	args []any
}

func (p ScanPosition) datedCondition() condition {
	if p.mediaKey == "" {
		return condition{text: `captured_at IS NOT NULL`}
	}
	return condition{
		text: `captured_at <= ? AND (captured_at < ? OR media_key > ?)`,
		args: []any{p.capturedAt.String, p.capturedAt.String, p.mediaKey},
	}
}

func (p ScanPosition) undatedCondition() condition {
	return condition{text: `captured_at IS NULL AND media_key > ?`, args: []any{p.mediaKey}}
}

func (s *Store) waitingWhere(wanted ScanWanted, after ScanPosition, limit int, where condition) ([]ScanItem, ScanPosition, error) {
	retryBefore := formatTime(wanted.RetryBefore)
	wantsSearch := []any{wanted.Search, ScanSearch, wanted.Search, retryBefore}
	wantsFaces := []any{wanted.Faces, ScanFaces, wanted.Faces, retryBefore}
	args := slices.Concat(wantsSearch, wantsFaces, where.args, wantsSearch, wantsFaces, []any{limit})

	rows, err := s.db.Query(`
		SELECT media_key, captured_at, `+awaitsScan+`, `+awaitsScan+` FROM media_items
		WHERE `+where.text+` AND local_path IS NOT NULL AND local_path != ''
		  AND (`+awaitsScan+` OR `+awaitsScan+`)
		ORDER BY captured_at DESC, media_key LIMIT ?`, args...)
	if err != nil {
		return nil, after, fmt.Errorf("finding pictures to look at: %w", err)
	}
	defer rows.Close()

	var found []ScanItem
	position := after
	for rows.Next() {
		var item ScanItem
		if err := rows.Scan(&position.mediaKey, &position.capturedAt, &item.WantsSearch, &item.WantsFaces); err != nil {
			return nil, after, fmt.Errorf("finding pictures to look at: %w", err)
		}
		item.MediaKey = position.mediaKey
		found = append(found, item)
	}
	if err := rows.Err(); err != nil {
		return nil, after, fmt.Errorf("finding pictures to look at: %w", err)
	}
	rows.Close()
	return found, position, s.fillIn(found)
}

func (s *Store) fillIn(waiting []ScanItem) error {
	keys := make([]string, len(waiting))
	for i, item := range waiting {
		keys[i] = item.MediaKey
	}
	items, err := s.Items(keys)
	if err != nil {
		return err
	}
	byKey := make(map[string]MediaItem, len(items))
	for _, item := range items {
		byKey[item.MediaKey] = item
	}
	for i, item := range waiting {
		waiting[i].MediaItem = byKey[item.MediaKey]
	}
	return nil
}

// Items returns the items that still exist, in the order the keys were given.
func (s *Store) Items(mediaKeys []string) ([]MediaItem, error) {
	byKey := make(map[string]MediaItem, len(mediaKeys))
	for chunk := range slices.Chunk(mediaKeys, departureChunk) {
		names, keys := keyList(chunk)
		items, err := s.queryItems(`SELECT `+itemColumns+` FROM media_items WHERE media_key IN (`+names+`)`, keys...)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			byKey[item.MediaKey] = item
		}
	}
	ordered := make([]MediaItem, 0, len(mediaKeys))
	for _, key := range mediaKeys {
		if item, found := byKey[key]; found {
			ordered = append(ordered, item)
		}
	}
	return ordered, nil
}

// MatchingKeys is every item the grid would show under where.
func (s *Store) MatchingKeys(where Where) (map[string]bool, error) {
	clause, bound := where.clause()
	rows, err := s.db.Query(`SELECT media_key FROM media_items`+clause, bound...)
	if err != nil {
		return nil, fmt.Errorf("narrowing the search: %w", err)
	}
	defer rows.Close()

	matching := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("narrowing the search: %w", err)
		}
		matching[key] = true
	}
	return matching, rows.Err()
}

// PictureScan is what the search service said about one picture, or that it could not be read.
type PictureScan struct {
	MediaKey string
	Readable bool
	Vector   []byte
}

// SaveSearchScans records a batch in one transaction and returns the keys it recorded: a photo
// that has left the store while the service was looking at it is left out altogether, and so is
// being told that a picture cannot be read after it has been.
func (s *Store) SaveSearchScans(identity string, scans []PictureScan, at time.Time) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("recording what search saw: %w", err)
	}
	defer tx.Rollback()

	var recorded []string
	for _, scan := range scans {
		held, err := holds(tx, scan.MediaKey)
		if err != nil {
			return nil, fmt.Errorf("recording what search saw: %w", err)
		}
		if !held {
			continue
		}
		written, err := saveSearchScan(tx, identity, scan, at)
		if err != nil {
			return nil, fmt.Errorf("recording what search saw: %w", err)
		}
		if written {
			recorded = append(recorded, scan.MediaKey)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("recording what search saw: %w", err)
	}
	return recorded, nil
}

func holds(tx *sql.Tx, mediaKey string) (bool, error) {
	var held bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM media_items WHERE media_key = ?)`, mediaKey).Scan(&held)
	return held, err
}

// recordScan reports whether it wrote. A picture can be shown twice, when a walk starts over
// while it is being looked at, and a refusal the second time must not undo the first answer.
func recordScan(tx *sql.Tx, mediaKey string, service ScanService, identity string, readable bool, at time.Time) (bool, error) {
	result, err := tx.Exec(`
		INSERT INTO picture_scans (media_key, service, model, readable, scanned_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(media_key, service) DO UPDATE SET model = excluded.model, readable = excluded.readable,
			scanned_at = excluded.scanned_at
		WHERE excluded.readable OR NOT picture_scans.readable OR picture_scans.model != excluded.model`,
		mediaKey, service, identity, readable, formatTime(at))
	if err != nil {
		return false, err
	}
	return rowsAffected(result) > 0, nil
}

func saveSearchScan(tx *sql.Tx, identity string, scan PictureScan, at time.Time) (bool, error) {
	written, err := recordScan(tx, scan.MediaKey, ScanSearch, identity, scan.Readable, at)
	if err != nil || !written {
		return false, err
	}
	if !scan.Readable {
		_, err := tx.Exec(`DELETE FROM picture_vectors WHERE media_key = ?`, scan.MediaKey)
		return true, err
	}
	_, err = tx.Exec(`
		INSERT INTO picture_vectors (media_key, vector) VALUES (?, ?)
		ON CONFLICT(media_key) DO UPDATE SET vector = excluded.vector`, scan.MediaKey, scan.Vector)
	return true, err
}

// PictureVector is one picture as the search index holds it.
type PictureVector struct {
	MediaKey string
	IsVideo  bool
	Vector   []byte
}

const vectorsOfOneIdentity = `FROM picture_vectors v
	JOIN picture_scans s ON s.media_key = v.media_key AND s.service = 'search' AND s.model = ? AND s.readable = 1`

// PictureVectors is one page of the vectors made under identity, in key order after the key given.
// Vectors made under any other identity are not comparable with them and are never returned.
func (s *Store) PictureVectors(identity, after string, limit int) ([]PictureVector, error) {
	rows, err := s.db.Query(`SELECT v.media_key, m.is_video, v.vector `+vectorsOfOneIdentity+`
		JOIN media_items m ON m.media_key = v.media_key
		WHERE v.media_key > ? ORDER BY v.media_key LIMIT ?`, identity, after, limit)
	if err != nil {
		return nil, fmt.Errorf("reading picture vectors: %w", err)
	}
	defer rows.Close()

	var vectors []PictureVector
	for rows.Next() {
		var vector PictureVector
		if err := rows.Scan(&vector.MediaKey, &vector.IsVideo, &vector.Vector); err != nil {
			return nil, fmt.Errorf("reading picture vectors: %w", err)
		}
		vectors = append(vectors, vector)
	}
	return vectors, rows.Err()
}

func (s *Store) PictureVectorCount(identity string) (int, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) `+vectorsOfOneIdentity, identity).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting picture vectors: %w", err)
	}
	return count, nil
}

// ScanProgress is how much of the backed-up library one service has looked at under an identity.
type ScanProgress struct {
	Library    int
	Scanned    int
	Unreadable int
}

func (s *Store) ScanProgress(service ScanService, identity string) (ScanProgress, error) {
	var progress ScanProgress
	err := s.db.QueryRow(`
		SELECT COUNT(*),
			COUNT(s.media_key),
			COALESCE(SUM(CASE WHEN s.readable = 0 THEN 1 ELSE 0 END), 0)
		FROM media_items m
		LEFT JOIN picture_scans s ON s.media_key = m.media_key AND s.service = ? AND s.model = ?
		WHERE m.local_path IS NOT NULL AND m.local_path != ''`, service, identity).
		Scan(&progress.Library, &progress.Scanned, &progress.Unreadable)
	if err != nil {
		return ScanProgress{}, fmt.Errorf("counting the pictures looked at: %w", err)
	}
	return progress, nil
}
