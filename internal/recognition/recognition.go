// Package recognition is photo search by description and faces: the two services that look at the
// pictures, what gpb keeps in memory of their answers, the sweep that shows them the library, and
// what can be done about the people they find.
//
// Nothing here logs a picture, a phrase, a name, a key or an address with its credentials.
package recognition

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"gpb/internal/config"
	"gpb/internal/pictures"
	"gpb/internal/store"
)

type (
	Person       = store.Person
	PersonChange = store.PersonChange
)

var (
	ErrSearchOff          = errors.New("photo search is off")
	ErrEmptyPhrase        = errors.New("there is nothing to search for")
	ErrServiceUnavailable = errors.New("the search service did not answer")
	ErrNoSuchPerson       = store.ErrNoSuchPerson
	ErrSamePerson         = store.ErrSamePerson
	ErrNameTooLong        = errors.New("a name can be at most 100 characters")
	ErrNoCover            = errors.New("there is no cover for this person")
)

// Options is what a Service is built from. A service whose address is empty is off.
type Options struct {
	Search config.Search
	Faces  config.Faces
	Store  *store.Store
	// SweepRenditions are Google's renditions at the sweep's own pace, and ViewRenditions those
	// for something somebody is waiting to see.
	SweepRenditions pictures.Renditions
	ViewRenditions  pictures.Renditions
	// BackupRunning keeps the sweep off Google while a backup has its turn. It may be nil.
	BackupRunning func() bool
	// Erased is told that all face data was deleted, which the last copy of the database still
	// holds. It may be nil, and must not call back into the Service.
	Erased func()
}

type Service struct {
	store  *store.Store
	search *searchClient
	faces  *faceClient
	// facesModel is kept with faces off too: what is stored was made under it.
	facesModel      string
	sweepRenditions pictures.Renditions
	viewRenditions  pictures.Renditions
	backupRunning   func() bool
	erased          func()

	searchHealth, faceHealth health
	retries                  sync.WaitGroup

	// writing is held while the database and what is in memory are changed together, so that the
	// sweep cannot hand a face to a person who is being merged away, and a photo that is forgotten
	// cannot be put back. It is taken before any database call and never inside one.
	writing  sync.Mutex
	loaded   atomic.Bool
	vectors  *searchIndex
	people   *faceMemory
	revision uint64

	suggesting  sync.Mutex
	suggested   []nearPair
	suggestedAt uint64

	phrases phraseMemory
	counts  countCache

	wake chan struct{}
	// walkAgain asks a walk that is under way to start over from the newest picture.
	walkAgain      atomic.Bool
	coverSlots     chan struct{}
	toldOtherModel atomic.Bool

	now         func() time.Time
	serviceRest time.Duration
	testTimeout time.Duration
	afterSave   func()
}

func New(options Options) *Service {
	s := &Service{
		store:           options.Store,
		facesModel:      options.Faces.Model,
		sweepRenditions: options.SweepRenditions,
		viewRenditions:  options.ViewRenditions,
		backupRunning:   options.BackupRunning,
		erased:          options.Erased,
		searchHealth:    health{service: "search"},
		faceHealth:      health{service: "face"},
		vectors:         newSearchIndex(),
		people:          newFaceMemory(),
		counts:          countCache{keptFor: countsKeptFor},
		wake:            make(chan struct{}, 1),
		coverSlots:      make(chan struct{}, coversAtOnce),
		now:             time.Now,
		serviceRest:     serviceRest,
		testTimeout:     testTimeout,
		afterSave:       func() {},
	}
	if options.Search.Enabled() {
		s.search = newSearchClient(options.Search)
	}
	if options.Faces.Enabled() {
		s.faces = newFaceClient(options.Faces)
	}
	if s.backupRunning == nil {
		s.backupRunning = func() bool { return false }
	}
	if s.erased == nil {
		s.erased = func() {}
	}
	return s
}

// SearchEnabled reports whether there is a search service to ask.
func (s *Service) SearchEnabled() bool { return s.search != nil }

// FacesAvailable reports whether there is anything to show about people: faces are on, or some
// are stored from when they were.
func (s *Service) FacesAvailable() (bool, error) {
	if s.faces != nil {
		return true, nil
	}
	return s.store.AnyPeople()
}

// Wake says that there is something new to look for: a resting sweep looks now rather than at its
// next quarter of an hour, and one at work starts over from the newest picture.
func (s *Service) Wake() {
	s.walkAgain.Store(true)
	s.roundWithoutWaiting()
}

// roundWithoutWaiting has the next round follow the one under way, or begin now.
func (s *Service) roundWithoutWaiting() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// pageSize is how many rows one read of the memory's load takes: the store has a single
// connection, and one long read would hold up every page.
const pageSize = 2000

func (s *Service) ensureLoaded() error {
	if s.loaded.Load() {
		return nil
	}
	s.writing.Lock()
	defer s.writing.Unlock()
	return s.loadLocked()
}

func (s *Service) loadLocked() error {
	if s.loaded.Load() {
		return nil
	}
	vectors, err := s.readVectors()
	if err != nil {
		return err
	}
	people, err := s.readFaces()
	if err != nil {
		return err
	}
	s.vectors.replace(vectors)
	s.people = people
	s.revision++
	s.loaded.Store(true)
	return nil
}

func (s *Service) readVectors() (*searchIndex, error) {
	index := newSearchIndex()
	if s.search == nil {
		return index, nil
	}
	for after := ""; ; {
		page, err := s.store.PictureVectors(searchIdentity(s.search.model), after, pageSize)
		if err != nil || len(page) == 0 {
			return index, err
		}
		for _, picture := range page {
			index.put(picture.MediaKey, picture.IsVideo, fromBytes(picture.Vector))
			after = picture.MediaKey
		}
	}
}

func (s *Service) readFaces() (*faceMemory, error) {
	memory := newFaceMemory()
	for after := int64(0); ; {
		page, err := s.store.StoredFaces(after, pageSize)
		if err != nil || len(page) == 0 {
			return memory, err
		}
		for _, face := range page {
			memory.add(faceRecord{id: face.ID, key: face.MediaKey, picture: pictureOf(face.MediaKey, face.SHA256),
				person: face.Person, excluded: setOf(face.NotPeople)}, fromBytes(face.Vector))
			after = face.ID
		}
	}
}

// restoreMemory puts the memory back as the database has it after a change that was not committed.
// Should the database not be readable either, whoever needs the memory next tries again.
func (s *Service) restoreMemory() {
	s.loaded.Store(false)
	if err := s.loadLocked(); err != nil {
		log.Printf("recognition: reading what is stored again: %v", err)
	}
}

// refreshMemory loads what is in the database, and loads it again when the counts no longer agree:
// that is how a photo the command line moved away leaves this process.
func (s *Service) refreshMemory() error {
	s.writing.Lock()
	defer s.writing.Unlock()

	if s.loaded.Load() {
		agrees, err := s.memoryAgrees()
		if err != nil || agrees {
			return err
		}
		s.loaded.Store(false)
	}
	return s.loadLocked()
}

func (s *Service) memoryAgrees() (bool, error) {
	faces, err := s.store.FaceCount()
	if err != nil {
		return false, err
	}
	vectors := 0
	if s.search != nil {
		if vectors, err = s.store.PictureVectorCount(searchIdentity(s.search.model)); err != nil {
			return false, err
		}
	}
	return faces == s.people.len() && vectors == s.vectors.len(), nil
}

// Forgotten drops what memory holds of an item the store has just removed. It is what
// store.OnForget is given.
func (s *Service) Forgotten(mediaKey string) {
	s.writing.Lock()
	defer s.writing.Unlock()

	// What is not loaded holds nothing, and a load reads only what is left.
	if !s.loaded.Load() {
		return
	}
	s.vectors.remove(mediaKey)
	s.people.forget(mediaKey)
	s.revision++
}

// withoutPath drops the file's name from an error, which may be the name of a person or a place.
func withoutPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	}
	return err
}
