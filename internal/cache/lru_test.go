package cache

import "testing"

func TestLRUEvictsLeastRecentlyUsed(t *testing.T) {
	c := NewLRU[string, int](10)
	c.Add("a", 1, 4)
	c.Add("b", 2, 4)
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a should be present")
	}
	c.Add("c", 3, 4) // evicts b, the least recently used

	if _, ok := c.Get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("a = %v, %v", v, ok)
	}
	if v, ok := c.Get("c"); !ok || v != 3 {
		t.Fatalf("c = %v, %v", v, ok)
	}
}

func TestLRURejectsOversizedEntries(t *testing.T) {
	c := NewLRU[string, int](5)
	c.Add("big", 1, 6)
	if _, ok := c.Get("big"); ok {
		t.Fatal("entry larger than the cache should not be stored")
	}
}

func TestLRUUpdatesExistingKey(t *testing.T) {
	c := NewLRU[string, int](10)
	c.Add("a", 1, 4)
	c.Add("a", 2, 6)
	if v, ok := c.Get("a"); !ok || v != 2 {
		t.Fatalf("a = %v, %v", v, ok)
	}
	c.Add("b", 3, 5) // total cost 11 > 10, so a is evicted
	if _, ok := c.Get("a"); ok {
		t.Fatal("a should have been evicted after the cost grew")
	}
}
