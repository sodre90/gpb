package recognition

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"gpb/internal/store"
)

const (
	resultLimit       = 200
	rememberedPhrases = 100
)

// phraseMemory keeps the vectors of the phrases asked last, so that paging, changing a filter and
// going back never ask the service again.
type phraseMemory struct {
	mu      sync.Mutex
	vectors map[string][]int8
	oldest  []string
}

func (p *phraseMemory) recall(phrase string) ([]int8, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	vector, found := p.vectors[phrase]
	if found {
		p.oldest = append(slices.DeleteFunc(p.oldest, func(other string) bool { return other == phrase }), phrase)
	}
	return vector, found
}

func (p *phraseMemory) remember(phrase string, vector []int8) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.vectors == nil {
		p.vectors = map[string][]int8{}
	}
	if _, held := p.vectors[phrase]; !held {
		p.oldest = append(p.oldest, phrase)
	}
	p.vectors[phrase] = vector
	for len(p.oldest) > rememberedPhrases {
		delete(p.vectors, p.oldest[0])
		p.oldest = p.oldest[1:]
	}
}

// Found is what a search came to: at most 200 items, best first, and how much of the library it
// could have found them in.
type Found struct {
	Items   []store.MediaItem
	Indexed int
	Library int
}

// Search finds the items closest to what the phrase describes, among those where allows. It
// returns ErrSearchOff, ErrEmptyPhrase, ErrNoSuchPerson or ErrServiceUnavailable for the cases a
// page tells apart.
func (s *Service) Search(ctx context.Context, phrase string, where store.Where) (Found, error) {
	if s.search == nil {
		return Found{}, ErrSearchOff
	}
	if phrase = strings.TrimSpace(phrase); phrase == "" {
		return Found{}, ErrEmptyPhrase
	}
	if where.Person != 0 {
		if _, err := s.store.Person(where.Person); err != nil {
			return Found{}, err
		}
	}
	if err := s.ensureLoaded(); err != nil {
		return Found{}, err
	}
	query, err := s.phraseVector(ctx, phrase)
	if err != nil {
		return Found{}, err
	}
	keep, err := s.filter(where)
	if err != nil {
		return Found{}, err
	}
	items, err := s.store.Items(s.vectors.nearest(query, resultLimit, keep))
	if err != nil {
		return Found{}, err
	}
	counts, err := s.currentCounts()
	if err != nil {
		return Found{}, err
	}
	return Found{Items: items, Indexed: s.vectors.len(), Library: counts.search.Library}, nil
}

func (s *Service) phraseVector(ctx context.Context, phrase string) ([]int8, error) {
	if vector, found := s.phrases.recall(phrase); found {
		return vector, nil
	}
	vector, err := s.search.phrase(ctx, phrase)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		s.searchHealth.phraseFailed(err)
		return nil, err
	}
	s.searchHealth.phraseAnswered()
	s.phrases.remember(phrase, vector)
	return vector, nil
}

// filter leaves the narrowing to store.Where, and asks it for the matching keys only when more
// than the kind is narrowed: the index knows which of its pictures are videos.
func (s *Service) filter(where store.Where) (func(key string, video bool) bool, error) {
	kind := where.Kind
	ofTheKind := func(_ string, video bool) bool {
		return kind == "" || video == (kind == store.KindVideo)
	}
	if where.Within == nil && where.Person == 0 && where.Filename == "" {
		return ofTheKind, nil
	}
	matching, err := s.store.MatchingKeys(where)
	if err != nil {
		return nil, err
	}
	return func(key string, _ bool) bool { return matching[key] }, nil
}
