package recognition

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"gpb/internal/store"
)

// failuresInARow is how many pictures in a row a service may fail for no clear reason, while it
// passes its test, before it is taken to be down all the same.
const failuresInARow = 20

var errKeepsFailing = errors.New("it fails one picture after another")

// health is how one service has been answering. Only a round's test of it or a retry finds it well
// again; the test made after a picture has failed can only find it down.
type health struct {
	service string

	mu       sync.Mutex
	answered bool
	problem  string
	retryAt  time.Time
	retrying bool
	failed   int
	// phraseProblem is about the last phrase alone. The sweep takes no notice of it.
	phraseProblem string
}

func (h *health) phraseFailed(cause error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.phraseProblem = fmt.Sprintf("The last search failed: %v.", cause)
}

func (h *health) phraseAnswered() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.phraseProblem = ""
	h.answered = h.problem == ""
}

func (h *health) up() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.problem != "" {
		log.Printf("recognition: the %s service answers again", h.service)
	}
	h.answered, h.problem, h.phraseProblem, h.retryAt = true, "", "", time.Time{}
}

// down records that the service is not to be asked for a while, and says so in the log once.
func (h *health) down(cause error, now time.Time, rest time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sentence := h.sentence(cause)
	if h.problem == "" {
		log.Printf("recognition: %s", sentence)
	}
	h.answered, h.problem, h.retryAt, h.failed = false, sentence, now.Add(rest), 0
}

// failedAPicture counts a picture that the service failed for no clear reason although it passes
// its test.
func (h *health) failedAPicture(now time.Time, rest time.Duration) {
	h.mu.Lock()
	h.failed++
	tooMany := h.problem == "" && h.failed >= failuresInARow
	h.mu.Unlock()
	if tooMany {
		h.down(errKeepsFailing, now, rest)
	}
}

func (h *health) countFailuresFromNothing() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failed = 0
}

func (h *health) sentence(cause error) string {
	var answered *serviceError
	switch {
	case errors.Is(cause, errKeepsFailing):
		return fmt.Sprintf("The %s service answers the test picture but has failed %d pictures in a row. gpb will try again in a few minutes.", h.service, failuresInARow)
	case errors.As(cause, &answered):
		return fmt.Sprintf("The %s service refused to work: %v. Check its address, key and model; gpb will try again in a few minutes.", h.service, cause)
	case errors.Is(cause, errBadAnswer):
		return fmt.Sprintf("The %s service cannot be used: %v. Check its address and model; gpb will try again in a few minutes.", h.service, cause)
	default:
		return fmt.Sprintf("The %s service did not answer: %v. gpb will try again in a few minutes.", h.service, cause)
	}
}

// isDown is true from a failure until a test passes: nothing but a test is sent meanwhile.
func (h *health) isDown() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.problem != ""
}

// claimRetry reports whether it is time to test a service that is down, and keeps a second caller
// from testing it at the same time.
func (h *health) claimRetry(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.problem == "" || h.retrying || now.Before(h.retryAt) {
		return false
	}
	h.retrying = true
	return true
}

func (h *health) retried() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retrying = false
}

func (h *health) report() (answering bool, problem string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.answered && h.phraseProblem == "", cmp.Or(h.problem, h.phraseProblem)
}

// countsKeptFor is how long the counts a page shows are reused. Counting the library against what
// has been looked at reads every row, and a page must not do that on each view.
const countsKeptFor = 15 * time.Second

type counted struct {
	search, faces store.ScanProgress
	otherModel    bool
}

type countCache struct {
	keptFor time.Duration

	mu    sync.Mutex
	at    time.Time
	value counted
}

func (c *countCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = time.Time{}
}

func (s *Service) currentCounts() (counted, error) {
	s.counts.mu.Lock()
	defer s.counts.mu.Unlock()

	if !s.counts.at.IsZero() && s.now().Sub(s.counts.at) < s.counts.keptFor {
		return s.counts.value, nil
	}
	var value counted
	var err error
	if s.search != nil {
		if value.search, err = s.store.ScanProgress(store.ScanSearch, searchIdentity(s.search.model)); err != nil {
			return counted{}, err
		}
	}
	people, err := s.store.AnyPeople()
	if err != nil {
		return counted{}, err
	}
	if s.faces != nil || people {
		if value.faces, err = s.store.ScanProgress(store.ScanFaces, s.facesModel); err != nil {
			return counted{}, err
		}
	}
	if s.faces != nil {
		if value.otherModel, err = s.store.FacesFromAnotherModel(s.facesModel); err != nil {
			return counted{}, err
		}
	}
	s.counts.value, s.counts.at = value, s.now()
	return value, nil
}

// ServiceStatus is how one of the two is doing. Problem is a sentence saying what is wrong, and
// empty when nothing is; Answering is false also before the service has been tried. Library is the
// backed-up files, Scanned those the service has looked at and Unreadable those of them that could
// not be read.
type ServiceStatus struct {
	On        bool
	Answering bool
	Problem   string
	store.ScanProgress
}

// FacesStatus adds the two reasons for which faces are on and nothing is looked at.
type FacesStatus struct {
	ServiceStatus
	Stopped    bool
	OtherModel bool
}

type Status struct {
	Search    ServiceStatus
	Faces     FacesStatus
	HasPeople bool
}

// Status is what a page says about search and faces. Its counts are up to countsKeptFor old.
func (s *Service) Status() (Status, error) {
	counts, err := s.currentCounts()
	if err != nil {
		return Status{}, err
	}
	var status Status
	if status.HasPeople, err = s.store.AnyPeople(); err != nil {
		return Status{}, err
	}
	if status.Faces.Stopped, err = s.store.FaceScanningStopped(); err != nil {
		return Status{}, err
	}
	if s.search != nil {
		status.Search.On, status.Search.ScanProgress = true, counts.search
		status.Search.Answering, status.Search.Problem = s.searchHealth.report()
	}
	status.Faces.ScanProgress = counts.faces
	if s.faces != nil {
		status.Faces.On, status.Faces.OtherModel = true, counts.otherModel
		status.Faces.Answering, status.Faces.Problem = s.faceHealth.report()
		if counts.otherModel {
			status.Faces.Problem = s.otherModelSentence()
		}
	}
	return status, nil
}

func (s *Service) otherModelSentence() string {
	return fmt.Sprintf("The stored faces were made by another model than %s, so no new pictures are looked at for faces. Delete all face data to start again with this one.", s.faces.model)
}
