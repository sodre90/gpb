package store

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	benchItems    = 100_000
	benchFaces    = 180_000
	benchIdentity = "model 512px 70"
)

// lookedAtLibrary is a database of about the size a library of 100,000 has once search and faces
// have been through it.
func lookedAtLibrary(b *testing.B) *Store {
	b.Helper()
	s, err := Open(filepath.Join(b.TempDir(), "gpb.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	source := rand.NewChaCha8([32]byte{1})
	noise := func(length int) []byte {
		bytes := make([]byte, length)
		source.Read(bytes)
		return bytes
	}
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, arguments ...any) {
		if _, err := tx.Exec(query, arguments...); err != nil {
			b.Fatal(err)
		}
	}
	key := func(i int) string { return fmt.Sprintf("AF1QipM-%056d", i) }
	for i := range benchItems {
		captured := formatTime(time.Unix(int64(1_500_000_000+i*600), 0))
		exec(`INSERT INTO media_items (media_key, filename, captured_at, state, first_seen_at, local_path, size_bytes,
			sha256, thumbnail_url, is_video) VALUES (?, ?, ?, 'done', ?, ?, 3000000, ?, ?, 0)`,
			key(i), fmt.Sprintf("IMG_%08d.jpg", i), captured, captured,
			fmt.Sprintf("/photos/2019/07/IMG_%08d.jpg", i), fmt.Sprintf("%064x", i),
			fmt.Sprintf("https://photos.fife.usercontent.google.com/pw/%0150d", i))
		for _, service := range []string{"search", "faces"} {
			exec(`INSERT INTO picture_scans (media_key, service, model, readable, scanned_at)
				VALUES (?, ?, ?, 1, ?)`, key(i), service, benchIdentity, captured)
		}
		exec(`INSERT INTO picture_vectors (media_key, vector) VALUES (?, ?)`, key(i), noise(768))
	}
	for range 500 {
		exec(`INSERT INTO people DEFAULT VALUES`)
	}
	for i := range benchFaces {
		exec(`INSERT INTO faces (media_key, person_id, x0, y0, x1, y1, score, vector)
			VALUES (?, ?, 0.1, 0.1, 0.4, 0.4, 0.9, ?)`, key(i%benchItems), i%500+1, noise(512))
	}
	// One face in twenty was taken out of somebody, and one in a hundred out of two.
	exec(`INSERT INTO face_exclusions (face_id, person_id) SELECT id, id % 500 + 1 FROM faces WHERE id % 20 = 0`)
	exec(`INSERT INTO face_exclusions (face_id, person_id) SELECT id, (id + 1) % 500 + 1 FROM faces WHERE id % 100 = 0`)
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return s
}

// BenchmarkRecognitionAt100000Items times what holds the store's single connection, and so every
// page, at the size the design was drawn for.
func BenchmarkRecognitionAt100000Items(b *testing.B) {
	s := lookedAtLibrary(b)
	wanted := ScanWanted{Search: benchIdentity, Faces: benchIdentity, RetryBefore: time.Now()}
	check := func(b *testing.B, err error) {
		if err != nil {
			b.Fatal(err)
		}
	}

	b.Run("database copy", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "copy.db")
		for b.Loop() {
			check(b, s.BackupTo(path))
		}
		info, err := os.Stat(path)
		check(b, err)
		b.ReportMetric(float64(info.Size())/1e6, "MB")
	})
	b.Run("scan progress", func(b *testing.B) {
		for b.Loop() {
			_, err := s.ScanProgress(ScanSearch, benchIdentity)
			check(b, err)
		}
	})
	b.Run("faces of another model", func(b *testing.B) {
		for b.Loop() {
			_, err := s.FacesFromAnotherModel(benchIdentity)
			check(b, err)
		}
	})
	b.Run("people", func(b *testing.B) {
		for b.Loop() {
			_, err := s.People(true)
			check(b, err)
		}
	})
	b.Run("vector count", func(b *testing.B) {
		for b.Loop() {
			_, err := s.PictureVectorCount(benchIdentity)
			check(b, err)
		}
	})
	b.Run("nothing waiting", func(b *testing.B) {
		for b.Loop() {
			_, _, err := s.WaitingForScan(wanted, ScanPosition{}, 16)
			check(b, err)
		}
	})
	b.Run("one page of the load", func(b *testing.B) {
		for b.Loop() {
			_, err := s.StoredFaces(benchFaces/2, 2000)
			check(b, err)
		}
	})
}
