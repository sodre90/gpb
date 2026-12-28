package vault

import (
	"bytes"
	"container/list"
	"errors"
	"sync"
)

const defaultThumbCacheBytes = 32 << 20

var errThumbLoadPanicked = errors.New("vault: thumbnail load panicked")

type thumbCache struct {
	mu       sync.Mutex
	maxBytes int
	curBytes int
	entries  map[string]*list.Element
	order    *list.List
	inflight map[string]*thumbFlight
	closed   bool
}

type thumbCacheEntry struct {
	id         string
	headerHash string
	data       []byte
}

type thumbFlight struct {
	done       chan struct{}
	headerHash string
	data       []byte
	err        error
	removed    bool
	waiters    int
}

func newThumbCache(maxBytes int) *thumbCache {
	return &thumbCache{
		maxBytes: maxBytes,
		entries:  make(map[string]*list.Element),
		order:    list.New(),
		inflight: make(map[string]*thumbFlight),
	}
}

func (c *thumbCache) getOrLoad(id, headerHash string, load func() ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrLocked
	}
	if elem, ok := c.entries[id]; ok {
		entry := elem.Value.(*thumbCacheEntry)
		if entry.headerHash == headerHash {
			c.order.MoveToFront(elem)
			out := bytes.Clone(entry.data)
			c.mu.Unlock()
			return out, nil
		}
	}
	if flight, ok := c.inflight[id]; ok && flight.headerHash == headerHash {
		flight.waiters++
		c.mu.Unlock()
		<-flight.done
		c.mu.Lock()
		closed := c.closed
		err := flight.err
		var out []byte
		if !closed && err == nil && len(flight.data) > 0 {
			out = bytes.Clone(flight.data)
		}
		flight.waiters--
		if flight.waiters == 0 && flight.data != nil {
			clear(flight.data)
			flight.data = nil
		}
		c.mu.Unlock()
		if closed {
			return nil, ErrLocked
		}
		if err != nil {
			return nil, err
		}
		return out, nil
	}

	flight := &thumbFlight{
		done:       make(chan struct{}),
		headerHash: headerHash,
	}
	c.inflight[id] = flight
	c.mu.Unlock()

	var (
		data []byte
		err  error
	)
	panicked := true
	defer func() {
		if !panicked {
			return
		}
		c.mu.Lock()
		if c.inflight[id] == flight {
			delete(c.inflight, id)
		}
		if c.closed {
			flight.err = ErrLocked
		} else {
			flight.err = errThumbLoadPanicked
		}
		close(flight.done)
		c.mu.Unlock()
	}()

	data, err = load()
	panicked = false

	c.mu.Lock()
	if c.inflight[id] == flight {
		delete(c.inflight, id)
	}
	if c.closed {
		clear(data)
		flight.err = ErrLocked
		close(flight.done)
		c.mu.Unlock()
		return nil, ErrLocked
	}
	if flight.removed {
		clear(data)
		flight.err = ErrItemNotFound
		close(flight.done)
		c.mu.Unlock()
		return nil, ErrItemNotFound
	}
	if err == nil && len(data) > 0 && c.maxBytes > 0 && len(data) <= c.maxBytes {
		c.removeLocked(id)
		stored := bytes.Clone(data)
		elem := c.order.PushFront(&thumbCacheEntry{
			id:         id,
			headerHash: headerHash,
			data:       stored,
		})
		c.entries[id] = elem
		c.curBytes += len(stored)
		for c.curBytes > c.maxBytes && c.order.Len() > 0 {
			back := c.order.Back()
			c.order.Remove(back)
			evicted := back.Value.(*thumbCacheEntry)
			delete(c.entries, evicted.id)
			c.curBytes -= len(evicted.data)
			clear(evicted.data)
			evicted.data = nil
		}
	}
	flight.err = err
	var out []byte
	if err == nil {
		if flight.waiters > 0 {
			flight.data = data
			out = bytes.Clone(data)
		} else {
			out = data
		}
	}
	close(flight.done)
	c.mu.Unlock()

	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *thumbCache) remove(id string) {
	c.mu.Lock()
	if flight, ok := c.inflight[id]; ok {
		flight.removed = true
		delete(c.inflight, id)
	}
	c.removeLocked(id)
	c.mu.Unlock()
}

func (c *thumbCache) pruneMissing(valid map[string]int) {
	c.mu.Lock()
	for id := range c.entries {
		if _, ok := valid[id]; !ok {
			c.removeLocked(id)
		}
	}
	for id, flight := range c.inflight {
		if _, ok := valid[id]; !ok {
			flight.removed = true
			delete(c.inflight, id)
		}
	}
	c.mu.Unlock()
}

func (c *thumbCache) removeLocked(id string) {
	elem, ok := c.entries[id]
	if !ok {
		return
	}
	c.order.Remove(elem)
	delete(c.entries, id)
	entry := elem.Value.(*thumbCacheEntry)
	c.curBytes -= len(entry.data)
	clear(entry.data)
	entry.data = nil
}

func (c *thumbCache) clear() {
	c.mu.Lock()
	c.closed = true
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		entry := elem.Value.(*thumbCacheEntry)
		clear(entry.data)
		entry.data = nil
	}
	c.entries = make(map[string]*list.Element)
	c.order.Init()
	c.curBytes = 0
	c.mu.Unlock()
}
