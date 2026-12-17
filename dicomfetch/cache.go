package dicomfetch

import (
	"container/list"
	"sync"

	"github.com/neomat-prog/go-dicom-gateway/source"
)

// instanceCache is an LRU cache bounded by total instance bytes. A maxBytes of
// zero means unbounded.
type instanceCache struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[source.InstanceRef]*list.Element // values are *FetchedInstance
}

func newInstanceCache(maxBytes int64) *instanceCache {
	return &instanceCache{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[source.InstanceRef]*list.Element),
	}
}

func (c *instanceCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

func (c *instanceCache) bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curBytes
}

func (c *instanceCache) get(ref source.InstanceRef) (FetchedInstance, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[ref]
	if !ok {
		return FetchedInstance{}, false
	}
	c.ll.MoveToFront(el) // recency update
	return *el.Value.(*FetchedInstance), true
}

func (c *instanceCache) put(instance FetchedInstance) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if el, ok := c.items[instance.Ref]; ok {
		cached := el.Value.(*FetchedInstance)
		c.curBytes += int64(len(instance.Data)) - int64(len(cached.Data))
		*cached = instance
		c.ll.MoveToFront(el)
	} else {
		c.items[instance.Ref] = c.ll.PushFront(&instance)
		c.curBytes += int64(len(instance.Data))
	}

	if c.maxBytes <= 0 {
		return
	}
	for c.curBytes > c.maxBytes && c.ll.Len() > 1 {
		c.evictOldest()
	}
}

func (c *instanceCache) evictOldest() {
	el := c.ll.Back()
	if el == nil {
		return
	}
	evicted := el.Value.(*FetchedInstance)
	c.ll.Remove(el)
	delete(c.items, evicted.Ref)
	c.curBytes -= int64(len(evicted.Data))
}
