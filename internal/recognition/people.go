package recognition

import (
	"context"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"gpb/internal/pictures"
	"gpb/internal/store"
)

const (
	nameLimit = 100

	coverEdge     = 160
	coverAttempts = 4
	coversAtOnce  = 4
)

// PeopleState says how far looking for the people in one photo has got. Off also stands for a photo
// that is not backed up: only what is on disk is ever looked at.
type PeopleState string

const (
	PeopleOff     PeopleState = "off"
	PeopleWaiting PeopleState = "waiting"
	PeopleDone    PeopleState = "done"
)

// PhotoPeople is who is to be shown for one photo. People found earlier are there whatever the
// state.
type PhotoPeople struct {
	People []Person
	State  PeopleState
}

// People lists everybody, the named first and then those in the most photos.
func (s *Service) People(includeHidden bool) ([]Person, error) {
	return s.store.People(includeHidden)
}

// PeopleIn is everybody not hidden who has a face in the item, in the order People lists them.
func (s *Service) PeopleIn(item store.MediaItem) (PhotoPeople, error) {
	// The state is read first: the sweep saves a picture's faces and its scan together, and read the
	// other way round a save between the two would answer "done" with nobody in the photo.
	state, err := s.peopleState(item)
	if err != nil {
		return PhotoPeople{}, err
	}
	people, err := s.store.PeopleIn(item.MediaKey)
	if err != nil {
		return PhotoPeople{}, err
	}
	return PhotoPeople{People: people, State: state}, nil
}

func (s *Service) peopleState(item store.MediaItem) (PeopleState, error) {
	looked, err := s.store.LookedForFaces(item.MediaKey)
	switch {
	case err != nil:
		return "", err
	case looked:
		return PeopleDone, nil
	case s.faces == nil, item.LocalPath == "":
		return PeopleOff, nil
	}
	stopped, err := s.store.FaceScanningStopped()
	switch {
	case err != nil:
		return "", err
	case stopped:
		return PeopleOff, nil
	}
	return PeopleWaiting, nil
}

func (s *Service) Person(id int64) (Person, error) { return s.store.Person(id) }

// UpdatePerson renames, hides or shows a person. A name is trimmed, and an empty one takes the
// name away.
func (s *Service) UpdatePerson(id int64, change PersonChange) (Person, error) {
	if change.Name != nil {
		name := strings.TrimSpace(*change.Name)
		if utf8.RuneCountInString(name) > nameLimit {
			return Person{}, ErrNameTooLong
		}
		change.Name = &name
	}
	if err := s.store.ChangePerson(id, change); err != nil {
		return Person{}, err
	}
	return s.store.Person(id)
}

// Merge makes two people one, which is into.
func (s *Service) Merge(into, other int64) (Person, error) {
	if into == other {
		return Person{}, ErrSamePerson
	}
	s.writing.Lock()
	defer s.writing.Unlock()

	if err := s.loadLocked(); err != nil {
		return Person{}, err
	}
	if err := s.store.MergePeople(into, other); err != nil {
		return Person{}, err
	}
	s.people.merge(into, other)
	s.revision++
	return s.store.Person(into)
}

// KeepApart is the "No" to a suggestion.
func (s *Service) KeepApart(a, b int64) error {
	if a == b {
		return ErrSamePerson
	}
	return s.store.KeepApart(a, b)
}

// RemovePhotos takes a person out of photos they are not in. Their faces there never join that
// person again, and are grouped again at once without them.
func (s *Service) RemovePhotos(person int64, mediaKeys []string) error {
	s.writing.Lock()
	defer s.writing.Unlock()

	if err := s.loadLocked(); err != nil {
		return err
	}
	if _, err := s.store.Person(person); err != nil {
		return err
	}
	err := s.store.EditFaces(func(edit *store.FaceEdit) error { return s.takeOut(edit, person, mediaKeys) })
	if err != nil {
		s.restoreMemory()
		return fmt.Errorf("taking photos out of a person: %w", err)
	}
	s.revision++
	return nil
}

func (s *Service) takeOut(edit *store.FaceEdit, person int64, mediaKeys []string) error {
	taken, err := edit.FacesIn(person, mediaKeys)
	if err != nil {
		return err
	}
	for _, face := range taken {
		if err := edit.Exclude(face.ID, person); err != nil {
			return err
		}
		s.people.exclude(face.ID, person)
	}
	for _, face := range biggestFirst(taken, func(face store.Face) store.Box { return face.Box }) {
		if err := s.regroup(edit, face.ID); err != nil {
			return err
		}
	}
	emptied, err := edit.DropIfEmpty(person)
	if err != nil {
		return err
	}
	if emptied {
		s.people.forgetPerson(person)
	}
	return nil
}

// DeleteFaces erases every person and face. With stopScanning they are not looked for again until
// StartFaceScanning, across restarts too; without it the sweep starts over.
func (s *Service) DeleteFaces(stopScanning bool) error {
	s.writing.Lock()
	defer s.writing.Unlock()

	if err := s.store.DeleteAllFaces(stopScanning); err != nil {
		return err
	}
	s.people = newFaceMemory()
	s.revision++
	s.counts.forget()
	s.toldOtherModel.Store(false)
	s.erased()
	if !stopScanning {
		s.Wake()
	}
	if err := s.store.ScrubWAL(); err != nil {
		return fmt.Errorf("the face data is deleted, but the database log could not be cleared of it: %w", err)
	}
	return nil
}

func (s *Service) StartFaceScanning() error {
	if err := s.store.StartFaceScanning(); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// Cover is a small picture of a person's face and the face it was cut from, which is the version
// a cover's address carries.
type Cover struct {
	JPEG []byte
	Face int64
}

// Cover returns a person's cover, cutting it the first time it is asked for from the biggest
// well-scored face that can be opened. ErrNoCover means there is none to be had just now.
func (s *Service) Cover(ctx context.Context, person int64) (Cover, error) {
	stored, face, made, err := s.store.Cover(person)
	if err != nil {
		return Cover{}, err
	}
	if made {
		return Cover{JPEG: stored, Face: face}, nil
	}

	select {
	case s.coverSlots <- struct{}{}:
		defer func() { <-s.coverSlots }()
	case <-ctx.Done():
		return Cover{}, ctx.Err()
	}
	candidates, err := s.store.CoverCandidates(person, coverAttempts)
	if err != nil {
		return Cover{}, err
	}
	opener := pictures.NewOpener(s.viewRenditions)
	for _, candidate := range candidates {
		crop, err := s.cropOf(ctx, opener, candidate)
		if ctx.Err() != nil {
			return Cover{}, ctx.Err()
		}
		if err != nil {
			log.Printf("recognition: a face could not be cut out for a cover: %v", withoutPath(err))
			continue
		}
		// The photo may have been moved away while it was being cut, and then neither the store
		// nor the caller gets the crop.
		saved, err := s.store.SaveCover(person, candidate, crop)
		if err != nil {
			return Cover{}, err
		}
		if !saved {
			break
		}
		return Cover{JPEG: crop, Face: candidate.ID}, nil
	}
	return Cover{}, ErrNoCover
}

func (s *Service) cropOf(ctx context.Context, opener *pictures.Opener, face store.Face) ([]byte, error) {
	items, err := s.store.Items([]string{face.MediaKey})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, pictures.ErrUnreadable
	}
	opened, err := opener.Open(ctx, items[0])
	if err != nil {
		return nil, err
	}
	return pictures.Face(opened, face.Box, coverEdge)
}
