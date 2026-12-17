package triagepace

import (
	"cmp"
	"slices"
)

// maxTracked is how many ids each map of the Book holds; past it the id put least recently is dropped.
const maxTracked = 4096

// bounded is a map of at most maxTracked ids that drops the one put least recently when a new one would pass the
// bound, in constant time on average: an id dropped is only asked about sooner (its cursor starts over, its backoff
// resets), never later, and an item that keeps moving stays. Its zero value is ready. Under the Book's mu.
type bounded[T any] struct {
	m     map[string]boundedEntry[T]
	order []boundedKey // ids in the order they were put, each with the sequence of the entry it was put with
	seq   uint64
}

type boundedEntry[T any] struct {
	v   T
	seq uint64
}

type boundedKey struct {
	id  string
	seq uint64
}

func (b *bounded[T]) get(id string) (T, bool) {
	e, ok := b.m[id]
	return e.v, ok
}

func (b *bounded[T]) len() int { return len(b.m) }

// put sets id's value and makes it the newest: its older place in the order is passed over (its sequence is not the
// entry's any more).
func (b *bounded[T]) put(id string, v T) {
	if b.m == nil {
		b.m = map[string]boundedEntry[T]{}
	}
	b.seq++
	b.m[id] = boundedEntry[T]{v: v, seq: b.seq}
	b.order = append(b.order, boundedKey{id, b.seq})
	for len(b.m) > maxTracked {
		k := b.order[0]
		b.order = b.order[1:]
		if e, ok := b.m[k.id]; ok && e.seq == k.seq {
			delete(b.m, k.id)
		}
	}
	if len(b.order) > 2*maxTracked { // entries deleted meanwhile: rebuild the order from what is left
		b.order = b.order[:0:0]
		for id, e := range b.m {
			b.order = append(b.order, boundedKey{id, e.seq})
		}
		slices.SortFunc(b.order, func(x, y boundedKey) int { return cmp.Compare(x.seq, y.seq) })
	}
}

func (b *bounded[T]) del(id string) { delete(b.m, id) }
