package recognition

import (
	"cmp"
	"runtime"
	"slices"

	"gpb/internal/store"
)

const (
	suggestionDistance = 0.40
	suggestionLimit    = 10
)

// Suggestion is two people who look like one.
type Suggestion struct {
	A, B Person
}

type nearPair struct {
	people     store.PersonPair
	similarity float32
}

// average is what a person looks like on the whole, each picture counted once.
type average struct {
	person    int64
	direction []float32
	pictures  map[string]bool
}

func (m *faceMemory) averages() []average {
	byPerson := map[int64]*average{}
	for slot, record := range m.records {
		if record.person == 0 {
			continue
		}
		known := byPerson[record.person]
		if known == nil {
			known = &average{person: record.person, direction: make([]float32, faceWidth), pictures: map[string]bool{}}
			byPerson[record.person] = known
		}
		if known.pictures[record.picture] {
			continue
		}
		known.pictures[record.picture] = true
		for i, value := range m.vector(slot) {
			known.direction[i] += float32(value) / m.norms[slot]
		}
	}

	var all []average
	for _, known := range byPerson {
		if length := unitLength(known.direction); length > 0 {
			for i := range known.direction {
				known.direction[i] /= length
			}
			all = append(all, *known)
		}
	}
	slices.SortFunc(all, func(a, b average) int { return cmp.Compare(a.person, b.person) })
	return all
}

func shareAPicture(a, b average) bool {
	for picture := range a.pictures {
		if b.pictures[picture] {
			return true
		}
	}
	return false
}

// nearPairs compares everybody with everybody. Two people who are in one photograph are two
// people, however alike.
func nearPairs(people []average) []nearPair {
	workers := runtime.GOMAXPROCS(0)
	found := make([][]nearPair, workers)
	atMost(workers, workers, func(worker int) {
		for i := worker; i < len(people); i += workers {
			for _, other := range people[i+1:] {
				similarity := floatDot(people[i].direction, other.direction)
				if similarity > 1-suggestionDistance && !shareAPicture(people[i], other) {
					found[worker] = append(found[worker], nearPair{store.PairOf(people[i].person, other.person), similarity})
				}
			}
		}
	})
	all := slices.Concat(found...)
	slices.SortFunc(all, func(a, b nearPair) int {
		return cmp.Or(cmp.Compare(b.similarity, a.similarity), cmp.Compare(a.people[0], b.people[0]), cmp.Compare(a.people[1], b.people[1]))
	})
	return all
}

// pairsThatLookAlike is worked out again only once the faces have changed.
func (s *Service) pairsThatLookAlike() ([]nearPair, error) {
	s.suggesting.Lock()
	defer s.suggesting.Unlock()

	s.writing.Lock()
	err := s.loadLocked()
	revision := s.revision
	var people []average
	if err == nil && revision != s.suggestedAt {
		people = s.people.averages()
	}
	s.writing.Unlock()

	if err != nil {
		return nil, err
	}
	if revision != s.suggestedAt {
		s.suggested, s.suggestedAt = nearPairs(people), revision
	}
	return s.suggested, nil
}

// Suggestions are the pairs of visible people who look most alike and that nobody has kept apart,
// at most ten of them.
func (s *Service) Suggestions() ([]Suggestion, error) {
	pairs, err := s.pairsThatLookAlike()
	if err != nil {
		return nil, err
	}
	visible, err := s.store.People(false)
	if err != nil {
		return nil, err
	}
	apart, err := s.store.KeptApart()
	if err != nil {
		return nil, err
	}
	byID := map[int64]Person{}
	for _, person := range visible {
		byID[person.ID] = person
	}

	var suggestions []Suggestion
	for _, pair := range pairs {
		a, aVisible := byID[pair.people[0]]
		b, bVisible := byID[pair.people[1]]
		if aVisible && bVisible && !apart[pair.people] {
			suggestions = append(suggestions, Suggestion{A: a, B: b})
		}
		if len(suggestions) == suggestionLimit {
			break
		}
	}
	return suggestions, nil
}
