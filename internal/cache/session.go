package cache

// FetchSession accumulates streaming fetch results with key-based merge
// semantics. Each session represents one refresh of one list.
//
// Lifecycle:
//
//  1. Seed with the currently cached items via [NewFetchSession].
//  2. Call [FetchSession.Apply] for each page as it arrives. New keys are
//     appended; existing keys are updated in place (preserving position).
//  3. On the final page (done=true, err=nil) call [FetchSession.Finalize]
//     to drop items that were never observed during this session.
//  4. On error, discard the session without calling Finalize so that
//     accumulated state remains visible to the user.
//
// FetchSession is single-use. Create a fresh one for each refresh.
//
// The session keeps a key→position index alongside items so that
// [FetchSession.Apply] is O(1) per item (and therefore O(M) per page,
// O(N) per full stream). Without the index, Apply is O(N) per item and
// streaming a 100k-item resource locks the UI for minutes.
type FetchSession[T any] struct {
	items      []T
	index      map[string]int // key → position in items (first occurrence)
	seen       []bool         // Only seed rows can disappear during a refresh.
	duplicates []int          // seed rows sharing an earlier key
	keyOf      func(T) string
}

// NewFetchSession seeds a session with the currently displayed items.
// current is copied — the caller's slice is not retained. keyOf must
// return a stable identity for each item (e.g. the item's Name field).
func NewFetchSession[T any](current []T, keyOf func(T) string) *FetchSession[T] {
	items := make([]T, len(current))
	copy(items, current)
	index := make(map[string]int, len(current))
	var duplicates []int
	for i, item := range items {
		k := keyOf(item)
		if _, exists := index[k]; !exists {
			// Match the linear-scan semantics of the original Apply: when
			// the seed contains duplicate keys, updates land on the first
			// occurrence.
			index[k] = i
		} else {
			duplicates = append(duplicates, i)
		}
	}
	return &FetchSession[T]{
		items:      items,
		index:      index,
		seen:       make([]bool, len(current)),
		duplicates: duplicates,
		keyOf:      keyOf,
	}
}

// Items returns the current merged slice. The returned slice is owned by
// the session and must not be mutated by the caller. It is safe to read
// until the next call to [FetchSession.Apply] or [FetchSession.Finalize].
func (s *FetchSession[T]) Items() []T { return s.items }

// Apply merges a page of items into the session. For each item:
//   - if its key matches an existing entry, that entry is replaced in
//     place (preserving position in the list);
//   - otherwise it is appended to the end.
//
// Every key in the page is recorded as "seen" so that [FetchSession.Finalize]
// can distinguish items that still exist from items that have been
// deleted server-side.
//
// O(len(page)) amortised, thanks to the key→position index.
func (s *FetchSession[T]) Apply(page []T) {
	for _, item := range page {
		k := s.keyOf(item)
		if i, ok := s.index[k]; ok {
			s.items[i] = item
			if i < len(s.seen) {
				s.seen[i] = true
			}
			continue
		}
		s.index[k] = len(s.items)
		s.items = append(s.items, item)
	}
}

// Finalize drops items whose keys were never seen during the session and
// returns the resulting slice. Call this exactly once, when the final
// streaming page arrives successfully (done=true, err=nil). Do not call
// Finalize on an error path — keep the accumulated state so the user
// still sees what the fetch did manage to return.
func (s *FetchSession[T]) Finalize() []T {
	// Duplicate seed rows share the first occurrence's visibility.
	for _, i := range s.duplicates {
		s.seen[i] = s.seen[s.index[s.keyOf(s.items[i])]]
	}
	// The session owns this slice. Compact it only when a seed row
	// disappeared and release references to the removed tail.
	write := 0
	for i, seen := range s.seen {
		if seen {
			if write != i {
				s.items[write] = s.items[i]
			}
			write++
		}
	}
	if write < len(s.seen) {
		write += copy(s.items[write:], s.items[len(s.seen):])
		clear(s.items[write:])
		s.items = s.items[:write]
	}
	return s.items
}
