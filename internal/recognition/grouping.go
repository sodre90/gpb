package recognition

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"gpb/internal/store"
)

// Distances are cosine distances between face vectors. Measured 2026-12-24 on 1,941 faces in 1,000
// photos: chaining neighbours at 0.5 merged people (109 faces shared a photo with another of the
// same group), while adding faces one at a time to the nearest known person was stable whatever
// their order at 0.4 to 0.5.
const (
	samePersonDistance = 0.45
	// copyDistance is how little the same face differs between two copies of one photograph.
	copyDistance = 0.05
	voterCount   = 5
)

// choice is where a new face goes: to a person there is, to a new one made with the founders, or
// nowhere for now.
type choice struct {
	person   int64
	founders []int64
}

// choose lets the nearest faces of other pictures that belong to somebody vote. With none of
// those, enough faces nobody has yet make a new person together with this one.
func (m *faceMemory) choose(face faceRecord, vector []int8) choice {
	near := m.neighbours(vector, face.picture, 1-samePersonDistance)
	barred := barredFrom(face.excluded, near)

	somebodyIsNear := slices.ContainsFunc(near, func(n neighbour) bool { return n.person != 0 && !barred[n.person] })
	if somebodyIsNear {
		winner := vote(near, barred)
		if winner == 0 || m.hasFaceOf(winner, face.key) {
			return choice{}
		}
		return choice{person: winner}
	}

	founders := waitingAmong(near)
	if len(founders) < 2 {
		return choice{}
	}
	return choice{founders: founders}
}

// barredFrom are the people a face may not join: those it was itself taken out of, and anyone a
// face nearer to it than any of theirs was taken out of. Without the second, the look-alikes of a
// removed face would be voted straight back in by the several faces that are a little further off.
func barredFrom(itsOwn map[int64]bool, near []neighbour) map[int64]bool {
	barred := map[int64]bool{}
	maps.Copy(barred, itsOwn)
	nearerMember := map[int64]bool{}
	for _, n := range near {
		if n.person != 0 {
			nearerMember[n.person] = true
		}
		for person := range n.excluded {
			if !nearerMember[person] {
				barred[person] = true
			}
		}
	}
	return barred
}

// vote counts the nearest faces that have a say: one that belongs to somebody speaks for them, and
// one that was taken out of somebody speaks against. Whoever is barred is out of the running, so
// nothing said for or against them is a say. Copies of one picture speak once. A tie goes to
// whoever has the nearest face.
func vote(near []neighbour, barred map[int64]bool) int64 {
	type say struct {
		picture string
		person  int64
		against string
	}
	heard := map[say]bool{}
	tally := map[int64]int{}
	var candidates []int64
	for _, n := range near {
		person := n.person
		if barred[person] {
			person = 0
		}
		against := stillInTheRunning(n.excluded, barred)
		voice := say{n.picture, person, fmt.Sprint(against)}
		if (person == 0 && len(against) == 0) || heard[voice] {
			continue
		}
		heard[voice] = true
		if person != 0 {
			if !slices.Contains(candidates, person) {
				candidates = append(candidates, person)
			}
			tally[person]++
		}
		for _, excluded := range against {
			tally[excluded]--
		}
		if len(heard) == voterCount {
			break
		}
	}

	var winner int64
	most := 0
	for _, person := range candidates {
		if tally[person] > most {
			winner, most = person, tally[person]
		}
	}
	return winner
}

func stillInTheRunning(people, barred map[int64]bool) []int64 {
	var running []int64
	for person := range people {
		if !barred[person] {
			running = append(running, person)
		}
	}
	slices.Sort(running)
	return running
}

// waitingAmong are the neighbours nobody has yet, the nearest of each picture: two faces in one
// picture are two people.
func waitingAmong(near []neighbour) []int64 {
	var waiting []int64
	pictures := map[string]bool{}
	for _, n := range near {
		if n.person == 0 && !pictures[n.picture] {
			pictures[n.picture] = true
			waiting = append(waiting, n.id)
		}
	}
	return waiting
}

// twin is this face as it was found in another copy of the same photograph.
func (m *faceMemory) twin(picture, mediaKey string, vector []int8) (faceRecord, bool) {
	vectorLength := length(vector)
	var best faceRecord
	closest := float32(1 - copyDistance)
	found := false
	for _, id := range m.byPicture[picture] {
		slot := m.slots[id]
		if record := m.records[slot]; record.key != mediaKey {
			if similarity := m.similarity(slot, vector, vectorLength); similarity >= closest {
				best, closest, found = record, similarity, true
			}
		}
	}
	return best, found
}

// withCopies adds to faces that are about to join a person the unclaimed ones that are the same
// face in another copy of the same photograph: one for an item at most, none for an item that the
// person is in already, and none that is kept out of them.
func (m *faceMemory) withCopies(ids []int64, person int64) []int64 {
	all := slices.Clone(ids)
	taken := map[string]bool{}
	for _, id := range ids {
		if face, _, held := m.face(id); held {
			taken[face.key] = true
		}
	}
	for _, id := range ids {
		for _, other := range m.unclaimedCopies(id) {
			if !taken[other.key] && !other.excluded[person] && !m.hasFaceOf(person, other.key) {
				taken[other.key] = true
				all = append(all, other.id)
			}
		}
	}
	return all
}

// unclaimedCopies are the faces nobody has that are this one in another copy of its photograph,
// the most alike first.
func (m *faceMemory) unclaimedCopies(id int64) []neighbour {
	original, vector, held := m.face(id)
	if !held {
		return nil
	}
	vectorLength := length(vector)
	var copies []neighbour
	for _, other := range m.byPicture[original.picture] {
		slot := m.slots[other]
		if m.records[slot].person != 0 {
			continue
		}
		if similarity := m.similarity(slot, vector, vectorLength); similarity >= 1-copyDistance {
			copies = append(copies, neighbour{faceRecord: m.records[slot], similarity: similarity})
		}
	}
	slices.SortFunc(copies, func(a, b neighbour) int {
		return cmp.Or(cmp.Compare(b.similarity, a.similarity), cmp.Compare(a.id, b.id))
	})
	return copies
}

// join decides who a face belongs to and, when that is somebody new, makes them and moves the
// founders over. It returns the person, or zero for a face that waits.
func (s *Service) join(edit *store.FaceEdit, face faceRecord, vector []int8) (int64, error) {
	chosen := s.people.choose(face, vector)
	if len(chosen.founders) == 0 {
		return chosen.person, nil
	}
	person, err := edit.NewPerson()
	if err != nil {
		return 0, err
	}
	return person, s.move(edit, s.people.withCopies(chosen.founders, person), person)
}

func (s *Service) move(edit *store.FaceEdit, faces []int64, person int64) error {
	for _, id := range faces {
		if err := edit.SetPerson(id, person); err != nil {
			return err
		}
		s.people.setPerson(id, person)
	}
	return nil
}

// addFace records a face found in a picture and puts it where it belongs. A copy's face goes where
// the original's went, so that three copies of one photograph never make a person.
func (s *Service) addFace(edit *store.FaceEdit, mediaKey, picture string, found detection) error {
	record := faceRecord{key: mediaKey, picture: picture}
	if twin, copied := s.people.twin(picture, mediaKey, found.vector); copied {
		record.excluded = maps.Clone(twin.excluded)
		if twin.person != 0 && !s.people.hasFaceOf(twin.person, mediaKey) {
			record.person = twin.person
		}
	} else {
		person, err := s.join(edit, record, found.vector)
		if err != nil {
			return err
		}
		record.person = person
	}

	id, err := edit.AddFace(store.Face{MediaKey: mediaKey, Person: record.person,
		NotPeople: slices.Collect(maps.Keys(record.excluded)), Box: found.box, Score: found.score,
		Vector: asBytes(found.vector)})
	if err != nil {
		return err
	}
	record.id = id
	s.people.add(record, found.vector)
	return nil
}

// regroup decides again about a face that was taken out of somebody.
func (s *Service) regroup(edit *store.FaceEdit, id int64) error {
	face, vector, held := s.people.face(id)
	if !held || face.person != 0 {
		return nil
	}
	person, err := s.join(edit, face, vector)
	if err != nil || person == 0 {
		return err
	}
	return s.move(edit, s.people.withCopies([]int64{id}, person), person)
}

func area(box store.Box) float64 { return (box.X1 - box.X0) * (box.Y1 - box.Y0) }

// biggestFirst orders faces as they are decided about: the clearest of a picture first.
func biggestFirst[T any](faces []T, box func(T) store.Box) []T {
	ordered := slices.Clone(faces)
	slices.SortStableFunc(ordered, func(a, b T) int {
		switch sizeOfA, sizeOfB := area(box(a)), area(box(b)); {
		case sizeOfA > sizeOfB:
			return -1
		case sizeOfA < sizeOfB:
			return 1
		default:
			return 0
		}
	})
	return ordered
}
