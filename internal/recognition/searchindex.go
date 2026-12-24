package recognition

import (
	"cmp"
	"container/heap"
	"slices"
	"sync"
)

// searchIndex is every picture's vector, one after another: 76 MB for 98,616 pictures. It has a
// lock of its own so that a search never waits for faces to be grouped.
type searchIndex struct {
	mu     sync.RWMutex
	keys   []string
	videos []bool
	norms  []float32
	values []int8
	slots  map[string]int
}

func newSearchIndex() *searchIndex { return &searchIndex{slots: map[string]int{}} }

func (x *searchIndex) vector(slot int) []int8 {
	return x.values[slot*searchWidth : (slot+1)*searchWidth]
}

func (x *searchIndex) len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.keys)
}

func (x *searchIndex) put(key string, video bool, vector []int8) {
	if len(vector) != searchWidth {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if slot, held := x.slots[key]; held {
		copy(x.vector(slot), vector)
		x.videos[slot], x.norms[slot] = video, length(vector)
		return
	}
	x.slots[key] = len(x.keys)
	x.keys = append(x.keys, key)
	x.videos = append(x.videos, video)
	x.norms = append(x.norms, length(vector))
	x.values = append(x.values, vector...)
}

// remove fills the gap with the last picture, and clears where that one was.
func (x *searchIndex) remove(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	slot, held := x.slots[key]
	if !held {
		return
	}
	last := len(x.keys) - 1
	x.keys[slot], x.videos[slot], x.norms[slot] = x.keys[last], x.videos[last], x.norms[last]
	copy(x.vector(slot), x.vector(last))
	clear(x.vector(last))
	x.slots[x.keys[slot]] = slot
	delete(x.slots, key)
	x.keys[last] = ""
	x.keys, x.videos, x.norms = x.keys[:last], x.videos[:last], x.norms[:last]
	x.values = x.values[:last*searchWidth]
}

// replace takes over everything another index holds.
func (x *searchIndex) replace(with *searchIndex) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.keys, x.videos, x.norms, x.values, x.slots = with.keys, with.videos, with.norms, with.values, with.slots
}

type match struct {
	key   string
	score float32
}

func bestFirst(a, b match) int {
	return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key))
}

// weakestFirst is a heap of the best matches so far with the one to beat on top.
type weakestFirst []match

func (w weakestFirst) Len() int           { return len(w) }
func (w weakestFirst) Less(i, j int) bool { return bestFirst(w[i], w[j]) > 0 }
func (w weakestFirst) Swap(i, j int)      { w[i], w[j] = w[j], w[i] }
func (w *weakestFirst) Push(x any)        { *w = append(*w, x.(match)) }
func (w *weakestFirst) Pop() any {
	last := (*w)[len(*w)-1]
	*w = (*w)[:len(*w)-1]
	return last
}

// nearest returns the keys of the limit pictures closest to the query that keep accepts, best
// first. keep is called from several goroutines at once.
func (x *searchIndex) nearest(query []int8, limit int, keep func(key string, video bool) bool) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()

	queryLength := length(query)
	matches := inShares(len(x.keys), func(from, to int) []match {
		best := make(weakestFirst, 0, limit+1)
		for slot := from; slot < to; slot++ {
			candidate := match{key: x.keys[slot], score: float32(dot(query, x.vector(slot))) / (queryLength * x.norms[slot])}
			if len(best) == limit && bestFirst(candidate, best[0]) > 0 {
				continue
			}
			if !keep(candidate.key, x.videos[slot]) {
				continue
			}
			heap.Push(&best, candidate)
			if len(best) > limit {
				heap.Pop(&best)
			}
		}
		return best
	})

	slices.SortFunc(matches, bestFirst)
	keys := make([]string, 0, min(limit, len(matches)))
	for _, found := range matches[:min(limit, len(matches))] {
		keys = append(keys, found.key)
	}
	return keys
}
