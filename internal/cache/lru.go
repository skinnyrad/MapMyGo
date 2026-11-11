package cache

import (
	"container/list"
	"sync"
)

// LRU is a concurrency-safe least-recently-used cache that evicts entries
// until the sum of their costs is at most maxCost.
type LRU[K comparable, V any] struct {
	mu      sync.Mutex
	maxCost int
	cost    int
	ll      *list.List
	items   map[K]*list.Element
}

type lruEntry[K comparable, V any] struct {
	key   K
	value V
	cost  int
}

func NewLRU[K comparable, V any](maxCost int) *LRU[K, V] {
	return &LRU[K, V]{
		maxCost: maxCost,
		ll:      list.New(),
		items:   make(map[K]*list.Element),
	}
}

func (c *LRU[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*lruEntry[K, V]).value, true
}

func (c *LRU[K, V]) Add(key K, value V, cost int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cost > c.maxCost {
		return
	}
	if el, ok := c.items[key]; ok {
		e := el.Value.(*lruEntry[K, V])
		c.cost += cost - e.cost
		e.value = value
		e.cost = cost
		c.ll.MoveToFront(el)
	} else {
		el := c.ll.PushFront(&lruEntry[K, V]{key: key, value: value, cost: cost})
		c.items[key] = el
		c.cost += cost
	}
	for c.cost > c.maxCost {
		back := c.ll.Back()
		e := back.Value.(*lruEntry[K, V])
		c.ll.Remove(back)
		delete(c.items, e.key)
		c.cost -= e.cost
	}
}
