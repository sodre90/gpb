package recognition

import (
	"maps"
	"math"
	"slices"
	"testing"
)

// around builds a memory of faces at chosen similarities to the one being decided about.
type around struct{ *faceMemory }

func faceAt(similarity float64, own int) []int8 {
	share := similarity * similarity
	return quantized(along(faceWidth, map[int]float64{0: share, own: 1 - share}))
}

func newFace() (faceRecord, []int8) {
	return faceRecord{key: "new", picture: "new"}, faceAt(1, 1)
}

func (m around) holds(similarity float64, person, notPerson int64) int64 {
	id := int64(m.len() + 1)
	key := number(id)
	record := faceRecord{id: id, key: key, picture: key, person: person}
	if notPerson != 0 {
		record.keepOut(notPerson)
	}
	m.add(record, faceAt(similarity, int(id)))
	return id
}

func (m around) decides(t *testing.T) choice {
	t.Helper()
	face, vector := newFace()
	return m.choose(face, vector)
}

func TestTheNearestFiveThatBelongToSomebodyVote(t *testing.T) {
	const first, second = 1, 2
	m := around{newFaceMemory()}
	m.holds(0.95, first, 0)
	m.holds(0.90, second, 0)
	m.holds(0.89, second, 0)
	// Nobody's faces have no say, however near.
	m.holds(0.97, 0, 0)
	if got := m.decides(t).person; got != second {
		t.Errorf("two against one: person %d", got)
	}

	m.holds(0.85, first, 0)
	if got := m.decides(t).person; got != first {
		t.Errorf("a tie goes to whoever has the nearest face: person %d", got)
	}

	m.holds(0.80, first, 0)
	for range 3 {
		m.holds(0.60, second, 0)
	}
	if got := m.decides(t).person; got != first {
		t.Errorf("beyond the five nearest nobody counts: person %d", got)
	}
}

func TestAFaceTakenOutOfSomebodyVotesAgainstThem(t *testing.T) {
	const person = 1
	m := around{newFaceMemory()}
	// The nearest of all is one of theirs, so nobody is barred outright.
	m.holds(0.95, person, 0)
	m.holds(0.90, 0, person)
	m.holds(0.70, person, 0)
	if got := m.decides(t).person; got != person {
		t.Fatalf("two for and one against: person %d", got)
	}

	m.holds(0.89, 0, person)
	m.holds(0.88, 0, person)
	if got := m.decides(t); got.person != 0 {
		t.Errorf("two for and three against: %+v", got)
	}
}

func TestAPersonAlreadyInThePhotoTakesNoSecondFaceThere(t *testing.T) {
	m := around{newFaceMemory()}
	m.holds(0.9, 1, 0)
	m.add(faceRecord{id: 99, key: "new", picture: "new", person: 1}, faceAt(0.3, 9))

	if got := m.decides(t); got.person != 0 || got.founders != nil {
		t.Errorf("got %+v", got)
	}
}

func TestAPersonIsFoundedByThreeFacesFromThreePictures(t *testing.T) {
	m := around{newFaceMemory()}
	first := m.holds(0.9, 0, 0)
	if got := m.decides(t); got.founders != nil {
		t.Errorf("two faces founded a person: %+v", got)
	}
	m.add(faceRecord{id: 50, key: "other key", picture: number(first), person: 0}, faceAt(0.89, 50))
	if got := m.decides(t); got.founders != nil {
		t.Errorf("two faces of one picture counted twice: %+v", got)
	}
	second := m.holds(0.8, 0, 0)
	got := m.decides(t).founders
	slices.Sort(got)
	if !slices.Equal(got, []int64{first, second}) {
		t.Errorf("founders %v", got)
	}
}

func TestTheDistanceThatMakesTwoFacesOnePerson(t *testing.T) {
	for similarity, joins := range map[float64]bool{0.57: true, 0.53: false} {
		m := around{newFaceMemory()}
		m.holds(similarity, 1, 0)
		if got := m.decides(t).person == 1; got != joins {
			t.Errorf("a distance of %.2f joins: %v", math.Round((1-similarity)*100)/100, got)
		}
	}
}

func TestRemovingFacesFromMemoryKeepsTheRestInPlace(t *testing.T) {
	m := around{newFaceMemory()}
	for i := range 5 {
		m.holds(0.5+float64(i)/10, int64(i+1), 0)
	}
	m.remove(2)
	m.remove(5)

	if m.len() != 3 || len(m.values) != 3*faceWidth {
		t.Fatalf("%d faces", m.len())
	}
	for id, slot := range m.slots {
		record, vector, _ := m.face(id)
		want := faceAt(0.5+float64(id-1)/10, int(id))
		if record.id != id || m.records[slot].person != id || !slices.Equal(vector, want) {
			t.Errorf("face %d is not where it says", id)
		}
	}
}

func TestWhatIsRemovedFromMemoryIsNotKeptPastItsEnd(t *testing.T) {
	faces := around{newFaceMemory()}
	faces.holds(0.9, 1, 0)
	last := faces.holds(0.8, 1, 0)
	faces.remove(1)
	faces.remove(last)
	for _, gone := range faces.records[:2] {
		if gone.id != 0 || gone.key != "" || gone.picture != "" {
			t.Errorf("a removed face is still held: %+v", gone)
		}
	}

	vectors := newSearchIndex()
	vectors.put("first", false, quantized(subject(1)))
	vectors.put("second", false, quantized(subject(2)))
	vectors.remove("first")
	vectors.remove("second")
	if beyond := vectors.keys[:2]; beyond[0] != "" || beyond[1] != "" {
		t.Errorf("removed keys are still held: %q", beyond)
	}
}

func TestWhoeverIsBarredTakesUpNoneOfTheFiveVoices(t *testing.T) {
	const barred, other = 1, 2
	m := around{newFaceMemory()}
	for range voterCount {
		m.holds(0.9, 0, barred)
	}
	m.holds(0.7, other, 0)

	if got := m.decides(t).person; got != other {
		t.Errorf("person %d", got)
	}
}

func TestCopiesFollowOnlyWhereTheyMayGo(t *testing.T) {
	const person = 7
	m := newFaceMemory()
	add := func(id int64, key string, similarity float64, belongsTo int64, keptOutOf ...int64) {
		m.add(faceRecord{id: id, key: key, picture: "one photograph", person: belongsTo, excluded: setOf(keptOutOf)},
			faceAt(similarity, int(id)))
	}
	add(1, "original", 1, 0)
	add(2, "original", 0.99, 0)
	add(3, "copy", 0.98, 0)
	add(4, "copy", 0.99, 0)
	add(5, "kept out", 0.99, 0, person)
	add(6, "theirs already", 0.99, 0)
	add(7, "theirs already", 0.3, person)

	if got := m.withCopies([]int64{1}, person); !slices.Equal(got, []int64{1, 4}) {
		t.Errorf("the faces that go: %v", got)
	}
}

func TestMergingInMemoryMovesWhoFacesAreKeptOutOf(t *testing.T) {
	const into, from, third = 1, 2, 3
	m := newFaceMemory()
	add := func(id, person int64, keptOutOf ...int64) {
		key := number(id)
		m.add(faceRecord{id: id, key: key, picture: key, person: person, excluded: setOf(keptOutOf)}, faceAt(0.9, int(id)))
	}
	add(1, into, from)
	add(2, from, into, third)
	add(3, 0, from, into)
	add(4, 0, from)

	m.merge(into, from)

	for id, want := range map[int64][]int64{1: nil, 2: {third}, 3: {into}, 4: {into}} {
		record, _, _ := m.face(id)
		if got := slices.Sorted(maps.Keys(record.excluded)); !slices.Equal(got, want) {
			t.Errorf("face %d is kept out of %v, not %v", id, got, want)
		}
	}
	if m.members[into] != 2 || m.members[from] != 0 {
		t.Errorf("members: %v", m.members)
	}
}
