package recognition

import (
	"cmp"
	"slices"
)

type faceRecord struct {
	id      int64
	key     string
	picture string
	person  int64
	// excluded are the people the face was taken out of.
	excluded map[int64]bool
}

func (r *faceRecord) keepOut(person int64) {
	if r.excluded == nil {
		r.excluded = map[int64]bool{}
	}
	r.excluded[person] = true
}

func setOf(people []int64) map[int64]bool {
	var set map[int64]bool
	for _, person := range people {
		if set == nil {
			set = map[int64]bool{}
		}
		set[person] = true
	}
	return set
}

// pictureOf names the photograph a face is in: two items with the same bytes are one picture, so
// their faces count once.
func pictureOf(mediaKey, sha256 string) string {
	if sha256 != "" {
		return sha256
	}
	return "key:" + mediaKey
}

// faceMemory is every face without its box: enough to decide who a new one belongs to.
type faceMemory struct {
	records   []faceRecord
	norms     []float32
	values    []int8
	slots     map[int64]int
	byKey     map[string][]int64
	byPicture map[string][]int64
	members   map[int64]int
}

func newFaceMemory() *faceMemory {
	return &faceMemory{slots: map[int64]int{}, byKey: map[string][]int64{}, byPicture: map[string][]int64{},
		members: map[int64]int{}}
}

func (m *faceMemory) len() int { return len(m.records) }

func (m *faceMemory) vector(slot int) []int8 { return m.values[slot*faceWidth : (slot+1)*faceWidth] }

func (m *faceMemory) face(id int64) (faceRecord, []int8, bool) {
	slot, held := m.slots[id]
	if !held {
		return faceRecord{}, nil, false
	}
	return m.records[slot], m.vector(slot), true
}

func (m *faceMemory) add(record faceRecord, vector []int8) {
	if len(vector) != faceWidth {
		return
	}
	m.slots[record.id] = len(m.records)
	m.records = append(m.records, record)
	m.norms = append(m.norms, length(vector))
	m.values = append(m.values, vector...)
	m.byKey[record.key] = append(m.byKey[record.key], record.id)
	m.byPicture[record.picture] = append(m.byPicture[record.picture], record.id)
	m.count(record.person, 1)
}

func (m *faceMemory) count(person int64, by int) {
	if person == 0 {
		return
	}
	if m.members[person] += by; m.members[person] == 0 {
		delete(m.members, person)
	}
}

func (m *faceMemory) setPerson(id, person int64) {
	if slot, held := m.slots[id]; held {
		m.count(m.records[slot].person, -1)
		m.records[slot].person = person
		m.count(person, 1)
	}
}

func (m *faceMemory) exclude(id, person int64) {
	if slot, held := m.slots[id]; held {
		m.setPerson(id, 0)
		m.records[slot].keepOut(person)
	}
}

func (m *faceMemory) merge(into, from int64) {
	for i := range m.records {
		record := &m.records[i]
		if record.person == from {
			m.setPerson(record.id, into)
		}
		if record.excluded[from] {
			delete(record.excluded, from)
			record.keepOut(into)
		}
		if record.person == into {
			delete(record.excluded, into)
		}
	}
}

// forgetPerson does what the database does when a person is deleted: nobody is left kept out of
// somebody who is no longer there.
func (m *faceMemory) forgetPerson(person int64) {
	for i := range m.records {
		delete(m.records[i].excluded, person)
	}
}

// forget drops the faces of one item, and whoever that leaves without a face.
func (m *faceMemory) forget(mediaKey string) {
	var theirs []int64
	for _, id := range slices.Clone(m.byKey[mediaKey]) {
		if person := m.records[m.slots[id]].person; person != 0 {
			theirs = append(theirs, person)
		}
		m.remove(id)
	}
	for _, person := range theirs {
		if m.members[person] == 0 {
			m.forgetPerson(person)
		}
	}
}

func (m *faceMemory) remove(id int64) {
	slot, held := m.slots[id]
	if !held {
		return
	}
	gone := m.records[slot]
	m.count(gone.person, -1)
	unlist(m.byKey, gone.key, id)
	unlist(m.byPicture, gone.picture, id)

	last := len(m.records) - 1
	m.records[slot], m.norms[slot] = m.records[last], m.norms[last]
	copy(m.vector(slot), m.vector(last))
	clear(m.vector(last))
	m.slots[m.records[slot].id] = slot
	delete(m.slots, id)
	m.records[last] = faceRecord{}
	m.records, m.norms, m.values = m.records[:last], m.norms[:last], m.values[:last*faceWidth]
}

func unlist(index map[string][]int64, name string, id int64) {
	index[name] = slices.DeleteFunc(index[name], func(listed int64) bool { return listed == id })
	if len(index[name]) == 0 {
		delete(index, name)
	}
}

func (m *faceMemory) hasFaceOf(person int64, mediaKey string) bool {
	return slices.ContainsFunc(m.byKey[mediaKey], func(id int64) bool { return m.records[m.slots[id]].person == person })
}

func (m *faceMemory) similarity(slot int, vector []int8, vectorLength float32) float32 {
	return float32(dot(vector, m.vector(slot))) / (vectorLength * m.norms[slot])
}

type neighbour struct {
	faceRecord
	similarity float32
}

// nearestFirst puts a face that was taken out of somebody before one as near that was not, so
// that a tie keeps a face out rather than letting it in.
func nearestFirst(a, b neighbour) int {
	return cmp.Or(cmp.Compare(b.similarity, a.similarity), cmp.Compare(len(b.excluded), len(a.excluded)),
		cmp.Compare(a.id, b.id))
}

// neighbours are the faces of other pictures at least this similar to the vector, nearest first.
func (m *faceMemory) neighbours(vector []int8, exceptPicture string, atLeast float32) []neighbour {
	vectorLength := length(vector)
	near := inShares(len(m.records), func(from, to int) []neighbour {
		var found []neighbour
		for slot := from; slot < to; slot++ {
			if similarity := m.similarity(slot, vector, vectorLength); similarity >= atLeast && m.records[slot].picture != exceptPicture {
				found = append(found, neighbour{faceRecord: m.records[slot], similarity: similarity})
			}
		}
		return found
	})
	slices.SortFunc(near, nearestFirst)
	return near
}
