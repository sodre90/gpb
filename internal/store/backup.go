package store

import (
	"fmt"
	"os"
)

// BackupTo writes a consistent copy of the database to path, replacing whatever was there.
//
// VACUUM INTO rather than a file copy: the live database is in WAL mode, so its file on disk is
// only half the story and a copy taken while a sync run is writing would be a torn one. VACUUM
// INTO reads through a transaction and writes a complete, already-compacted database.
//
// It refuses to write over an existing file, which is the whole reason for the staging name: the
// alternative is deleting last week's copy before this week's is known to have worked, leaving a
// window with no backup at all in it.
func (s *Store) BackupTo(path string) error {
	// Settled only once the copy is in place: a process stopped half way leaves it owed, and so
	// does anything erased after the count was read.
	erasures, err := s.erasureCount()
	if err != nil {
		return err
	}
	if err := s.copyTo(path); err != nil {
		return err
	}
	return s.settleErasures(erasures)
}

// FreshCopyOwed reports whether search, face or description data has been erased that the last
// copy of the database may still hold.
func (s *Store) FreshCopyOwed() (bool, error) {
	var owed bool
	if err := s.db.QueryRow(`SELECT erasures > erasures_copied FROM recognition_state`).Scan(&owed); err != nil {
		return false, fmt.Errorf("reading whether the database copy is outdated: %w", err)
	}
	return owed, nil
}

func (s *Store) erasureCount() (int64, error) {
	var erasures int64
	if err := s.db.QueryRow(`SELECT erasures FROM recognition_state`).Scan(&erasures); err != nil {
		return 0, fmt.Errorf("counting what has been erased: %w", err)
	}
	return erasures, nil
}

func (s *Store) settleErasures(copied int64) error {
	_, err := s.db.Exec(`UPDATE recognition_state SET erasures_copied = MAX(erasures_copied, ?)`, copied)
	if err != nil {
		return fmt.Errorf("recording what the database copy is without: %w", err)
	}
	return nil
}

func (s *Store) copyTo(path string) error {
	staging := path + ".part"
	if err := os.Remove(staging); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("clearing the previous backup attempt: %w", err)
	}

	if _, err := s.db.Exec(`VACUUM INTO ?`, staging); err != nil {
		return fmt.Errorf("copying the database to %s: %w", staging, err)
	}

	if err := os.Rename(staging, path); err != nil {
		return fmt.Errorf("putting the database copy in place: %w", err)
	}
	return nil
}
