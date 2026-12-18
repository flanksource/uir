package sql

import (
	lru "container/list"
	"fmt"
	"sync"
)

// memoCapacity is how many results each extraction memo keeps. Template SQL
// repeats heavily, so a few thousand distinct texts cover a rule corpus's
// repeats; a library cache must not grow with its input.
const memoCapacity = 4096

// memo is a bounded, least-recently-used cache, safe for concurrent use. Its
// values are shared: a caller hands out copies, never the value itself.
type memo[V any] struct {
	mu       sync.Mutex
	capacity int
	order    *lru.List // front is most recently used; elements hold *memoItem[V]
	items    map[string]*lru.Element
}

type memoItem[V any] struct {
	key   string
	value V
}

func newMemo[V any](capacity int) *memo[V] {
	if capacity <= 0 {
		panic(fmt.Sprintf("sql: a memo of capacity %d holds nothing", capacity))
	}
	return &memo[V]{capacity: capacity, order: lru.New(), items: map[string]*lru.Element{}}
}

func (m *memo[V]) get(key string) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	m.order.MoveToFront(element)
	return element.Value.(*memoItem[V]).value, true
}

// put stores value under key, evicting the least recently used entry when
// the memo is full.
func (m *memo[V]) put(key string, value V) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, ok := m.items[key]; ok {
		element.Value.(*memoItem[V]).value = value
		m.order.MoveToFront(element)
		return
	}
	m.items[key] = m.order.PushFront(&memoItem[V]{key: key, value: value})
	if m.order.Len() > m.capacity {
		oldest := m.order.Back()
		m.order.Remove(oldest)
		delete(m.items, oldest.Value.(*memoItem[V]).key)
	}
}

func (m *memo[V]) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.order.Len()
}
