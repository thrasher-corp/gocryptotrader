package cache

// New returns a new concurrent-safe LRU cache with input capacity
func New(capacity uint64) *LRUCache {
	return &LRUCache{
		lru: NewLRUCache(capacity),
	}
}

// Add adds a new entry to the cache. It ignores keys that are unequal to
// themselves, such as NaN, as documented by [LRU.Add].
func (l *LRUCache) Add(k, v any) {
	l.m.Lock()
	defer l.m.Unlock()
	l.lru.Add(k, v)
}

// Get looks up a key's value from the cache.
func (l *LRUCache) Get(key any) (value any) {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.Get(key)
}

// Peek looks up a key's value from the cache without marking it as recently used.
func (l *LRUCache) Peek(key any) (value any) {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.Peek(key)
}

// getOldest looks up old key's value from the cache
func (l *LRUCache) getOldest() (key, value any) {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.getOldest()
}

// getNewest looks up a key's value from the cache.
func (l *LRUCache) getNewest() (key, value any) {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.getNewest()
}

// ContainsOrAdd returns true for an existing key. Otherwise it calls [LRU.Add]
// and returns false, including for ignored keys.
func (l *LRUCache) ContainsOrAdd(key, value any) bool {
	l.m.Lock()
	defer l.m.Unlock()
	if l.lru.Contains(key) {
		return true
	}
	l.lru.Add(key, value)
	return false
}

// Contains checks if cache contains key
func (l *LRUCache) Contains(key any) bool {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.Contains(key)
}

// Remove entry from cache
func (l *LRUCache) Remove(key any) bool {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.Remove(key)
}

// Clear is used to clear the cache.
func (l *LRUCache) Clear() {
	l.m.Lock()
	l.lru.Clear()
	l.m.Unlock()
}

// Len returns the number of items in the cache.
func (l *LRUCache) Len() uint64 {
	l.m.Lock()
	defer l.m.Unlock()
	return l.lru.Len()
}

// SetCapacity resizes the cache in place, evicting the least recently used entries.
// A zero capacity removes all entries and prevents new entries being retained.
func (l *LRUCache) SetCapacity(capacity uint64) {
	l.m.Lock()
	defer l.m.Unlock()
	l.lru.Cap = capacity
	for l.lru.Len() > capacity {
		l.lru.removeOldestEntry()
	}
}
