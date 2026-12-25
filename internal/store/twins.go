package store

import (
	"database/sql"
	"fmt"
)

// Twin is a written-off file whose photograph is still backed up under another key. SameBytes
// says which of the two rules made it one: the same hash, or the same name and capture second
// with the kept copy at least as large.
type Twin struct {
	WrittenOff MediaItem
	Kept       MediaItem
	SameBytes  bool
}

// WrittenOffTwins lists every written-off item that still has a file, paired with the
// backed-up copy of it, oldest capture first. An item with more than one copy is paired with
// the best of them: one with the same bytes before one with the same name, and the largest
// after that.
func (s *Store) WrittenOffTwins() ([]Twin, error) {
	const writtenOffWithAFile = `media_items.state = ? AND media_items.local_path IS NOT NULL
		  AND copy.local_path IS NOT NULL`
	rows, err := s.db.Query(`
		SELECT written_off, kept, same_bytes FROM (
			SELECT media_items.media_key AS written_off, copy.media_key AS kept, 1 AS same_bytes,
			       media_items.captured_at AS taken, copy.size_bytes AS kept_size
			FROM media_items JOIN media_items copy ON `+sameBytesCopy+`
			WHERE `+writtenOffWithAFile+`
			UNION ALL
			SELECT media_items.media_key, copy.media_key, 0, media_items.captured_at, copy.size_bytes
			FROM media_items JOIN media_items copy ON `+sameNameCopy+`
			WHERE `+writtenOffWithAFile+`)
		ORDER BY taken, written_off, same_bytes DESC, kept_size DESC`,
		string(StateMissingUpstream), string(StateMissingUpstream))
	if err != nil {
		return nil, fmt.Errorf("finding written-off copies: %w", err)
	}
	defer rows.Close()

	type pairing struct {
		writtenOff, kept string
		sameBytes        bool
	}
	var pairings []pairing
	for rows.Next() {
		var pair pairing
		if err := rows.Scan(&pair.writtenOff, &pair.kept, &pair.sameBytes); err != nil {
			return nil, fmt.Errorf("scanning a written-off copy: %w", err)
		}
		if len(pairings) > 0 && pairings[len(pairings)-1].writtenOff == pair.writtenOff {
			continue
		}
		pairings = append(pairings, pair)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("finding written-off copies: %w", err)
	}

	var twins []Twin
	for _, pair := range pairings {
		writtenOff, err := s.Item(pair.writtenOff)
		if err != nil {
			return nil, err
		}
		kept, err := s.Item(pair.kept)
		if err != nil {
			return nil, err
		}
		twins = append(twins, Twin{WrittenOff: writtenOff, Kept: kept, SameBytes: pair.sameBytes})
	}
	return twins, nil
}

// Forget removes an item's row, the album memberships and selection that point at it, and
// everything search, faces and descriptions stored about it, as one. It is the only way a row leaves
// media_items. The duplicates command calls it for a photograph still recorded under the key of
// the copy that stays, and the vault for one it holds the sealed copy of.
func (s *Store) Forget(mediaKey string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("forgetting an item: %w", err)
	}
	defer tx.Rollback()

	if err := takeOffLocalAlbumCounts(tx, mediaKey); err != nil {
		return fmt.Errorf("forgetting an item: %w", err)
	}
	if err := eraseRecognition(tx, mediaKey); err != nil {
		return fmt.Errorf("forgetting an item: %w", err)
	}
	for _, table := range []string{"album_items", "media_selection", "media_items"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE media_key = ?`, mediaKey); err != nil {
			return fmt.Errorf("forgetting an item: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("forgetting an item: %w", err)
	}
	if s.forgotten != nil {
		s.forgotten(mediaKey)
	}
	return nil
}

// OnForget installs what is told about each item Forget has removed, once the removal is
// committed. It is set before the store is shared between goroutines.
func (s *Store) OnForget(told func(mediaKey string)) {
	s.forgotten = told
}

// eraseRecognition removes what the services said about an item, and whoever that leaves without a
// single face, name and all.
func eraseRecognition(tx *sql.Tx, mediaKey string) error {
	for _, step := range []string{
		`UPDATE recognition_state SET erasures = erasures + 1
			WHERE EXISTS (SELECT 1 FROM picture_scans WHERE media_key = :key)
			   OR EXISTS (SELECT 1 FROM faces WHERE media_key = :key)
			   OR EXISTS (SELECT 1 FROM picture_descriptions WHERE media_key = :key)`,
		`UPDATE people SET cover = NULL, cover_face_id = NULL
			WHERE cover_face_id IN (SELECT id FROM faces WHERE media_key = :key)`,
		`DELETE FROM people
			WHERE id IN (SELECT person_id FROM faces WHERE media_key = :key)
			  AND NOT EXISTS (SELECT 1 FROM faces WHERE person_id = people.id AND media_key != :key)`,
		`DELETE FROM faces WHERE media_key = :key`,
		`DELETE FROM picture_vectors WHERE media_key = :key`,
		`DELETE FROM picture_scans WHERE media_key = :key`,
		`DELETE FROM picture_descriptions WHERE media_key = :key`,
	} {
		if _, err := tx.Exec(step, sql.Named("key", mediaKey)); err != nil {
			return err
		}
	}
	return nil
}

// takeOffLocalAlbumCounts lowers the count of every local album holding the item. Google's own
// albums are left alone: their count is what Google last said, and the next listing says it again.
func takeOffLocalAlbumCounts(tx *sql.Tx, mediaKey string) error {
	_, err := tx.Exec(`
		UPDATE albums SET item_count = item_count - 1
		WHERE kind = 'local' AND id IN (SELECT album_id FROM album_items WHERE media_key = ?)`, mediaKey)
	return err
}
