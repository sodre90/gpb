package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Box is a rectangle in an upright picture, each edge a fraction of the picture's width or height.
type Box struct {
	X0, Y0, X1, Y1 float64
}

// Face is one face found in a picture. Person is zero when it belongs to nobody, and NotPeople are
// those it was taken out of. SHA256 is that of the file the face was found in: two items with the
// same digest are the same picture.
type Face struct {
	ID        int64
	MediaKey  string
	SHA256    string
	Person    int64
	NotPeople []int64
	Box       Box
	Score     float64
	Vector    []byte
}

// Person is somebody the faces were grouped into. CoverFace is the face the cover is or will be
// cut from, and zero when the person has none.
type Person struct {
	ID        int64
	Name      string
	Hidden    bool
	Photos    int
	CoverFace int64
}

// PersonChange is what to change about a person; a nil field stays as it is.
type PersonChange struct {
	Name   *string
	Hidden *bool
}

// PersonPair is two people, the smaller id first.
type PersonPair [2]int64

func PairOf(a, b int64) PersonPair { return PersonPair{min(a, b), max(a, b)} }

var (
	ErrNoSuchPerson = errors.New("there is no such person")
	ErrSamePerson   = errors.New("that is one and the same person")
)

// The exclusions come as one more column of the face: a second query would wait for ever on the
// store's single connection while this one is still being read.
const faceColumns = `f.id, f.media_key, COALESCE(m.sha256, ''), COALESCE(f.person_id, 0),
	(SELECT group_concat(person_id) FROM face_exclusions WHERE face_id = f.id),
	f.x0, f.y0, f.x1, f.y1, f.score`

const facesWithTheirItem = ` FROM faces f JOIN media_items m ON m.media_key = f.media_key `

func (face *Face) columns() []any {
	return []any{&face.ID, &face.MediaKey, &face.SHA256, &face.Person, (*listedIDs)(&face.NotPeople),
		&face.Box.X0, &face.Box.Y0, &face.Box.X1, &face.Box.Y1, &face.Score}
}

// listedIDs reads what group_concat makes of some ids, which is NULL when there are none.
type listedIDs []int64

func (ids *listedIDs) Scan(value any) error {
	var list sql.NullString
	if err := list.Scan(value); err != nil || !list.Valid {
		return err
	}
	for text := range strings.SplitSeq(list.String, ",") {
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return err
		}
		*ids = append(*ids, id)
	}
	return nil
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func queryFaces(db querier, withVectors bool, query string, args ...any) ([]Face, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("reading faces: %w", err)
	}
	defer rows.Close()

	var faces []Face
	for rows.Next() {
		var face Face
		into := face.columns()
		if withVectors {
			into = append(into, &face.Vector)
		}
		if err := rows.Scan(into...); err != nil {
			return nil, fmt.Errorf("reading a face: %w", err)
		}
		faces = append(faces, face)
	}
	return faces, rows.Err()
}

// StoredFaces is one page of every face, vectors and all, in id order after the id given.
func (s *Store) StoredFaces(after int64, limit int) ([]Face, error) {
	return queryFaces(s.db, true, `SELECT `+faceColumns+`, f.vector`+facesWithTheirItem+`
		WHERE f.id > ? ORDER BY f.id LIMIT ?`, after, limit)
}

func (s *Store) FaceCount() (int, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM faces`).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting faces: %w", err)
	}
	return count, nil
}

// FacesFromAnotherModel reports whether any stored face was made by a model other than the one
// given. Such vectors cannot be compared with its own.
func (s *Store) FacesFromAnotherModel(model string) (bool, error) {
	var found bool
	err := s.db.QueryRow(`
		SELECT EXISTS (SELECT 1 FROM picture_scans p
			WHERE p.service = 'faces' AND p.model != ?
			  AND EXISTS (SELECT 1 FROM faces f WHERE f.media_key = p.media_key))`, model).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("checking which model made the faces: %w", err)
	}
	return found, nil
}

// FaceEdit is the database's side of deciding who faces belong to: one transaction, so that a face,
// the person made for it and the faces that joined that person are kept or lost together.
type FaceEdit struct {
	tx *sql.Tx
}

// EditFaces runs edit inside one transaction. The store has a single connection, so edit must reach
// the database only through what it is given.
func (s *Store) EditFaces(edit func(*FaceEdit) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("changing faces: %w", err)
	}
	defer tx.Rollback()

	if err := edit(&FaceEdit{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("changing faces: %w", err)
	}
	return nil
}

func (e *FaceEdit) ScanningStopped() (bool, error) {
	var stopped bool
	err := e.tx.QueryRow(`SELECT face_scanning_stopped FROM recognition_state`).Scan(&stopped)
	return stopped, err
}

// Holds reports whether the store still knows the item.
func (e *FaceEdit) Holds(mediaKey string) (bool, error) { return holds(e.tx, mediaKey) }

// SHA256 is the digest of the item's file, or empty when none is recorded.
func (e *FaceEdit) SHA256(mediaKey string) (string, error) {
	var digest sql.NullString
	err := e.tx.QueryRow(`SELECT sha256 FROM media_items WHERE media_key = ?`, mediaKey).Scan(&digest)
	return digest.String, err
}

func (e *FaceEdit) RecordScan(mediaKey, model string, readable bool, at time.Time) error {
	_, err := recordScan(e.tx, mediaKey, ScanFaces, model, readable, at)
	return err
}

func (e *FaceEdit) NewPerson() (int64, error) {
	result, err := e.tx.Exec(`INSERT INTO people DEFAULT VALUES`)
	if err != nil {
		return 0, fmt.Errorf("adding a person: %w", err)
	}
	return result.LastInsertId()
}

func (e *FaceEdit) AddFace(face Face) (int64, error) {
	result, err := e.tx.Exec(`
		INSERT INTO faces (media_key, person_id, x0, y0, x1, y1, score, vector) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		face.MediaKey, nullZero(face.Person), face.Box.X0, face.Box.Y0, face.Box.X1, face.Box.Y1, face.Score, face.Vector)
	if err != nil {
		return 0, fmt.Errorf("adding a face: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("adding a face: %w", err)
	}
	for _, person := range face.NotPeople {
		if err := e.keepOut(id, person); err != nil {
			return 0, fmt.Errorf("adding a face: %w", err)
		}
	}
	return id, nil
}

func (e *FaceEdit) keepOut(faceID, person int64) error {
	_, err := e.tx.Exec(`INSERT OR IGNORE INTO face_exclusions (face_id, person_id) VALUES (?, ?)`, faceID, person)
	return err
}

func (e *FaceEdit) SetPerson(faceID, person int64) error {
	_, err := e.tx.Exec(`UPDATE faces SET person_id = ? WHERE id = ?`, nullZero(person), faceID)
	return err
}

// FacesIn lists a person's faces in the items given and in every other copy of the same picture:
// whoever is not in one copy of a photograph is not in the others.
func (e *FaceEdit) FacesIn(person int64, mediaKeys []string) ([]Face, error) {
	var found []Face
	seen := map[int64]bool{}
	for chunk := range slices.Chunk(mediaKeys, departureChunk) {
		names, keys := keyList(chunk)
		faces, err := queryFaces(e.tx, false, `SELECT `+faceColumns+facesWithTheirItem+`
			WHERE f.person_id = ? AND (f.media_key IN (`+names+`)
				OR m.sha256 IN (SELECT sha256 FROM media_items WHERE media_key IN (`+names+`) AND sha256 IS NOT NULL))`,
			slices.Concat([]any{person}, keys, keys)...)
		if err != nil {
			return nil, err
		}
		for _, face := range faces {
			if !seen[face.ID] {
				seen[face.ID] = true
				found = append(found, face)
			}
		}
	}
	return found, nil
}

// Exclude takes a face out of a person and records that it does not belong there. A cover cut from
// that face goes with it.
func (e *FaceEdit) Exclude(faceID, person int64) error {
	if err := e.SetPerson(faceID, 0); err != nil {
		return fmt.Errorf("taking a face out of a person: %w", err)
	}
	if err := e.keepOut(faceID, person); err != nil {
		return fmt.Errorf("taking a face out of a person: %w", err)
	}
	_, err := e.tx.Exec(`UPDATE people SET cover = NULL, cover_face_id = NULL WHERE id = ? AND cover_face_id = ?`,
		person, faceID)
	return err
}

// DropIfEmpty removes a person no face belongs to any longer, and reports whether it did.
func (e *FaceEdit) DropIfEmpty(person int64) (bool, error) {
	result, err := e.tx.Exec(`
		DELETE FROM people WHERE id = ? AND NOT EXISTS (SELECT 1 FROM faces WHERE person_id = people.id)`, person)
	if err != nil {
		return false, fmt.Errorf("removing an empty person: %w", err)
	}
	return rowsAffected(result) > 0, nil
}

func nullZero(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// bestFaceFirst is which face stands for a person: the biggest of the well-scored ones.
const bestFaceFirst = `(score >= 0.8) DESC, (x1 - x0) * (y1 - y0) DESC, id`

const peopleColumns = `p.id, p.name, p.hidden,
	(SELECT COUNT(DISTINCT media_key) FROM faces WHERE person_id = p.id) AS photos,
	COALESCE(p.cover_face_id, (SELECT id FROM faces WHERE person_id = p.id ORDER BY ` + bestFaceFirst + ` LIMIT 1), 0)`

const namedFirstThenMostPhotos = ` ORDER BY p.name = '', photos DESC, p.id`

func (s *Store) queryPeople(query string, args ...any) ([]Person, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("reading people: %w", err)
	}
	defer rows.Close()

	var people []Person
	for rows.Next() {
		var person Person
		if err := rows.Scan(&person.ID, &person.Name, &person.Hidden, &person.Photos, &person.CoverFace); err != nil {
			return nil, fmt.Errorf("reading a person: %w", err)
		}
		people = append(people, person)
	}
	return people, rows.Err()
}

// People lists the named first, and within each half those in the most photos first.
func (s *Store) People(includeHidden bool) ([]Person, error) {
	return s.queryPeople(`SELECT `+peopleColumns+` FROM people p WHERE p.hidden = 0 OR ?`+
		namedFirstThenMostPhotos, includeHidden)
}

// PeopleIn lists everybody not hidden who has a face in the item, each once, in the order People
// lists them.
func (s *Store) PeopleIn(mediaKey string) ([]Person, error) {
	return s.queryPeople(`SELECT `+peopleColumns+` FROM people p
		WHERE p.hidden = 0 AND p.id IN (SELECT person_id FROM faces WHERE media_key = ?)`+
		namedFirstThenMostPhotos, mediaKey)
}

// LookedForFaces reports whether the item has been shown to a face service, under any model and
// whether or not the picture could be read.
func (s *Store) LookedForFaces(mediaKey string) (bool, error) {
	var looked bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM picture_scans WHERE media_key = ? AND service = ?)`,
		mediaKey, ScanFaces).Scan(&looked)
	if err != nil {
		return false, fmt.Errorf("reading whether faces were looked for: %w", err)
	}
	return looked, nil
}

func (s *Store) Person(id int64) (Person, error) {
	people, err := s.queryPeople(`SELECT `+peopleColumns+` FROM people p WHERE p.id = ?`, id)
	switch {
	case err != nil:
		return Person{}, err
	case len(people) == 0:
		return Person{}, ErrNoSuchPerson
	default:
		return people[0], nil
	}
}

func (s *Store) AnyPeople() (bool, error) {
	var found bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM people)`).Scan(&found); err != nil {
		return false, fmt.Errorf("looking for people: %w", err)
	}
	return found, nil
}

func (s *Store) ChangePerson(id int64, change PersonChange) error {
	result, err := s.db.Exec(`UPDATE people SET name = COALESCE(?, name), hidden = COALESCE(?, hidden) WHERE id = ?`,
		change.Name, change.Hidden, id)
	if err != nil {
		return fmt.Errorf("changing a person: %w", err)
	}
	if rowsAffected(result) == 0 {
		return ErrNoSuchPerson
	}
	return nil
}

func requirePeople(tx *sql.Tx, ids ...int64) error {
	for _, id := range ids {
		var found bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM people WHERE id = ?)`, id).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrNoSuchPerson
		}
	}
	return nil
}

// MergePeople moves everything of from into into, which keeps its own name unless it has none, and
// removes from.
func (s *Store) MergePeople(into, from int64) error {
	if into == from {
		return ErrSamePerson
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("merging people: %w", err)
	}
	defer tx.Rollback()

	if err := requirePeople(tx, into, from); err != nil {
		return err
	}
	for _, step := range []string{
		`UPDATE faces SET person_id = :into WHERE person_id = :from`,
		`INSERT OR IGNORE INTO face_exclusions (face_id, person_id)
			SELECT face_id, :into FROM face_exclusions WHERE person_id = :from`,
		// What is the person's own, by either of the two names, is no longer kept out of them.
		`DELETE FROM face_exclusions WHERE person_id = :into
			AND face_id IN (SELECT id FROM faces WHERE person_id = :into)`,
		`UPDATE people SET name = (SELECT name FROM people WHERE id = :from) WHERE id = :into AND name = ''`,
		`INSERT OR IGNORE INTO people_kept_apart (a, b)
			SELECT MIN(other, :into), MAX(other, :into) FROM (
				SELECT CASE WHEN a = :from THEN b ELSE a END AS other FROM people_kept_apart
				WHERE a = :from OR b = :from)
			WHERE other != :into`,
		`DELETE FROM people WHERE id = :from`,
	} {
		if _, err := tx.Exec(step, sql.Named("into", into), sql.Named("from", from)); err != nil {
			return fmt.Errorf("merging people: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("merging people: %w", err)
	}
	return nil
}

// KeepApart records that two people are not the same one, so that nobody is asked again.
func (s *Store) KeepApart(a, b int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("keeping two people apart: %w", err)
	}
	defer tx.Rollback()

	if err := requirePeople(tx, a, b); err != nil {
		return err
	}
	pair := PairOf(a, b)
	if _, err := tx.Exec(`INSERT OR IGNORE INTO people_kept_apart (a, b) VALUES (?, ?)`, pair[0], pair[1]); err != nil {
		return fmt.Errorf("keeping two people apart: %w", err)
	}
	return tx.Commit()
}

func (s *Store) KeptApart() (map[PersonPair]bool, error) {
	rows, err := s.db.Query(`SELECT a, b FROM people_kept_apart`)
	if err != nil {
		return nil, fmt.Errorf("reading who is kept apart: %w", err)
	}
	defer rows.Close()

	apart := map[PersonPair]bool{}
	for rows.Next() {
		var pair PersonPair
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			return nil, fmt.Errorf("reading who is kept apart: %w", err)
		}
		apart[pair] = true
	}
	return apart, rows.Err()
}

// DeleteAllFaces erases every person, every face and the record of which pictures were looked at
// for faces, and with stopScanning set keeps them from being found again.
func (s *Store) DeleteAllFaces(stopScanning bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("deleting face data: %w", err)
	}
	defer tx.Rollback()

	for _, step := range []string{
		`DELETE FROM faces`,
		`DELETE FROM people`,
		`DELETE FROM picture_scans WHERE service = 'faces'`,
	} {
		if _, err := tx.Exec(step); err != nil {
			return fmt.Errorf("deleting face data: %w", err)
		}
	}
	if _, err := tx.Exec(`UPDATE recognition_state SET face_scanning_stopped = ?, erasures = erasures + 1`, stopScanning); err != nil {
		return fmt.Errorf("deleting face data: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("deleting face data: %w", err)
	}
	return nil
}

func (s *Store) FaceScanningStopped() (bool, error) {
	var stopped bool
	if err := s.db.QueryRow(`SELECT face_scanning_stopped FROM recognition_state`).Scan(&stopped); err != nil {
		return false, fmt.Errorf("reading whether face scanning is stopped: %w", err)
	}
	return stopped, nil
}

func (s *Store) StartFaceScanning() error {
	if _, err := s.db.Exec(`UPDATE recognition_state SET face_scanning_stopped = 0`); err != nil {
		return fmt.Errorf("starting face scanning again: %w", err)
	}
	return nil
}

// CoverCandidates are the faces a person's cover could be cut from, the best first.
func (s *Store) CoverCandidates(person int64, limit int) ([]Face, error) {
	return queryFaces(s.db, false, `SELECT `+faceColumns+facesWithTheirItem+`
		WHERE f.person_id = ? ORDER BY `+bestFaceFirst+` LIMIT ?`, person, limit)
}

// Cover is the stored cover picture and the face it was cut from, if one has been made.
func (s *Store) Cover(person int64) ([]byte, int64, bool, error) {
	var cover []byte
	var face sql.NullInt64
	err := s.db.QueryRow(`SELECT cover, cover_face_id FROM people WHERE id = ?`, person).Scan(&cover, &face)
	if err == sql.ErrNoRows {
		return nil, 0, false, ErrNoSuchPerson
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("reading a cover: %w", err)
	}
	return cover, face.Int64, len(cover) > 0 && face.Valid, nil
}

// SaveCover keeps a cover only while the face it was cut from still belongs to that person, and
// reports whether it did: the photo may have been moved away while it was being cut.
func (s *Store) SaveCover(person int64, face Face, picture []byte) (bool, error) {
	result, err := s.db.Exec(`
		UPDATE people SET cover = ?, cover_face_id = ?
		WHERE id = ? AND EXISTS (SELECT 1 FROM faces WHERE id = ? AND media_key = ? AND person_id = people.id)`,
		picture, face.ID, person, face.ID, face.MediaKey)
	if err != nil {
		return false, fmt.Errorf("keeping a cover: %w", err)
	}
	return rowsAffected(result) > 0, nil
}
