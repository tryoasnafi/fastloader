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

// cell is one place in a request's trie. leaf holds the first key to reach it and child holds
// later keys. child is set once by CAS. leaf is set by CAS and then only swapped for another leaf
// of the same key, so a cell never loses its key, a walk takes no lock, and nothing is removed.
type cell[K comparable, V any] struct {
	leaf  atomic.Pointer[leaf[K, V]]
	child atomic.Pointer[node[K, V]]
}

type node[K comparable, V any] [cellsPerNode]cell[K, V]

// leaf holds a slot's hash, key and results. The slot sits in a batch, or in a primed value. A
// cell that holds the leaf publishes the slot, and a lookup compares the key here without loading
// r. A marker is a leaf whose r is nil. Invalidate swaps one in for the key's leaf, walks for other
// keys pass it, and the next Load or Prime of the key swaps its own leaf in for it.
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

// find returns the cell where key's walk stops, with key's leaf or marker when the cell holds one,
// and the shift for the level below it. An insert of key starts at that cell. Past 64 bits the
// shift picks cell 0, so keys with equal hashes chain downward.
func (req *requestState[K, V]) find(key K, hash uint64) (*leaf[K, V], *cell[K, V], uint) {
	c, shift := &req.root[hash&cellMask], uint(cellBits)
	for {
		hookAt(siteFind)
		lf := c.leaf.Load()
		if lf == nil {
			return nil, c, shift
		}
		if lf.holds(key, hash) {
			return lf, c, shift
		}
		below := c.child.Load()
		if below == nil {
			return nil, c, shift
		}
		c, shift = &below[(hash>>shift)&cellMask], shift+cellBits
	}
}

// insert publishes mine from cell c, where find stopped and saw seen, key's marker or nil. It
// returns mine, or the leaf of a Load or Prime of the same key that published first, with the cell
// that holds it. It returns nil on a marker newer than seen: an Invalidate swapped out key's leaf
// after find, so the caller must find key again.
func insert[K comparable, V any](c *cell[K, V], shift uint, mine, seen *leaf[K, V]) (*leaf[K, V], *cell[K, V]) {
	key := mine.key
	for {
		hookAt(siteLeafCAS)
		cur := c.leaf.Load()
		if cur == nil {
			hookAt(siteLeafEmpty)
			if c.leaf.CompareAndSwap(nil, mine) {
				return mine, c
			}
			cur = c.leaf.Load()
		}
		if cur.holds(key, mine.hash) {
			if cur.r != nil {
				return cur, c
			}
			if cur != seen {
				return nil, c
			}
			hookAt(siteMarkerSeen)
			if c.leaf.CompareAndSwap(cur, mine) {
				return mine, c
			}
			// A Load or Prime of the key swapped its leaf in for the marker first. Look again.
			continue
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

// resolve returns the slot the caller waits on, the key's leaf or a slot it claims and publishes,
// with the caller counted as one of its batch's waiters. Hashing already happened, so nothing here
// can panic.
func (req *requestState[K, V]) resolve(key K, hash uint64) (*results[K, V], int) {
	for {
		found, c, shift := req.find(key, hash)
		if found != nil && found.r != nil {
			if found.r.join() {
				return found.r, found.slot
			}
			req.swapInMarker(found, c)
			continue
		}
		b, mine := req.claim(key, hash)
		won, wonCell := insert(c, shift, mine, found)
		if won != mine {
			// Nobody waits on this slot, so mark it dead. A Load or Prime of the same key published
			// first, maybe into another batch, or an Invalidate came between find and insert.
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
		// Join before the commit, so the batch cannot run before its claimers count as waiters.
		joined := won != nil && won.r.join()
		b.commit()
		if joined {
			return won.r, won.slot
		}
		if won != nil {
			// Every caller waiting on won's batch left before this one joined.
			req.swapInMarker(won, wonCell)
		}
		// A swapped-out leaf may sit in this slot's batch, so a slot here would send the key to
		// one Fetch twice. Start over from a find that sees the new marker.
	}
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

// prime publishes key and val unless the request already has a result for key. A marker, or the
// leaf of an abandoned batch, counts as none.
func (req *requestState[K, V]) prime(key K, val V, hash uint64) {
	var pr *primed[K, V]
	for {
		found, c, shift := req.find(key, hash)
		if found != nil && found.r != nil {
			if !found.r.abandoned() {
				hookAt(sitePrimeDrop)
				return
			}
			req.swapInMarker(found, c)
			continue
		}
		if pr == nil {
			pr = &primed[K, V]{}
			pr.val[0] = val
			pr.r.vals, pr.r.done = pr.val[:], closedDone
			pr.leaf = leaf[K, V]{hash: hash, key: key, r: &pr.r}
		}
		won, wonCell := insert(c, shift, &pr.leaf, found)
		if won == &pr.leaf {
			return
		}
		if won != nil {
			if !won.r.abandoned() {
				hookAt(sitePrimeDrop)
				return
			}
			req.swapInMarker(won, wonCell)
		}
		// An Invalidate swapped in a marker after find, or an abandoned leaf is gone. Find again.
	}
}

// invalidate swaps a marker in for key's leaf. A key with no leaf, or a marker already, is left
// alone.
func (req *requestState[K, V]) invalidate(key K, hash uint64) {
	found, c, _ := req.find(key, hash)
	if found == nil || found.r == nil {
		return
	}
	req.swapInMarker(found, c)
}

// swapInMarker CASes a marker in for lf, its key's leaf in cell c, so the next Load or Prime of the
// key publishes a leaf of its own. Invalidate calls it, and so does a caller that meets the leaf of
// an abandoned batch.
func (req *requestState[K, V]) swapInMarker(lf *leaf[K, V], c *cell[K, V]) {
	// Seal the leaf's batch if it is still open, or a Load that finds the marker could claim a slot
	// beside the leaf's and one Fetch would get the key twice. A batch past req.cur is sealed.
	hookAt(siteSeal)
	if b := req.cur.Load(); b != nil && lf.r == &b.results && b.seal() {
		go b.execute()
	}
	hookAt(siteInvalidate)
	// Only swapInMarker swaps out a leaf, and only for a marker, so a lost CAS means another call
	// did it first.
	c.leaf.CompareAndSwap(lf, &leaf[K, V]{hash: lf.hash, key: lf.key})
}
