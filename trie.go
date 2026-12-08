package fastloader

import (
	"hash/maphash"
	"sync/atomic"
)

const (
	// cellBits hash bits pick a cell at each level of a request's trie.
	cellBits     = 4
	cellsPerNode = 1 << cellBits
	cellMask     = cellsPerNode - 1
)

// cell is one place in a request's trie. leaf is the first key to reach it and child holds later
// keys. Each is set once by CAS and never changes, so a walk takes no lock and nothing is removed.
type cell[K comparable, V any] struct {
	leaf  atomic.Pointer[leaf[K, V]]
	child atomic.Pointer[node[K, V]]
}

type node[K comparable, V any] [cellsPerNode]cell[K, V]

// leaf holds a slot's hash, key and results, in a batch or a primed. A cell that holds it
// publishes the slot, and a lookup compares the key here without loading r.
type leaf[K comparable, V any] struct {
	hash uint64
	key  K
	r    *results[K, V]
	slot int
}

func (lf *leaf[K, V]) holds(key K, hash uint64) bool {
	return lf.hash == hash && lf.key == key
}

func (l *Loader[K, V]) hash(key K) uint64 {
	if h, ok := hookHash(key); ok {
		return h
	}
	return maphash.Comparable(l.seed, key)
}

// find returns key's leaf, or nil with the cell where an insert of key starts and the shift for the
// level below it. Past 64 bits the shift picks cell 0, so keys with equal hashes chain downward.
func (req *requestState[K, V]) find(key K, hash uint64) (*leaf[K, V], *cell[K, V], uint) {
	c, shift := &req.root[hash&cellMask], uint(cellBits)
	for {
		hookAt(siteFind)
		lf := c.leaf.Load()
		if lf == nil {
			return nil, c, shift
		}
		if lf.holds(key, hash) {
			return lf, nil, 0
		}
		below := c.child.Load()
		if below == nil {
			return nil, c, shift
		}
		c, shift = &below[(hash>>shift)&cellMask], shift+cellBits
	}
}

// insert publishes mine from cell c, where find stopped. It returns mine, or the leaf of a Load or
// Prime of the same key that published first.
func insert[K comparable, V any](c *cell[K, V], shift uint, mine *leaf[K, V]) *leaf[K, V] {
	key := mine.key
	for {
		hookAt(siteLeafCAS)
		cur := c.leaf.Load()
		if cur == nil {
			hookAt(siteLeafEmpty)
			if c.leaf.CompareAndSwap(nil, mine) {
				return mine
			}
			cur = c.leaf.Load()
		}
		if cur.holds(key, mine.hash) {
			return cur
		}
		below := c.child.Load()
		if below == nil {
			// The node is private until the CAS. A loser drops its own and descends into the winner's.
			hookAt(siteChildCAS)
			fresh := new(node[K, V])
			if c.child.CompareAndSwap(nil, fresh) {
				below = fresh
			} else {
				below = c.child.Load()
			}
		}
		c, shift = &below[(mine.hash>>shift)&cellMask], shift+cellBits
	}
}

// resolve returns the slot the caller waits on, the key's leaf or a slot it claims and publishes.
// Hashing already happened, so nothing here can panic.
func (req *requestState[K, V]) resolve(key K, hash uint64) (*results[K, V], int) {
	found, c, shift := req.find(key, hash)
	if found != nil {
		return found.r, found.slot
	}
	b, mine := req.claim(key, hash)
	won := insert(c, shift, mine)
	if won != mine {
		// A Load or Prime of the same key published first, maybe into another batch. Nobody waits
		// on this slot, so mark it dead and wait on the winner's.
		hookAt(siteDeadSlot)
		dead := b.dead.Load()
		if dead == nil {
			slots := int(req.l.capacity)
			if req.l.wait < 0 {
				slots = 1
			}
			fresh := newSlotSet(slots)
			if b.dead.CompareAndSwap(nil, &fresh) {
				dead = &fresh
			} else {
				dead = b.dead.Load()
			}
		}
		dead.add(mine.slot)
	}
	b.commit()
	return won.r, won.slot
}

// primed holds a resolved single-slot result, its value, and the leaf that publishes it with its
// key, in one allocation.
type primed[K comparable, V any] struct {
	r    results[K, V]
	val  [1]V
	leaf leaf[K, V]
}

// closedDone is the done channel of every primed result; nothing waits on it to order anything.
var closedDone = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// prime publishes key and val unless the request already has a leaf for key.
func (req *requestState[K, V]) prime(key K, val V, hash uint64) {
	found, c, shift := req.find(key, hash)
	if found != nil {
		hookAt(sitePrimeDrop)
		return
	}
	pr := &primed[K, V]{}
	pr.val[0] = val
	pr.r.vals, pr.r.done = pr.val[:], closedDone
	pr.leaf = leaf[K, V]{hash: hash, key: key, r: &pr.r}
	if insert(c, shift, &pr.leaf) != &pr.leaf {
		hookAt(sitePrimeDrop)
	}
}
